package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

const trimOldStamp = "2000-01-01T00:00:00.000000000Z"

func backdateTrimEvents(t *testing.T, s *Store, turnID, keepSource string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE turn_id=? AND kind LIKE 'supervisor_%' AND json_extract(payload_json,'$.source_event_id')<>?`,
		trimOldStamp, turnID, keepSource); err != nil {
		t.Fatal(err)
	}
}

func supervisorEventCount(t *testing.T, s *Store, query string, args ...any) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The trim removes only the supervisor activity and usage events past the window on a settled turn, keeps the newest activity row of the
// turn even when it is past the window, keeps every event of a turn that has not settled, and touches nothing else.
func TestTrimSupervisorEventsKeepsTheNewestActivityAndUnsettledTurns(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	for _, id := range []string{"a-1", "a-2", "a-3"} {
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, id, "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "u-1", "usage", "", usageFrame(map[string]any{"tokens_in": 5})); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "a-4", "activity", "assistant", []byte(`{"summary":"assistant"}`)); err != nil {
		t.Fatal(err)
	}
	second := nextTurn(t, s, f, "ses_test", 0)
	if err := s.RecordTurnEvent(ctx, second.ID, f.agent.ID, "b-1", "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, second.ID, f.agent.ID, "b-use", "usage", "", usageFrame(map[string]any{"tokens_in": 7})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	backdateTrimEvents(t, s, f.turn.ID, "a-4")
	other := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE kind NOT LIKE 'supervisor_%'`)
	messages := supervisorEventCount(t, s, `SELECT COUNT(*) FROM message`)
	rows, bytes, err := s.SupervisorEventsPastRetention(ctx, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if rows != 4 || bytes <= 0 {
		t.Fatalf("past retention = %d rows, %d bytes, want 4 rows with payload", rows, bytes)
	}
	trimmed, trimBytes, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if trimmed != 4 || trimBytes != bytes {
		t.Fatalf("trim = %d rows, %d bytes, want the 4 counted rows and their bytes", trimmed, trimBytes)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind LIKE 'supervisor_%'`, f.turn.ID); got != 1 {
		t.Fatalf("the settled turn kept %d supervisor events, want only its newest activity row", got)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='supervisor_activity'`, f.turn.ID); got != 1 {
		t.Fatalf("the settled turn kept %d activity rows", got)
	}
	var kept string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.source_event_id') FROM event WHERE turn_id=? AND kind='supervisor_activity'`, f.turn.ID).Scan(&kept); err != nil || kept != "a-4" {
		t.Fatalf("the kept activity row is %q, %v, want a-4 (the newest of the turn)", kept, err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind LIKE 'supervisor_%'`, second.ID); got != 2 {
		t.Fatalf("the unsettled turn kept %d supervisor events, want both", got)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE kind NOT LIKE 'supervisor_%'`); got != other {
		t.Fatalf("non-supervisor events went %d -> %d", other, got)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM message`); got != messages {
		t.Fatalf("messages went %d -> %d", messages, got)
	}
	if again, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil || again != 0 {
		t.Fatalf("second trim took %d more rows, err %v", again, err)
	}
}

func TestTrimSupervisorEventsKeepsMeaningfulActivityBeforeRateLimit(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	for _, row := range []struct{ id, summary string }{
		{"started", "turn.started"}, {"older", "tool_use"}, {"meaningful", "assistant"}, {"last", "rate_limit_event"},
	} {
		if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, row.id, "activity", row.summary, []byte(`{"summary":"`+row.summary+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE turn_id=? AND kind='supervisor_activity'`, trimOldStamp, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	removed, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour))
	if err != nil || removed != 2 {
		t.Fatalf("trim removed %d, %v; want 2", removed, err)
	}
	rows, err := s.db.Query(`SELECT json_extract(payload_json,'$.source_event_id') FROM event WHERE turn_id=? AND kind='supervisor_activity' ORDER BY seq`, f.turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var kept []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 || kept[0] != "meaningful" || kept[1] != "last" {
		t.Fatalf("kept activity = %v", kept)
	}
}

// The trim of one settled turn with thousands of activity rows stays bounded: the kept seqs are computed once per statement (a grouped
// anti-join), not by correlated MAX subqueries per candidate row, which made the trim quadratic in the turn's row count.
func TestTrimSupervisorEventsOfOneTurnIsBoundedByTheTurnNotTheRowCount(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	var base int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM event`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`WITH RECURSIVE g(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM g WHERE i<?)
		INSERT INTO event(id,seq,kind,agent_id,turn_id,payload_json,created_at)
		SELECT 'evt_bound'||i, ?+i, 'supervisor_activity', ?, ?, '{"summary":"tool_use"}', ? FROM g`,
		5000, base, f.agent.ID, f.turn.ID, trimOldStamp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE seq_counter SET value=? WHERE id=1`, base+5000); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	planRows, err := s.db.Query(`EXPLAIN QUERY PLAN SELECT e.seq`+supervisorTrimSQL, trimOldStamp)
	if err != nil {
		t.Fatal(err)
	}
	var plan []string
	for planRows.Next() {
		var id, parent, unused int
		var detail string
		if err := planRows.Scan(&id, &parent, &unused, &detail); err != nil {
			planRows.Close()
			t.Fatal(err)
		}
		plan = append(plan, detail)
		if strings.Contains(strings.ToUpper(detail), "CORRELATED") {
			planRows.Close()
			t.Fatalf("trim query plans a per-row correlated subquery: %v", plan)
		}
	}
	if err := planRows.Err(); err != nil {
		planRows.Close()
		t.Fatal(err)
	}
	planRows.Close()
	trimmed, _, err := s.TrimSupervisorEvents(context.Background(), time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// 5000 activity rows on the turn, its newest activity row stays: 4999 go.
	if trimmed != 4999 {
		t.Fatalf("trim took %d rows, want 4999", trimmed)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='supervisor_activity'`, f.turn.ID); got != 1 {
		t.Fatalf("the turn kept %d activity rows, want its newest activity row", got)
	}
}

// One transaction takes at most supervisorTrimBatch rows; a larger backlog is removed over several.
func TestTrimSupervisorEventsRunsInBatches(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	var base int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(seq),0) FROM event`).Scan(&base); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`WITH RECURSIVE g(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM g WHERE i<?)
		INSERT INTO event(id,seq,kind,agent_id,turn_id,payload_json,created_at)
		SELECT 'evt_batch'||i, ?+i, 'supervisor_activity', ?, ?, '{"summary":"tool_use"}', ? FROM g`,
		5002, base, f.agent.ID, f.turn.ID, trimOldStamp); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE seq_counter SET value=? WHERE id=1`, base+5002); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	trimmed, _, err := s.TrimSupervisorEvents(context.Background(), time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	// 5002 rows on the turn, its newest activity row stays: 5001 go, one batch of 5000 and one of 1.
	if trimmed != 5001 {
		t.Fatalf("trim took %d rows, want 5001 across the batches", trimmed)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='supervisor_activity'`, f.turn.ID); got != 1 {
		t.Fatalf("the turn kept %d activity rows, want its newest activity row", got)
	}
}

// A turn that has not settled keeps its activity through a trim, so the stuck-turn read (health.go) still sees the last activity it had.
func TestTrimKeepsARunningTurnsActivityForTheStuckRead(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, trimOldStamp, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "a-1", "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at='2000-01-01T00:00:05.000000000Z' WHERE turn_id=? AND kind='supervisor_activity'`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	flags, err := s.AgentHealth(ctx, f.agent.ID, time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(flags) != 1 || flags[0].Code != "stuck" || flags[0].Since != "2000-01-01T00:00:05.000000000Z" {
		t.Fatalf("before the trim the turn reads as %+v", flags)
	}
	if _, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	flags, err = s.AgentHealth(ctx, f.agent.ID, time.Now(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(flags) != 1 || flags[0].Code != "stuck" || flags[0].Since != "2000-01-01T00:00:05.000000000Z" {
		t.Fatalf("after the trim the turn reads as %+v, want its activity still seen", flags)
	}
}

// The card's last activity (agentOwnActivitySQL) survives a trim when the newest activity row of the turn does: every event of the
// agent is old here, the activity row is the newest of them all, and it must still be the newest after the trim.
func TestTrimKeepsTheCardLastActivity(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "a-1", "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE agent_id=?`, trimOldStamp, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE event SET created_at='2000-01-01T00:00:05.000000000Z' WHERE kind='supervisor_activity'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	cards, err := s.AgentCardsForRoom(ctx, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].LastActivityAt != "2000-01-01T00:00:05.000000000Z" {
		t.Fatalf("after the trim the card reads %+v, want its newest activity row still seen", cards)
	}
}

// An interrupt that requeues still carries its caution after a trim: the turn had not settled, so the activity the decision reads stayed.
func TestTrimKeepsTheInterruptCaution(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", []byte(`{"kind":"activity","source_event_id":"src-1","summary":"ran a command"}`)); err != nil {
		t.Fatal(err)
	}
	backdateTrimEvents(t, s, f.turn.ID, "none-kept")
	if _, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='supervisor_activity'`, f.turn.ID); got != 1 {
		t.Fatalf("the running turn kept %d activity rows through the trim, want 1", got)
	}
	requestInterrupt(t, s, f.turn.ID, TurnInterruptRequeue)
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, requestedInterruptExit); err != nil {
		t.Fatal(err)
	}
	var cautions int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit_retry WHERE note_id=? AND caution=1`, f.note.ID).Scan(&cautions); err != nil {
		t.Fatal(err)
	}
	if cautions != 1 {
		t.Fatalf("cautions=%d, want the caution the turn's activity earns", cautions)
	}
}

