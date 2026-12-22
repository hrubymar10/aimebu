package store

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// usageFrame is the frame an adapter's usage event becomes.
func usageFrame(fields map[string]any) []byte {
	data, _ := json.Marshal(map[string]any{"type": "usage", "usage": fields})
	return data
}

// nextTurn ends the agent's active turn and starts another in the given session.
func nextTurn(t *testing.T, s *Store, f executionFixture, session string, generation int) Turn {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited' WHERE agent_id=? AND exec IN ('pending','running')`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT OR IGNORE INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,?,'fresh_with_history','now')`, session, f.agent.ID, generation); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(context.Background(), Turn{AgentID: f.agent.ID, SessionID: session, Generation: generation, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	return turn
}

func costOf(t *testing.T, s *Store, sourceID string) (cost, total sql.NullFloat64) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT cost_est,cost_total FROM usage_record WHERE source_event_id=?`, sourceID).Scan(&cost, &total); err != nil {
		t.Fatalf("%s: %v", sourceID, err)
	}
	return
}

// Claude reports a resumed session's whole spend in every result, so a turn costs the difference from the session's previous total. This is the
// sequence a real three-turn run produced (the totals grew while each turn's own tokens were small).
func TestClaudeCostIsPricedAsTheDifferenceFromTheSessionTotal(t *testing.T) {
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
	near := func(got sql.NullFloat64, want float64) bool { return got.Valid && math.Abs(got.Float64-want) < 1e-9 }
	cumulative := func(total float64) map[string]any {
		return map[string]any{"cost_estimate": total, "cost_cumulative": true, "tokens_in": 5}
	}

	record(f.turn, "a", cumulative(0.001333))
	record(nextTurn(t, s, f, "ses_test", 0), "b", cumulative(0.002172))
	record(nextTurn(t, s, f, "ses_test", 0), "c", cumulative(0.002811))
	for id, want := range map[string]float64{"a": 0.001333, "b": 0.000839, "c": 0.000639} {
		if cost, _ := costOf(t, s, id); !near(cost, want) {
			t.Errorf("turn %s costs %+v, want %v", id, cost, want)
		}
	}
	var sum float64
	if err := s.db.QueryRow(`SELECT SUM(cost_est) FROM usage_record`).Scan(&sum); err != nil || math.Abs(sum-0.002811) > 1e-9 {
		t.Fatalf("what the limits sum is %v (%v), want the session's own total 0.002811", sum, err)
	}
	if _, total := costOf(t, s, "c"); !near(total, 0.002811) {
		t.Errorf("the running total is not remembered: %+v", total)
	}

	// A new session (a later generation) starts from nothing: its first report is its own cost, not a difference from the old one.
	record(nextTurn(t, s, f, "ses_next", 1), "d", cumulative(0.0005))
	if cost, _ := costOf(t, s, "d"); !near(cost, 0.0005) {
		t.Errorf("the first report of a new session is %+v, want 0.0005", cost)
	}
	// A total that went down is unknown, never zero, and it never moves the baseline down: the remembered total stays the higher one,
	// so a later turn above the old baseline is charged only its own spend instead of counting the already-charged history again.
	record(nextTurn(t, s, f, "ses_next", 1), "e", cumulative(0.0004))
	if cost, total := costOf(t, s, "e"); cost.Valid || !near(total, 0.0005) {
		t.Errorf("a falling total: cost %+v total %+v, want unknown cost and the baseline kept at 0.0005", cost, total)
	}
	record(nextTurn(t, s, f, "ses_next", 1), "g", cumulative(0.0009))
	if cost, _ := costOf(t, s, "g"); !near(cost, 0.0004) {
		t.Errorf("after the fall: %+v, want 0.0004", cost)
	}
	// A harness that reports each turn's own cost (not a running total) is recorded as it is, and its row derives the session's running
	// total (the previous total plus its own), so a later cumulative report is priced against it instead of counting this turn again.
	record(nextTurn(t, s, f, "ses_next", 1), "h", map[string]any{"cost_estimate": 0.01})
	if cost, total := costOf(t, s, "h"); !near(cost, 0.01) || !near(total, 0.0109) {
		t.Errorf("a per-turn cost: %+v %+v, want 0.01 and the derived running total 0.0109", cost, total)
	}
	// A turn with no cost carries the chain's last remembered cost total forward unchanged, so the next report still subtracts from it.
	record(nextTurn(t, s, f, "ses_next", 1), "i", map[string]any{"tokens_in": 3, "partial": true})
	if cost, total := costOf(t, s, "i"); cost.Valid || !near(total, 0.0109) {
		t.Errorf("a turn with no cost: %+v %+v, want unknown cost and the carried baseline 0.0109", cost, total)
	}
	// The next cumulative report is priced from the derived running total (0.0109 after h), not from the last harness-reported one.
	record(nextTurn(t, s, f, "ses_next", 1), "j", cumulative(0.0122))
	if cost, _ := costOf(t, s, "j"); !near(cost, 0.0013) {
		t.Errorf("after a per-turn-cost turn: %+v, want 0.0013", cost)
	}
}

func TestResumedGenerationKeepsNativeSessionCostBaseline(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	const handle = "aaaaaaaa-aaaa-4aaa-aaaa-aaaaaaaaaaaa"
	if _, err := s.db.Exec(`UPDATE session SET native_session_id=? WHERE id='ses_test'`, handle); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "before-stop", "usage", "", usageFrame(map[string]any{"cost_estimate": 1.25, "cost_cumulative": true})); err != nil {
		t.Fatal(err)
	}
	continued := nextTurn(t, s, f, "ses_continued", 1)
	if _, err := s.db.Exec(`UPDATE session SET native_session_id=?,start_mode='native_resume' WHERE id='ses_continued'`, handle); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, continued.ID, f.agent.ID, "after-start", "usage", "", usageFrame(map[string]any{"cost_estimate": 1.40, "cost_cumulative": true})); err != nil {
		t.Fatal(err)
	}
	cost, _ := costOf(t, s, "after-start")
	if !cost.Valid || math.Abs(cost.Float64-0.15) > 1e-9 {
		t.Fatalf("continued native session charged %+v rather than 0.15", cost)
	}
}

// A Claude session that spans the upgrade carries on from the total its last pre-upgrade turn stored, so its next turn is priced as the
// difference and not as the whole session over again. Only Claude's stored cost was a running total.
func TestMigrationStartsTheCostChainFromTheLastStoredClaudeCost(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	var backfill string
	for _, m := range migrations {
		if i := strings.Index(m.sql, "UPDATE usage_record SET cost_total"); i >= 0 {
			backfill = m.sql[i:]
		}
	}
	if backfill == "" {
		t.Fatal("no migration carries the cost_total backfill")
	}
	// What the previous code stored: the running total as the turn's cost, and no cost_total. (The store today derives a running
	// total for a fresh chain's first own-cost row, so the fixture clears it to reproduce the pre-fix shape the backfill judges.)
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "old", "usage", "", usageFrame(map[string]any{"cost_estimate": 0.5})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE usage_record SET cost_total=NULL WHERE source_event_id='old'`); err != nil {
		t.Fatal(err)
	}
	// An agent of another tool: its stored cost was its own, so it is not a total.
	if _, err := s.db.Exec(backfill); err != nil {
		t.Fatal(err)
	}
	if _, total := costOf(t, s, "old"); total.Valid {
		t.Fatalf("a codex agent's cost became a running total: %+v", total)
	}
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(backfill); err != nil {
		t.Fatal(err)
	}
	if cost, total := costOf(t, s, "old"); !total.Valid || total.Float64 != 0.5 || cost.Float64 != 0.5 {
		t.Fatalf("a Claude agent's stored cost: cost %+v total %+v", cost, total)
	}
	// The session's next turn reports the new running total; it is priced as the difference.
	next := nextTurn(t, s, f, "ses_test", 0)
	if err := s.RecordTurnEvent(ctx, next.ID, f.agent.ID, "new", "usage", "", usageFrame(map[string]any{"cost_estimate": 0.7, "cost_cumulative": true})); err != nil {
		t.Fatal(err)
	}
	if cost, total := costOf(t, s, "new"); !cost.Valid || math.Abs(cost.Float64-0.2) > 1e-9 || total.Float64 != 0.7 {
		t.Fatalf("the first turn after the upgrade: cost %+v total %+v, want 0.2 of 0.7", cost, total)
	}
	if _, err := s.db.Exec(backfill); err != nil { // idempotent: it never rewrites a total that is already remembered
		t.Fatal(err)
	}
	if _, total := costOf(t, s, "new"); total.Float64 != 0.7 {
		t.Fatalf("running the backfill again rewrote a remembered total: %+v", total)
	}
}

