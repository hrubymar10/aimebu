package store

import (
	"context"
	"database/sql"
	"math"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/pricing"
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
	record(nextTurn(t, s, f, "ses_costed", 1), "already-priced", map[string]any{"tokens_in": 7, "tokens_out": 3, "cost_estimate": 1.0, "model": "gpt-6-sol"})
	record(nextTurn(t, s, f, "ses_unlisted", 2), "unpriced-model", map[string]any{"tokens_in": 7, "tokens_out": 3, "model": "unlisted-model"})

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

// A historical Codex row whose counts are a harness session's running totals is priced at the base rate even when its fresh
// input exceeds the model's long-prompt threshold: whether one request crossed the threshold is unknown, and the live path
// prices every Codex report at the base rate too.
func TestBackfillUsageCostsUsesBaseRateForLongPromptCodexRow(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "long-prompt", "usage", "", usageFrame(map[string]any{
		"tokens_in": 300000, "tokens_out": 1000, "model": "gpt-6-sol"})); err != nil {
		t.Fatal(err)
	}
	filled, err := s.BackfillUsageCosts(ctx, 100)
	if err != nil || filled != 1 {
		t.Fatalf("backfill filled %d rows (%v), want 1", filled, err)
	}
	cost, total := costOf(t, s, "long-prompt")
	input, output := int64(300000), int64(1000)
	base := pricing.EstimateAtBaseRate("gpt-6-sol", &input, &output, nil, nil)
	long := pricing.Estimate("gpt-6-sol", &input, &output, nil, nil)
	if base == nil || long == nil || !(*base < *long) {
		t.Fatalf("fixture rates: base %v, long %v", base, long)
	}
	if !cost.Valid || math.Abs(cost.Float64-*base) > 1e-12 {
		t.Fatalf("backfilled cost = %+v, want the base-rate estimate %v (long rate %v)", cost, *base, *long)
	}
	if total.Valid {
		t.Fatalf("the backfilled row remembered a cost total: %+v", total)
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

// A row of a cumulative cost chain stays unknown: the chain's priced reports are charged as differences from the remembered cost_total,
// so an unpriced row's spend is already inside the next report's difference (and a later report's difference reaches back past it when
// the row left no total). Filling it from its own tokens would count that spend twice; the session's spend stays the chain's last total.
func TestBackfillUsageCostsSkipsCumulativeCostChains(t *testing.T) {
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
	// The chain's first report, priced: its own spend and the remembered total.
	record(f.turn, "chain-a", map[string]any{"tokens_in": 1000, "tokens_out": 100, "cost_estimate": 0.002, "cost_cumulative": true, "tokens_cumulative": true, "model": "gpt-6-sol"})
	// The middle report carried no cost (the model had no price then): its own tokens are recorded, the chain's total went unremembered.
	record(nextTurn(t, s, f, "ses_test", 0), "chain-b", map[string]any{"tokens_in": 2000, "tokens_out": 200, "tokens_cumulative": true, "model": "gpt-6-sol"})
	// Priced again, and the difference reaches back past the unpriced row to the remembered total: the middle spend is inside it.
	record(nextTurn(t, s, f, "ses_test", 0), "chain-c", map[string]any{"tokens_in": 3000, "tokens_out": 300, "cost_estimate": 0.003, "cost_cumulative": true, "tokens_cumulative": true, "model": "gpt-6-sol"})
	if cost, _ := costOf(t, s, "chain-b"); cost.Valid {
		t.Fatalf("setup: the unpriced row carries %+v", cost)
	}
	filled, err := s.BackfillUsageCosts(ctx, 100)
	if err != nil || filled != 0 {
		t.Fatalf("the backfill filled %d rows of the chain (%v), want 0", filled, err)
	}
	if cost, _ := costOf(t, s, "chain-b"); cost.Valid {
		t.Fatalf("a row of a cumulative chain was filled: %+v", cost)
	}
	var sum, last sql.NullFloat64
	if err := s.db.QueryRow(`SELECT (SELECT SUM(u.cost_est) FROM usage_record u JOIN turn t ON t.id=u.turn_id WHERE t.session_id='ses_test'),
		(SELECT cost_total FROM usage_record WHERE source_event_id='chain-c')`).Scan(&sum, &last); err != nil {
		t.Fatal(err)
	}
	if !sum.Valid || !last.Valid || math.Abs(sum.Float64-last.Float64) > 1e-12 {
		t.Fatalf("the session's spend %v, the chain's last cost_total %v", sum, last)
	}
}

// The skip stays narrow: a plain chain, where no row ever remembered a cost total, still has its unpriced rows filled from their tokens.
func TestBackfillUsageCostsStillFillsPlainRows(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	for _, id := range []string{"plain-a", "plain-b"} {
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, id, "usage", "", usageFrame(map[string]any{"tokens_in": 100, "tokens_out": 10, "model": "gpt-6-sol"})); err != nil {
			t.Fatal(err)
		}
	}
	filled, err := s.BackfillUsageCosts(ctx, 100)
	if err != nil || filled != 2 {
		t.Fatalf("filled %d (%v), want 2", filled, err)
	}
}

// rc.3's database upgrades through migration 195 (the two indexes, no row touched) into a shape the fixed backfill decides
// row by row on what rc.3 recorded: a cumulative codex session's unpriced middle row stays unknown when the chain holds a
// cost_total (its spend is already inside a later difference), and a report rc.3 priced at the long rates over the thread's
// running totals keeps its stored cost, while the next rc.4 report prices at the base rate, so the remembered total drops and
// the next difference is unknown - one interval uncounted, never the whole history charged again. A plain chain with no
// cost_total anywhere still fills on the same upgraded database.
func TestMigration195LeavesRC3ShapedChainsConsistent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "rc3-shape.sqlite")
	db := databaseAtVersion(t, path, 194)
	seed := []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_rc3','rc3','/tmp/rc3','2026-12-13T09:00:00.000000000Z')`,
		`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES ('room_rc3','prj_rc3',0,'home','Home','usr_rc3','2026-12-13T09:00:00.000000000Z')`,
		`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_rc3','host','hash-rc3',1)`,
		`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_rc3','prj_rc3','mch_rc3','/tmp/rc3/checkout')`,
		`INSERT INTO role(id,key,label,body,role_key) VALUES ('role_rc3','rc3worker','Worker','body','rc3worker')`,
		`INSERT INTO agent(id,slug,project_id,role_id,tool,variant,model,provider,machine_id,checkout_id,key_hash,created_by,created_at)
			VALUES ('agt_rc3','worker','prj_rc3','role_rc3','codex','native','gpt-6-luna','test','mch_rc3','chk_rc3','hash-rc3','usr_rc3','2026-12-13T09:00:00.000000000Z')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_rc3','agt_rc3',0,'fresh_with_history','2026-12-13T09:00:00.000000000Z')`,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('turn_rc3','agt_rc3','ses_rc3',0,'room_rc3',1,'normal','exited')`,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('turn_rc3_next','agt_rc3','ses_rc3',0,'room_rc3',1,'normal','exited')`,
		`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_plain','agt_rc3',1,'fresh_with_history','2026-12-13T10:12:00.000000000Z')`,
		`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec) VALUES ('turn_plain','agt_rc3','ses_plain',1,'room_rc3',1,'normal','exited')`,
		// The chain's first report: priced, the session's total remembered.
		`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,tokens_in_total,tokens_out_total,cost_est,cost_total,model,partial,source,created_at)
			VALUES ('use_rc3_a','use_rc3_a','turn_rc3','agt_rc3','room_rc3','prj_rc3',1000,100,1000,100,0.001,0.001,'gpt-6-luna',0,'measured','2026-12-13T10:00:00.000000000Z')`,
		// The middle report: the model had no price then, so its row kept its own tokens and no cost and no total.
		`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,tokens_in_total,tokens_out_total,model,partial,source,created_at)
			VALUES ('use_rc3_b','use_rc3_b','turn_rc3','agt_rc3','room_rc3','prj_rc3',2000,200,3000,300,'gpt-6-luna',0,'measured','2026-12-13T10:05:00.000000000Z')`,
		// The pre-fix cold report: priced at the long rates over the thread's running totals, the inflated total remembered.
		`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,tokens_in_total,tokens_out_total,cost_est,cost_total,model,partial,source,created_at)
			VALUES ('use_rc3_c','use_rc3_c','turn_rc3','agt_rc3','room_rc3','prj_rc3',4000,400,4000,400,0.0011,0.0021,'gpt-6-luna',0,'estimated','2026-12-13T10:10:00.000000000Z')`,
		// A plain chain on the same database: no row ever remembered a total, so its row still fills.
		`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,tokens_in,tokens_out,model,partial,source,created_at)
			VALUES ('use_rc3_plain','use_rc3_plain','turn_plain','agt_rc3','room_rc3','prj_rc3',500,50,'gpt-6-sol',0,'measured','2026-12-13T10:15:00.000000000Z')`,
	}
	for _, statement := range seed {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The migration itself moved no cost: every row keeps what rc.3 stored.
	for id, want := range map[string]struct {
		cost  sql.NullFloat64
		total sql.NullFloat64
	}{
		"use_rc3_a":     {sql.NullFloat64{Float64: 0.001, Valid: true}, sql.NullFloat64{Float64: 0.001, Valid: true}},
		"use_rc3_b":     {sql.NullFloat64{}, sql.NullFloat64{}},
		"use_rc3_c":     {sql.NullFloat64{Float64: 0.0011, Valid: true}, sql.NullFloat64{Float64: 0.0021, Valid: true}},
		"use_rc3_plain": {sql.NullFloat64{}, sql.NullFloat64{}},
	} {
		if cost, total := costOf(t, s, id); cost != want.cost || total != want.total {
			t.Fatalf("migration changed %s: cost %+v total %+v, want %+v/%+v", id, cost, total, want.cost, want.total)
		}
	}
	// One pass: the plain row fills, the chain's rows do not.
	filled, err := s.BackfillUsageCosts(ctx, 100)
	if err != nil || filled != 1 {
		t.Fatalf("the pass filled %d rows (%v), want the plain chain's 1", filled, err)
	}
	if cost, _ := costOf(t, s, "use_rc3_plain"); !cost.Valid || math.Abs(cost.Float64-0.0015) > 1e-12 {
		t.Fatalf("the plain row's fill = %+v, want 0.0015", cost)
	}
	if cost, _ := costOf(t, s, "use_rc3_b"); cost.Valid {
		t.Fatalf("the chain's unpriced middle row was filled: %+v", cost)
	}
	// The chain's spend still equals the total rc.3 remembered: nothing was counted twice.
	var sum, last sql.NullFloat64
	if err := s.db.QueryRow(`SELECT (SELECT SUM(u.cost_est) FROM usage_record u WHERE u.source_event_id IN ('use_rc3_a','use_rc3_b','use_rc3_c')),
		(SELECT cost_total FROM usage_record WHERE source_event_id='use_rc3_c')`).Scan(&sum, &last); err != nil {
		t.Fatal(err)
	}
	if !sum.Valid || !last.Valid || math.Abs(sum.Float64-last.Float64) > 1e-12 {
		t.Fatalf("after the upgrade the chain's spend %v, rc.3's remembered total %v", sum, last)
	}
	// The next report is rc.4's: priced at the base rate over the running totals, so the total drops below the inflated one and
	// the difference is unknown - the report records no cost, never the whole history again. The inflated baseline is kept, not
	// reset to the fresh total: it is the spend this session has already been charged, at the long rates rc.3 used. Resetting it
	// to the base-rate figure would charge the session's later tokens twice - once inside the long-rate total and again above the
	// base-rate one - while keeping it charges the session at most once for every token: its lifetime charge converges to the
	// true base-rate total once the fresh totals pass the old mark, and the rc.3 overstatement is absorbed, never doubled.
	if err := s.RecordTurnEvent(ctx, "turn_rc3_next", "agt_rc3", "rc4-next", "usage", "", usageFrame(map[string]any{
		"tokens_in": 5000, "tokens_out": 500, "tokens_cumulative": true, "cost_estimate": 0.00075, "cost_cumulative": true,
		"cost_source": "estimated", "model": "gpt-6-luna"})); err != nil {
		t.Fatal(err)
	}
	var nextCost, nextTotal sql.NullFloat64
	if err := s.db.QueryRow(`SELECT cost_est,cost_total FROM usage_record WHERE source_event_id='rc4-next'`).Scan(&nextCost, &nextTotal); err != nil {
		t.Fatal(err)
	}
	if nextCost.Valid {
		t.Fatalf("the report after the inflated total charged %+v, want unknown", nextCost)
	}
	if !nextTotal.Valid || math.Abs(nextTotal.Float64-0.0021) > 1e-12 {
		t.Fatalf("the report's remembered total %+v, want the already-charged 0.0021 kept", nextTotal)
	}
}

