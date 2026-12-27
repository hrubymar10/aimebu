package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// makeOwnWorktree makes an agent worktree the way a spawn request does, on the fixture's host machine, and returns it with its
// per-name lock still held (the caller releases it with own.Done() after the rollback it drives).
func makeOwnWorktree(t *testing.T, f *fixture, slug string) *store.AgentWorktree {
	t.Helper()
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	name := slug
	own, reason := f.srv.agentWorktreeFor(t.Context(), f.room, machine, &name, "")
	if own == nil {
		t.Fatalf("make worktree: %s", reason)
	}
	if !own.Fresh {
		t.Fatalf("a worktree made at a free name must be fresh: %+v", own)
	}
	return own
}

// A spawn request that fails after making the worktree must not take a late edit with it: the rollback asks the keep rules a
// manual removal applies without force, and an edit between the making and the rollback preserves the checkout.
func TestFailedRequestRollbackKeepsALateTrackedEdit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "lateedit")
	defer own.Done()
	if err := os.WriteFile(filepath.Join(own.Path, "tracked.txt"), []byte("late edit\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(own.Path); err != nil {
		t.Fatalf("a late edit must keep the checkout: %v", err)
	}
	body, err := os.ReadFile(filepath.Join(own.Path, "tracked.txt"))
	if err != nil || string(body) != "late edit\n" {
		t.Fatalf("the late edit must survive the rollback: %q %v", body, err)
	}
}

