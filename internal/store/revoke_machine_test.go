package store

import (
	"context"
	"path/filepath"
	"testing"
)

// revokeMachineFixture seeds a project with one agent on the untouched host machine (the seedExecution fixture's own) and three agents on
// a second machine that the test revokes: one with an undispatched pending turn, queued notes and the checkout writer, one still running
// a turn, and one already stopped.
func revokeMachineFixture(t *testing.T) (*Store, executionFixture, string) {
	t.Helper()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_rev','revoked','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path)
		VALUES ('chk_rev',?,'mch_rev',?)`, f.project.ID, filepath.Join(f.project.Folder, "rev")); err != nil {
		t.Fatal(err)
	}
	stopped, err := s.CreateAgent(ctx, Agent{
		Slug: "revoked", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_rev",
		CheckoutID: "chk_rev", KeyHash: "key", CreatedBy: "usr_test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at)
		VALUES ('ses_rev',?,0,'fresh_with_history','now')`, stopped.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordTurn(ctx, Turn{AgentID: stopped.ID, SessionID: "ses_rev",
		Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{"wake one", "wake two"} {
		message, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_test", Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.InsertNote(ctx, Note{AgentID: stopped.ID, MessageID: message.ID,
			RoomID: f.room.ID, WakeReason: "human_message"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE checkout SET writer_state='reserved',writer_agent_id=? WHERE id='chk_rev'`, stopped.ID); err != nil {
		t.Fatal(err)
	}
	busy, err := s.CreateAgent(ctx, Agent{
		Slug: "busy", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_rev",
		CheckoutID: "chk_rev", KeyHash: "key", CreatedBy: "usr_test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at)
		VALUES ('ses_busy',?,0,'fresh_with_history','now')`, busy.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordTurn(ctx, Turn{AgentID: busy.ID, SessionID: "ses_busy",
		Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "running"}); err != nil {
		t.Fatal(err)
	}
	quiet, err := s.CreateAgent(ctx, Agent{
		Slug: "quiet", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_rev",
		CheckoutID: "chk_rev", KeyHash: "key", CreatedBy: "usr_test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped',stopped_at='2000-01-01T00:00:00.000000000Z',desired_rev=7 WHERE id=?`, quiet.ID); err != nil {
		t.Fatal(err)
	}
	return s, f, stopped.ID
}

// Revoking a machine runs its not-yet-stopped agents through the same stop lifecycle a deliberate stop runs: the undispatched pending
// turn is cancelled, the queued notes are dropped, the checkout writer is released, stopped_at is set and the agent is observed
// 'stopped' (no supervisor will confirm the stop), so its name frees up again. An agent the machine already stopped is not touched.
func TestRevokeMachineStopsItsAgentsThroughTheStopLifecycle(t *testing.T) {
	t.Parallel()
	s, f, stoppedID := revokeMachineFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET home_room_id=? WHERE id=?`, f.room.ID, stoppedID); err != nil {
		t.Fatal(err)
	}
	var taken int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM agent WHERE slug='revoked' AND desired='active'`).Scan(&taken); err != nil || taken != 1 {
		t.Fatalf("before the revocation the slug is held by %d agents, want 1: %v", taken, err)
	}
	if err := s.RevokeMachine(ctx, "mch_rev"); err != nil {
		t.Fatal(err)
	}
	var desired, observed, keyHash string
	var stoppedAt, endedAt *string
	if err := s.db.QueryRow(`SELECT desired,observed,key_hash,stopped_at FROM agent WHERE id=?`, stoppedID).
		Scan(&desired, &observed, &keyHash, &stoppedAt); err != nil {
		t.Fatal(err)
	}
	if desired != "stopped" || observed != "stopped" || keyHash != "" || stoppedAt == nil {
		t.Fatalf("the revoked agent reads desired=%q observed=%q key_hash=%q stopped_at=%v", desired, observed, keyHash, stoppedAt)
	}
	var exec, outcome, settle string
	if err := s.db.QueryRow(`SELECT exec,outcome,settle,ended_at FROM turn WHERE agent_id=?`, stoppedID).
		Scan(&exec, &outcome, &settle, &endedAt); err != nil {
		t.Fatal(err)
	}
	if exec != "killed" || outcome != "cancelled" || settle != "settled" || endedAt == nil {
		t.Fatalf("the pending turn reads exec=%q outcome=%q settle=%q ended_at=%v", exec, outcome, settle, endedAt)
	}
	var dropped int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND state='dropped'`, stoppedID).Scan(&dropped); err != nil || dropped != 2 {
		t.Fatalf("dropped notes = %d, %v, want 2", dropped, err)
	}
	var writerState string
	var writerAgent *string
	if err := s.db.QueryRow(`SELECT writer_state,writer_agent_id FROM checkout WHERE id='chk_rev'`).Scan(&writerState, &writerAgent); err != nil {
		t.Fatal(err)
	}
	if writerState != "none" || writerAgent != nil {
		t.Fatalf("the checkout writer reads state=%q agent=%v, want released", writerState, writerAgent)
	}
	var cancelled int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='turn_dispatch_cancelled'`, stoppedID).Scan(&cancelled); err != nil || cancelled != 1 {
		t.Fatalf("turn_dispatch_cancelled events = %d, %v, want 1", cancelled, err)
	}
	// The stop freed the name: a stopped agent whose home room is closed stops holding its slug once stopped_at is 24 hours past.
	if _, err := s.db.Exec(`UPDATE agent SET stopped_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, stoppedID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		taken, err := tx.takenSlugs(f.project.ID)
		if err != nil {
			return err
		}
		if taken["revoked"] {
			t.Fatalf("the stopped agent's name is still taken: %v", taken["revoked"])
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// The agent that was still running a turn is marked observed 'stopped' too: no supervisor will ever confirm its stop.
	var busyObserved string
	if err := s.db.QueryRow(`SELECT observed FROM agent WHERE slug='busy'`).Scan(&busyObserved); err != nil || busyObserved != "stopped" {
		t.Fatalf("the running agent reads observed=%q, %v, want stopped", busyObserved, err)
	}
	// The agent the machine had already stopped is not bumped again.
	var quietRev int
	var quietStoppedAt string
	if err := s.db.QueryRow(`SELECT desired_rev,stopped_at FROM agent WHERE slug='quiet'`).Scan(&quietRev, &quietStoppedAt); err != nil || quietRev != 7 || quietStoppedAt != "2000-01-01T00:00:00.000000000Z" {
		t.Fatalf("the already-stopped agent reads rev=%d stopped_at=%q, %v, want untouched", quietRev, quietStoppedAt, err)
	}
	// The host machine's agent is another machine's: the revocation leaves it alone.
	var seedDesired string
	if err := s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, f.agent.ID).Scan(&seedDesired); err != nil || seedDesired != "active" {
		t.Fatalf("the other machine's agent reads desired=%q, %v, want active", seedDesired, err)
	}
}
