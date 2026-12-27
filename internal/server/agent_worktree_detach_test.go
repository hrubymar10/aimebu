package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The sweep chain that seated a reviewer in the project's main checkout: a reviewer with an own worktree in a room whose
// worktree was preserved (kept on disk, not ready) had its own worktree removed, and the detach sent it to the project folder
// because the room's worktree was not ready. A preserved room worktree still exists on disk, so it is the destination; the
// main checkout is never one while the project could hold worktrees.
func TestSweepDetachesAReviewerToAPreservedRoomWorktreeNotTheMainCheckout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "chain", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	_, item, err := f.srv.roomCheckoutPath(t.Context(), room, machine, false, "")
	if err != nil || item == nil || item.State != "ready" {
		t.Fatalf("the room's worktree: %+v err=%v", item, err)
	}
	seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_rev_chain", "chainrev", "stopped", "stopped")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET role_id=(SELECT id FROM role WHERE role_key='reviewer') WHERE id='agt_rev_chain'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE room_worktree SET state='preserved' WHERE room_id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	path, err := f.db.AgentCheckoutPath(t.Context(), "agt_rev_chain")
	if err != nil {
		t.Fatal(err)
	}
	if path == root {
		t.Fatalf("the reviewer was seated in the project's main checkout: %q", path)
	}
	if path != item.Path {
		t.Fatalf("the reviewer goes back to the room's preserved worktree: %q, want %q", path, item.Path)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_rev_chain"); err != nil || !found || own.State != "removed" {
		t.Fatalf("the own worktree row: %+v found=%v err=%v", own, found, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".aimebu", "worktrees", room.ID+"-chainrev")); !os.IsNotExist(err) {
		t.Fatalf("the reviewer's own worktree folder survived the sweep: %v", err)
	}
}

// A reviewer whose room has no worktree on disk while the project could hold worktrees has no sound checkout to go back to:
// the sweep leaves its own worktree alone instead of seating the reviewer in the project's main checkout, and the manual
// removal is refused with the ways out. A worker keeps the project-folder fallback it always had.
func TestAReviewerWithoutADetachDestinationKeepsItsWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "no destination", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, reviewerPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_rev_nodest", "nodestrev", "stopped", "stopped")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET role_id=(SELECT id FROM role WHERE role_key='reviewer') WHERE id='agt_rev_nodest'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	if _, err := os.Stat(reviewerPath); err != nil {
		t.Fatalf("the reviewer's own worktree was removed with nowhere sound to send it: %v", err)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_rev_nodest"); err != nil || !found || own.State != "ready" {
		t.Fatalf("the own worktree row stays ready: %+v found=%v err=%v", own, found, err)
	}
	if path, err := f.db.AgentCheckoutPath(t.Context(), "agt_rev_nodest"); err != nil || path != reviewerPath {
		t.Fatalf("the reviewer keeps its own checkout: %q err=%v", path, err)
	}

	resp := f.request(http.MethodDelete, "/api/agents/agt_rev_nodest/worktree", map[string]any{}, true)
	defer resp.Body.Close()
	var refused map[string]string
	_ = json.NewDecoder(resp.Body).Decode(&refused)
	if resp.StatusCode != http.StatusConflict || refused["error"] != "no_detach_destination" {
		t.Fatalf("the manual removal is refused with the ways out: %d %v", resp.StatusCode, refused)
	}
	if _, err := os.Stat(reviewerPath); err != nil {
		t.Fatalf("the refused removal took the folder anyway: %v", err)
	}
}

// With the project's worktree mode off the project folder is where every agent of the project works, the reviewer
// included: the spawn's shared-checkout rule allows the sharing there, so the sweep removes a stopped reviewer's own
// worktree like a worker's and detaches the reviewer to the project folder.
func TestModeOffSweepRemovesAReviewersOwnWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "mode off sweep", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, reviewerPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_rev_modeoff", "modeoffrev", "stopped", "stopped")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET role_id=(SELECT id FROM role WHERE role_key='reviewer') WHERE id='agt_rev_modeoff'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "off"}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("settings: %d", resp.StatusCode)
	}

	f.srv.sweepStoppedAgentWorktrees(t.Context())

	if _, err := os.Stat(reviewerPath); !os.IsNotExist(err) {
		t.Fatalf("the reviewer's own worktree survived a sweep that had a sound destination: %v", err)
	}
	if path, err := f.db.AgentCheckoutPath(t.Context(), "agt_rev_modeoff"); err != nil || path != root {
		t.Fatalf("the reviewer is detached to the project folder it may share: %q err=%v", path, err)
	}
	if own, found, err := f.db.AgentWorktreeOf(t.Context(), "agt_rev_modeoff"); err != nil || !found || own.State != "removed" {
		t.Fatalf("the own worktree row: %+v found=%v err=%v", own, found, err)
	}
}

