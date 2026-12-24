package store

import (
	"context"
	"errors"
	"testing"
)

// The own-both owner rule binds non-lead actors only: a lead may seat any
// project agent in any open task room of its project, including a worker of
// one dispatcher into another dispatcher's task room.
func TestLeadJoinsWorkerAcrossDispatcherTracks(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()

	card, joined, err := s.AddExistingAgentToTaskRoom(ctx, f.lead, f.roomB, f.workerAJoin)
	if err != nil {
		t.Fatalf("lead joining dispatcher A's worker to dispatcher B's task room: %v", err)
	}
	if !joined || card.ID != f.workerAJoin {
		t.Fatalf("lead cross-track join joined=%v card=%+v; want joined with worker %s", joined, card, f.workerAJoin)
	}
	var members int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, f.roomB, f.workerAJoin).Scan(&members); err != nil {
		t.Fatal(err)
	}
	if members != 1 {
		t.Fatalf("worker membership rows in room B = %d, want 1", members)
	}
	// A replay returns the same card without a second membership.
	if _, joined, err := s.AddExistingAgentToTaskRoom(ctx, f.lead, f.roomB, f.workerAJoin); err != nil || joined {
		t.Fatalf("lead cross-track replay joined=%v err=%v; want joined=false", joined, err)
	}
	// The non-lead rule still binds: a dispatcher cannot seat another track's
	// agent into its own room, and the refusal names the agent and its owner
	// while still matching ErrForbidden.
	var foreign *ForeignAgentError
	if _, _, err := s.AddExistingAgentToTaskRoom(ctx, f.dispB, f.roomB, f.workerAJoin); !errors.As(err, &foreign) || !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B joining A worker to B room = %v, want ForeignAgentError wrapping forbidden", err)
	}
}
