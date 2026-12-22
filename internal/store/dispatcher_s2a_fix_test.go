package store

import (
	"context"
	"errors"
	"testing"
	"time"
)

// S2a review gap B1: a routing room admits only its durable owner dispatcher
// and the project lead. Spawning a second dispatcher must never seat it in the
// first dispatcher's routing room, and the sole unowned routing room is taken
// by the first dispatcher that claims it.
func TestS2aRoutingRoomAdmissionAndSecondDispatcherSeat(t *testing.T) {
	s, project, task, _, lead := wakeFixture(t)
	insertDispatcherRole(t, s)
	routing := insertRoutingRoom(t, s, project.ID)
	actor := ownerSpawner(t, s, project.ID)
	ctx := context.Background()

	dispA, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-s2a-a")
	if err != nil {
		t.Fatalf("spawn dispatcher A: %v", err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, routing).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != dispA.ID {
		t.Fatalf("sole unowned routing room owner = %q, want first dispatcher %q", owner, dispA.ID)
	}

	dispB, err := spawnAsOwner(s, task.ID, actor, "dispatcher", "k-s2a-b")
	if err != nil {
		t.Fatalf("spawn second dispatcher B: %v", err)
	}
	var memberB int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, routing, dispB.ID).Scan(&memberB); err != nil {
		t.Fatal(err)
	}
	if memberB != 0 {
		t.Fatalf("second dispatcher B is a member of A's routing room")
	}
	if got := homeRoomOfAgent(t, s, dispB.ID); got == routing {
		t.Fatalf("second dispatcher B homed in A's routing room %q", got)
	}
	if err := s.AddMember(ctx, routing, "agent", dispB.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("AddMember(B, A's routing room) = %v, want ErrForbidden", err)
	}
	worker, err := spawnAsOwner(s, task.ID, actor, "worker", "k-s2a-w")
	if err != nil {
		t.Fatalf("spawn worker: %v", err)
	}
	if err := s.AddMember(ctx, routing, "agent", worker.ID); !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrTeamFlowRule) {
		t.Fatalf("AddMember(worker, routing room) = %v, want forbidden or team flow rule", err)
	}
	// The project lead is still admitted to a routing room.
	if err := s.AddMember(ctx, routing, "agent", lead.ID); err != nil {
		t.Fatalf("AddMember(lead, routing room): %v", err)
	}
}

// S2a review gap B2: a durable owner demoted to a non-managing role no longer
// takes recovery, ask or idle notices; the healthy lead fallback does.
func TestS2aDemotedOwnerFallsBackToHealthyLead(t *testing.T) {
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, f.dispA, f.workerA); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE settings_project SET worker_recovery_to_lead=1,worker_recovery_escalate_minutes=30 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	workerRole := mustRoleID(t, s, "worker")
	if _, err := s.db.Exec(`UPDATE agent SET role_id=? WHERE id=?`, workerRole, f.dispA); err != nil {
		t.Fatal(err)
	}
	err := s.Tx(ctx, func(tx *Tx) error {
		manager, _, _, err := tx.workerRecoveryLead(f.projectID, f.roomA, f.workerA)
		if err != nil {
			return err
		}
		if manager != f.lead {
			t.Errorf("recovery manager = %q, want healthy lead %q", manager, f.lead)
		}
		ask, err := tx.workerAskManager(f.projectID, f.roomA, f.workerA)
		if err != nil {
			return err
		}
		if ask.ID != f.lead {
			t.Errorf("ask manager = %q, want healthy lead %q", ask.ID, f.lead)
		}
		idle, err := tx.workerIdleManager(f.workerA, f.projectID, "")
		if err != nil {
			return err
		}
		if idle != f.lead {
			t.Errorf("idle manager = %q, want healthy lead %q", idle, f.lead)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// S2a review gap B3: the dispatcher-owner stop copy is independent of the
// lead lookup and of the lead being the actor; a lead owner is not duplicated.
func TestS2aStopNoticeReachesDispatcherOwnerWithoutLeadOrWhenLeadActor(t *testing.T) {
	t.Run("no active lead", func(t *testing.T) {
		s, f, _, lead, dispatcher := personChangeStoreFixture(t)
		if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, dispatcher.ID, f.agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, time.Now().UTC().Format(timestampLayout), f.turn.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, lead.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(context.Background(), func(tx *Tx) error { return tx.NoteLeadOfStop(f.agent.ID) }); err != nil {
			t.Fatal(err)
		}
		if notes := outputSources(t, s, dispatcher.ID, "worker_stopped"); len(notes) != 1 {
			t.Fatalf("dispatcher owner stop notes = %d, want 1", len(notes))
		}
		if notes := outputSources(t, s, lead.ID, "worker_stopped"); len(notes) != 0 {
			t.Fatalf("stopped lead stop notes = %d, want 0", len(notes))
		}
	})
	t.Run("lead actor still copies dispatcher owner", func(t *testing.T) {
		s, f, _, lead, dispatcher := personChangeStoreFixture(t)
		if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, dispatcher.ID, f.agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, time.Now().UTC().Format(timestampLayout), f.turn.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(context.Background(), func(tx *Tx) error { return tx.NoteLeadOfStopUnlessActor(f.agent.ID, lead.ID) }); err != nil {
			t.Fatal(err)
		}
		if notes := outputSources(t, s, dispatcher.ID, "worker_stopped"); len(notes) != 1 {
			t.Fatalf("dispatcher owner stop notes = %d, want 1", len(notes))
		}
		if notes := outputSources(t, s, lead.ID, "worker_stopped"); len(notes) != 0 {
			t.Fatalf("lead actor got its own stop note %d, want 0", len(notes))
		}
	})
	t.Run("lead owner is not duplicated", func(t *testing.T) {
		s, f, _, lead, _ := personChangeStoreFixture(t)
		if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, lead.ID, f.agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, time.Now().UTC().Format(timestampLayout), f.turn.ID); err != nil {
			t.Fatal(err)
		}
		if err := s.Tx(context.Background(), func(tx *Tx) error { return tx.NoteLeadOfStop(f.agent.ID) }); err != nil {
			t.Fatal(err)
		}
		if notes := outputSources(t, s, lead.ID, "worker_stopped"); len(notes) != 1 {
			t.Fatalf("lead owner stop notes = %d, want exactly 1", len(notes))
		}
	})
}

// S2a review note: the person-change notice's owner dispatcher check observes
// the same stopped/lost exclusion as the stop and idle paths.
func TestS2aPersonChangeSkipsObservedLostDispatcherOwner(t *testing.T) {
	s, f, owner, lead, dispatcher := personChangeStoreFixture(t)
	if _, err := s.db.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, dispatcher.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='lost' WHERE id=?`, dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		return tx.NotePersonAgentChange(f.agent.ID, owner, "resumed", "stopped", "active", f.room.ID)
	}); err != nil {
		t.Fatal(err)
	}
	var dispatcherNotes, leadNotes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='agent_changed'`, dispatcher.ID).Scan(&dispatcherNotes); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='agent_changed'`, lead.ID).Scan(&leadNotes); err != nil {
		t.Fatal(err)
	}
	if dispatcherNotes != 0 {
		t.Fatalf("lost dispatcher owner got %d agent_changed notes, want 0", dispatcherNotes)
	}
	if leadNotes != 1 {
		t.Fatalf("healthy lead got %d agent_changed notes, want 1", leadNotes)
	}
}
