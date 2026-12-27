package server

import (
	"net/http"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// The reviewer's shared-checkout question must not fail open when the machine's supervisor cannot answer the worktree
// validation: a validation the supervisor refuses, or a supervisor that is gone mid-answer, refuses the reviewer like any
// fixable failure, and only a supervisor that predates worktree support (which can never hold a worktree) keeps the sharing.
// These tests need a remote machine, which the remote-machines switch disables by default, so they stay sequential.

// remoteReviewerMachine adds an admitted remote machine whose supervisor answers a path probe with the folder as spelled and
// every other frame with reply. It returns the machine's id and its connection.
func (f *fixture) remoteReviewerMachine(t *testing.T, worktreeSupport bool, reply func(request protocol.Frame) protocol.Frame) (string, *machineConn) {
	t.Helper()
	remote := f.remoteMachine(t, true)
	conn := &machineConn{id: remote, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		supportsPathProbe: true, supportsWorktree: worktreeSupport,
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[remote] = conn
	f.srv.machineMu.Unlock()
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
				if reply != nil {
					waiter <- reply(request)
				}
			case <-conn.done:
				return
			}
		}
	}()
	return remote, conn
}

func worktreeRefusal(code, message string) func(request protocol.Frame) protocol.Frame {
	return func(request protocol.Frame) protocol.Frame {
		return protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Code: code, Message: message}
	}
}

func spawnReviewerRequest(t *testing.T, f *fixture, key, machine string) (int, map[string]any) {
	t.Helper()
	return postJSON(t, f, "/api/rooms/"+f.room.ID+"/agents",
		map[string]any{"role_key": "reviewer", "tool": "fake", "variant": "test", "model": "test", "machine_id": machine}, key)
}

func TestReviewerSpawnRefusedWhenASupervisorValidateErrors(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	// The room's decision is a stale project_folder (one a failure stamped), so the spawn reaches the reviewer's
	// shared-checkout question instead of failing on the room's own worktree.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET checkout_mode='project_folder' WHERE id=?`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remote, _ := f.remoteReviewerMachine(t, true, worktreeRefusal("branch_conflict", "the room's branch is checked out in another worktree"))
	status, body := spawnReviewerRequest(t, f, "validate-error", remote)
	if status != http.StatusConflict || body["error"] != "reviewer_checkout_required" {
		t.Fatalf("a supervisor that refuses the validation must not seat a reviewer in the main checkout: %d %v", status, body)
	}
	var count int
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM agent WHERE project_id=?`, f.project.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("a refused spawn must not leave an agent behind: %d", count)
	}
}

func TestReviewerSpawnRefusedWhenASupervisorDisconnectsOnValidate(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	// The room's decision is a stale project_folder, so the spawn reaches the reviewer's shared-checkout question.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET checkout_mode='project_folder' WHERE id=?`, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	remote := f.remoteMachine(t, true)
	conn := &machineConn{id: remote, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), bound: map[string]int{},
		supportsPathProbe: true, supportsWorktree: true,
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[remote] = conn
	f.srv.machineMu.Unlock()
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
				// The supervisor hangs up instead of answering the validation.
				close(conn.done)
				return
			case <-conn.done:
				return
			}
		}
	}()
	status, body := spawnReviewerRequest(t, f, "validate-gone", remote)
	if status != http.StatusConflict || body["error"] != "reviewer_checkout_required" {
		t.Fatalf("a supervisor that disconnects during the validation must not seat a reviewer in the main checkout: %d %v", status, body)
	}
}

func TestReviewerSpawnSharesCheckoutOnASupervisorWithoutWorktreeSupport(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	remote, _ := f.remoteReviewerMachine(t, false, nil)
	status, body := spawnReviewerRequest(t, f, "validate-old", remote)
	if status != http.StatusCreated {
		t.Fatalf("a supervisor that can never hold a worktree keeps the sharing: %d %v", status, body)
	}
	path, err := f.db.AgentCheckoutPath(t.Context(), body["id"].(string))
	if err != nil || path != "/remote/project" {
		t.Fatalf("the reviewer works in the project's folder on that machine: %q %v", path, err)
	}
}

