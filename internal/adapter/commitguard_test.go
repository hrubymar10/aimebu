package adapter

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const guardKey = "aak_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

// answering is a fake server for the hooks: it answers the commit-guard route with a fixed status and body, and keeps the last request.
type answering struct {
	mu     sync.Mutex
	status int
	body   string
	last   struct{ auth, kind, text, accept string }
}

// seen is the last request, taken under the lock.
func (a *answering) seen() (auth, kind, text, accept string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.last.auth, a.last.kind, a.last.text, a.last.accept
}

func (a *answering) answer(status int, body string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.status, a.body = status, body
}

func (a *answering) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	data := make([]byte, 1<<20)
	n, _ := r.Body.Read(data)
	a.mu.Lock()
	a.last.auth, a.last.kind, a.last.text, a.last.accept = r.Header.Get("Authorization"), r.URL.Query().Get("kind"), string(data[:n]), r.Header.Get("Accept")
	status, body := a.status, a.body
	a.mu.Unlock()
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

// hookTools puts curl and cut, which the hooks use and the restricted test PATH lacks, on PATH for the test.
func hookTools(t *testing.T) {
	t.Helper()
	bin := t.TempDir()
	for _, tool := range []string{"curl", "cut"} {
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
}

// guardedWorker is a worktree and the env of a worker whose turn can reach url as the agent.
func guardedWorker(t *testing.T, url, role string) (dir string, env []string) {
	t.Helper()
	hookTools(t)
	_, worktree := guardFixture(t)
	spec := workerSpec(worktree, role)
	spec.AgentTools = &AgentToolsAccess{AgentID: spec.Agent.ID, ServerURL: url, Key: guardKey, Command: "/x/aimebu"}
	return worktree, CheckoutGuardEnv(spec, nil, false, "")
}

func stage(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, ok := gitIn(t, dir, nil, "add", name); !ok {
		t.Fatalf("add: %s", out)
	}
}

// The hooks post what git has, as the agent, and turn the server's verdict into git's refusal: the matching text and its place, the advice to
// reword, and never anything else.
func TestCommitGuardHooksAskTheServerAndRefuseOnAMatch(t *testing.T) {
	fake := &answering{status: 200, body: "match\tmessage\tFORBIDDEN-word\tproject setting line 4\n"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	dir, env := guardedWorker(t, srv.URL, "worker")
	out, ok := gitIn(t, dir, env, "commit", "-q", "--allow-empty", "-m", "fix: a FORBIDDEN-word")
	if ok || !strings.Contains(out, `the commit message contains "FORBIDDEN-word" (pattern: project setting line 4): reword`) || !strings.Contains(out, "reword or remove it") || !strings.Contains(out, "not a security boundary") {
		t.Fatalf("ok=%t out=%q", ok, out)
	}
	if auth, kind, text, accept := fake.seen(); auth != "Bearer "+guardKey || kind != "message" || !strings.Contains(text, "fix: a FORBIDDEN-word") || accept != "text/plain" {
		t.Fatalf("request: %q %q %q %q", auth, kind, text, accept)
	}

	fake.answer(200, "match\ta b.txt:3\tsecret-thing7\n")
	stage(t, dir, "a b.txt", "one\ntwo\nsee secret-thing7\n")
	out, ok = gitIn(t, dir, env, "commit", "-q", "-m", "clean")
	if ok || !strings.Contains(out, `the added line a b.txt:3 contains "secret-thing7"`) {
		t.Fatalf("ok=%t out=%q", ok, out)
	}
	if _, kind, text, _ := fake.seen(); kind != "staged" || !strings.Contains(text, "+see secret-thing7") || !strings.Contains(text, "+++ b/a b.txt") {
		t.Fatalf("the staged diff was not sent: %q %q", kind, text)
	}

	fake.answer(200, "ok\n")
	if out, ok := gitIn(t, dir, env, "commit", "-q", "-m", "clean message"); !ok {
		t.Fatalf("an ok answer refused: %s", out)
	}
	// Nothing staged: nothing to post, nothing refused (the message hook still asks).
	if out, ok := gitIn(t, dir, env, "commit", "-q", "--allow-empty", "-m", "empty"); !ok {
		t.Fatalf("ok=%t %s", ok, out)
	} else if _, kind, _, _ := fake.seen(); kind != "message" {
		t.Fatalf("kind=%q", kind)
	}
	// A lead is not exempt.
	dir, env = guardedWorker(t, srv.URL, "lead")
	fake.answer(200, "match\tmessage\tx\n")
	if out, ok := gitIn(t, dir, env, "commit", "-q", "--allow-empty", "-m", "x"); ok {
		t.Fatalf("lead passed: %s", out)
	}
	if strings.Contains(strings.Join(env, "\n"), checkoutGuardEnvName) || strings.Contains(strings.Join(env, "\n"), "reference-transaction") {
		t.Fatalf("a lead got the checkout guard: %v", env)
	}
	// --no-verify skips the hooks.
	if out, ok := gitIn(t, dir, env, "commit", "-q", "--no-verify", "--allow-empty", "-m", "x"); !ok {
		t.Fatalf("--no-verify refused: %s", out)
	}
}

// When the hook cannot get an answer, or the answer is that the pattern file is unusable, it refuses and tells the agent to tell the person: never
// to edit the file, never with a pattern.
func TestCommitGuardHooksFailClosed(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string
	}{
		"does not compile": {409, "error\tpattern_file_does_not_compile\n", "commit guard: the owner's pattern file does not compile; tell the person in your home room"},
		"unreadable":       {409, "error\tpattern_file_unreadable\n", "commit guard: the owner's pattern file cannot be read; tell the person in your home room"},
		"refused key":      {401, `{"error":"unauthorized"}`, "commit guard could not reach aimebu (HTTP 401); tell the person in your home room"},
		"server error":     {500, "boom", "commit guard could not reach aimebu (HTTP 500); tell the person in your home room"},
		"garbage":          {200, "<html>\n", "commit guard could not reach aimebu (unexpected answer); tell the person in your home room"},
		"too large":        {413, `{"error":"request_too_large"}`, "commit guard: the text to check is too large; tell the person in your home room"},
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(&answering{status: tc.status, body: tc.body})
			defer srv.Close()
			dir, env := guardedWorker(t, srv.URL, "worker")
			out, ok := gitIn(t, dir, env, "commit", "-q", "--allow-empty", "-m", "anything")
			if ok || !strings.Contains(out, tc.want) {
				t.Fatalf("ok=%t out=%q", ok, out)
			}
		})
	}
	// A server that is gone.
	srv := httptest.NewServer(&answering{status: 200, body: "ok\n"})
	dir, env := guardedWorker(t, srv.URL, "worker")
	srv.Close()
	out, ok := gitIn(t, dir, env, "commit", "-q", "--allow-empty", "-m", "anything")
	if ok || !strings.Contains(out, "commit guard could not reach aimebu (no answer); tell the person in your home room") {
		t.Fatalf("ok=%t out=%q", ok, out)
	}
}

