package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/commitguard"
)

func (f *fixture) commitGuardCall(t *testing.T, key, kind, text string, plain bool) (int, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/commit-guard?kind="+kind, strings.NewReader(text))
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if plain {
		req.Header.Set("Content-Type", "text/plain")
		req.Header.Set("Accept", "text/plain")
	} else {
		data, _ := json.Marshal(map[string]string{"kind": kind, "text": text})
		req.Body = io.NopCloser(strings.NewReader(string(data)))
		req.ContentLength = int64(len(data))
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body)
}

// The route answers with the matching substring and its place, never the list; no file or an empty one passes; a file that cannot be read or
// compiled answers 409; any active agent's key works, from any project, and no key does not.
func TestAgentCommitGuardRoute(t *testing.T) {
	b := newCommitGuardFixture(t)
	_, otherKey := b.secondProjectAgent(t, "guardother")
	patterns := filepath.Join(t.TempDir(), "patterns")
	t.Setenv(commitguard.EnvPatterns, patterns)

	// No file: nothing is checked.
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "forbidden-word", true); code != 200 || body != "ok\n" {
		t.Fatalf("no file: %d %q", code, body)
	}
	if err := os.WriteFile(patterns, []byte("# list\nforbidden-word\nsecret-thing[0-9]+\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	diff := "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -1,1 +1,2 @@\n keep forbidden-word\n+see secret-thing7\n"
	for _, tc := range []struct {
		name, key, kind, text, plain, json string
	}{
		{"message", b.workerKey, "message", "fix: FORBIDDEN-word\n", "match\tmessage\tFORBIDDEN-word\tserver file line 2\n", `{"match":"FORBIDDEN-word","pattern":"server file line 2","where":"message"}`},
		{"staged", b.workerKey, "staged", diff, "match\tf.txt:2\tsecret-thing7\tserver file line 3\n", `{"match":"secret-thing7","pattern":"server file line 3","where":"f.txt:2"}`},
		{"clean message", b.workerKey, "message", "fix: clean\n", "ok\n", `{"ok":true}`},
		{"another project's key", otherKey, "message", "fine\n", "ok\n", `{"ok":true}`},
	} {
		if code, body := b.commitGuardCall(t, tc.key, tc.kind, tc.text, true); code != 200 || body != tc.plain {
			t.Errorf("%s plain: %d %q", tc.name, code, body)
		}
		if code, body := b.commitGuardCall(t, tc.key, tc.kind, tc.text, false); code != 200 || strings.TrimSpace(body) != tc.json {
			t.Errorf("%s json: %d %q", tc.name, code, body)
		}
	}
	// Whatever the answer, the other pattern of the list is never in it.
	for _, plain := range []bool{true, false} {
		if _, body := b.commitGuardCall(t, b.workerKey, "message", "uses secret-thing42", plain); strings.Contains(body, "forbidden-word") || strings.Contains(body, "[0-9]") {
			t.Errorf("the answer leaks the list: %q", body)
		}
	}
	if code, _ := b.commitGuardCall(t, "", "message", "x", true); code != 401 {
		t.Errorf("no key: %d", code)
	}
	if code, _ := b.commitGuardCall(t, b.workerKey, "other", "x", true); code != 400 {
		t.Errorf("bad kind: %d", code)
	}
	// An empty file passes; a file that does not compile or cannot be read is refused, naming no pattern.
	if err := os.WriteFile(patterns, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "forbidden-word", true); code != 200 || body != "ok\n" {
		t.Fatalf("empty file: %d %q", code, body)
	}
	if err := os.WriteFile(patterns, []byte("broken(pattern\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "x", true); code != 409 || body != "error\tpattern_file_does_not_compile\n" {
		t.Fatalf("bad pattern: %d %q", code, body)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "x", false); code != 409 || strings.Contains(body, "broken") || !strings.Contains(body, "pattern_file_does_not_compile") {
		t.Fatalf("bad pattern json: %d %q", code, body)
	}
	// A pattern that only matches nothing is a no-op (the file still works); one that can also match text refuses on it.
	if err := os.WriteFile(patterns, []byte("a*\nx|\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "bcd", true); code != 200 || body != "ok\n" {
		t.Fatalf("empty-only match: %d %q", code, body)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "bxd", true); code != 200 || body != "match\tmessage\tx\tserver file line 2\n" {
		t.Fatalf("x|: %d %q", code, body)
	}
	t.Setenv(commitguard.EnvPatterns, t.TempDir()) // a directory exists but cannot be read as a file
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "x", true); code != 409 || body != "error\tpattern_file_unreadable\n" {
		t.Fatalf("unreadable: %d %q", code, body)
	}
}

// The real hooks against the real route, in a temporary repository: a hit in the message or in an added line is refused, naming the match and
// its place and never the other pattern; context and removed lines, a missing, empty or comment-only file pass; a bad pattern file refuses.
func TestCommitGuardHooksAgainstTheRoute(t *testing.T) {
	bin := t.TempDir()
	for _, tool := range []string{"git", "curl", "cut"} {
		found := false
		for _, dir := range []string{"/usr/bin", "/bin", "/usr/local/bin", "/opt/homebrew/bin"} {
			if _, err := os.Stat(filepath.Join(dir, tool)); err == nil {
				found = os.Symlink(filepath.Join(dir, tool), filepath.Join(bin, tool)) == nil
				break
			}
		}
		if !found {
			t.Skipf("%s is not installed", tool)
		}
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	b := newCommitGuardFixture(t)
	patterns := filepath.Join(t.TempDir(), "patterns")
	t.Setenv(commitguard.EnvPatterns, patterns)

	// The worker's checkout is a linked worktree of a temporary main repository, the shape a real checkout has: the main-checkout guard
	// (internal/adapter/checkoutguard.go) refuses a ref move in the main checkout itself, and a standalone repository reads as that main
	// checkout to it, so a fixture that commits in one would test the refusal, not the commit guard.
	mainRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(t.TempDir(), "linked")
	gitAt := func(dir string, env []string, args ...string) (string, bool) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = os.Environ() // testenv.Isolate has dropped this agent's own guards (GIT_CONFIG_*, AIMEBU_GUARD_CHECKOUT, AIMEBU_COMMIT_GUARD_URL).
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_NOSYSTEM=1")
		cmd.Env = append(cmd.Env, env...)
		out, err := cmd.CombinedOutput()
		return string(out), err == nil
	}
	git := func(env []string, args ...string) (string, bool) {
		return gitAt(repo, env, args...)
	}
	for _, args := range [][]string{{"init", "-q", "-b", "master"}, {"commit", "-q", "--allow-empty", "-m", "one"}} {
		if out, ok := gitAt(mainRepo, nil, args...); !ok {
			t.Fatalf("git %v: %s", args, out)
		}
	}
	if out, ok := gitAt(mainRepo, nil, "worktree", "add", "--quiet", repo); !ok {
		t.Fatalf("git worktree add: %s", out)
	}
	if repo, err = filepath.EvalSymlinks(repo); err != nil {
		t.Fatal(err)
	}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: b.worker.ID}, CheckoutPath: repo, ContextJSON: []byte(`{"you_are":{"role":"worker"}}`)}
	spec.AgentTools = &adapter.AgentToolsAccess{AgentID: b.worker.ID, ServerURL: b.http.URL, Key: b.workerKey, Command: "/x/aimebu"}
	env := adapter.CheckoutGuardEnv(spec, nil, false, "")
	if len(env) == 0 {
		t.Skip("git older than 2.54: no config-based hooks")
	}
	stage := func(name, text string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if out, ok := git(nil, "add", name); !ok {
			t.Fatal(out)
		}
	}

	// No file, an empty file, comments only: nothing is checked.
	for i, content := range []*string{nil, ptr(""), ptr("# forbidden-word\n\n  \n")} {
		if content != nil {
			if err := os.WriteFile(patterns, []byte(*content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		stage(fmt.Sprintf("a%d.txt", i), "forbidden-word\n")
		if out, ok := git(env, "commit", "-q", "-m", "forbidden-word"); !ok {
			t.Fatalf("no check expected: %s", out)
		}
	}
	if err := os.WriteFile(patterns, []byte("# the list\nforbidden-word\nsecret-thing[0-9]+\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ok := git(env, "commit", "-q", "--allow-empty", "-m", "fix: the FORBIDDEN-Word case")
	if ok || !strings.Contains(out, `the commit message contains "FORBIDDEN-Word"`) || !strings.Contains(out, "reword or remove it") {
		t.Fatalf("message: ok=%t %q", ok, out)
	}
	if strings.Contains(out, "secret-thing") {
		t.Fatalf("the refusal prints the other pattern: %q", out)
	}
	stage("a b.txt", "one\ntwo\nsee secret-thing7\n")
	out, ok = git(env, "commit", "-q", "-m", "clean")
	if ok || !strings.Contains(out, `the added line a b.txt:3 contains "secret-thing7"`) || strings.Contains(out, "forbidden-word") {
		t.Fatalf("added line: ok=%t %q", ok, out)
	}
	// The same file with the word only in context and in a removed line passes.
	if out, ok := git(nil, "reset", "-q", "a b.txt"); !ok {
		t.Fatal(out)
	}
	_ = os.Remove(filepath.Join(repo, "a b.txt"))
	if err := os.WriteFile(patterns, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	stage("c.txt", "keep forbidden-word\ngone forbidden-word\nlast\n")
	if out, ok := git(env, "commit", "-q", "-m", "base"); !ok {
		t.Fatal(out)
	}
	if err := os.WriteFile(patterns, []byte("forbidden-word\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stage("c.txt", "keep forbidden-word\nlast\nnew clean line\n")
	if out, ok := git(env, "commit", "-q", "-m", "edit near the word"); !ok {
		t.Fatalf("context or removed line refused: %s", out)
	}
	// A pattern file that does not compile refuses, without a pattern in the message.
	if err := os.WriteFile(patterns, []byte("broken(pattern\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, ok = git(env, "commit", "-q", "--allow-empty", "-m", "anything")
	if ok || !strings.Contains(out, "the owner's pattern file does not compile; tell the person in your home room") || strings.Contains(out, "broken") {
		t.Fatalf("bad file: ok=%t %q", ok, out)
	}
}

func ptr(s string) *string { return &s }

func (b commitGuardFixture) setGuardPatterns(t *testing.T, project, text string) *http.Response {
	t.Helper()
	return b.request("PUT", "/api/projects/"+project+"/settings", map[string]string{"commit_guard_patterns": text}, true)
}

// A project's own patterns are checked on top of the server file; they never reach another project; an empty setting changes nothing; the
// refusal names the pattern's line in its list; a line that does not compile is refused on save with its number, and the setting reads back.
func TestAgentCommitGuardProjectPatterns(t *testing.T) {
	b := newCommitGuardFixture(t)
	_, otherKey := b.secondProjectAgent(t, "guardother")
	patterns := filepath.Join(t.TempDir(), "patterns")
	t.Setenv(commitguard.EnvPatterns, patterns)
	if err := os.WriteFile(patterns, []byte("server-word\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// An empty setting: only the server file counts.
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "project-word", true); code != 200 || body != "ok\n" {
		t.Fatalf("empty setting: %d %q", code, body)
	}
	resp := b.setGuardPatterns(t, b.project.ID, "# mine\n\nproject-word\n(?i)Mixed-Case\n")
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	var saved struct {
		CommitGuardPatterns string `json:"commit_guard_patterns"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.CommitGuardPatterns != "# mine\n\nproject-word\n(?i)Mixed-Case\n" {
		t.Fatalf("saved %q %v", saved.CommitGuardPatterns, err)
	}
	resp.Body.Close()
	resp = b.request("GET", "/api/projects/"+b.project.ID+"/settings", nil, false)
	saved.CommitGuardPatterns = ""
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.CommitGuardPatterns != "# mine\n\nproject-word\n(?i)Mixed-Case\n" {
		t.Fatalf("reload %q %v", saved.CommitGuardPatterns, err)
	}
	resp.Body.Close()

	diff := "diff --git a/f.txt b/f.txt\n--- a/f.txt\n+++ b/f.txt\n@@ -0,0 +1,2 @@\n+fine\n+uses PROJECT-word\n"
	for _, tc := range []struct{ name, key, kind, text, want string }{
		{"union: server file", b.workerKey, "message", "a server-word", "match\tmessage\tserver-word\tserver file line 1\n"},
		{"union: project, message", b.workerKey, "message", "a Project-Word", "match\tmessage\tProject-Word\tproject setting line 3\n"},
		{"union: project, added line", b.workerKey, "staged", diff, "match\tf.txt:2\tPROJECT-word\tproject setting line 3\n"},
		{"(?i) flag", b.workerKey, "message", "MIXED-case", "match\tmessage\tMIXED-case\tproject setting line 4\n"},
		{"isolation: another project's agent", otherKey, "message", "project-word", "ok\n"},
		{"isolation: the server file still applies", otherKey, "message", "server-word", "match\tmessage\tserver-word\tserver file line 1\n"},
	} {
		if code, body := b.commitGuardCall(t, tc.key, tc.kind, tc.text, true); code != 200 || body != tc.want {
			t.Errorf("%s: %d %q, want %q", tc.name, code, body, tc.want)
		}
	}
	// An invalid line is refused on save with its number, and nothing is stored.
	resp = b.setGuardPatterns(t, b.project.ID, "fine\n\nbroken(pattern\n")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(body), "line 3") {
		t.Fatalf("invalid save: %d %s", resp.StatusCode, body)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "project-word", true); code != 200 || !strings.HasPrefix(body, "match\t") {
		t.Fatalf("the refused save changed the setting: %d %q", code, body)
	}
	// Clearing the setting restores the plain behaviour.
	if resp = b.setGuardPatterns(t, b.project.ID, ""); resp.StatusCode != 200 {
		t.Fatalf("clear: %d", resp.StatusCode)
	}
	if code, body := b.commitGuardCall(t, b.workerKey, "message", "project-word", true); code != 200 || body != "ok\n" {
		t.Fatalf("cleared: %d %q", code, body)
	}
}