func TestAControlResumeOfAReviewerOnAnUnreachableSupervisorIsRefused(t *testing.T) {
	t.Setenv("AIMEBU_FORCE_ENABLE_REMOTE_MACHINES", "1")
	f := newFixture(t)
	f.seed()
	f.enableReviewers("reviewer")
	initRepo(t, f.project.Folder)
	remote, _ := f.remoteReviewerMachine(t, true, worktreeRefusal("branch_conflict", "the room's branch is checked out in another worktree"))
	reviewer, _ := f.createToolAgentNamed(t, "role_reviewer_default", "remoterev")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET machine_id=? WHERE id=?`, remote, reviewer.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE checkout SET machine_id=?, canonical_path='/remote/project' WHERE id='chk_tools'`, remote)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stopViaControl(t, f, reviewer.ID, 0)
	status, body := controlDesired(t, f, reviewer.ID, "active", 1)
	if status != http.StatusConflict || body["error"] != "reviewer_checkout_required" {
		t.Fatalf("a reviewer whose supervisor cannot answer the validation must not be activated in the main checkout: %d %v", status, body)
	}
}

func TestAToolResumeOfAnotherProjectsAgentIsAnsweredByTheOrdinaryNotFound(t *testing.T) {
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "crossresume")
	other, peer := f.otherProjectAgent(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, other.ID); err != nil {
			return err
		}
		room, err := tx.CreateRoom(store.Room{ProjectID: other.ID, Kind: "task", Title: "other task", CreatedBy: peer.ID})
		if err != nil {
			return err
		}
		var reviewer store.Agent
		if reviewer, err = tx.CreateAgent(store.Agent{Slug: "otherrev", ProjectID: other.ID, RoleID: "role_reviewer_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: f.machineID, CheckoutID: "chk_second", KeyHash: "placeholder4", CreatedBy: "test"}); err != nil {
			return err
		}
		if err := tx.AddMember(room.ID, "agent", reviewer.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id='chk_second'`, other.Folder)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	initRepo(t, other.Folder)
	status, body := toolResume(t, f, leadKey, "no-such-agent-anywhere", "crossresume-unknown")
	if status != http.StatusNotFound {
		t.Fatalf("an unknown agent keeps its 404: %d %v", status, body)
	}
	var foreignID string
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM agent WHERE slug='otherrev'`).Scan(&foreignID); err != nil {
		t.Fatal(err)
	}
	status, body = toolResume(t, f, leadKey, foreignID, "crossresume-foreign")
	if status == http.StatusConflict && body["error"] == "reviewer_checkout_required" {
		t.Fatalf("the refusal must not tell a lead of another project about its reviewer: %d %v", status, body)
	}
	if status != http.StatusNotFound || body["error"] != "not_found" {
		t.Fatalf("the ordinary not-found answers another project's agent: %d %v", status, body)
	}
}

func TestAStalePreservedRoomWorktreeIsNotOfferedAsADestination(t *testing.T) {
	f := newFixture(t)
	f.seed()
	initRepo(t, f.project.Folder)
	machine, err := f.db.MachineByID(t.Context(), f.machineID)
	if err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(t.TempDir(), "removed", "tree")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'abc123def456abc123def456abc123def456abc1','kept-branch','kept','preserved',datetime('now'),datetime('now'))`, f.room.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			VALUES (?,?,?,'preserved',datetime('now'))`, f.room.ID, f.machineID, gone)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	path, _, err := f.srv.existingCheckoutPath(t.Context(), f.room, machine)
	if err != nil {
		t.Fatal(err)
	}
	if path == gone {
		t.Fatalf("a preserved worktree whose folder is gone must not be offered: %q", path)
	}
	if path != filepath.ToSlash(f.project.Folder) {
		t.Fatalf("the destination falls back to the project folder: %q", path)
	}
}
