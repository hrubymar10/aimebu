package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// claudeLoginExit is the exit a claude turn ends with when its login was rejected.
func claudeLoginExit() adapter.ExitInfo {
	return adapter.ExitInfo{ExitCode: 1,
		ErrorEvent:   `{"is_error":true,"result":"Failed to authenticate: OAuth token revoked. Log in again."}`,
		ErrorSummary: "Failed to authenticate: OAuth token revoked. Log in again."}
}

// loginAlertCount counts an agent's credential_alert events.
func loginAlertCount(t *testing.T, s *Store, agentID string) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='credential_alert' AND agent_id=?`, agentID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// recordFreshTurn records a new pending turn for a fresh agent with the given tool and mode and reports the given exit on it, the way a
// fresh delivery's failure lands. Every case gets its own agent and turn (the turn table holds one row per agent, and an already-exited
// turn reports nothing at all), so each one walks the pending→running→exited path the hook sits behind.
func recordFreshTurn(t *testing.T, s *Store, f executionFixture, tool, mode string, exit adapter.ExitInfo) string {
	t.Helper()
	ctx := context.Background()
	agent, err := s.CreateAgent(ctx, Agent{Slug: "worker-" + tool + "-" + mode, ProjectID: f.project.ID, RoleID: "role_test",
		Tool: tool, Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test",
		CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at)
		VALUES ('ses_'||?, ?, 0, 'fresh_with_history','now')`, agent.ID, agent.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: "ses_" + agent.ID,
		Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: mode, Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, turn.ID, agent.ID, 0, exit); err != nil {
		t.Fatal(err)
	}
	return agent.ID
}

// A claude turn that ended on a rejected login raises the owner's credential_alert (kind login_revoked), once per agent and hour: the
// supervisor's re-delivery needs a newer token to reach the credentials file, and when none did the person has to log in again.
func TestClaudeRejectedLoginRecordsACredentialAlertOnce(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, claudeLoginExit()); err != nil {
		t.Fatal(err)
	}
	if n := loginAlertCount(t, s, f.agent.ID); n != 1 {
		t.Fatalf("alerts=%d", n)
	}
	var payload string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='credential_alert' AND agent_id=?`, f.agent.ID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(payload, "login_revoked") || !strings.Contains(payload, "Failed to authenticate") {
		t.Fatalf("payload=%s", payload)
	}
	// A second raise within the hour for the same agent is dropped.
	if err := s.Tx(ctx, func(tx *Tx) error {
		return tx.recordClaudeLoginAlert(f.agent.ID, "Failed to authenticate: OAuth token revoked. Log in again.")
	}); err != nil {
		t.Fatal(err)
	}
	if n := loginAlertCount(t, s, f.agent.ID); n != 1 {
		t.Fatalf("a second alert within the window was recorded: %d", n)
	}
}

// The alert is scoped to what it names: another tool's turn, a claude turn whose error says nothing about the login, a correction turn
// and a cancelled turn raise nothing. Each case runs on its own fresh turn (an already-exited turn reports nothing at all), and the
// positive control at the end proves the hook ran at all: a hook that ignored its conditions fails the control or one of the cases.
func TestClaudeRejectedLoginAlertScopes(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	revoked := claudeLoginExit()
	unrelated := adapter.ExitInfo{ExitCode: 1,
		ErrorEvent:   `{"is_error":true,"result":"Overloaded: try again later"}`,
		ErrorSummary: "Overloaded: try again later"}

	// A codex turn with the same revoked-login evidence raises nothing (codex re-reads its live target on a 401).
	recordFreshTurn(t, s, f, "codex", "normal", revoked)
	// A claude turn whose error names no login raises nothing.
	recordFreshTurn(t, s, f, "claude", "normal", unrelated)
	// A claude correction turn is not the re-delivery's course: nothing.
	recordFreshTurn(t, s, f, "claude", "correction", revoked)
	// A cancelled claude turn is the person's or the stop's doing: nothing.
	cancelled := revoked
	cancelled.CancelIntent = true
	recordFreshTurn(t, s, f, "claude", "normal", cancelled)
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='credential_alert'`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("alerts=%d, want none for any out-of-scope case", total)
	}

	// Positive control with the same shape as the cases above: the revoked evidence on a normal claude turn raises exactly one alert,
	// so the out-of-scope cases exercised the hook rather than a path that never reaches it.
	control := recordFreshTurn(t, s, f, "claude", "normal", revoked)
	if n := loginAlertCount(t, s, control); n != 1 {
		t.Fatalf("control alerts=%d, want 1", n)
	}
}

// The hour window only counts the agent's own login_revoked alerts: a newer alert of another kind must not silence the next one, and an
// old login_revoked must not be misread through it. A long summary is cut at a rune boundary, so a multibyte sentence cannot end in a
// broken rune.
func TestClaudeLoginAlertWindowAndDetail(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.recordClaudeLoginAlert(f.agent.ID, "first revoked login") }); err != nil {
		t.Fatal(err)
	}
	// The first login_revoked alert is already outside the hour window.
	old := time.Now().UTC().Add(-2 * time.Hour).Format(timestampLayout)
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE kind='credential_alert' AND agent_id=?`, old, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	// A newer alert of another kind must not stand in for the agent's last login_revoked alert.
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "credential_alert", AgentID: f.agent.ID,
			PayloadJSON: payloadJSON(map[string]string{"kind": "needs_relogin", "detail": "another kind of notice"})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.recordClaudeLoginAlert(f.agent.ID, "second revoked login") }); err != nil {
		t.Fatal(err)
	}
	var payloads []string
	rows, err := s.db.Query(`SELECT payload_json FROM event WHERE kind='credential_alert' AND agent_id=? ORDER BY seq`, f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		payloads = append(payloads, p)
	}
	rows.Close()
	var revoked []string
	for _, p := range payloads {
		if strings.Contains(p, `"kind":"login_revoked"`) {
			revoked = append(revoked, p)
		}
	}
	if len(revoked) != 2 || !strings.Contains(revoked[0], "first revoked login") || !strings.Contains(revoked[1], "second revoked login") {
		t.Fatalf("the window must only count login_revoked alerts, got %v", payloads)
	}

	// A summary whose 300th byte sits inside a multibyte rune is cut at the rune boundary, not mid-rune. The window is pushed aside so
	// the truncation record lands.
	if _, err := s.db.Exec(`UPDATE event SET created_at=? WHERE kind='credential_alert' AND agent_id=? AND json_extract(payload_json,'$.kind')='login_revoked'`, old, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	long := strings.Repeat("\u00e9", 200) // 400 bytes, every rune two bytes wide
	if err := s.Tx(ctx, func(tx *Tx) error { return tx.recordClaudeLoginAlert(f.agent.ID, long) }); err != nil {
		t.Fatal(err)
	}
	var detail string
	if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='credential_alert' AND agent_id=? ORDER BY seq DESC LIMIT 1`, f.agent.ID).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, strings.Repeat("\u00e9", 150)) || strings.Contains(detail, "\ufffd") {
		t.Fatalf("the detail must keep whole runes up to the cap: %q", detail)
	}
}