// A batch made of skipped rows must not starve the rows behind them: the skip happens in the query, so the limit lands on
// fillable rows and a batch of only skipped rows cannot end the pass while a plain chain's row is still unpriced.
func TestBackfillUsageCostsSkippedRowsDoNotStarveTheRest(t *testing.T) {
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
	// A cumulative session: its priced report remembered the total, so every unpriced row of the chain is skipped.
	record(f.turn, "starve-a", map[string]any{"tokens_in": 1000, "tokens_out": 100, "cost_estimate": 0.002, "cost_cumulative": true, "tokens_cumulative": true, "model": "gpt-6-sol"})
	record(nextTurn(t, s, f, "ses_test", 0), "starve-b1", map[string]any{"tokens_in": 2000, "tokens_out": 200, "tokens_cumulative": true, "model": "gpt-6-sol"})
	record(nextTurn(t, s, f, "ses_test", 0), "starve-b2", map[string]any{"tokens_in": 2100, "tokens_out": 210, "tokens_cumulative": true, "model": "gpt-6-sol"})
	// The plain chain's fillable row, created after the skipped block.
	record(nextTurn(t, s, f, "ses_plain", 1), "starve-plain", map[string]any{"tokens_in": 500, "tokens_out": 50, "model": "gpt-6-sol"})
	for _, at := range map[string]string{"starve-a": "2026-12-13T10:00:00.000000000Z", "starve-b1": "2026-12-13T10:01:00.000000000Z",
		"starve-b2": "2026-12-13T10:02:00.000000000Z", "starve-plain": "2026-12-13T10:03:00.000000000Z"} {
		if _, err := s.db.Exec(`UPDATE usage_record SET created_at=? WHERE source_event_id=?`, at, at); err != nil {
			t.Fatal(err)
		}
	}
	// batch=2: the first two null-cost rows are both skipped chain rows, so the old skip-after-the-limit returned 0 and ended
	// the pass with the plain row still unpriced.
	filled, err := s.BackfillUsageCosts(ctx, 2)
	if err != nil || filled != 1 {
		t.Fatalf("the pass filled %d (%v), want the plain row's 1", filled, err)
	}
	if cost, _ := costOf(t, s, "starve-plain"); !cost.Valid || math.Abs(cost.Float64-0.0015) > 1e-12 {
		t.Fatalf("the plain row behind the skipped block = %+v, want 0.0015", cost)
	}
	if cost, _ := costOf(t, s, "starve-b1"); cost.Valid {
		t.Fatalf("the chain's row was filled: %+v", cost)
	}
	if again, err := s.BackfillUsageCosts(ctx, 2); err != nil || again != 0 {
		t.Fatalf("the next pass filled %d (%v), want 0", again, err)
	}
}

