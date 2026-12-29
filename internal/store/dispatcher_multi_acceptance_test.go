package store

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// Acceptance: stopping a dispatcher keeps its owned task room and worker
// (only open items and rounds move to the lead) while the periodic sweeps and
// a second stop race the transition. The test uses only APIs that exist on the
// single-dispatcher parent, so it compiles there and shows the no-move
// behavior as red-on-parent evidence.
func TestDispatcherMultiStopFailoverRaceAcceptance(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.roomA, "agent", f.dispA); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispA).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	stop := func() error {
		return s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "stopped", rev, false, false)
			if errors.Is(err, ErrStaleRev) || errors.Is(err, ErrInvalidTransition) {
				return nil
			}
			return err
		})
	}
	errs := make(chan error, 8)
	var wg sync.WaitGroup
	run := func(fn func() error) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- fn()
		}()
	}
	run(func() error { return s.SweepDispatcherStalls(ctx, time.Now()) })
	run(func() error { return s.SweepIdleWorkers(ctx, time.Now()) })
	run(func() error { return s.SweepWorkerAsks(ctx) })
	run(func() error { return s.SweepWorkerRecoveries(ctx) })
	run(stop)
	run(stop)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent stop/sweep: %v", err)
		}
	}
	var roomOwner, agentOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, f.roomA).Scan(&roomOwner); err != nil || roomOwner != f.dispA {
		t.Fatalf("owned task room after stop = %q, %v; want kept %q", roomOwner, err, f.dispA)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, f.workerA).Scan(&agentOwner); err != nil || agentOwner != f.dispA {
		t.Fatalf("owned worker after stop = %q, %v; want kept %q", agentOwner, err, f.dispA)
	}
}

// Acceptance: a routing-<slug> title creates the keyed routing room owned by
// that dispatcher, and the built-in dispatcher role is multi. Both fail on the
// single-dispatcher parent (no title normalization, singleton cardinality).
func TestDispatcherMultiRoutingTitleAndCardinalityAcceptance(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	var cardinality string
	if err := s.db.QueryRow(`SELECT cardinality FROM role WHERE id='role_dispatcher_default'`).Scan(&cardinality); err != nil || cardinality != "multi" {
		t.Fatalf("dispatcher role cardinality = %q, %v; want multi", cardinality, err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "routing-dispa", CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	if room.TeamFlowRoomKey != "routing-dispa" || !room.Restricted || room.Purpose != RoomPurposeGeneral {
		t.Fatalf("routing-dispa fields = %+v; want key routing-dispa, restricted, general purpose", room)
	}
	var owner string
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		owner, err = ownerOfRoom(ctx, tx.tx, room.ID)
		return err
	}); err != nil || owner != f.dispA {
		t.Fatalf("routing-dispa owner = %q, %v; want %q", owner, err, f.dispA)
	}
}
