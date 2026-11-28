package store

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// A replayed supervisor event is recognised by its source_event_id and its exact raw frame: the same frame again is accepted and stored
// once, a changed frame or a changed kind conflicts. Since A18-1 the row carries a sha256 of the frame and its payload no longer repeats
// the frame as event_raw.
func TestSupervisorEventReplayConflict(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	frame := []byte(`{"kind":"activity","summary":"ran a command","ts":"2026-11-28T12:00:00Z"}`)
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", frame); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", frame); err != nil {
		t.Fatalf("the identical replay: %v", err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND json_extract(payload_json,'$.source_event_id')='src-1'`, f.turn.ID); got != 1 {
		t.Fatalf("the replay stored a second row: %d", got)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", []byte(`{"kind":"activity","summary":"changed"}`)); err == nil {
		t.Fatal("a changed frame was accepted")
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "usage", "", frame); err == nil {
		t.Fatal("a changed kind was accepted")
	}
}

// The payload of a stored supervisor event no longer repeats the raw frame: the event_raw member is gone, and the row carries its hash.
func TestSupervisorEventPayloadHasNoEventRaw(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	frame := []byte(`{"kind":"activity","summary":"ran a command"}`)
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", frame); err != nil {
		t.Fatal(err)
	}
	var payload, hash string
	if err := s.db.QueryRow(`SELECT payload_json,COALESCE(raw_hash,'') FROM event WHERE turn_id=? AND json_extract(payload_json,'$.source_event_id')='src-1'`, f.turn.ID).Scan(&payload, &hash); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(payload, "event_raw") {
		t.Fatalf("the payload still carries the whole frame: %s", payload)
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := decoded["source_event_id"]; !ok {
		t.Fatalf("the payload lost its source_event_id: %s", payload)
	}
	if _, ok := decoded["summary"]; !ok {
		t.Fatalf("the payload lost its summary: %s", payload)
	}
	if hash == "" {
		t.Fatal("the row has no raw_hash")
	}
}

// A row written before the hash column existed keeps the old comparison: the frame its payload still carries decides, so an old replay
// is accepted when the frame matches and conflicts when it does not.
func TestSupervisorEventReplayAgainstALegacyRow(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	frame := []byte(`{"kind":"activity","summary":"ran a command","ts":"2026-11-28T12:00:00Z"}`)
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", frame); err != nil {
		t.Fatal(err)
	}
	// Make the row look exactly like one the older code wrote: the frame back in the payload, no hash.
	legacy, err := json.Marshal(map[string]any{"source_event_id": "src-1", "summary": "ran a command", "event_raw": string(frame)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET payload_json=?,raw_hash=NULL WHERE turn_id=? AND json_extract(payload_json,'$.source_event_id')='src-1'`, string(legacy), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", frame); err != nil {
		t.Fatalf("the identical replay against a legacy row: %v", err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", []byte(`{"kind":"activity","summary":"changed"}`)); err == nil {
		t.Fatal("a changed frame was accepted against a legacy row")
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "usage", "", frame); err == nil {
		t.Fatal("a changed kind was accepted against a legacy row")
	}
}
