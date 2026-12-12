package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// uncachedFixture is a recoveryFixture whose agent runs pi or opencode, the two harnesses whose exit evidence carries the
// provider's own error, with a native session handle on record so a continuation resumes the same session.
func uncachedFixture(t *testing.T, tool string) (*Store, executionFixture, string) {
	t.Helper()
	s, f, owner := recoveryFixture(t, false)
	if _, err := s.db.Exec(`UPDATE agent SET tool=? WHERE id=?`, tool, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='ses-native-1',native_session_started_at=? WHERE id=?`, timestamp(), "ses_test"); err != nil {
		t.Fatal(err)
	}
	return s, f, owner
}

// uncachedRefusal is the exit evidence a pi or opencode turn leaves when the provider refuses its prompt with the
// uncached-tokens refusal: the harness's own provider error, the only place the store reads that wording.
func uncachedRefusal() adapter.ExitInfo {
	return adapter.ExitInfo{ExitCode: 1, ErrorEvent: "Provider error: HTTP 429 uncached_tokens_limit: too many uncached tokens re-read within 15 minutes"}
}

func uncachedContinuationCount(t *testing.T, s *Store) int {
	t.Helper()
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind=?`, eventUncachedContinuation).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestUncachedRefusalContinuesOnceWithCompactionMark(t *testing.T) {
	t.Parallel()
	s, f, owner := uncachedFixture(t, "pi")
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	if count := uncachedContinuationCount(t, s); count != 1 {
		t.Fatalf("continuation events = %d, want 1", count)
	}
	var outcome, settle string
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if outcome != "unknown" || settle != "settled" {
		t.Fatalf("origin turn = %s/%s, want unknown/settled", outcome, settle)
	}
	var items int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE agent_id=? AND state='open'`, f.agent.ID).Scan(&items); err != nil {
		t.Fatal(err)
	}
	if items != 0 {
		t.Fatalf("open inbox items = %d, want none: the first refusal is no recovery card and no gate", items)
	}
	var compact int
	var child, childParent, childExec, childMode string
	if err := s.db.QueryRow(`SELECT id,parent_turn_id,exec,mode,compact_session FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).
		Scan(&child, &childParent, &childExec, &childMode, &compact); err != nil {
		t.Fatal(err)
	}
	if childExec != "pending" || childMode != "normal" || compact != 1 {
		t.Fatalf("child turn = %s/%s compact=%d, want pending/normal/1", childExec, childMode, compact)
	}
	var handle string
	if err := s.db.QueryRow(`SELECT native_session_id FROM session WHERE id='ses_test'`).Scan(&handle); err != nil {
		t.Fatal(err)
	}
	if handle != "ses-native-1" {
		t.Fatalf("pi keeps its session: native handle = %q, want ses-native-1", handle)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("continuation dispatch ready=%t error=%v", ready, err)
	}
	if !delivery.CompactSession {
		t.Fatal("the pi continuation's deliver does not carry compact_session")
	}
	if delivery.NativeSessionHandle != "ses-native-1" {
		t.Fatalf("continuation resumes handle %q, want ses-native-1", delivery.NativeSessionHandle)
	}
	found := false
	for _, note := range delivery.Notes {
		if strings.Contains(note.Body, uncachedContinuationNote) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the continuation note is not delivered: %+v", delivery.Notes)
	}
	_ = owner
}

// admitChild admits the continuation turn with every note it carries (the moved task note and the system continuation note).
func admitChild(t *testing.T, s *Store, agent Agent, child string) {
	t.Helper()
	rows, err := s.db.Query(`SELECT note_id FROM turn_note WHERE turn_id=?`, child)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := s.AdmitTurn(context.Background(), Admission{TurnID: child, AgentID: agent.ID, MachineID: agent.MachineID,
		Generation: 0, DesiredRev: 0, NoteIDs: ids}); err != nil {
		t.Fatal(err)
	}
}

