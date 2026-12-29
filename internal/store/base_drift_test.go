package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// driftContext dispatches one turn to agent and returns the worktree_base_drift block of its context ("" when absent).
func driftContext(t *testing.T, s *Store, roomID string, agent Agent) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "user", AuthorID: "owner", Body: "@" + agent.Slug + " go"}); err != nil {
		t.Fatal(err)
	}
	got, ready, err := s.PrepareDispatch(ctx, agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("prepare ready=%t err=%v", ready, err)
	}
	if err := s.CancelPreparedDispatch(ctx, got.TurnID); err != nil {
		t.Fatal(err)
	}
	raw := string(got.Context)
	i := strings.Index(raw, `"worktree_base_drift"`)
	if i < 0 {
		return ""
	}
	return raw[i:]
}

func TestDispatchContextCarriesBaseDriftOnlyAtTheThreshold(t *testing.T) {
	s, project, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.RequestRoomWorktree(ctx, room.ID, "v2"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRoomWorktree(ctx, room.ID, one.MachineID, "/tmp/wake/wt", "v2", "abc1234", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	// The worker runs in the room's worktree: its checkout is that folder (the lead keeps the project's main checkout).
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_one_wt',?,'mch_wake','/tmp/wake/wt')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET checkout_id='chk_one_wt' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	var behind int
	var failure error
	done := make(chan struct{}, 8)
	s.drift.compute = func(_ context.Context, dir, baseRef, baseCommit string, min int) (worktree.Drift, error) {
		if dir != "/tmp/wake/wt" || baseRef != "v2" || baseCommit != "abc1234" {
			t.Errorf("lookup of %q %q %q", dir, baseRef, baseCommit)
		}
		if failure != nil {
			return worktree.Drift{}, failure
		}
		d := worktree.Drift{Behind: behind}
		if behind >= min {
			d.Subjects = []string{"newest one", "odd `quote` \"x\""}
		}
		return d, nil
	}
	s.drift.done = func() { done <- struct{}{} }
	refresh := func() {
		s.drift.mu.Lock()
		for _, e := range s.drift.entries {
			e.at = e.at.Add(-2 * baseDriftTTL)
		}
		s.drift.mu.Unlock()
	}
	// The first dispatch only starts the lookup: the transaction never waits for git.
	behind = 7
	if got := driftContext(t, s, room.ID, one); got != "" {
		t.Fatalf("a cold cache must say nothing: %s", got)
	}
	<-done
	got := driftContext(t, s, room.ID, one)
	if !strings.Contains(got, "your worktree is 7 commits behind `v2`") || !strings.Contains(got, "newest one") {
		t.Fatalf("7 behind: %s", got)
	}
	// Below the configured threshold: nothing.
	t.Setenv("AIMEBU_BASE_DRIFT_MIN", "8")
	driftContext(t, s, room.ID, one)
	<-done
	if got := driftContext(t, s, room.ID, one); got != "" {
		t.Fatalf("7 behind with a threshold of 8: %s", got)
	}
	t.Setenv("AIMEBU_BASE_DRIFT_MIN", "7")
	driftContext(t, s, room.ID, one)
	<-done
	if got := driftContext(t, s, room.ID, one); !strings.Contains(got, "7 commits behind") {
		t.Fatalf("7 behind with a threshold of 7: %s", got)
	}
	// 0 turns the line off, whatever the cache holds.
	t.Setenv("AIMEBU_BASE_DRIFT_MIN", "0")
	if got := driftContext(t, s, room.ID, one); got != "" {
		t.Fatalf("disabled: %s", got)
	}
	// An unresolvable base ref says nothing and never fails the dispatch.
	t.Setenv("AIMEBU_BASE_DRIFT_MIN", "")
	failure = errors.New("unknown revision")
	refresh()
	driftContext(t, s, room.ID, one) // serves the stale answer and starts the refresh
	<-done
	if got := driftContext(t, s, room.ID, one); got != "" {
		t.Fatalf("unresolvable base: %s", got)
	}
}

// TestDispatchContextLeavesBaseDriftOutForATurnOutsideTheWorktree: the line says "your worktree", so a turn that does not
// run in the room's worktree carries nothing — a lead or a dispatcher works in the project's main checkout, and the
// drifted folder is one it never builds in.
func TestDispatchContextLeavesBaseDriftOutForATurnOutsideTheWorktree(t *testing.T) {
	s, project, room, one, lead := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.RequestRoomWorktree(ctx, room.ID, "v2"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordRoomWorktree(ctx, room.ID, one.MachineID, "/tmp/wake/wt", "v2", "abc1234", "ready", "", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR REPLACE INTO role(id,key,label,body,role_key,cap_is_lead,cap_can_spawn) VALUES ('role_dispatcher_wt','dispatcher','Dispatcher','dispatch','dispatcher',0,1)`); err != nil {
		t.Fatal(err)
	}
	dispatcher, err := s.CreateAgent(ctx, Agent{Slug: "disp", ProjectID: project.ID, RoleID: "role_dispatcher_wt", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: "mch_wake", CheckoutID: "chk_wake", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_disp',?,0,'fresh_with_history',?)`, dispatcher.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	// The worker runs in the room's worktree; the lead and the dispatcher keep the project's main checkout.
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_one_wt',?,'mch_wake','/tmp/wake/wt')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET checkout_id='chk_one_wt' WHERE id=?`, one.ID); err != nil {
		t.Fatal(err)
	}
	s.drift.compute = func(_ context.Context, dir, baseRef, baseCommit string, min int) (worktree.Drift, error) {
		if dir != "/tmp/wake/wt" || baseRef != "v2" || baseCommit != "abc1234" {
			t.Errorf("lookup of %q %q %q", dir, baseRef, baseCommit)
		}
		return worktree.Drift{Behind: 9, Subjects: []string{"newest one"}}, nil
	}
	done := make(chan struct{}, 8)
	s.drift.done = func() { done <- struct{}{} }
	// The worker's first dispatch only starts the lookup; the next one carries the line.
	if got := driftContext(t, s, room.ID, one); got != "" {
		t.Fatalf("a cold cache must say nothing: %s", got)
	}
	<-done
	if got := driftContext(t, s, room.ID, one); !strings.Contains(got, "9 commits behind") {
		t.Fatalf("worker in the worktree: %s", got)
	}
	if got := driftContext(t, s, room.ID, lead); got != "" {
		t.Fatalf("lead in the main checkout: %s", got)
	}
	if got := driftContext(t, s, room.ID, dispatcher); got != "" {
		t.Fatalf("dispatcher in the main checkout: %s", got)
	}
}
