package server

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func (f *fixture) commandGuardCall(t *testing.T, key, input, patterns string) (int, string) {
	t.Helper()
	form := url.Values{}
	form.Set("input", input)
	form.Set("patterns", patterns)
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/command-guard", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

func commandGuardHookInput(command, tool, session string) string {
	return `{"tool_name":"` + tool + `","session_id":"` + session + `","tool_input":{"command":"` + command + `"}}`
}

// The hook asks, the server answers allow or deny in one word, and the answer never carries a pattern or the command: an allowed command is
// `allow`, a matched one `deny` with the refusal the hook turns into the PreToolUse answer, and neither text appears anywhere in the body.
func TestAgentCommandGuardRoute(t *testing.T) {
	b := newCommitGuardFixture(t)
	_, otherKey := b.secondProjectAgent(t, "guardother2")
	snapshot := "*cargo test*\n# comment\ngo test\n"
	input := commandGuardHookInput("timeout -k 10 300 cargo test ./...", "Bash", "sess-1")

	if code, body := b.commandGuardCall(t, b.workerKey, input, snapshot); code != 200 || body != "deny\n" {
		t.Fatalf("a matched command: %d %q", code, body)
	}
	if code, body := b.commandGuardCall(t, otherKey, input, snapshot); code != 200 || body != "deny\n" {
		t.Fatalf("another project's active agent: %d %q", code, body)
	}
	if code, body := b.commandGuardCall(t, b.workerKey, commandGuardHookInput("go build ./...", "Bash", "sess-1"), snapshot); code != 200 || body != "allow\n" {
		t.Fatalf("an unrelated command: %d %q", code, body)
	}
	// A command that is not a bash-tool call is allowed: the hook matcher is `*`, the server filters.
	if code, body := b.commandGuardCall(t, b.workerKey, commandGuardHookInput("cargo test", "Read", "sess-1"), snapshot); code != 200 || body != "allow\n" {
		t.Fatalf("a non-Bash tool: %d %q", code, body)
	}
	for _, body := range []string{"cargo test", "go test"} {
		if code, got := b.commandGuardCall(t, b.workerKey, input, snapshot); strings.Contains(got, body) {
			t.Fatalf("the answer echoes command text %q: %d %q", body, code, got)
		}
	}
}

// The guard fails closed, with the error the contract answers: a malformed hook payload, a missing command, a snapshot that does not parse
// or is over the limit — each is a 400 error, so the hook refuses and never passes (only a body over the limit is 413). A command the
// parser cannot see through is a different answer: it is refused with the parse reason the agent reads (see the unparseable test).
func TestAgentCommandGuardFailsClosed(t *testing.T) {
	b := newCommitGuardFixture(t)
	snapshot := "*cargo test*\n"
	for _, tc := range []struct{ name, input, patterns string }{
		{"malformed input", "not json", snapshot},
		{"no command", `{"tool_name":"Bash","tool_input":{}}`, snapshot},
		{"snapshot does not parse", commandGuardHookInput("echo hi", "Bash", "s"), "go test,a\n"},
		{"empty snapshot", commandGuardHookInput("echo hi", "Bash", "s"), ""},
	} {
		code, body := b.commandGuardCall(t, b.workerKey, tc.input, tc.patterns)
		if code != http.StatusBadRequest || !strings.Contains(body, "invalid_request") {
			t.Fatalf("%s: %d %q", tc.name, code, body)
		}
		for _, text := range []string{"touch", "unterminated", "echo hi"} {
			if strings.Contains(body, text) {
				t.Fatalf("%s: the error echoes command text: %d %q", tc.name, code, body)
			}
		}
	}
}

// A command the parser cannot see through is refused with the parse reason, not with a bare error: the answer is `unparseable: <reason>`,
// the reason is the guard's own vocabulary for why the parse stopped, and neither the command text nor a pattern appears anywhere in it —
// the hook turns it into the refusal that tells the agent what went wrong, instead of the generic one.
func TestAgentCommandGuardUnparseableNamesTheReason(t *testing.T) {
	b := newCommitGuardFixture(t)
	input := commandGuardHookInput(`touch 'unterminated`, "Bash", "sess-1")
	code, body := b.commandGuardCall(t, b.workerKey, input, "*touch*\n")
	if code != http.StatusOK || !strings.HasPrefix(body, "unparseable: ") {
		t.Fatalf("an unparseable command: %d %q", code, body)
	}
	reason := strings.TrimPrefix(strings.TrimSpace(body), "unparseable: ")
	if reason == "" || strings.Contains(reason, "touch") || strings.Contains(reason, "unterminated") || strings.Contains(reason, "*") {
		t.Fatalf("the reason is empty or carries command or pattern text: %q", body)
	}
}

// Without the caller's key, or with an agent that is not active, the route refuses as the toolbox does, and the hook's curl then refuses:
// no key or a wrong key is 401; a paused agent that is not running is 403 `agent is not accepting toolbox writes` (the toolbox
// middleware's own refusal); a paused agent that is still in its turn passes that gate and hits the handler's own active check, the
// same 403 `an active agent is required` the commit guard route gives (agent_commit_guard.go: a valid key alone is not enough, the
// agent must be active).
func TestAgentCommandGuardAuth(t *testing.T) {
	b := newCommitGuardFixture(t)
	input := commandGuardHookInput("cargo test", "Bash", "s")
	if code, _ := b.commandGuardCall(t, "", input, "*cargo test*\n"); code != http.StatusUnauthorized {
		t.Fatalf("no key: %d", code)
	}
	if code, _ := b.commandGuardCall(t, "aak_wrong", input, "*cargo test*\n"); code != http.StatusUnauthorized {
		t.Fatalf("a wrong key: %d", code)
	}
	paused, _ := b.createToolAgentNamed(t, "role_worker_default", "guardpaused")
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=?`, paused.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key, err := b.srv.Auth.IssueAgentKey(t.Context(), paused.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, body := b.commandGuardCall(t, key, input, "*cargo test*\n")
	if code != http.StatusForbidden || !strings.Contains(body, "agent is not accepting toolbox writes") {
		t.Fatalf("a paused idle agent: %d %q", code, body)
	}
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET observed='in_turn' WHERE id=?`, paused.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, body = b.commandGuardCall(t, key, input, "*cargo test*\n")
	if code != http.StatusForbidden || !strings.Contains(body, "an active agent is required") {
		t.Fatalf("a paused in-turn agent: %d %q", code, body)
	}
}
