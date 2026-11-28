package store

import (
	"context"
	"testing"
	"time"
)

func TestUsageFrameReplayAfterTrimKeepsOneUsageRecord(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	frame := usageFrame(map[string]any{"tokens_in": 5})
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "usage-1", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE turn_id=? AND kind='supervisor_usage'`, trimOldStamp, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if removed, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil || removed != 1 {
		t.Fatalf("trimmed %d, %v", removed, err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "usage-1", "usage", "", frame); err != nil {
		t.Fatalf("usage replay: %v", err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM usage_record WHERE source_event_id='usage-1'`); got != 1 {
		t.Fatalf("usage records = %d", got)
	}
}
