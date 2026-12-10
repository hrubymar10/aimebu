package store

import (
	"context"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func TestResourceRetryDelaysAndFallsThroughAfterThree(t *testing.T) {
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 5, 29, 0, 0, time.UTC)
	s.resourceRetryNow = func() time.Time { return now }
	exit := adapter.ExitInfo{ExitCode: 255, ErrorEvent: "EAGAIN", ResourceExhausted: true, ResourceNeverStarted: true, DefiniteFailure: true}
	turnID := f.turn.ID
	for i, delay := range resourceRetryDelays {
		if err := s.RecordProcessInfo(ctx, turnID, f.agent.ID, 0, exit); err != nil {
			t.Fatal(err)
		}
		var child, payload string
		if err := s.db.QueryRow(`SELECT t.id,e.payload_json FROM turn t JOIN event e ON e.turn_id=t.id AND e.kind=? WHERE t.parent_turn_id=?`, eventResourceRetry, turnID).Scan(&child, &payload); err != nil {
			t.Fatal(err)
		}
		var fields map[string]string
		if err := json.Unmarshal([]byte(payload), &fields); err != nil {
			t.Fatal(err)
		}
		if fields["next_attempt_at"] != now.Add(delay).Format(timestampLayout) || fields["retry_number"] != string(rune('1'+i)) {
			t.Fatalf("retry %d: %+v", i, fields)
		}
		if swept, err := s.SweepUndispatchedNormalTurns(ctx); err != nil || swept != 0 {
			t.Fatalf("delayed retry lost during startup sweep: %d %v", swept, err)
		}
		if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
			t.Fatalf("retry dispatched early: %t, %v", ready, err)
		}
		now = now.Add(delay)
		delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
		if err != nil || !ready || delivery.TurnID != child || len(delivery.Notes) != 1 || delivery.Notes[0].NoteID != f.note.ID {
			t.Fatalf("retry delivery=%+v ready=%t err=%v", delivery, ready, err)
		}
		turnID = child
	}
	if count, err := s.ResourceRetriesLastHour(ctx, f.agent.MachineID, time.Now()); err != nil || count != 3 {
		t.Fatalf("machine resource retry count=%d err=%v", count, err)
	}
	if err := s.RecordProcessInfo(ctx, turnID, f.agent.ID, 0, exit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" {
		t.Fatalf("fourth failure: items=%+v err=%v", items, err)
	}
}

func TestMidTurnResourceContinuationWaitsAndSharesBudget(t *testing.T) {
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 5, 29, 0, 0, time.UTC)
	s.resourceRetryNow = func() time.Time { return now }
	exit := adapter.ExitInfo{ExitCode: 255, ErrorEvent: "EAGAIN", ResourceExhausted: true}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, exit); err != nil {
		t.Fatal(err)
	}
	var child string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=?`, f.turn.ID).Scan(&child); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("early continuation ready=%t err=%v", ready, err)
	}
	now = now.Add(2 * time.Minute)
	if delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || !ready || delivery.TurnID != child || len(delivery.Notes) != 2 {
		t.Fatalf("continuation=%+v ready=%t err=%v", delivery, ready, err)
	}
	if err := s.RecordProcessInfo(ctx, child, f.agent.ID, 0, exit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" {
		t.Fatalf("second failure: items=%+v err=%v", items, err)
	}
}