// The hooks exist only for a turn that can reach the server as the agent, ask the address the harness reaches (a container gets the launcher's
// address and the key by name), and the key is added when the harness environment has none.
func TestCommitGuardEnvCarriesTheAddressAndTheKey(t *testing.T) {
	spec := workerSpec("/host/wt", "worker")
	if env := strings.Join(CheckoutGuardEnv(spec, nil, false, ""), "\n"); strings.Contains(env, "commit-msg") || strings.Contains(env, commitGuardURLEnvName) {
		t.Fatalf("no agent access, yet: %q", env)
	}
	spec.AgentTools = &AgentToolsAccess{AgentID: spec.Agent.ID, ServerURL: "http://127.0.0.1:9997", Key: guardKey, Command: "/x/aimebu"}
	env := strings.Join(CheckoutGuardEnv(spec, nil, false, ""), "\n")
	for _, want := range []string{commitGuardURLEnvName + "=http://127.0.0.1:9997\n", "AIMEBU_AGENT_KEY=" + guardKey, "commit-msg", "pre-commit", "hook.aimebu-author.event", "GIT_CONFIG_COUNT=8"} {
		if !strings.Contains(env+"\n", want) {
			t.Errorf("%q missing from %q", want, env)
		}
	}
	// The harness's own key entry is kept, and not doubled.
	env = strings.Join(CheckoutGuardEnv(spec, []string{"AIMEBU_AGENT_KEY=" + guardKey}, false, ""), "\n")
	if strings.Count(env, "AIMEBU_AGENT_KEY=") != 1 {
		t.Errorf("key doubled: %q", env)
	}
	// A container reaches a loopback server as host.docker.internal, and gets the variables forwarded by name.
	guardGitVersions.Store("docker\x00pi-docker-test\x00", guardGit{})
	spec.LauncherPath = "/x/pi-docker-test"
	docker := strings.Join(CheckoutGuardEnv(spec, nil, true, "pi-docker-test"), "\n")
	for _, want := range []string{commitGuardURLEnvName + "=http://host.docker.internal:9997\n", "HARNESS_DOCKER_FORWARD_ENV=GIT_CONFIG_COUNT,AIMEBU_GUARD_CHECKOUT,AIMEBU_COMMIT_GUARD_URL,AIMEBU_AGENT_KEY,GIT_CONFIG_KEY_0"} {
		if !strings.Contains(docker+"\n", want) {
			t.Errorf("%q missing from %q", want, docker)
		}
	}
	// With a launcher address the container gets that.
	spec.AgentServerURL = "https://bus.example:8443"
	if docker := strings.Join(CheckoutGuardEnv(spec, nil, true, "pi-docker-test"), "\n"); !strings.Contains(docker, commitGuardURLEnvName+"=https://bus.example:8443\n") {
		t.Errorf("launcher address: %q", docker)
	}
}

// The hook leaves no temporary directory behind, whether it passes or refuses.
func TestCommitGuardHooksLeaveNothingBehind(t *testing.T) {
	fake := &answering{status: 200, body: "ok\n"}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	dir, env := guardedWorker(t, srv.URL, "worker")
	tmp := t.TempDir()
	env = append(env, "TMPDIR="+tmp)
	stage(t, dir, "f.txt", "x\n")
	if out, ok := gitIn(t, dir, env, "commit", "-q", "-m", "passes"); !ok {
		t.Fatal(out)
	}
	fake.answer(200, "match\tmessage\tx\n")
	if out, ok := gitIn(t, dir, env, "commit", "-q", "--allow-empty", "-m", "refused"); ok {
		t.Fatal(out)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("left behind: %v", entries)
	}
}