// Untracked files and ignored files are work the rollback cannot prove worthless, so both keep the checkout; an ignored file
// under .aimebu alone (the runtime's own) does not.
func TestFailedRequestRollbackKeepsUntrackedAndIgnoredFiles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "untracked")
	defer own.Done()
	if err := os.WriteFile(filepath.Join(own.Path, "note.txt"), []byte("untracked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(own.Path, "note.txt")); err != nil {
		t.Fatalf("an untracked file must keep the checkout: %v", err)
	}

	// An ignored file that is not the runtime's own keeps the checkout too.
	exclude := filepath.Join(f.project.Folder, ".git", "info", "exclude")
	if err := os.MkdirAll(filepath.Dir(exclude), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exclude, []byte("secret.txt\n.aimebu\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(own.Path, "secret.txt"), []byte("ignored\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ignored := filepath.Join(own.Path, ".aimebu", "runtime.file")
	if err := os.MkdirAll(filepath.Dir(ignored), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ignored, []byte("runtime\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(own.Path, "secret.txt")); err != nil {
		t.Fatalf("an ignored file that is not the runtime's own must keep the checkout: %v", err)
	}

	// A checkout whose only extra content is the runtime's own ignored .aimebu files is still taken away.
	if err := os.Remove(filepath.Join(own.Path, "note.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(own.Path, "secret.txt")); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(own.Path); !os.IsNotExist(err) {
		t.Fatalf("ignored .aimebu runtime files alone must not keep the checkout: %v", err)
	}
}

// A commit the request's branch picked up between the making and the rollback keeps the checkout: the rollback does not
// judge the branch's own history leniently the way the closed-room sweep does. A detached HEAD keeps it as well, through the
// branch refusal every removal applies.
func TestFailedRequestRollbackKeepsUnmergedWorkAndADetachedHead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "unmerged")
	defer own.Done()
	if err := os.WriteFile(filepath.Join(own.Path, "work.txt"), []byte("committed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, own.Path, "add", "work.txt")
	gitTest(t, own.Path, "commit", "-qm", "work")
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(own.Path, "work.txt")); err != nil {
		t.Fatalf("a commit on the branch must keep the checkout: %v", err)
	}
	if head := gitRevParse(t, own.Path, "rev-parse", "HEAD"); head == "" {
		t.Fatal("the branch's commit must stay reachable")
	}

	// A HEAD that left the branch is refused before anything is judged, on the force path too.
	detached := makeOwnWorktree(t, f, "detached")
	defer detached.Done()
	gitTest(t, detached.Path, "checkout", "--detach")
	f.srv.discardAgentWorktree(t.Context(), detached)
	if _, err := os.Stat(detached.Path); err != nil {
		t.Fatalf("a detached HEAD must keep the checkout: %v", err)
	}
}

// A nested repository inside the checkout is work the rollback must not delete.
func TestFailedRequestRollbackKeepsANestedRepository(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "nested")
	defer own.Done()
	nested := filepath.Join(own.Path, "bundle")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, nested, "init", "-q")
	gitTest(t, nested, "config", "user.name", "Test")
	gitTest(t, nested, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(nested, "inside.txt"), []byte("nested\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, nested, "add", "inside.txt")
	gitTest(t, nested, "commit", "-qm", "nested")
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(nested, "inside.txt")); err != nil {
		t.Fatalf("a nested repository must keep the checkout: %v", err)
	}
}

// A submodule the base commits: its folder is empty in a fresh worktree, and a repository started inside it (what a
// submodule update leaves) is work the rollback must not delete.
func TestFailedRequestRollbackKeepsAPopulatedSubmodule(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	lib := filepath.Join(t.TempDir(), "lib")
	if err := os.MkdirAll(lib, 0o755); err != nil {
		t.Fatal(err)
	}
	gitTest(t, lib, "init", "-q")
	gitTest(t, lib, "config", "user.name", "Test")
	gitTest(t, lib, "config", "user.email", "test@example.invalid")
	if err := os.WriteFile(filepath.Join(lib, "lib.txt"), []byte("lib\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, lib, "add", "lib.txt")
	gitTest(t, lib, "commit", "-qm", "lib")
	if err := os.WriteFile(filepath.Join(f.project.Folder, ".gitmodules"), []byte("[submodule \"lib\"]\n\tpath = lib\n\turl = "+lib+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, f.project.Folder, "add", ".gitmodules")
	gitTest(t, f.project.Folder, "update-index", "--add", "--cacheinfo", "160000,"+gitRevParse(t, lib, "rev-parse", "HEAD")+",lib")
	gitTest(t, f.project.Folder, "commit", "-qm", "add lib")
	sub := makeOwnWorktree(t, f, "submod")
	defer sub.Done()
	gitTest(t, sub.Path, "init", "-q", "lib")
	f.srv.discardAgentWorktree(t.Context(), sub)
	if _, err := os.Stat(filepath.Join(sub.Path, "lib")); err != nil {
		t.Fatalf("a populated submodule must keep the checkout: %v", err)
	}
}

// The rollback asks the worktree guard first: an active agent whose checkout is the folder, a queued command working in it,
// or another room's or agent's record over it keeps the checkout, and so does a guard that cannot answer.
func TestFailedRequestRollbackKeepsAWorktreeAnotherOwnerHolds(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "owned")
	defer own.Done()

	// An active agent seated in the folder.
	owner := f.ownerUserID(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`,
			"chk_rollback_busy", f.project.ID, f.machineID, own.Path); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at,home_room_id,desired,observed)
			VALUES (?,?,?,(SELECT id FROM role WHERE role_key='worker'),'fake','test','test','fake',?,?,'key',?,'now',?,?,?)`,
			"agt_rollback_busy", "busyrollback", f.project.ID, f.machineID, "chk_rollback_busy", owner, f.room.ID, "active", "idle")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(own.Path, "tracked.txt")); err != nil {
		t.Fatalf("an active agent in the folder must keep the checkout: %v", err)
	}

	// A queued command whose working directory is inside the folder holds it the same way.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id='agt_rollback_busy'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO command_job(id,agent_id,generation,machine_id,project_id,room_id,label,cmd,cwd,timeout_seconds,state,created_at)
			VALUES ('job_rollback_busy','agt_rollback_busy',0,?,?,?,'test','sleep 1',?,60,'queued','now')`,
			f.machineID, f.project.ID, f.room.ID, filepath.Join(own.Path, "sub"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(own.Path, "tracked.txt")); err != nil {
		t.Fatalf("a queued command in the folder must keep the checkout: %v", err)
	}

	// Another room's record over the folder is an owner too.
	// (A record of the spawning room itself is exempt in the guard: the name is fresh to the request, so a same-room record
	// can only describe the folder this request itself just ensured.)
	other, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "Other owner", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.RequestRoomWorktree(t.Context(), other.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.db.RecordRoomWorktree(t.Context(), other.ID, f.machineID, own.Path, "", "", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(filepath.Join(own.Path, "tracked.txt")); err != nil {
		t.Fatalf("another room's record over the folder must keep the checkout: %v", err)
	}
}

// A guard that cannot answer keeps the checkout: the rollback fails closed, the way the sweeps' removals do.
func TestFailedRequestRollbackKeepsTheCheckoutWhenTheGuardCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "guarderr")
	defer own.Done()
	// The premise: the fixture's own guard answers on an intact database, and the rollback on it removes a clean checkout, so
	// a keep behind the failing guard is caused by the failed guard alone.
	if _, _, err := f.srv.Store.WorktreeGuard(t.Context(), f.machineID, own.Path, f.room.ID); err != nil {
		t.Fatalf("the premise: the guard answers on an intact database: %v", err)
	}
	f.srv.discardAgentWorktree(t.Context(), own)
	if _, err := os.Stat(own.Path); !os.IsNotExist(err) {
		t.Fatalf("the premise: the rollback removes a clean checkout while the guard answers: %v", err)
	}
	// A second worktree under another name, for the rollback whose guard cannot answer. The guard's first query reads the
	// room_worktree_instance table, so the test drops that table in the fixture's own database before the rollback: the
	// guard then errors on it and the rollback keeps the folder. The rollback's own lookups (machine, folder) read other
	// tables and still answer, so the keep is caused by the failed guard alone; on a rollback that never asks the guard
	// (one that removes with force without looking) the drop changes nothing and the folder is deleted anyway.
	second := makeOwnWorktree(t, f, "guarderr2")
	defer second.Done()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TABLE room_worktree_instance`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f.srv.discardAgentWorktree(t.Context(), second)
	if _, err := os.Stat(filepath.Join(second.Path, "tracked.txt")); err != nil {
		t.Fatalf("a guard that cannot answer must keep the checkout: %v", err)
	}
}

// A clean checkout the request itself made is still taken away, and its branch stays for a later request to reuse.
func TestFailedRequestRollbackStillRemovesACleanCheckout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	own := makeOwnWorktree(t, f, "clean")
	f.srv.discardAgentWorktree(t.Context(), own)
	own.Done()
	if _, err := os.Stat(own.Path); !os.IsNotExist(err) {
		t.Fatalf("a clean checkout must still be removed: %v", err)
	}
	if out := gitRevParse(t, f.project.Folder, "branch", "--list", own.Branch); strings.TrimSpace(out) == "" {
		t.Fatalf("the branch must stay: %q", out)
	}
}

// rollbackRemoteFixture is a connected remote machine whose supervisor records every worktree frame and answers removals
// from a reply the test switches.
type rollbackRemoteFixture struct {
	machine store.Machine
	frames  []protocol.Frame
	reply   *worktree.Result
}

func newRollbackRemoteFixture(t *testing.T, f *fixture) *rollbackRemoteFixture {
	t.Helper()
	var remote store.Machine
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		var err error
		remote, err = tx.CreateMachine(store.Machine{Name: "rollback-remote", KeyHash: "rollback-remote-key", Approved: true})
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,?,'/remote/project')`, f.project.ID, remote.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := &machineConn{id: remote.ID, supportsPathProbe: true, supportsWorktree: true, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[conn.id] = conn
	f.srv.machineMu.Unlock()
	t.Cleanup(func() { close(conn.done) })
	remoteFixture := &rollbackRemoteFixture{machine: remote}
	stop := make(chan struct{})
	t.Cleanup(func() { close(stop) })
	go func() {
		for {
			select {
			case request := <-conn.sendQueue:
				conn.harnessMu.Lock()
				waiter := conn.pathPending[request.ReqID]
				conn.harnessMu.Unlock()
				if waiter == nil {
					continue
				}
				if request.Type == protocol.PathProbe {
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: request.ReqID, CanonicalPath: request.CheckoutPath}
					continue
				}
				if request.Type != protocol.WorktreeOp || request.WorktreeAction != "remove" {
					waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID,
						Code: "worktree_failed", Message: "unexpected frame"}
					continue
				}
				remoteFixture.frames = append(remoteFixture.frames, request)
				payload, _ := json.Marshal(worktree.Result{State: "removed", Path: request.RoomID})
				if remoteFixture.reply != nil {
					payload, _ = json.Marshal(*remoteFixture.reply)
				}
				waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
			case <-stop:
				return
			}
		}
	}()
	return remoteFixture
}

// On a remote machine the rollback travels to that machine's supervisor as the same guarded non-force removal: the frame
// carries no force, and the recorded base ref and commit travel with it so the keep rules can judge the checkout there.
func TestFailedRequestRollbackOnARemoteMachineRemovesWithoutForce(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	remote := newRollbackRemoteFixture(t, f)
	name := f.room.ID + "-away"
	own := &store.AgentWorktree{Fresh: true, ProjectID: f.project.ID, RoomID: f.room.ID, MachineID: remote.machine.ID,
		Name: name, Branch: "aimebu/" + name, Path: "/remote/project/.aimebu/worktrees/" + name,
		BaseRef: "main", BaseCommit: "0123456789abcdef0123456789abcdef01234567"}
	f.srv.discardAgentWorktree(t.Context(), own)
	if len(remote.frames) != 1 {
		t.Fatalf("the rollback must ask the machine once: %d", len(remote.frames))
	}
	frame := remote.frames[0]
	if frame.WorktreeForce {
		t.Fatal("the rollback must never send force to a machine")
	}
	if frame.BaseRef != "main" || frame.BaseCommit != own.BaseCommit || frame.RoomID != name {
		t.Fatalf("the keep rules need the base: ref=%q commit=%q room=%q", frame.BaseRef, frame.BaseCommit, frame.RoomID)
	}

	// A machine that answers preserved keeps the checkout, and nothing is sent again for it.
	remote.frames = nil
	remote.reply = &worktree.Result{State: "preserved", Reason: "2 uncommitted or generated files"}
	f.srv.discardAgentWorktree(t.Context(), own)
	if len(remote.frames) != 1 {
		t.Fatalf("the second rollback must ask the machine once: %d", len(remote.frames))
	}
	if remote.frames[0].WorktreeForce {
		t.Fatal("the rollback must never send force to a machine")
	}
}
