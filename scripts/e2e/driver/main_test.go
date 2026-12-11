package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

// The e2e build inherits PATH. An agent's git shim directory on it makes the build's VCS stamping fail (the shim
// refuses without its guard environment), so cleanEnv must drop every shim directory and keep a plain git.
func TestCleanEnvDropsTheGitShimFromPath(t *testing.T) {
	shimScript := "#!/bin/sh\naimebu_git_shim() {\necho 'fake shim refused' >&2\nexit 97\n}\naimebu_git_shim \"$@\"\n"
	namedShim := t.TempDir()
	markedShim := t.TempDir()
	plain := t.TempDir()
	if err := testenv.WriteExecutable(filepath.Join(namedShim, "git"), []byte(shimScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(markedShim, "git"), []byte(shimScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testenv.WriteExecutable(filepath.Join(plain, "git"), []byte("#!/bin/sh\nexec /usr/bin/git \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{namedShim, plain, markedShim}, string(filepath.ListSeparator)))
	t.Setenv("AIMEBU_GUARD_SHIMDIR", namedShim)

	var path string
	for _, item := range cleanEnv() {
		if value, ok := strings.CutPrefix(item, "PATH="); ok {
			path = value
		}
	}
	want := plain
	if path != want {
		t.Fatalf("cleanEnv must drop every git shim directory from PATH and keep the plain git's: got %q, want %q", path, want)
	}
}

func TestDeriveDockerHost(t *testing.T) {
	for _, tc := range []struct {
		name, explicit, route, want string
		container                   bool
		bad                         bool
	}{
		{name: "host", want: "host-gateway"},
		{name: "container route", container: true, route: "172.18.0.4", want: "172.18.0.4"},
		{name: "explicit overrides route", explicit: "10.1.2.3", container: true, route: "172.18.0.4", want: "10.1.2.3"},
		{name: "missing route", container: true, bad: true},
		{name: "loopback route", container: true, route: "127.0.0.1", bad: true},
		{name: "invalid explicit", explicit: "host-gateway", bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := deriveDockerHost(tc.explicit, tc.container, tc.route)
			if tc.bad {
				if err == nil || !strings.Contains(err.Error(), "IPv4 address") {
					t.Fatalf("got %q, err %v", got, err)
				}
			} else if err != nil || got != tc.want {
				t.Fatalf("got %q, err %v; want %q", got, err, tc.want)
			}
		})
	}
}

// The wait under test with every docker command injected: the browser command, the diagnostics' docker ps
// and docker logs. Nothing here starts a daemon; the fake answers what the real docker would.
type fakeDocker struct {
	mu         sync.Mutex
	contact    string // when set, the fake delivers the container's address at once (the fetch's first half)
	psBlocks   bool   // when set, `docker ps` blocks until its context is done, to prove the diagnostics' bound
	psOutput   string // what `docker ps` answers
	logsOut    string // what `docker logs` answers
	browserRan bool   // set when the browser command was invoked, so the test can assert it ran once
	psRan      bool
	logsRan    bool
}

func (f *fakeDocker) run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	switch {
	case len(args) > 0 && args[0] == "run":
		f.mu.Lock()
		f.browserRan = true
		f.mu.Unlock()
		// The real command's fetch is its first half: the contact lands before the rest runs on. Then the
		// command blocks on its context, which awaitContact cancels when the wait returns — the same
		// cancellation run()'s browserContext applies to the real container.
		if f.contact != "" && awaitContactPeer != nil {
			awaitContactPeer <- f.contact
		}
		<-ctx.Done()
		return ctx.Err()
	case len(args) > 0 && args[0] == "ps":
		f.mu.Lock()
		f.psRan = true
		f.mu.Unlock()
		if f.psBlocks {
			<-ctx.Done() // the bound's context cancels: the block ends inside the bound, not before it
			return ctx.Err()
		}
		if stdout != nil {
			_, _ = stdout.Write([]byte(f.psOutput))
		}
		return nil
	case len(args) > 0 && args[0] == "logs":
		f.mu.Lock()
		f.logsRan = true
		f.mu.Unlock()
		if stdout != nil {
			_, _ = stdout.Write([]byte(f.logsOut))
		}
		return nil
	}
	return nil
}

// awaitContactPeer is set by awaitContact so the fake's browser command can deliver the container's
// address the way the real container's probe fetch does.
var awaitContactPeer chan string

// awaitContact runs awaitScratchContact with the fake, on a real probe listener on a free port, and returns
// its error. wait sets the wait directly (the wait parameter, not the env); the fake's browser command
// blocks on ctx.Done() or the test's stop channel, never on a fixed sleep, so nothing races the deadline.
func awaitContact(t *testing.T, fake *fakeDocker, wait time.Duration) error {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	probe := listener.(*net.TCPListener)
	peer := make(chan string, 1)
	awaitContactPeer = peer
	t.Cleanup(func() { awaitContactPeer = nil })
	saved := runDocker
	t.Cleanup(func() { runDocker = saved })
	runDocker = fake.run
	// The single browser command is started the way run() starts it: by the caller, under its own context,
	// before the wait. The fake blocks on that context; it is cancelled when the wait returns, the same
	// cancellation run()'s browserContext applies to the real container.
	browserContext, stopBrowser := context.WithCancel(context.Background())
	defer stopBrowser()
	browserDone := make(chan error, 1)
	go func() { browserDone <- runDocker(browserContext, []string{"run", "fake"}, nil, nil) }()
	return awaitScratchContact(peer, browserDone, "host-gateway", probe, "fake-browser-image", nil, &wait)
}

// A container that never reaches the probe fails at the deadline with the diagnostics, daemon-free: the
// error names the bound, the gateway address and port, what `docker ps` says (from the fake), and the logs
// tail (from the fake). The lower bound is asserted (elapsed at least the wait); no upper bound on wall
// clock, so a busy gate cannot flake it. The fake blocks on its context, not on a sleep racing the deadline.
func TestScratchContactWaitTimesOutWithDiagnostics(t *testing.T) {
	fake := &fakeDocker{psOutput: "abc123 Exited (0) 2 minutes ago fake-browser-image", logsOut: "fetch failed: connection refused"}
	began := time.Now()
	err := awaitContact(t, fake, 50*time.Millisecond)
	if err == nil {
		t.Fatal("a container that never contacts must not look contacted")
	}
	if elapsed := time.Since(began); elapsed < 50*time.Millisecond {
		t.Fatalf("the wait ended before its deadline: %v", elapsed)
	}
	for _, want := range []string{
		"did not reach scratch host within 50ms",
		"gateway address host-gateway",
		"docker reports about the browser container: abc123 Exited (0) 2 minutes ago fake-browser-image",
		"docker logs tail of the last browser container: fetch failed: connection refused",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the timeout error must name %q: %v", want, err)
		}
	}
	if !fake.psRan || !fake.logsRan {
		t.Fatalf("the diagnostics must run docker ps and docker logs through the same hook: ps=%t logs=%t", fake.psRan, fake.logsRan)
	}
}

// A container that reaches the probe inside the wait is contacted; the docker command's end alone does not
// count as contact (the real browser command keeps running after its fetch). No diagnostics ran.
func TestScratchContactWaitAcceptsAContainerInsideTheBound(t *testing.T) {
	fake := &fakeDocker{contact: "192.0.2.9"}
	err := awaitContact(t, fake, 50*time.Millisecond)
	if err != nil {
		t.Fatalf("a container inside the bound must be accepted: %v", err)
	}
	if fake.psRan || fake.logsRan {
		t.Fatal("a successful contact runs no diagnostics")
	}
}

// The diagnostics are bounded: a `docker ps` that blocks until its context is done must not hang the
// timeout's error. The bound is shrunk (diagnosticDockerWait is a var) so the block fails within it, the
// error still returns, and the failure is named inline ("docker ps failed within"). The test fails if the
// bound were deleted: the fake blocks forever and the test hangs.
func TestScratchContactDiagnosticsAreBounded(t *testing.T) {
	saved := diagnosticDockerWait
	t.Cleanup(func() { diagnosticDockerWait = saved })
	diagnosticDockerWait = 50 * time.Millisecond
	fake := &fakeDocker{psBlocks: true}
	began := time.Now()
	err := awaitContact(t, fake, 50*time.Millisecond)
	if err == nil {
		t.Fatal("the timeout error must still return when docker ps blocks")
	}
	if !strings.Contains(err.Error(), "docker ps failed within") {
		t.Fatalf("a blocked docker ps must fail within the bound, named inline: %v", err)
	}
	if elapsed := time.Since(began); elapsed < 100*time.Millisecond {
		t.Fatalf("the blocked ps must have consumed its own bound after the wait: %v", elapsed)
	}
	if !fake.psRan {
		t.Fatal("docker ps must have run through the hook")
	}
}

// An AIMEBU_E2E_CONTACT_WAIT that is not a positive integer is ignored with a log line, not silently: the
// log output is captured and asserted to name the variable and the default. A nil wait parameter takes the
// env (or the default when the env is unset); the parameter wins over the env.
func TestScratchContactWaitBadOverrideIsLogged(t *testing.T) {
	var buffer bytes.Buffer
	saved := log.Writer()
	log.SetOutput(&buffer)
	t.Cleanup(func() { log.SetOutput(saved) })
	t.Setenv("AIMEBU_E2E_CONTACT_WAIT", "abc")
	if got := scratchContactWaitOrDefault(nil); got != scratchContactWait {
		t.Fatalf("a non-numeric override must fall back to the default: got %v", got)
	}
	logged := buffer.String()
	for _, want := range []string{"AIMEBU_E2E_CONTACT_WAIT", "abc", scratchContactWait.String()} {
		if !strings.Contains(logged, want) {
			t.Fatalf("the fallback must be logged with %q: %q", want, logged)
		}
	}
	buffer.Reset()
	t.Setenv("AIMEBU_E2E_CONTACT_WAIT", "")
	if got := scratchContactWaitOrDefault(nil); got != scratchContactWait {
		t.Fatalf("no env and no parameter must give the default: got %v", got)
	}
	if buffer.String() != "" {
		t.Fatalf("a good (absent) value must not log: %q", buffer.String())
	}
	ten := 10 * time.Second
	buffer.Reset()
	if got := scratchContactWaitOrDefault(&ten); got != 10*time.Second {
		t.Fatalf("the parameter must win over the env: got %v", got)
	}
	if buffer.String() != "" {
		t.Fatalf("the parameter path must not log: %q", buffer.String())
	}
}
