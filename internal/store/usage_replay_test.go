package store

import (
	"context"
	"testing"
	"time"
)

// A usage frame replayed after its event row was trimmed changes nothing: its spend is already recorded, so the replay must not
// re-append the supervisor_usage event (which would move the agent's last activity), must not consume the session's cost-reset
// marker again, and must answer nil the way a recognized replay does.
func TestUsageReplayAfterATrimMovesNothing(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	frame := usageFrame(map[string]any{"tokens_in": 5})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "u-replay", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	costOf(t, s, "u-replay") // fails when the first recording did not land
	if _, err := s.db.Exec(`INSERT INTO cost_reset_marker(id,session_id,turn_id,created_at) VALUES ('crm_replay','ses_test',?,'now')`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE turn_id=? AND kind LIKE 'supervisor_%'`, trimOldStamp, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	trimmed, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour))
	if err != nil || trimmed != 1 {
		t.Fatalf("trim took %d rows, %v, want the one usage event row", trimmed, err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='supervisor_usage'`, f.turn.ID); got != 0 {
		t.Fatalf("the trim left %d usage event rows", got)
	}
	cards, err := s.AgentCardsForRoom(ctx, f.room.ID)
	if err != nil || len(cards) != 1 {
		t.Fatalf("cards=%+v err=%v", cards, err)
	}
	before := cards[0].LastActivityAt
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "u-replay", "usage", "", frame); err != nil {
		t.Fatalf("the replay errored, want nil: %v", err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind LIKE 'supervisor_%'`, f.turn.ID); got != 0 {
		t.Fatalf("the replay re-appended %d supervisor events, want none", got)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM cost_reset_marker WHERE session_id='ses_test'`); got != 1 {
		t.Fatalf("the replay left %d cost-reset markers, want the one it must not consume", got)
	}
	cards, err = s.AgentCardsForRoom(ctx, f.room.ID)
	if err != nil || len(cards) != 1 || cards[0].LastActivityAt != before {
		t.Fatalf("last activity moved by the replay: %q -> %q", before, cards[0].LastActivityAt)
	}
	// A replay of a different frame of the same turn is still recorded: the guard only silences an already-recorded source id.
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "u-replay-2", "usage", "", usageFrame(map[string]any{"tokens_in": 7})); err != nil {
		t.Fatal(err)
	}
	costOf(t, s, "u-replay-2")
}