// A session whose turns were priced two ways (the warm path before it priced at the base rates: a crossed turn's long-tier delta,
// then the cold report's base-rate running total) leaves the reported total below the remembered sum. The baseline must not drop
// with it: the remembered total stays the higher one, so the spend the session already charged is never counted again, and the
// spend recorded so far still adds up to the total the session is remembered at.
func TestUsageCostMixedWarmAndColdSequenceKeepsTheSpend(t *testing.T) {
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	record := func(turn Turn, id string, fields map[string]any) {
		t.Helper()
		if err := s.RecordTurnEvent(ctx, turn.ID, f.agent.ID, id, "usage", "", usageFrame(fields)); err != nil {
			t.Fatal(err)
		}
	}
	near := func(got sql.NullFloat64, want float64) bool { return got.Valid && math.Abs(got.Float64-want) < 1e-9 }
	// A warm crossed turn's long-tier delta (0.2/0.75 over 280k in, 1k out), then a warm turn below the threshold.
	record(f.turn, "w1", map[string]any{"cost_estimate": 0.05675})
	record(nextTurn(t, s, f, "ses_test", 0), "w2", map[string]any{"cost_estimate": 0.00125})
	// The cold report prices the thread's running totals at the base rates (0.1/0.5 over 290k in, 1.5k out): below the sum.
	record(nextTurn(t, s, f, "ses_test", 0), "c1", map[string]any{"cost_estimate": 0.02975, "cost_cumulative": true})
	if cost, total := costOf(t, s, "c1"); cost.Valid || !near(total, 0.058) {
		t.Fatalf("the cold report below the remembered sum: cost %+v total %+v, want unknown and the baseline kept at 0.058", cost, total)
	}
	record(nextTurn(t, s, f, "ses_test", 0), "w3", map[string]any{"cost_estimate": 0.00125})
	if cost, total := costOf(t, s, "w3"); !near(cost, 0.00125) || !near(total, 0.05925) {
		t.Fatalf("the turn after the fall: cost %+v total %+v, want 0.00125 of the kept baseline (0.05925)", cost, total)
	}
	var sum float64
	if err := s.db.QueryRow(`SELECT SUM(cost_est) FROM usage_record`).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	if _, finalTotal := costOf(t, s, "w3"); math.Abs(sum-finalTotal.Float64) > 1e-9 {
		t.Fatalf("the recorded spend %v does not add up to the remembered total %v: spend was lost or counted twice", sum, finalTotal)
	}
}