func TestUncachedRefusalRepeatGatesWithinWindow(t *testing.T) {
	t.Parallel()
	s, f, owner := uncachedFixture(t, "pi")
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	var child string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&child); err != nil {
		t.Fatal(err)
	}
	admitChild(t, s, f.agent, child)
	if err := s.AckTurn(ctx, child, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, child, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	if count := uncachedContinuationCount(t, s); count != 1 {
		t.Fatalf("continuation events = %d, want still 1: the window's repeat takes the gate", count)
	}
	var resetAt string
	if err := s.db.QueryRow(`SELECT reset_at FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&resetAt); err != nil {
		t.Fatal(err)
	}
	want := time.Now().UTC().Add(uncachedLimitWindow).Format(timestampLayout)
	if resetAt[:16] != want[:16] {
		t.Fatalf("provider limit reset = %s, want about %s", resetAt, want)
	}
	var outcome string
	if err := s.db.QueryRow(`SELECT outcome FROM turn WHERE id=?`, child).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" {
		t.Fatalf("gated turn outcome = %s, want failed", outcome)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
		t.Fatalf("gate inbox = %+v error=%v, want one usage_info notice", items, err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("gated dispatch ready=%t error=%v", ready, err)
	}
}

func TestUncachedRefusalAfterResetContinuesAgain(t *testing.T) {
	t.Parallel()
	s, f, _ := uncachedFixture(t, "pi")
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	var child string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&child); err != nil {
		t.Fatal(err)
	}
	admitChild(t, s, f.agent, child)
	if err := s.AckTurn(ctx, child, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, child, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	// The window ends: the limit lifts on its own, and the next refusal is a first one again.
	later := time.Now().Add(16 * time.Minute)
	s.uncachedLimitNow = func() time.Time { return later }
	if _, err := s.db.Exec(`UPDATE provider_limit SET reset_at=? WHERE agent_id=?`, time.Now().Add(-time.Minute).UTC().Format(timestampLayout), f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceProviderLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || !ready {
		t.Fatalf("dispatch after the reset ready=%t error=%v", ready, err)
	}
	var next string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE agent_id=? AND exec='pending' ORDER BY id LIMIT 1`, f.agent.ID).Scan(&next); err != nil {
		t.Fatal(err)
	}
	admitChild(t, s, f.agent, next)
	if err := s.AckTurn(ctx, next, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, next, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	if count := uncachedContinuationCount(t, s); count != 2 {
		t.Fatalf("continuation events = %d, want 2: a refusal after the reset is a first one again", count)
	}
	var limited int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&limited); err != nil {
		t.Fatal(err)
	}
	if limited != 0 {
		t.Fatal("a refusal after the reset must not gate the agent")
	}
}

func TestUncachedRefusalOpenCodeStartsFreshWithoutCompaction(t *testing.T) {
	t.Parallel()
	s, f, _ := uncachedFixture(t, "opencode")
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, uncachedRefusal()); err != nil {
		t.Fatal(err)
	}
	if count := uncachedContinuationCount(t, s); count != 1 {
		t.Fatalf("continuation events = %d, want 1", count)
	}
	var compact int
	var child string
	if err := s.db.QueryRow(`SELECT id,compact_session FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&child, &compact); err != nil {
		t.Fatal(err)
	}
	if compact != 0 {
		t.Fatal("an OpenCode continuation must not carry compact_session")
	}
	var handle string
	var startMode string
	if err := s.db.QueryRow(`SELECT COALESCE(native_session_id,''),start_mode FROM session WHERE id='ses_test'`).Scan(&handle, &startMode); err != nil {
		t.Fatal(err)
	}
	if handle != "" || startMode != "fresh_with_history" {
		t.Fatalf("opencode continues fresh: handle=%q start_mode=%s", handle, startMode)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("continuation dispatch ready=%t error=%v", ready, err)
	}
	if delivery.CompactSession {
		t.Fatal("the OpenCode continuation's deliver must not carry compact_session")
	}
	if delivery.NativeSessionHandle != "" {
		t.Fatalf("the OpenCode continuation resumes handle %q, want none (fresh session)", delivery.NativeSessionHandle)
	}
	found := false
	for _, note := range delivery.Notes {
		if strings.Contains(note.Body, "Handoff:") && strings.Contains(note.Body, "fresh one") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the fresh session's handoff note is missing: %+v", delivery.Notes)
	}
}

func TestPlainRateLimitTakesRecoveryNotUncachedPath(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"pi", "opencode"} {
		t.Run(tool, func(t *testing.T) {
			s, f, owner := uncachedFixture(t, tool)
			ctx := context.Background()
			info := adapter.ExitInfo{ExitCode: 1, ErrorEvent: "Provider error: APIError (HTTP 429): rate limit reached, slow down"}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
				t.Fatal(err)
			}
			if count := uncachedContinuationCount(t, s); count != 0 {
				t.Fatalf("continuation events = %d, want 0: a plain rate limit is not the uncached refusal", count)
			}
			var limited int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&limited); err != nil {
				t.Fatal(err)
			}
			if limited != 0 {
				t.Fatal("a plain rate limit must not gate the agent")
			}
			items, err := s.InboxForUser(ctx, owner)
			if err != nil || len(items) != 1 || items[0].Kind != "recovery" {
				t.Fatalf("plain rate limit inbox = %+v error=%v, want the ordinary recovery card", items, err)
			}
		})
	}
}

func TestUsageLimitRoutingUnchangedByUncachedPath(t *testing.T) {
	t.Parallel()
	s, f, owner := uncachedFixture(t, "pi")
	ctx := context.Background()
	future := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	info := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf("Pi provider error: usage limit reached, try again at %s", future.Format(time.RFC3339))}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	if count := uncachedContinuationCount(t, s); count != 0 {
		t.Fatalf("continuation events = %d, want 0: the usage-limit routing is unchanged", count)
	}
	var resetAt string
	if err := s.db.QueryRow(`SELECT reset_at FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&resetAt); err != nil {
		t.Fatal(err)
	}
	if resetAt != future.Format(timestampLayout) {
		t.Fatalf("provider limit reset = %s, want %s", resetAt, future.Format(timestampLayout))
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
		t.Fatalf("usage limit inbox = %+v error=%v, want the usage_info notice", items, err)
	}
}
