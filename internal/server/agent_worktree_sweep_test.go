package server

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// seedStoppedAgentWithOwnWorktree makes an agent of the fixture's project with an own worktree on disk, records the worktree,
// and leaves the agent's desired and observed state to the caller.
func seedStoppedAgentWithOwnWorktree(t *testing.T, f *fixture, roomID, id, slug string, desired, observed string) (store.AgentWorktree, string) {
	t.Helper()
	name := store.AgentWorktreeName(roomID, slug)
	created, err := worktree.Ensure(t.Context(), f.project.Folder, name, "")
	if err != nil || created.State != "ready" {
		t.Fatalf("ensure %s: %+v err=%v", name, created, err)
	}
	checkout := "chk_" + id
	owner := f.ownerUserID(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, checkout, f.project.ID, f.machineID, created.Path); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired,observed)
			VALUES (?,?,?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,?,'key',?,'now',?,?,?)`,
			id, slug, f.project.ID, f.machineID, checkout, owner, roomID, desired, observed)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,'agent',?,'now')`, roomID, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	own := store.AgentWorktree{AgentID: id, RoomID: roomID, MachineID: f.machineID, Name: name, Branch: "aimebu/" + name,
		Path: created.Path, BaseRef: created.BaseRef, BaseCommit: created.BaseCommit}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error { return tx.RecordAgentWorktree(own) }); err != nil {
		t.Fatal(err)
	}
	return own, created.Path
}

