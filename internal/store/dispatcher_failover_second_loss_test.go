package store

import (
	"context"
	"testing"
)

// A dispatcher that lost a turn once and was sent back to work by its lead can
// lose a turn again. The second loss must fail it over again: the failover
// marker may not be identical to the first loss's marker, or the dedup swallows
// the second failover and the dispatcher's track stays with a dead agent. Two
// failover calls for the same loss (a sweep racing the reconcile hello) must
// still dedup to one event.
func TestSecondLostTurnOfARecoveredDispatcherFailsOverAgain(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	// One session carries both turns: recovery resumes the same session and
	// a retry records a new turn in it.
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?, ?,0,'fresh_with_history',?)`,
		"ses_losses", f.dispA, timestamp()); err != nil {
		t.Fatal(err)
	}
	lose := func(turnID string) bool {
		// The same loss seen twice is the same turn: the repeat re-loses the
		// turn that is already there instead of recording a new one.
		if _, err := s.db.Exec(`INSERT OR IGNORE INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,?,0,?,1,'normal','running',?)`,
			turnID, f.dispA, "ses_losses", f.roomA, timestamp()); err != nil {
			t.Fatal(err)
		}
		var failedOver bool
		if err := s.Tx(ctx, func(tx *Tx) error {
			// loseOpenTurn marks the turn lost before it flips the dispatcher
			// and fails it over; mirror that order here.
			if _, err := tx.Exec(`UPDATE turn SET exec='lost',outcome='unknown' WHERE id=?`, turnID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, f.dispA); err != nil {
				return err
			}
			out, err := tx.failoverDispatcherLocked(f.dispA, "lost", "")
			if err != nil {
				return err
			}
			failedOver = out.FailedOver
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return failedOver
	}
	recover := func() {
		// The lead's recovery decision sends the dispatcher back to work: the
		// block clears and the agent observes idle again; neither the session
		// generation nor the desired revision moves.
		if _, err := s.db.Exec(`UPDATE agent SET observed='idle',recovery_block=0 WHERE id=?`, f.dispA); err != nil {
			t.Fatal(err)
		}
	}

	// A lost dispatcher keeps its rooms and workers; only its open items move,
	// once per loss.
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_loss1_rec")
	if !lose("trn_loss1") {
		t.Fatalf("first lost turn failed over = false, want true")
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after first loss = %d, want 1", n)
	}
	if lead := itemLead(t, s, "inb_loss1_rec"); lead != f.lead {
		t.Fatalf("open item lead after first loss = %q, want %q", lead, f.lead)
	}
	if owner := rowOwner(t, s, "room", f.roomA); owner != f.dispA {
		t.Fatalf("task room owner after first loss = %q, want kept %q", owner, f.dispA)
	}
	// The same loss seen twice (sweep racing the hello) stays deduped.
	if lose("trn_loss1") {
		t.Fatalf("repeated failover for the same loss fired again, want dedup")
	}
	if n := failoverEventCount(t, s, f.dispA); n != 1 {
		t.Fatalf("failover events after same-loss repeat = %d, want 1", n)
	}

	recover()
	// A second open item the loss left behind moves with the second loss; the
	// rooms and workers still do not move.
	openItemHeldBy(t, s, f.projectID, f.roomA, f.workerA, f.dispA, "inb_loss2_rec")
	if !lose("trn_loss2") {
		t.Fatalf("second lost turn of the recovered dispatcher failed over = false, want true")
	}
	if n := failoverEventCount(t, s, f.dispA); n != 2 {
		t.Fatalf("failover events after second loss = %d, want 2", n)
	}
	if lead := itemLead(t, s, "inb_loss2_rec"); lead != f.lead {
		t.Fatalf("open item lead after second loss = %q, want %q", lead, f.lead)
	}
	if owner := rowOwner(t, s, "agent", f.workerA); owner != f.dispA {
		t.Fatalf("worker owner after second loss = %q, want kept %q", owner, f.dispA)
	}
}