// A chain's cost-less own rows do not give the first costed report a baseline: it counts in full and remembers its total, and later
// cost-less rows carry that remembered total forward unchanged so the next cumulative report is priced as the difference.
func TestDerivedCostBaselineSurvivesACostlessRow(t *testing.T) {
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
	near := func(got sql.NullFloat64, want float64) bool { return got.Valid && math.Abs(got.Float64-want) < 1e-9 }
	record(f.turn, "costless-first", map[string]any{"tokens_in": 1000, "tokens_out": 100})
	if cost, total := costOf(t, s, "costless-first"); cost.Valid || total.Valid {
		t.Fatalf("the first cost-less row: cost %+v total %+v, want both unset (the chain has no costed row yet)", cost, total)
	}
	record(nextTurn(t, s, f, "ses_test", 0), "first-costed", map[string]any{"tokens_in": 10, "tokens_out": 1, "cost_estimate": 2.0})
	if cost, total := costOf(t, s, "first-costed"); !near(cost, 2.0) || !near(total, 2.0) {
		t.Fatalf("the first costed own row: cost %+v total %+v, want 2.0 recorded in full as the baseline", cost, total)
	}
	record(nextTurn(t, s, f, "ses_test", 0), "costless-after", map[string]any{"tokens_in": 20, "tokens_out": 2})
	if cost, total := costOf(t, s, "costless-after"); cost.Valid || !near(total, 2.0) {
		t.Fatalf("the cost-less row after the baseline: cost %+v total %+v, want no cost and the baseline carried forward at 2.0", cost, total)
	}
	record(nextTurn(t, s, f, "ses_test", 0), "cumulative-after", map[string]any{"tokens_in": 30, "tokens_out": 3, "cost_estimate": 5.0, "cost_cumulative": true})
	if cost, total := costOf(t, s, "cumulative-after"); !near(cost, 3.0) || !near(total, 5.0) {
		t.Fatalf("the cumulative report after the cost-less row: cost %+v total %+v, want the difference 3.0 from the carried baseline 2.0", cost, total)
	}
}
