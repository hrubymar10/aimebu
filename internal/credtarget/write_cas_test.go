package credtarget

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
)

// seedTokenOnlyTarget writes the tool's target form (no refresh token) and
// returns what is on disk: the state every fan-out writes and the state a
// running session sees.
func seedTokenOnlyTarget(t *testing.T, target Target, w *Writer) []byte {
	t.Helper()
	if err := w.WriteTarget(target, []byte(fullFor(t, target.Tool))); err != nil {
		t.Fatal(err)
	}
	return readFile(t, target.Path)
}

// fullFor picks the fixture full credential of a tool.
func fullFor(t *testing.T, tool string) string {
	t.Helper()
	switch tool {
	case ToolClaude:
		return fullClaudeA
	case ToolCodex:
		return fullCodexA
	}
	t.Fatalf("unknown tool %q", tool)
	return ""
}

// The core ask: a running Codex session rewrites auth.json without honouring
// any lock. A write that read the file before that must not clobber the
// session's version: the compare-and-swap refuses, the write re-reads,
// rebuilds and lands on top of what the session wrote.
func TestWriteTargetRepublishesWhatTheRacerWrote(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	seedTokenOnlyTarget(t, target, w)
	racer := `{"auth_mode":"chatgptAuthTokens","OPENAI_API_KEY":null,"racered":true,"tokens":{"id_token":"RACER.ID","access_token":"RACER-ACCESS","refresh_token":"","account_id":"racer"},"last_refresh":"2026-10-16T12:00:00.000000Z"}`
	var attempts atomic.Int64
	w.beforeWrite = func() {
		if attempts.Add(1) == 1 {
			if err := os.WriteFile(target.Path, []byte(racer), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	other := strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)
	if err := w.WriteTarget(target, []byte(other)); err != nil {
		t.Fatal(err)
	}
	if n := attempts.Load(); n != 2 {
		t.Fatalf("the changed file was not re-read and retried (%d attempts)", n)
	}
	got := readFile(t, target.Path)
	if !strings.Contains(string(got), `"racered":true`) {
		t.Fatalf("the racer's version was clobbered:\n%s", got)
	}
	if !strings.Contains(string(got), fakeAccessB) || strings.Contains(string(got), fakeRefresh) {
		t.Fatalf("the rebuilt target lost the new credential or gained a refresh token:\n%s", got)
	}
}

// A target that keeps changing under the writer is abandoned, not spun on:
// three attempts, then the target-changed error, with the last racer's file
// left exactly as it wrote it.
func TestWriteTargetGivesUpAfterThreeAttempts(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	seedTokenOnlyTarget(t, target, w)
	var attempts atomic.Int64
	w.beforeWrite = func() {
		n := int(attempts.Add(1))
		racers := []string{
			`{"auth_mode":"chatgptAuthTokens","OPENAI_API_KEY":null,"racered":true,"tokens":{"access_token":"RACER-A","refresh_token":"","account_id":"racer"}}`,
			`{"auth_mode":"chatgptAuthTokens","OPENAI_API_KEY":null,"racered":true,"tokens":{"access_token":"RACER-B","refresh_token":"","account_id":"racer"}}`,
			`{"auth_mode":"chatgptAuthTokens","OPENAI_API_KEY":null,"racered":true,"tokens":{"access_token":"RACER-C","refresh_token":"","account_id":"racer"}}`,
			`{"auth_mode":"chatgptAuthTokens","OPENAI_API_KEY":null,"racered":true,"tokens":{"access_token":"RACER-D","refresh_token":"","account_id":"racer"}}`,
		}
		if err := os.WriteFile(target.Path, []byte(racers[(n-1)%len(racers)]), 0o600); err != nil {
			t.Error(err)
		}
	}
	err := w.WriteTarget(target, []byte(strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)))
	if !errors.Is(err, ErrTargetChanged) || !errors.Is(err, atomicfile.ErrChanged) {
		t.Fatalf("err = %v, want ErrTargetChanged wrapping atomicfile.ErrChanged", err)
	}
	if n := attempts.Load(); n != 3 {
		t.Fatalf("%d attempts, want exactly 3", n)
	}
	got := readFile(t, target.Path)
	if !strings.Contains(string(got), "RACER-C") || strings.Contains(string(got), fakeAccessB) {
		t.Fatalf("the last racer's file was not left alone:\n%s", got)
	}
}

// An unimported login that appeared between the read and the publish is
// refused immediately, on the retry's re-read, without burning the last
// attempt on it.
func TestWriteTargetRefusesALoginThatAppearedWithoutARetry(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	seedTokenOnlyTarget(t, target, w)
	login := `{"tokens":{"access_token":"NEW","refresh_token":"` + fakeRefresh + `","account_id":"a"}}`
	var attempts atomic.Int64
	w.beforeWrite = func() {
		if attempts.Add(1) == 1 {
			if err := os.WriteFile(target.Path, []byte(login), 0o600); err != nil {
				t.Error(err)
			}
		}
	}
	err := w.WriteTarget(target, []byte(strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)))
	if !errors.Is(err, ErrRefreshTokenPresent) {
		t.Fatalf("err = %v, want ErrRefreshTokenPresent", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Fatalf("%d publishes, want the refusal at the retry's re-read, before a second publish", n)
	}
	if got := readFile(t, target.Path); string(got) != login {
		t.Fatalf("the login was modified:\n%s", got)
	}
}

// Only the contents and the existence of the file are the change signal: a
// mode change between the read and the publish passes the guard and the
// published mode wins.
func TestWriteTargetTreatsAModeOnlyChangeAsUnchanged(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	seedTokenOnlyTarget(t, target, w)
	other := strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)
	w.beforeWrite = func() {
		if err := os.Chmod(target.Path, 0o644); err != nil {
			t.Error(err)
		}
	}
	if err := w.WriteTarget(target, []byte(other)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(target.Path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("published mode %v %v", info, err)
	}
	if got := readFile(t, target.Path); !strings.Contains(string(got), fakeAccessB) {
		t.Fatalf("the write did not land:\n%s", got)
	}
}

// An error that is not a changed-target mismatch is reported as it is, with no
// retry around it.
func TestWriteTargetDoesNotRetryOtherErrors(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through a directory put in the file's place")
	}
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	seedTokenOnlyTarget(t, target, w)
	var attempts atomic.Int64
	w.beforeWrite = func() {
		attempts.Add(1)
		_ = os.Remove(target.Path)
		if err := os.Mkdir(target.Path, 0o700); err != nil {
			t.Error(err)
		}
	}
	err := w.WriteTarget(target, []byte(strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)))
	if err == nil || errors.Is(err, ErrTargetChanged) {
		t.Fatalf("err = %v, want the plain error without a retry", err)
	}
	if n := attempts.Load(); n != 1 {
		t.Fatalf("%d attempts, want one", n)
	}
}