// Two empty answers with tool activity in the turn that is being settled are still not a broken session after a trim.
func TestTrimKeepsTheSettleDecision(t *testing.T) {
	t.Parallel()
	s, f, _, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	if _, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, ""); err != nil {
		t.Fatal(err)
	}
	second := nextNormalTurn(t, s, f, f.turn, "")
	if err := s.RecordTurnEvent(ctx, second.ID, f.agent.ID, "src-1", "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
		t.Fatal(err)
	}
	backdateTrimEvents(t, s, second.ID, "none-kept")
	if _, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if got := supervisorEventCount(t, s, `SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='supervisor_activity'`, second.ID); got != 1 {
		t.Fatalf("the unsettled turn kept %d activity rows through the trim, want 1", got)
	}
	if _, err := applyCandidate(t, s, second, f.agent.ID, 0, ""); err != nil {
		t.Fatal(err)
	}
	if recoveries, _ := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID); len(recoveries) != 0 {
		t.Fatalf("after the trim the empty pair raised %+v, want none: the turn's activity was still there", recoveries)
	}
}

// A Codex thread reset still carries its caution after a trim.
func TestTrimKeepsTheSessionResetCaution(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	var sessionID string
	if err := s.db.QueryRow(`SELECT session_id FROM turn WHERE id=?`, f.turn.ID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='019a1b2c-3d4e',native_session_started_at=? WHERE id=?`, timestamp(), sessionID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "src-1", "activity", "ran a command", []byte(`{"kind":"activity","source_event_id":"src-1","summary":"ran a command"}`)); err != nil {
		t.Fatal(err)
	}
	backdateTrimEvents(t, s, f.turn.ID, "none-kept")
	if _, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, StderrTail: threadMissingStderr}); err != nil {
		t.Fatal(err)
	}
	var outcome, settle, noteState string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	var cautions int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit_retry WHERE note_id=? AND caution=1`, f.note.ID).Scan(&cautions); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" || settle != "settled" || noteState != "queued" || cautions != 1 {
		t.Fatalf("after the trim the reset reads outcome=%s settle=%s note=%s cautions=%d, want failed/settled/queued/1", outcome, settle, noteState, cautions)
	}
}

// A trimmed store still opens and serves its reads: the trim itself never leaves the database unreadable.
func TestTrimLeavesAReadableStore(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "a-1", "activity", "tool_use", []byte(`{"summary":"tool_use"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	backdateTrimEvents(t, s, f.turn.ID, "a-1")
	if _, _, err := s.TrimSupervisorEvents(ctx, time.Now().Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.EventBounds(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EventsBatchAfter(ctx, "usr_test", 0, 1<<40, 100); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CleanupSettings(ctx); err != nil {
		t.Fatal(err)
	}
}
