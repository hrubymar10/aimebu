package store

import (
	"context"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// overflowExit is the evidence a harness leaves when the provider refused the request as too large: the recorded gateway wording of the
// 2026-12-03 incidents, which the adapter's context-overflow pattern classifies.
var overflowExit = adapter.ExitInfo{ExitCode: 1, ErrorEvent: `Pi provider error: 400: {"message":"sealed_routing_request_too_large","type":"invalid_request_error","param":"routing","code":"400"}`}

// oversizeStartFailure is the evidence a start failure leaves when the adapter refused to launch a turn whose stored native session is
// larger than the model's declared context window and could not be compacted (the pi adapter's pre-turn oversized-session check): the
// reason names the stored size and the declared window, and it is phrased so the context-overflow classification treats it like every
// other overflow — the agent continues on a fresh native session with the overflow handoff.
var oversizeStartFailure = func() adapter.ExitInfo {
	reason := "the stored native session (300000 tokens) exceeds the model's context window (262144 tokens) and compaction failed: the session cannot be compacted"
	return adapter.ExitInfo{ExitCode: 1, StartFailure: true, DefiniteFailure: true,
		StderrTail: "harness failed to start: " + reason, ErrorSummary: reason}
}()

// continueOverflowExit drives one context-overflow exit and returns the automatic continuation turn it created, or "" when the exit took
// another path.
func continueOverflowExit(t *testing.T, s *Store, turnID, agentID string) string {
	t.Helper()
	if err := s.RecordProcessInfo(context.Background(), turnID, agentID, 0, overflowExit); err != nil {
		t.Fatal(err)
	}
	var childID string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, turnID).Scan(&childID); err != nil {
		t.Fatalf("no overflow continuation turn: %v", err)
	}
	return childID
}

