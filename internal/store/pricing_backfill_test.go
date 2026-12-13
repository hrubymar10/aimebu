package store

import (
	"context"
	"math"
	"testing"
)

// A historical turn whose model the price list now prices gets its cost
// filled from its own measured token counts, exactly once; an existing cost
// and a model nobody prices are left alone, and the totals include the fill.
func TestBackfillUsageCostsFillsAnUnpricedTurnOnce(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	record := func(turn Turn, id string, fields map[string]any) {
		t.Helper()
		if err := s.RecordTurnEvent(ctx, turn.ID, f.agent.ID, id, "usage", "", usageFrame(fields)); err != nil {
			t.Fatal(err)
		}
	}
	record(f.turn, "priced-later", map[string]any{"tokens_in": 100, "tokens_out": 10, "tokens_cache_read": 50, "tokens_cache_write": 5, "model": "gpt-6-sol"})
	record(nextTurn(t, s, f, "ses_test", 0), "already-priced", map[string]any{"tokens_in": 7, "tokens_out": 3, "cost_estimate": 1.0, "model": "gpt-6-sol"})
	record(nextTurn(t, s, f, "ses_test", 0), "unpriced-model", map[string]any{"tokens_in": 7, "tokens_out": 3, "model": "unlisted-model"})

	filled, err := s.BackfillUsageCosts(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if filled != 1 {
		t.Fatalf("first pass filled %d rows, want 1", filled)
	}
	// (100*2.0 + 10*10.0 + 50*0.2 + 5*2.5) / 1e6
	want := (100*2.0 + 10*10.0 + 50*0.2 + 5*2.5) / 1_000_000
	cost, _ := costOf(t, s, "priced-later")
	if !cost.Valid || math.Abs(cost.Float64-want) > 1e-12 {
		t.Fatalf("backfilled cost = %+v, want %v", cost, want)
	}
	var source string
	if err := s.db.QueryRow(`SELECT source FROM usage_record WHERE source_event_id='priced-later'`).Scan(&source); err != nil || source != "estimated" {
		t.Fatalf("backfilled source = %q (%v), want estimated", source, err)
	}
	if got, _ := costOf(t, s, "already-priced"); !got.Valid || got.Float64 != 1.0 {
		t.Fatalf("an existing cost was overwritten: %+v", got)
	}
	if got, _ := costOf(t, s, "unpriced-model"); got.Valid {
		t.Fatalf("an unpriced model got a cost: %+v", got)
	}

	filled, err = s.BackfillUsageCosts(ctx, 100)
	if err != nil || filled != 0 {
		t.Fatalf("second pass filled %d rows (%v), want 0", filled, err)
	}
	if again, _ := costOf(t, s, "priced-later"); !again.Valid || math.Abs(again.Float64-cost.Float64) > 1e-12 {
		t.Fatalf("the second pass changed the cost: %+v then %+v", cost, again)
	}

	totals, err := s.UsageTotalsFor(ctx, "room", f.room.ID, "all")
	if err != nil {
		t.Fatal(err)
	}
	if totals.Turns != 3 || totals.TurnsWithCost != 2 || totals.TurnsWithEstimatedCost != 1 || totals.Cost == nil || math.Abs(*totals.Cost-(1.0+want)) > 1e-12 {
		t.Fatalf("totals after the backfill: %+v", totals)
	}
}

// Small batches fill a few rows at a time and end on an empty one.
func TestBackfillUsageCostsWorksInBatches(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	for _, id := range []string{"a", "b", "c"} {
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, id, "usage", "", usageFrame(map[string]any{"tokens_in": 3, "tokens_out": 1, "model": "gpt-6-luna"})); err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []int{2, 1, 0} {
		filled, err := s.BackfillUsageCosts(ctx, 2)
		if err != nil || filled != want {
			t.Fatalf("batch filled %d (%v), want %d", filled, err, want)
		}
	}
	var unpriced int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM usage_record WHERE cost_est IS NULL`).Scan(&unpriced); err != nil || unpriced != 0 {
		t.Fatalf("%d rows still unpriced (%v)", unpriced, err)
	}
}