// With the worktree mode off a person can remove a stopped reviewer's own worktree through the API, and the reviewer is
// detached to the project folder the spawn's shared-checkout rule lets it share.
func TestModeOffWorktreeRemoveDetachesAReviewerToTheProjectFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "mode off remove", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	_, reviewerPath := seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_rev_modeoffapi", "modeoffapi", "stopped", "stopped")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET role_id=(SELECT id FROM role WHERE role_key='reviewer') WHERE id='agt_rev_modeoffapi'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", map[string]any{"worktree_mode": "off"}, true)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("settings: %d", resp.StatusCode)
	}

	removed := f.request(http.MethodDelete, "/api/agents/agt_rev_modeoffapi/worktree", map[string]any{}, true)
	defer removed.Body.Close()
	var body map[string]any
	_ = json.NewDecoder(removed.Body).Decode(&body)
	if removed.StatusCode != http.StatusOK || body["state"] != "removed" {
		t.Fatalf("the mode-off removal must go ahead: %d %v", removed.StatusCode, body)
	}
	if _, err := os.Stat(reviewerPath); !os.IsNotExist(err) {
		t.Fatalf("the worktree folder survived the removal: %v", err)
	}
	if path, err := f.db.AgentCheckoutPath(t.Context(), "agt_rev_modeoffapi"); err != nil || path != root {
		t.Fatalf("the reviewer is detached to the project folder it may share: %q err=%v", path, err)
	}
}

// The detach paths consult the spawn's own shared-checkout question, so every case it allows keeps its destination: a
// project folder that is not the root of a Git repository can never hold a worktree, and a reviewer may share it there.
func TestAReviewersSharedCheckoutQuestionAllowsANonGitFolder(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	allowed, why := f.srv.reviewerSharedCheckoutAllowed(t.Context(), f.room, machine)
	if !allowed {
		t.Fatalf("a folder that cannot hold a worktree lets a reviewer share it: %s", why)
	}
}

// A supervisor that predates worktree support can never hold a worktree, so the shared-checkout question allows the
// reviewer to share the folder there; the detach paths consult the same question. This test needs a remote machine,
// which the remote-machines switch disables by default, so it stays sequential.
func TestAReviewersSharedCheckoutQuestionAllowsASupervisorWithoutWorktreeSupport(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	remote, _ := f.remoteReviewerMachine(t, false, nil)
	machine, err := f.db.MachineByID(t.Context(), remote)
	if err != nil {
		t.Fatal(err)
	}
	allowed, why := f.srv.reviewerSharedCheckoutAllowed(t.Context(), f.room, machine)
	if !allowed {
		t.Fatalf("a supervisor that can never hold a worktree lets a reviewer share the folder: %s", why)
	}
}

// The exact chain the aster evidence showed, end to end: a reviewer with an own worktree in a task room; the room closes and
// its worktree is left preserved (kept on disk, not ready); the sweep removes the reviewer's own worktree; the reviewer is
// resumed and added to another task room. Its checkout must never be the project's main checkout — the detach sends it to the
// preserved room worktree, the resume keeps that checkout, and the add never moves it.
func TestSweptReviewerChainNeverSeatsTheReviewerInTheMainCheckout(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	root := f.project.Folder
	seedGitProject(t, root)
	room, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "chain", CreatedBy: f.ownerUserID(t)})
	if err != nil {
		t.Fatal(err)
	}
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	_, item, err := f.srv.roomCheckoutPath(t.Context(), room, machine, false, "")
	if err != nil || item == nil || item.State != "ready" {
		t.Fatalf("the room's worktree: %+v err=%v", item, err)
	}
	seedStoppedAgentWithOwnWorktree(t, f, room.ID, "agt_rev_chain2", "chainrev2", "stopped", "stopped")
	lead, leadKey := f.createToolAgentNamed(t, "role_leader_default", "chainlead")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET role_id=(SELECT id FROM role WHERE role_key='reviewer') WHERE id='agt_rev_chain2'`); err != nil {
			return err
		}
		return tx.AddMember(room.ID, "agent", lead.ID)
	}); err != nil {
		t.Fatal(err)
	}
	// The room closes, and its worktree is left preserved: the folder exists on disk, but the row is not ready.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed',closed_at='now',lifecycle_rev=lifecycle_rev+1 WHERE id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room_worktree SET state='preserved' WHERE room_id=?`, room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// The sweep removes the reviewer's own worktree and detaches it to the room's preserved worktree.
	f.srv.sweepStoppedAgentWorktrees(t.Context())
	detached, err := f.db.AgentCheckoutPath(t.Context(), "agt_rev_chain2")
	if err != nil {
		t.Fatal(err)
	}
	if detached == root {
		t.Fatalf("the detach seated the reviewer in the project's main checkout")
	}
	if detached != item.Path {
		t.Fatalf("the detach went to %q, want the preserved room worktree %q", detached, item.Path)
	}

	// The reviewer is resumed, then added to another task room.
	card, err := f.db.AgentCardByID(t.Context(), "agt_rev_chain2")
	if err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPost, "/api/agents/agt_rev_chain2/control", map[string]any{"desired": "active", "rev": card.DesiredRev}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("resume: %d", resp.StatusCode)
	}
	second, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "next", CreatedBy: lead.ID})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolPost(t, "/api/agent/rooms/"+second.ID+"/agents", leadKey, "chain-add", map[string]string{"agent_id": "agt_rev_chain2"})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("add to room: %d %s", resp.StatusCode, body)
	}
	final, err := f.db.AgentCheckoutPath(t.Context(), "agt_rev_chain2")
	if err != nil {
		t.Fatal(err)
	}
	if final == root {
		t.Fatalf("the chain seated the reviewer in the project's main checkout")
	}
	if final != item.Path {
		t.Fatalf("the reviewer's checkout moved: %q, want %q", final, item.Path)
	}
}
