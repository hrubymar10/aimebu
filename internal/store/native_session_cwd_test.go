package store

import (
	"context"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// An OpenCode turn that was delivered a stored native session but had to start
// fresh — the stored session directory was gone — reports that in its exit.
// The store answers with the same reset a missing thread gets: the handle is
// forgotten, the notes come back for one fresh retry, and the room sees the
// native_session_reset notice instead of a recovery card.

func seedOpencodeSession(t *testing.T, s *Store, f executionFixture, handle, cwd string) string {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE agent SET tool='opencode' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	var sessionID string
	if err := s.db.QueryRow(`SELECT session_id FROM turn WHERE id=?`, f.turn.ID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET native_session_id=?,native_session_cwd=?,native_session_started_at=? WHERE id=?`, handle, nullableString(cwd), timestamp(), sessionID); err != nil {
		t.Fatal(err)
	}
	return sessionID
}

func TestOpencodeLostSessionDirectoryResetsAndRequeuesOnce(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	sessionID := seedOpencodeSession(t, s, f, "gone", "/gone/checkout")
	ctx := context.Background()
	// First failure: the started turn exits 1 before any session output.
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, SessionRecreated: true}); err != nil {
		t.Fatal(err)
	}
	var resets, recoveries int
	var handle, cwd *string
	var noteState *string
	if err := s.db.QueryRow(`SELECT native_session_id,native_session_cwd FROM session WHERE id=?`, sessionID).Scan(&handle, &cwd); err != nil {
		t.Fatal(err)
	}
	if handle != nil && *handle != "" {
		t.Fatalf("handle = %v, want NULL", handle)
	}
	if cwd != nil && *cwd != "" {
		t.Fatalf("cwd = %v, want NULL", cwd)
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='native_session_reset' AND turn_id=? AND json_extract(payload_json,'$.reason')='opencode_session_missing'`, f.turn.ID).Scan(&resets)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='recovery'`).Scan(&recoveries)
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil || noteState == nil || *noteState != "queued" {
		t.Fatalf("note=%v err=%v", noteState, err)
	}
	if resets != 1 || recoveries != 0 {
		t.Fatalf("resets=%d recoveries=%d", resets, recoveries)
	}
	// The one fresh retry: a plain failure now takes the ordinary path.
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("next dispatch ready=%t err=%v", ready, err)
	}
	if delivery.NativeSessionStarted || delivery.NativeSessionHandle != "" {
		t.Fatalf("retry delivery = %+v, want a fresh turn", delivery)
	}
	// The fresh thread's first report records the handle and the directory it
	// actually runs in, not the forgotten one.
	if err := s.RecordNativeSessionStarted(ctx, delivery.TurnID, f.agent.ID, delivery.Generation, "src-retry", "fresh2", "/new/checkout"); err != nil {
		t.Fatal(err)
	}
	var retryHandle, retryCwd string
	if err := s.db.QueryRow(`SELECT native_session_id,native_session_cwd FROM session WHERE id=?`, sessionID).Scan(&retryHandle, &retryCwd); err != nil {
		t.Fatal(err)
	}
	if retryHandle != "fresh2" || retryCwd != "/new/checkout" {
		t.Fatalf("after the fresh report: handle=%q cwd=%q", retryHandle, retryCwd)
	}
	if err := s.RecordProcessInfo(ctx, delivery.TurnID, f.agent.ID, delivery.Generation, adapter.ExitInfo{ExitCode: 1}); err != nil {
		t.Fatal(err)
	}
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='native_session_reset'`).Scan(&resets)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='recovery'`).Scan(&recoveries)
	if resets != 1 || recoveries != 1 {
		t.Fatalf("after the retry: resets=%d recoveries=%d", resets, recoveries)
	}
}

// A downgraded turn that reported its fresh session before it was killed still
// carries the evidence: the ownThread guard does not suppress it, the notice is
// posted, and the turn settles the way it died.
func TestOpencodeKilledFreshTurnStillResetsAndPostsNotice(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	sessionID := seedOpencodeSession(t, s, f, "gone", "/gone/checkout")
	// The fresh run reported its own session, then the supervisor killed it.
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='fresh1' WHERE id=?`, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO event(seq,kind,project_id,room_id,agent_id,turn_id,payload_json,created_at)
		SELECT 99998,'native_session_started',a.project_id,t.room_id,t.agent_id,t.id,
		json_object('source_event_id','t:0001','native_session_handle','fresh1'),? FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`,
		timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session_context_delivery(session_id,role_revision,role_turn_id,role_confirmed,knowledge_revision,knowledge_turn_id,knowledge_confirmed) VALUES (?,?,?,1,?,?,1)`, sessionID, "role", f.turn.ID, "knowledge", f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 137, CancelIntent: true, SessionRecreated: true}); err != nil {
		t.Fatal(err)
	}
	var resets, recoveries, rows int
	var outcome, settle, noteState *string
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='native_session_reset' AND turn_id=? AND json_extract(payload_json,'$.reason')='opencode_session_missing'`, f.turn.ID).Scan(&resets)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='recovery'`).Scan(&recoveries)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM session_context_delivery WHERE session_id=?`, sessionID).Scan(&rows)
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil || noteState == nil || *noteState != "aborted" {
		t.Fatalf("note=%v err=%v", noteState, err)
	}
	if resets != 1 || recoveries != 0 || rows != 0 || outcome == nil || *outcome != "cancelled" || settle == nil || *settle != "settled" {
		t.Fatalf("resets=%d recoveries=%d context rows=%d outcome=%v settle=%v", resets, recoveries, rows, deref(outcome), deref(settle))
	}
	var handle *string
	if err := s.db.QueryRow(`SELECT native_session_id FROM session WHERE id=?`, sessionID).Scan(&handle); err != nil || handle != nil && *handle != "" {
		t.Fatalf("handle=%v err=%v", handle, err)
	}
}

// A downgraded turn that reported its fresh session and then died on its own
// (no cancel intent, the agent still active) takes the same reset: the notice
// posts and the notes come back for the retry, without a recovery card.
func TestOpencodeRecreatedFailedTurnStillResetsAndRequeues(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	sessionID := seedOpencodeSession(t, s, f, "gone", "/gone/checkout")
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='fresh1' WHERE id=?`, sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO event(seq,kind,project_id,room_id,agent_id,turn_id,payload_json,created_at)
		SELECT 99998,'native_session_started',a.project_id,t.room_id,t.agent_id,t.id,
		json_object('source_event_id','t:0001','native_session_handle','fresh1'),? FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`,
		timestamp(), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, SessionRecreated: true}); err != nil {
		t.Fatal(err)
	}
	var resets, recoveries int
	var outcome, noteState *string
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='native_session_reset' AND turn_id=? AND json_extract(payload_json,'$.reason')='opencode_session_missing'`, f.turn.ID).Scan(&resets)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='recovery'`).Scan(&recoveries)
	if err := s.db.QueryRow(`SELECT outcome FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil || noteState == nil || *noteState != "queued" {
		t.Fatalf("note=%v err=%v", noteState, err)
	}
	if resets != 1 || recoveries != 0 || outcome == nil || *outcome != "failed" {
		t.Fatalf("resets=%d recoveries=%d outcome=%v", resets, recoveries, deref(outcome))
	}
}

// A turn that was not delivered a stored session never carries the marker in
// the store's eyes: a fresh session has no started native handle to lose, so
// its exit is an ordinary failure and resets nothing.
func TestOpencodeFreshTurnNeverResetsFromTheMarker(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	if _, err := s.db.Exec(`UPDATE agent SET tool='opencode' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, SessionRecreated: true}); err != nil {
		t.Fatal(err)
	}
	var resets, recoveries int
	var block int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='native_session_reset' AND turn_id=?`, f.turn.ID).Scan(&resets)
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='recovery'`).Scan(&recoveries)
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&block); err != nil {
		t.Fatal(err)
	}
	if resets != 0 || recoveries != 1 || block != 1 {
		t.Fatalf("resets=%d recoveries=%d recovery_block=%d", resets, recoveries, block)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}