// The clear is conditional too: a target that changed under the clear is left
// exactly as the other writer left it, with the target-changed error.
func TestClearTargetRefusesWhenTheFileChangedUnderIt(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	seedTokenOnlyTarget(t, target, w)
	racer := `{"auth_mode":"chatgptAuthTokens","OPENAI_API_KEY":null,"tokens":{"access_token":"RACER-ACCESS","refresh_token":"","account_id":"racer"}}`
	w.beforeWrite = func() {
		if err := os.WriteFile(target.Path, []byte(racer), 0o600); err != nil {
			t.Error(err)
		}
	}
	err := w.ClearTarget(target)
	if !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("err = %v, want ErrTargetChanged", err)
	}
	if got := readFile(t, target.Path); string(got) != racer {
		t.Fatalf("the racer's file was removed:\n%s", got)
	}
}

// The Claude MCP-only rewrite is guarded the same way: a login a CLI saved
// between the read and the rewrite survives.
func TestClearTargetKeepsAnMCPSavedAfterItsRead(t *testing.T) {
	t.Parallel()
	target := claudeTarget(t)
	if err := os.MkdirAll(filepath.Dir(target.Path), 0o700); err != nil {
		t.Fatal(err)
	}
	before := `{"mcpOAuth":{"plane":{"accessToken":"MCP-A"}}}`
	if err := os.WriteFile(target.Path, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}
	w := &Writer{}
	w.beforeWrite = func() {
		if err := os.WriteFile(target.Path, []byte(`{"mcpOAuth":{"plane":{"accessToken":"MCP-B"}}}`), 0o600); err != nil {
			t.Error(err)
		}
	}
	err := w.ClearTarget(target)
	if !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("err = %v, want ErrTargetChanged", err)
	}
	if got := readFile(t, target.Path); !strings.Contains(string(got), "MCP-B") {
		t.Fatalf("the login saved after the read was destroyed:\n%s", got)
	}
}

// ClearActive clears through the same guarded writer: a target that changed
// under the clear is reported, the rest is unaffected.
func TestClearActiveLeavesAChangedTargetAlone(t *testing.T) {
	r := newTestRegistry(t)
	dir := t.TempDir()
	live := filepath.Join(dir, "live.json")
	if err := os.WriteFile(live, []byte(`{"claudeAiOauth":{"accessToken":"a","expiresAt":4102444800000}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.LivePath = func(string) (string, error) { return live, nil }
	fan := &FanOut{Registry: r, Writer: &Writer{}}
	fan.Writer.(*Writer).beforeWrite = func() {
		if err := os.WriteFile(live, []byte(`{"claudeAiOauth":{"accessToken":"changed","expiresAt":4102444800000}}`), 0o600); err != nil {
			t.Error(err)
		}
	}
	err := fan.ClearActive(ToolClaude)
	if !errors.Is(err, ErrTargetChanged) {
		t.Fatalf("err = %v, want ErrTargetChanged", err)
	}
	if got, _ := os.ReadFile(live); !strings.Contains(string(got), "changed") {
		t.Fatalf("the changed file was removed:\n%s", got)
	}
}

// The compare-and-swap narrows the lost-update window; it does not claim to
// have closed it. This pins the honest part of the contract: a write that
// finds the file matching still publishes and replaces the file.
func TestWriteTargetStillPublishesWhenTheGuardPasses(t *testing.T) {
	t.Parallel()
	target := codexTarget(t)
	w := &Writer{}
	if err := w.WriteTarget(target, []byte(fullCodexA)); err != nil {
		t.Fatal(err)
	}
	ino, _ := inode(t, target.Path)
	other := strings.ReplaceAll(fullCodexA, fakeAccessA, fakeAccessB)
	if err := w.WriteTarget(target, []byte(other)); err != nil {
		t.Fatal(err)
	}
	ino2, _ := inode(t, target.Path)
	if ino2 == ino {
		t.Fatal("a changed credential was not published")
	}
}