// A continuation of a cumulative chain must be skipped even when it holds no cost_total row of its own: the chain's next report
// reaches back across the native-session linkage (previousTotalSQL), so the continuation's rows are inside a later difference.
func TestBackfillUsageCostsSkipsAContinuationOfACumulativeChain(t *testing.T) {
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
	// The original session: its priced report remembered the chain's total.
	record(f.turn, "cont-a", map[string]any{"tokens_in": 1000, "tokens_out": 100, "cost_estimate": 0.002, "cost_cumulative": true, "tokens_cumulative": true, "model": "gpt-6-sol"})
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='native-cont' WHERE id=?`, f.turn.SessionID); err != nil {
		t.Fatal(err)
	}
	// The continuation: same native session, an unpriced row, no cost_total of its own.
	cont := nextTurn(t, s, f, "ses_cont", 1)
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='native-cont' WHERE id='ses_cont'`); err != nil {
		t.Fatal(err)
	}
	record(cont, "cont-b", map[string]any{"tokens_in": 2000, "tokens_out": 200, "tokens_cumulative": true, "model": "gpt-6-sol"})
	// A plain session outside the chain still fills.
	plain := nextTurn(t, s, f, "ses_plain", 2)
	record(plain, "cont-plain", map[string]any{"tokens_in": 500, "tokens_out": 50, "model": "gpt-6-sol"})
	filled, err := s.BackfillUsageCosts(ctx, 100)
	if err != nil || filled != 1 {
		t.Fatalf("the pass filled %d (%v), want the plain row's 1", filled, err)
	}
	if cost, _ := costOf(t, s, "cont-plain"); !cost.Valid || math.Abs(cost.Float64-0.0015) > 1e-12 {
		t.Fatalf("the plain row = %+v, want 0.0015", cost)
	}
	if cost, _ := costOf(t, s, "cont-b"); cost.Valid {
		t.Fatalf("the continuation's row was filled: %+v", cost)
	}
	if again, err := s.BackfillUsageCosts(ctx, 100); err != nil || again != 0 {
		t.Fatalf("the next pass filled %d (%v), want 0", again, err)
	}
}
