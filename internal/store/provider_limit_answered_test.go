package store

import (
	"context"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// A turn that ends on a provider 429 "session usage limit" error must not count as answered, even when the harness answered with a receipt
// and exited 0 (the gwen3 case: `turn_end answered, exit 0` after repeated 429s and nobody was told). The turn takes the provider-limited
// settlement instead: notes requeued, one usage_info notice, a provider_limit row gating the requeued notes.
func TestAnsweredTurnEndingOnProviderUsageLimitIsNotCountedAnswered(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	raw := `{"messages":[{"room":"` + f.room.ID + `","body":"done"}]}`
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	info := adapter.ExitInfo{ExitCode: 0, TerminalEvent: true,
		ErrorEvent: `{"type":"error","message":"provider 429: session usage limit exceeded"}`}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	var outcome, settle string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" || settle != "settled" {
		t.Fatalf("a turn that ended on a provider usage limit must settle failed: outcome=%s settle=%s", outcome, settle)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='provider_limit_detected'`, f.turn.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("the provider_limit_detected event must be recorded once: %d", events)
	}
	var noteState string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if noteState != "queued" {
		t.Fatalf("the turn's notes must be queued for another attempt: %s", noteState)
	}
	var limited int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&limited); err != nil {
		t.Fatal(err)
	}
	if limited != 1 {
		t.Fatalf("the provider limit must be on record: %d", limited)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" || !strings.Contains(items[0].Question, "codex") {
		t.Fatalf("inbox=%+v error=%v", items, err)
	}
}

// A healthy answered turn keeps its settlement: provider limit wording in a turn whose process exited cleanly without cap evidence changes
// nothing, and a turn that did not carry the evidence at all is untouched.
func TestAnsweredTurnWithoutUsageLimitEvidenceStillCompletes(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	raw := `{"messages":[{"room":"` + f.room.ID + `","body":"done"}]}`
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	info := adapter.ExitInfo{ExitCode: 0, TerminalEvent: true,
		ErrorEvent: `{"type":"error","message":"provider 429: rate limit exceeded, retry in 30 seconds"}`}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	var outcome string
	if err := s.db.QueryRow(`SELECT outcome FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if outcome != "completed" {
		t.Fatalf("a transient rate limit is not a cap: outcome=%s", outcome)
	}
	var limited int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&limited); err != nil {
		t.Fatal(err)
	}
	if limited != 0 {
		t.Fatalf("no provider limit may be recorded for a transient rate limit: %d", limited)
	}
}

// The exit report can arrive before the answer receipt (docs/contract.md): a capped exit reported while the turn is still pending must take
// the provider-limited settlement at once, and the receipt that arrives afterwards must settle nothing (settleAnswerTurn returns early on an
// already-settled turn, internal/store/answers_settle.go), so the turn still ends failed/queued with the limit on record.
func TestCappedExitBeforeAnswerIsNotCompleted(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	info := adapter.ExitInfo{ExitCode: 0, TerminalEvent: true,
		ErrorEvent: `{"type":"error","message":"provider 429: session usage limit exceeded"}`}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	var outcome, settle string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" || settle != "settled" {
		t.Fatalf("the capped exit must settle the turn failed at once: outcome=%s settle=%s", outcome, settle)
	}
	var noteState string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if noteState != "queued" {
		t.Fatalf("the turn's notes must be queued for another attempt: %s", noteState)
	}
	raw := `{"messages":[{"room":"` + f.room.ID + `","body":"done"}]}`
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" || settle != "settled" {
		t.Fatalf("the late receipt must not complete the turn: outcome=%s settle=%s", outcome, settle)
	}
	var limited int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&limited); err != nil {
		t.Fatal(err)
	}
	if limited != 1 {
		t.Fatalf("the provider limit must be on record: %d", limited)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" || !strings.Contains(items[0].Question, "codex") {
		t.Fatalf("inbox=%+v error=%v", items, err)
	}
	var events int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE turn_id=? AND kind='provider_limit_detected'`, f.turn.ID).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Fatalf("the provider_limit_detected event must be recorded once: %d", events)
	}
}