// A start failure whose evidence says the stored native session exceeds the model's declared window takes the same automatic continuation:
// the harness never launched, so the dead session is forgotten and the notes move to a child turn on a fresh native session with the
// overflow handoff and the re-orientation block.
func TestOversizeStartFailureContinuesOnAFreshSession(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='native-1' WHERE id='ses_test'`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, oversizeStartFailure); err != nil {
		t.Fatal(err)
	}
	var childID string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
		t.Fatalf("no continuation turn: %v", err)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("a continued start failure must not raise a recovery card: items=%+v err=%v", items, err)
	}
	var native any
	var start string
	if err := s.db.QueryRow(`SELECT native_session_id,start_mode FROM session WHERE id='ses_test'`).Scan(&native, &start); err != nil || native != nil || start != "fresh_with_history" {
		t.Fatalf("native=%v start=%q err=%v", native, start, err)
	}
	var outcome, settle string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil || outcome != "unknown" || settle != "settled" {
		t.Fatalf("origin turn=%s/%s err=%v", outcome, settle, err)
	}
	var noteState, messageBody string
	if err := s.db.QueryRow(`SELECT n.state,m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE 'Handoff: your previous session ran out of context%'`, f.agent.ID).Scan(&noteState, &messageBody); err != nil {
		t.Fatalf("no continuation note: %v", err)
	}
	if noteState != "queued" || !strings.Contains(messageBody, "Re-orientation after context compaction") {
		t.Fatalf("continuation note=%s body=%q", noteState, messageBody)
	}
	var kind string
	if err := s.db.QueryRow(`SELECT kind FROM event WHERE turn_id=? AND kind='turn_overflow_continuation'`, childID).Scan(&kind); err != nil {
		t.Fatalf("no continuation event: %v", err)
	}
}

// The first context-overflow exit of a session is continued on its own: the dead native session is forgotten, the notes move to a child
// turn whose note carries the overflow handoff and the re-orientation block, and no recovery card blocks the agent.
func TestContextOverflowContinuesOnceOnItsOwn(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='native-1' WHERE id='ses_test'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session_context_delivery(session_id,role_revision,role_turn_id,knowledge_revision,knowledge_turn_id) VALUES ('ses_test','1',?,'1',?)`, f.turn.ID, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	childID := continueOverflowExit(t, s, f.turn.ID, f.agent.ID)
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("the first overflow must not raise a recovery card: items=%+v err=%v", items, err)
	}
	var outcome, settle string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil || outcome != "unknown" || settle != "settled" {
		t.Fatalf("origin turn=%s/%s err=%v", outcome, settle, err)
	}
	var native any
	var start string
	if err := s.db.QueryRow(`SELECT native_session_id,start_mode FROM session WHERE id='ses_test'`).Scan(&native, &start); err != nil || native != nil || start != "fresh_with_history" {
		t.Fatalf("native=%v start=%q err=%v", native, start, err)
	}
	var delivered int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM session_context_delivery WHERE session_id='ses_test'`).Scan(&delivered); err != nil || delivered != 0 {
		t.Fatalf("the dead session's context delivery survived: %d %v", delivered, err)
	}
	var marker int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM cost_reset_marker WHERE session_id='ses_test'`).Scan(&marker); err != nil || marker != 1 {
		t.Fatalf("no cost reset marker: %d %v", marker, err)
	}
	var kind string
	if err := s.db.QueryRow(`SELECT kind FROM event WHERE turn_id=? AND kind='turn_overflow_continuation'`, childID).Scan(&kind); err != nil {
		t.Fatalf("no continuation event: %v", err)
	}
	var noteState, messageBody string
	if err := s.db.QueryRow(`SELECT n.state,m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE 'Handoff: your previous session ran out of context%'`, f.agent.ID).Scan(&noteState, &messageBody); err != nil {
		t.Fatalf("no continuation note: %v", err)
	}
	if noteState != "queued" || !strings.Contains(messageBody, "Handoff: your previous session ran out of context") {
		t.Fatalf("continuation note=%s body=%q", noteState, messageBody)
	}
	if !strings.Contains(messageBody, "Re-orientation after context compaction") {
		t.Fatalf("the continuation note carries no re-orientation block: %q", messageBody)
	}
	var reads int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn_room_read WHERE turn_id=?`, childID).Scan(&reads); err != nil || reads == 0 {
		t.Fatalf("the re-orientation rooms were not recorded as read: %d %v", reads, err)
	}
	if err := s.db.QueryRow(`SELECT n.state FROM note n JOIN turn_note tn ON tn.note_id=n.id WHERE tn.turn_id=? AND n.id=?`, childID, f.note.ID).Scan(&noteState); err != nil || noteState != "queued" {
		t.Fatalf("original note on the child=%s err=%v", noteState, err)
	}
	var blocked bool
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil || blocked {
		t.Fatalf("recovery_block=%t err=%v", blocked, err)
	}
	var noteState2, reason2 string
	if err := s.db.QueryRow(`SELECT n.state,n.wake_reason FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE 'Handoff: your previous session ran out of context%'`, f.agent.ID).Scan(&noteState2, &reason2); err != nil {
		t.Fatal(err)
	}
	t.Log("wake note:", noteState2, reason2)
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || delivery.TurnID != childID {
		t.Fatalf("continuation dispatch ready=%t turn=%s err=%v", ready, delivery.TurnID, err)
	}
	if len(delivery.Notes) != 2 || delivery.Notes[0].NoteID != f.note.ID {
		t.Fatalf("notes=%+v", delivery.Notes)
	}
}

// A second context overflow of the same chain raises the recovery item exactly as before the automatic continuation existed, so a session
// whose fresh start overflows again is not continued without end.
func TestSecondContextOverflowRaisesTheRecoveryCard(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	childID := continueOverflowExit(t, s, f.turn.ID, f.agent.ID)
	if err := s.RecordProcessInfo(context.Background(), childID, f.agent.ID, 0, overflowExit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" || items[0].TurnID != childID {
		t.Fatalf("the second overflow must raise recovery: items=%+v err=%v", items, err)
	}
	if items[0].RecoveryPhase != brokenSessionReason || strings.Join(items[0].Options, ",") != "Restart,Abandon" {
		t.Fatalf("options %v phase %q", items[0].Options, items[0].RecoveryPhase)
	}
}
