package server

import (
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// The guarded ensure travels as its own action to a supervisor that advertised the capability, and the agent's own
// worktree ensure travels as the plain ensure on every supervisor; an older supervisor is sent only the plain ensure,
// never the guarded action it does not know.
func TestRoomWorktreeEnsureGuardedActions(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// ask sends one worktree operation to the connection and answers it with a ready result, answering the frame the
	// server sent back for the assertion.
	ask := func(conn *machineConn, action string) protocol.Frame {
		got := make(chan protocol.Frame, 1)
		go func() {
			request := <-conn.sendQueue
			got <- request
			payload, _ := json.Marshal(worktree.Result{Path: "/remote/project/.aimebu/worktrees/room_test", Branch: "aimebu/room_test", State: "ready"})
			conn.harnessMu.Lock()
			waiter := conn.pathPending[request.ReqID]
			conn.harnessMu.Unlock()
			waiter <- protocol.Frame{V: protocol.Version, Type: protocol.WorktreeResult, ReqID: request.ReqID, Details: payload}
		}()
		if _, err := f.srv.machineWorktree(t.Context(), store.Machine{ID: conn.id}, "/remote/project", "room_test", "main", action, false); err != nil {
			t.Fatal(err)
		}
		return <-got
	}
	capable := &machineConn{id: "mch_guard_new", supportsWorktree: true, supportsWorktreeEnsureGuard: true, sendQueue: make(chan protocol.Frame, 4), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[capable.id] = capable
	f.srv.machineMu.Unlock()
	if request := ask(capable, "ensure_guarded"); request.WorktreeAction != "ensure_guarded" {
		t.Fatalf("the capable supervisor was sent %q", request.WorktreeAction)
	}
	if request := ask(capable, "ensure"); request.WorktreeAction != "ensure" {
		t.Fatalf("the agent own-worktree ensure was sent %q", request.WorktreeAction)
	}
	older := &machineConn{id: "mch_guard_old", supportsWorktree: true, sendQueue: make(chan protocol.Frame, 4), done: make(chan struct{})}
	f.srv.machineMu.Lock()
	f.srv.machines[older.id] = older
	f.srv.machineMu.Unlock()
	if request := ask(older, "ensure_guarded"); request.WorktreeAction != "ensure" {
		t.Fatalf("the older supervisor was sent %q", request.WorktreeAction)
	}
}