// A fully stopped agent's own worktree is swept whatever state its room is in, by the closed-room keep rules: a clean one is
// removed even when its branch is unmerged, the branch is kept under its own name, the agent is sent back to its room's
// checkout, and an unmerged branch keeps nothing from the decision. An untracked file keeps the worktree as preserved, and an
// agent that is not fully stopped is not a candidate at all.
func TestAgentSweepRemovesAStoppedAgentsCleanWorktreeAndKeepsTheBranch(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Agent sweep", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	clean, cleanPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_clean", "cleaner", "stopped", "stopped")
	if err := os.WriteFile(filepath.Join(cleanPath, "wip.txt"), []byte("unmerged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, cleanPath, "add", "wip.txt")
	gitTest(t, cleanPath, "commit", "-qm", "unmerged work")
	_, dirtyPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_dirty", "dirty", "stopped", "stopped")
	if err := os.WriteFile(filepath.Join(dirtyPath, "draft.txt"), []byte("unfinished\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, busyPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_busy", "busy", "active", "idle")

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	if _, err := os.Stat(cleanPath); !os.IsNotExist(err) {
		t.Fatalf("a stopped agent's clean worktree survived the sweep: %v", err)
	}
	own, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_sweep_clean")
	if err != nil || !found || own.State != "removed" {
		t.Fatalf("clean=%+v found=%v err=%v", own, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/"+clean.Branch)
	path, err := f.db.AgentCheckoutPath(t.Context(), "agt_sweep_clean")
	if err != nil || path != root {
		t.Fatalf("the agent should be back at the project folder: %q err=%v", path, err)
	}
	if _, err := os.Stat(dirtyPath); err != nil {
		t.Fatalf("the dirty worktree was removed: %v", err)
	}
	dirty, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_sweep_dirty")
	if err != nil || !found || dirty.State != "preserved" {
		t.Fatalf("dirty=%+v found=%v err=%v", dirty, found, err)
	}
	if _, err := os.Stat(busyPath); err != nil {
		t.Fatalf("an active agent's worktree was removed: %v", err)
	}
	if busy, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_sweep_busy"); err != nil || !found || busy.State != "ready" {
		t.Fatalf("busy=%+v found=%v err=%v", busy, found, err)
	}
}

// A stopped agent's own worktree left on the agent's own local branch follows the same branch rules as a closed room's:
// a clean one is removed (both branches keep every commit) and the agent is sent back to its room's checkout; a dirty one
// stays preserved and the reclaim of the build output still runs.
func TestAgentSweepRemovesAStoppedAgentsWorktreeOnAnotherBranch(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	// The project ignores its build directory, so the kept worktree has something the reclaim may take.
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore the build")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Agent branch sweep", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	clean, cleanPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_branch_clean", "branchclean", "stopped", "stopped")
	gitTest(t, cleanPath, "checkout", "-qb", "agent-branch")
	_, dirtyPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_branch_dirty", "branchdirty", "stopped", "stopped")
	gitTest(t, dirtyPath, "checkout", "-qb", "agent-branch-dirty")
	if err := os.MkdirAll(filepath.Join(dirtyPath, "target"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirtyPath, "target", "out"), []byte("built\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirtyPath, "draft.txt"), []byte("unfinished\n"), 0600); err != nil {
		t.Fatal(err)
	}

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	if _, err := os.Stat(cleanPath); !os.IsNotExist(err) {
		t.Fatalf("a stopped agent's clean worktree on another branch survived the sweep: %v", err)
	}
	own, found, err := f.db.AgentWorktreeOf(t.Context(), clean.AgentID)
	if err != nil || !found || own.State != "removed" {
		t.Fatalf("clean=%+v found=%v err=%v", own, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/"+clean.Branch)
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/agent-branch")
	path, err := f.db.AgentCheckoutPath(t.Context(), clean.AgentID)
	if err != nil || path != root {
		t.Fatalf("the agent should be back at the project folder: %q err=%v", path, err)
	}
	if _, err := os.Stat(dirtyPath); err != nil {
		t.Fatalf("the dirty worktree on another branch was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirtyPath, "target", "out")); !os.IsNotExist(err) {
		t.Fatalf("the reclaim did not run for the preserved worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dirtyPath, "draft.txt")); err != nil {
		t.Fatalf("the kept work was removed: %v", err)
	}
	dirty, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_sweep_branch_dirty")
	if err != nil || !found || dirty.State != "preserved" {
		t.Fatalf("dirty=%+v found=%v err=%v", dirty, found, err)
	}
	gitTest(t, root, "rev-parse", "--verify", "refs/heads/agent-branch-dirty")
}

// The removal and the detach race an agent's start: a resume that lands while the sweep holds the worktree lock — after the
// folder is gone, before the detach — leaves the row exactly as it was, never marked removed, and the agent desired active.
// Its spawn then fails worktree_gone and the desired state survives the failure; once the agent is stopped again, the next
// pass completes the removal of the missing path and the detach, which puts the agent on its room's checkout. A resume does
// not re-create the agent's own worktree; a new spawn naming the same slug makes it from the branch again, with its HEAD on
// the branch's last commit.
func TestAgentSweepRaceKeepsTheRowReadyAndTheAgentFailsItsSpawn(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Sweep race", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	own, ownPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_race", "racer", "stopped", "stopped")
	if err := os.WriteFile(filepath.Join(ownPath, "wip.txt"), []byte("unmerged\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, ownPath, "add", "wip.txt")
	gitTest(t, ownPath, "commit", "-qm", "unmerged work")
	pin := gitRevParse(t, ownPath, "rev-parse", "HEAD")

	actor := f.ownerUserID(t)
	resume := func() {
		t.Helper()
		card, err := f.db.AgentCardByID(t.Context(), own.AgentID)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.SetAgentDesired(own.AgentID, actor, "active", card.DesiredRev)
			return err
		}); err != nil {
			t.Fatalf("the resume through the store path failed: %v", err)
		}
	}
	original := agentSweepDetachSeam
	var raced bool
	agentSweepDetachSeam = func(agentID string) {
		if agentID == own.AgentID && !raced {
			raced = true
			resume()
		}
	}
	t.Cleanup(func() { agentSweepDetachSeam = original })

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	racedRow, found, err := f.db.AgentWorktreeOf(t.Context(), own.AgentID)
	if err != nil || !found || racedRow.State != "ready" {
		t.Fatalf("the raced row must stay ready, never removed: %+v found=%v err=%v", racedRow, found, err)
	}
	if _, err := os.Stat(ownPath); !os.IsNotExist(err) {
		t.Fatalf("the folder is already gone: %v", err)
	}
	card, err := f.db.AgentCardByID(t.Context(), own.AgentID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("the agent is desired active after the raced start: %+v err=%v", card, err)
	}

	// The spawn then fails worktree_gone, classified before it is stored, and the desired state survives the failure.
	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: own.AgentID, Generation: card.Generation}})
	defer conn.Close(websocket.StatusNormalClosure, "")
	rawMessage := protocol.SpawnCheckoutGonePrefix + "/removed/agent-worktree"
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.SpawnResult, AgentID: own.AgentID, Generation: card.Generation,
		ReqID: fmt.Sprintf("%s/%d", own.AgentID, card.Generation), Result: "error", Message: rawMessage})
	writeCtx, writeCancel := context.WithTimeout(context.Background(), waitGuard)
	defer writeCancel()
	if err := conn.Write(writeCtx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), time.Second)
	defer readCancel()
	if _, _, err := conn.Read(readCtx); err == nil {
		t.Fatal("a checkout-gone spawn_result must not be answered with an error frame")
	}
	reader, err := sql.Open("sqlite", "file:"+f.db.DBPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	var failures int
	var reason string
	if err := reader.QueryRow(`SELECT COUNT(*), COALESCE(MAX(json_extract(payload_json,'$.reason')),'')
		FROM event WHERE agent_id=? AND kind='agent_spawn_failed'`, own.AgentID).Scan(&failures, &reason); err != nil {
		t.Fatal(err)
	}
	if failures != 1 || reason != protocol.SpawnRefusedWorktreeGone {
		t.Fatalf("failures=%d reason=%q", failures, reason)
	}
	card, err = f.db.AgentCardByID(t.Context(), own.AgentID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("the failed spawn leaves the desired state intact: %+v err=%v", card, err)
	}

	// The agent is stopped again explicitly; the next pass completes the removal of the missing path and the detach. One pass
	// resets the spent cursor, the next one carries out the work.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.SetAgentDesired(own.AgentID, actor, "stopped", card.DesiredRev)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.sweepStoppedAgentWorktrees(t.Context())
	f.srv.sweepStoppedAgentWorktrees(t.Context())
	detached, found, err := f.db.AgentWorktreeOf(t.Context(), own.AgentID)
	if err != nil || !found || detached.State != "removed" {
		t.Fatalf("the next pass completes the detach: %+v found=%v err=%v", detached, found, err)
	}
	path, err := f.db.AgentCheckoutPath(t.Context(), own.AgentID)
	if err != nil || path != root {
		t.Fatalf("the agent is back at the project folder: %q err=%v", path, err)
	}

	// A new spawn naming the same slug makes the agent's own worktree from its branch again, with its HEAD on its last commit;
	// a resume would only land the agent on the room checkout asserted above, not re-create the worktree.
	machine, err := f.db.HostMachine(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	slug := "racer"
	recreated, reason := f.srv.agentWorktreeFor(t.Context(), room, machine, &slug, "")
	if reason != "" {
		t.Fatalf("the resumed agent's worktree: %s", reason)
	}
	if head := gitRevParse(t, recreated.Path, "rev-parse", "HEAD"); head != pin {
		t.Fatalf("re-created HEAD=%s, want the branch's last commit %s", head, pin)
	}
}

// The preserved agent rows rotate like the preserved room rows: one re-check offers at most 50 from a cursor over (agent,
// machine) that carries across runs, so a server with many kept agent worktrees spreads the git work over runs and the next
// run carries on from where the cursor stopped.
func TestAgentSweepRecheckCarriesOnFromTheCursor(t *testing.T) {
	f := newFixture(t)
	f.seed()
	seedGitProject(t, f.project.Folder)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Cursor", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	const total = 55
	owner := f.ownerUserID(t)
	for i := 0; i < total; i++ {
		id := fmt.Sprintf("agt_sweep_cur_%02d", i)
		name := room.ID + "-cur" + fmt.Sprintf("%02d", i)
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`,
				"chk_"+id, f.project.ID, f.machineID, fmt.Sprintf("/tmp/agent-sweep-cursor/%02d", i)); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired,observed)
				VALUES (?,?,?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,?,'key',?,'now',?,'stopped','stopped')`,
				id, fmt.Sprintf("cur%02d", i), f.project.ID, f.machineID, "chk_"+id, owner, room.ID); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO agent_worktree(agent_id,room_id,machine_id,name,branch_name,canonical_path,base_ref,base_commit,dirty_base_count,state,created_at,updated_at)
				VALUES (?,?,?,?,?,?,?,?,'0','preserved','now','now')`, id, room.ID, f.machineID, name, "aimebu/"+name,
				fmt.Sprintf("/tmp/agent-sweep-cursor/%02d", i), "main", "base")
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (removed, preserved int) {
		t.Helper()
		if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
			rows, err := tx.QueryContextRows(`SELECT state, COUNT(*) FROM agent_worktree WHERE agent_id LIKE 'agt_sweep_cur_%' GROUP BY state`)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var name string
				var count int
				if err := rows.Scan(&name, &count); err != nil {
					return err
				}
				if name == "removed" {
					removed = count
				}
				if name == "preserved" {
					preserved = count
				}
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		return removed, preserved
	}
	f.srv.recheckPreservedAgentWorktrees(t.Context())
	removed, preserved := state()
	if removed != 50 || preserved != total-50 {
		t.Fatalf("the first re-check must offer at most 50: removed=%d preserved=%d", removed, preserved)
	}
	f.srv.recheckPreservedAgentWorktrees(t.Context())
	removed, preserved = state()
	if removed != total || preserved != 0 {
		t.Fatalf("the next re-check carries on from the cursor: removed=%d preserved=%d", removed, preserved)
	}
	for i := 0; i < total; i++ {
		path, err := f.db.AgentCheckoutPath(t.Context(), fmt.Sprintf("agt_sweep_cur_%02d", i))
		if err != nil || path != f.project.Folder {
			t.Fatalf("agent %d is not back at the project folder: %q err=%v", i, path, err)
		}
	}
}

// A sweep guard question that names the worktree as the operation's room and the owning room as the allowed room exempts the
// agent's own records: an old supervisor that predates worktree_allowed_room is answered from room_id instead, which exempts
// nothing for an agent worktree and fails closed with the row kept.
func TestAgentSweepGuardQuestionNamesTheAllowedRoom(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Guard", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	own, ownPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_sweep_guard", "guard", "stopped", "stopped")
	inUse, owned, err := f.db.WorktreeGuard(t.Context(), f.machineID, ownPath, room.ID)
	if err != nil || inUse || owned {
		t.Fatalf("the owning room's records must not own the agent's own worktree: inUse=%t owned=%t err=%v", inUse, owned, err)
	}
	inUse, owned, err = f.db.WorktreeGuard(t.Context(), f.machineID, ownPath, own.Name)
	if err != nil || inUse || !owned {
		t.Fatalf("a guard question without the allowed room fails closed: inUse=%t owned=%t err=%v", inUse, owned, err)
	}
	if _, err := os.Stat(ownPath); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(own.Name, room.ID) {
		t.Fatalf("name %q", own.Name)
	}
}

// An agent-tool resume activates the agent the way person control does, so it must hold the agent's own worktree lock the
// same way: a resume that arrives while the sweep holds the lock waits for it instead of activating the agent while the
// removal of its worktree is under way.
func TestAgentToolResumeWaitsForTheAgentWorktreeLock(t *testing.T) {
	f := newFixture(t)
	f.seed()
	seedGitProject(t, f.project.Folder)
	own, _ := seedStoppedAgentWithOwnWorktree(t, f, f.room.ID, "agt_lock_resume", "locker", "stopped", "stopped")
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "locklead")

	release := f.srv.lockAgentWorktree(own.Name)
	type posted struct {
		resp *http.Response
		err  error
	}
	done := make(chan posted, 1)
	go func() {
		data, _ := json.Marshal(map[string]string{"reason": "wait for the sweep"})
		req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/agents/"+own.AgentID+"/resume", bytes.NewReader(data))
		if err != nil {
			done <- posted{err: err}
			return
		}
		req.Header.Set("Authorization", "Bearer "+leadKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "lock-resume-1")
		resp, err := http.DefaultClient.Do(req)
		done <- posted{resp: resp, err: err}
	}()
	select {
	case p := <-done:
		if p.err != nil {
			t.Fatalf("the resume request failed while the sweep's lock was held: %v", p.err)
		}
		t.Fatalf("the resume finished while the sweep's worktree lock was still held: status=%d", p.resp.StatusCode)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	var p posted
	select {
	case p = <-done:
	case <-time.After(waitGuard):
		timedOut(t, "the resume finishing after the lock was released", waitGuard)
	}
	if p.err != nil {
		t.Fatalf("the resume request failed: %v", p.err)
	}
	if p.resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(p.resp.Body)
		p.resp.Body.Close()
		t.Fatalf("resume status=%d body=%s", p.resp.StatusCode, body)
	}
	p.resp.Body.Close()
	card, err := f.db.AgentCardByID(t.Context(), own.AgentID)
	if err != nil || card.Desired != "active" {
		t.Fatalf("the resumed agent is desired active: %+v err=%v", card, err)
	}
}

// The stopped-agent sweep follows the closed-room keeps for the shared .aimebu/scratch and .aimebu/logs exemption: a clean
// agent worktree with only those plus ignored build output is removed, a loose .aimebu file keeps the worktree, and a dirty
// kept worktree still gives back its exempt scratch/logs and build output.
func TestAgentSweepReclaimsScratchAndLogsForCleanAndKeepsLooseAndDirty(t *testing.T) {
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("target/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, root, "add", ".gitignore")
	gitTest(t, root, "commit", "-qm", "ignore build")
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Agent scratch sweep", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	write := func(base, rel, content string) {
		t.Helper()
		path := filepath.Join(base, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	clean, cleanPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_scratch_clean", "scratchclean", "stopped", "stopped")
	write(cleanPath, ".aimebu/scratch/x.log", "scratch\n")
	write(cleanPath, ".aimebu/logs/run.log", "log\n")
	write(cleanPath, "target/out", "built\n")
	loose, loosePath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_scratch_loose", "scratchloose", "stopped", "stopped")
	write(loosePath, ".aimebu/note.txt", "mine\n")
	dirty, dirtyPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_scratch_dirty", "scratchdirty", "stopped", "stopped")
	if err := os.WriteFile(filepath.Join(dirtyPath, "tracked.txt"), []byte("uncommitted\n"), 0600); err != nil {
		t.Fatal(err)
	}
	write(dirtyPath, ".aimebu/scratch/x.log", "scratch\n")
	write(dirtyPath, ".aimebu/logs/run.log", "log\n")
	write(dirtyPath, "target/out", "built\n")

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	if _, err := os.Stat(cleanPath); !os.IsNotExist(err) {
		t.Fatalf("a clean agent worktree with scratch, logs and build output survived the sweep: %v", err)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), clean.AgentID); err != nil || !found || own.State != "removed" {
		t.Fatalf("clean agent=%+v found=%v err=%v", own, found, err)
	}
	if _, err := os.Stat(loosePath); err != nil {
		t.Fatalf("a loose .aimebu file did not keep the agent worktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(loosePath, ".aimebu", "note.txt")); err != nil {
		t.Fatalf("the loose note was removed: %v", err)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), loose.AgentID); err != nil || !found || own.State != "preserved" {
		t.Fatalf("loose agent=%+v found=%v err=%v", own, found, err)
	}
	if data, err := os.ReadFile(filepath.Join(dirtyPath, "tracked.txt")); err != nil || string(data) != "uncommitted\n" {
		t.Fatalf("the dirty tracked file changed: %q err=%v", data, err)
	}
	for _, rel := range []string{".aimebu/scratch", ".aimebu/logs", "target"} {
		if _, err := os.Stat(filepath.Join(dirtyPath, filepath.FromSlash(rel))); !os.IsNotExist(err) {
			t.Fatalf("exempt or build dir %s survived the kept agent worktree reclaim: %v", rel, err)
		}
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), dirty.AgentID); err != nil || !found || own.State != "preserved" {
		t.Fatalf("dirty agent=%+v found=%v err=%v", own, found, err)
	}
}
