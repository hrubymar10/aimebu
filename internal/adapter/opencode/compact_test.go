package opencode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

type compactRequest struct {
	mu         sync.Mutex
	method     string
	path       string
	query      string
	body       string
	user       string
	password   string
	summarized bool
}

func (r *compactRequest) snapshot() (method, path, query, body string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.method, r.path, r.query, r.body
}

func (r *compactRequest) credentials() (user, password string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.user, r.password
}

func (r *compactRequest) summarizedRequest() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.summarized
}

// serveAuth answers only a request that carries the password the fake opencode
// process received. It records the credentials so a test can check what the
// adapter sent.
func serveAuth(w http.ResponseWriter, r *http.Request, record *compactRequest, passwordPath string) bool {
	user, password, ok := r.BasicAuth()
	if !ok {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	expected, err := os.ReadFile(passwordPath)
	if err != nil || string(expected) == "" || user != compactServerUser || password != string(expected) {
		w.WriteHeader(http.StatusUnauthorized)
		return false
	}
	if record != nil {
		record.mu.Lock()
		record.user, record.password = user, password
		record.mu.Unlock()
	}
	return true
}

// compactServer is a fake OpenCode server: it lists one conversation before
// the summarize call and one retained summary after it. It requires basic
// auth with the password the fake opencode process got in its environment.
func compactServer(t *testing.T, record *compactRequest, passwordPath string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			if !serveAuth(w, r, nil, passwordPath) {
				return
			}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if !serveAuth(w, r, record, passwordPath) {
			return
		}
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/message"):
			record.mu.Lock()
			summarized := record.summarized
			record.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			if summarized {
				_, _ = io.WriteString(w, `[{"info":{"role":"assistant","summary":true,"tokens":{"input":120,"output":7,"reasoning":0,"cache":{"read":0,"write":0}}},"parts":[]}]`)
				return
			}
			_, _ = io.WriteString(w, `[{"info":{"role":"assistant","tokens":{"input":100,"output":10,"reasoning":0,"cache":{"read":5,"write":5}}},"parts":[]}]`)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/summarize"):
			body, _ := io.ReadAll(r.Body)
			record.mu.Lock()
			record.method, record.path, record.query = r.Method, r.URL.Path, r.URL.RawQuery
			record.body = string(body)
			record.summarized = true
			record.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `true`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// compactScript writes a fake opencode that passes the password it was given
// to the test, reports the fake server's address and stays alive until the
// adapter stops its process group.
func compactScript(t *testing.T, root, address, passwordPath string) string {
	t.Helper()
	path := filepath.Join(root, "opencode")
	source := "#!/bin/sh\nprintf '%s' \"$OPENCODE_SERVER_PASSWORD\" > " + shellQuote(passwordPath) +
		"\nprintf 'opencode server listening on " + address + "\\n'\nexec sleep 60\n"
	if err := testenv.WriteExecutable(path, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// shellQuote makes a string safe as one single-quoted shell word.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func TestCompactSummarizesTheNativeSession(t *testing.T) {
	record := &compactRequest{}
	root := t.TempDir()
	passwordPath := filepath.Join(root, "password")
	server := compactServer(t, record, passwordPath)
	checkout := t.TempDir()
	a := New(filepath.Join(root, "runtime"))
	a.Command = compactScript(t, root, server.URL, passwordPath)
	spec := adapter.TurnSpec{
		TurnID:               "turn_compact",
		Agent:                adapter.AgentSpec{ID: "agt_compact", Tool: "opencode", Variant: "native", Model: "acme/big-model"},
		NativeSessionHandle:  "ses_compact",
		NativeSessionStarted: true,
		CheckoutPath:         checkout,
		Mode:                 adapter.ModeNormal,
	}
	result, err := a.Compact(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if result.PreTokens != 120 || result.PostTokens != 7 {
		t.Fatalf("compaction = %+v, want 120 -> 7", result)
	}
	user, password := record.credentials()
	if user != compactServerUser {
		t.Fatalf("basic auth user = %q, want %q", user, compactServerUser)
	}
	if len(password) < 32 {
		t.Fatalf("basic auth password has %d bytes, want at least 32", len(password))
	}
	method, path, query, sentBody := record.snapshot()
	if method != http.MethodPost || path != "/session/ses_compact/summarize" {
		t.Fatalf("request = %s %s, want POST /session/ses_compact/summarize", method, path)
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	if values.Get("directory") != checkout {
		t.Fatalf("directory = %q, want %q", values.Get("directory"), checkout)
	}
	var body struct {
		ProviderID string `json:"providerID"`
		ModelID    string `json:"modelID"`
	}
	if err := json.Unmarshal([]byte(sentBody), &body); err != nil {
		t.Fatal(err)
	}
	if body.ProviderID != "acme" || body.ModelID != "big-model" {
		t.Fatalf("summarize body = %+v, want acme/big-model split", body)
	}
}

func TestCompactRefusesAServerThatDoesNotConfirm(t *testing.T) {
	root := t.TempDir()
	passwordPath := filepath.Join(root, "password")
	var mu sync.Mutex
	summarizeCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app" {
			if !serveAuth(w, r, nil, passwordPath) {
				return
			}
			_, _ = io.WriteString(w, `{}`)
			return
		}
		if !serveAuth(w, r, nil, passwordPath) {
			return
		}
		if strings.HasSuffix(r.URL.Path, "/message") {
			_, _ = io.WriteString(w, `[]`)
			return
		}
		mu.Lock()
		summarizeCalls++
		mu.Unlock()
		_, _ = io.WriteString(w, `false`)
	}))
	t.Cleanup(server.Close)
	a := New(filepath.Join(root, "runtime"))
	a.Command = compactScript(t, root, server.URL, passwordPath)
	_, err := a.Compact(context.Background(), adapter.TurnSpec{
		TurnID:               "turn_compact",
		Agent:                adapter.AgentSpec{ID: "agt_compact", Tool: "opencode", Variant: "native", Model: "acme/big-model"},
		NativeSessionHandle:  "ses_compact",
		NativeSessionStarted: true,
		CheckoutPath:         t.TempDir(),
		Mode:                 adapter.ModeNormal,
	})
	if err == nil || !strings.Contains(err.Error(), "did not confirm") {
		t.Fatalf("error = %v, want an unconfirmed compact", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if summarizeCalls != 1 {
		t.Fatalf("summarize calls = %d, want 1", summarizeCalls)
	}
}

// TestCompactRefusesAServerWithoutAuth proves the adapter does not compact
// against a server that answers unauthenticated requests: such a server would
// expose the session database and provider keys to every local process.
func TestCompactRefusesAServerWithoutAuth(t *testing.T) {
	root := t.TempDir()
	passwordPath := filepath.Join(root, "password")
	var mu sync.Mutex
	summarizeCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/summarize") {
			mu.Lock()
			summarizeCalls++
			mu.Unlock()
			_, _ = io.WriteString(w, `true`)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	t.Cleanup(server.Close)
	a := New(filepath.Join(root, "runtime"))
	a.Command = compactScript(t, root, server.URL, passwordPath)
	_, err := a.Compact(context.Background(), adapter.TurnSpec{
		TurnID:               "turn_compact",
		Agent:                adapter.AgentSpec{ID: "agt_compact", Tool: "opencode", Variant: "native", Model: "acme/big-model"},
		NativeSessionHandle:  "ses_compact",
		NativeSessionStarted: true,
		CheckoutPath:         t.TempDir(),
		Mode:                 adapter.ModeNormal,
	})
	if err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("error = %v, want a refusal naming the password", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if summarizeCalls != 0 {
		t.Fatalf("summarize calls = %d, want 0: the session was compacted without auth", summarizeCalls)
	}
}

// TestStopServerKillsTheProcessGroup proves the stop reaches descendants that
// survived the terminate: the fake ignores SIGTERM in the process and its
// child, and the child stops writing its heartbeat only when the group is
// killed.
func TestStopServerKillsTheProcessGroup(t *testing.T) {
	dir := t.TempDir()
	heartbeat := filepath.Join(dir, "heartbeat")
	script := filepath.Join(dir, "server")
	source := "#!/bin/sh\ntrap '' TERM\n( while :; do echo tick >> " + shellQuote(heartbeat) + "; sleep 0.1; done ) &\nwait\n"
	if err := testenv.WriteExecutable(script, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(script)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	var before int64
	for {
		info, err := os.Stat(heartbeat)
		if err == nil && info.Size() > 0 {
			before = info.Size()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("fake server did not start its heartbeat")
		}
		time.Sleep(20 * time.Millisecond)
	}
	start := time.Now()
	stopServer(cmd)
	elapsed := time.Since(start)
	if elapsed < 4*time.Second || elapsed > 20*time.Second {
		t.Fatalf("stop took %s, want the 5s escalation then a prompt return", elapsed)
	}
	if cmd.ProcessState == nil {
		t.Fatal("stop returned before the server was reaped")
	}
	stopped, err := os.Stat(heartbeat)
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if stopped.Size() <= before {
		t.Fatal("heartbeat did not advance before the stop")
	}
	time.Sleep(500 * time.Millisecond)
	info, err := os.Stat(heartbeat)
	if err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if info.Size() != stopped.Size() {
		t.Fatalf("heartbeat grew from %d to %d after the stop: a descendant survived", stopped.Size(), info.Size())
	}
}

func TestCompactNeedsAStartedSession(t *testing.T) {
	_, err := New(t.TempDir()).Compact(context.Background(), adapter.TurnSpec{
		TurnID: "turn_compact",
		Agent:  adapter.AgentSpec{ID: "agt_compact", Tool: "opencode", Variant: "native", Model: "acme/big-model"},
	})
	if err == nil {
		t.Fatal("compaction of an unstarted session was accepted")
	}
}

func TestCompactDockerNeedsTheCommandMode(t *testing.T) {
	// A launcher that prints no features at all predates the probe; the
	// compaction refuses it before anything starts.
	root := t.TempDir()
	path, record, _, _, _ := compactDockerLauncher(t, root, nil, "exit 0")
	_, err := (&Adapter{Command: path, Variant: "docker"}).Compact(context.Background(), compactDockerSpec(t.TempDir(), path))
	if err == nil || !strings.Contains(err.Error(), adapter.FeatureRunCommand) {
		t.Fatalf("error = %v, want the refusal naming %s", err, adapter.FeatureRunCommand)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("the launcher ran the command despite the missing feature (record %v)", err)
	}
}

func TestSplitModelKeepsSlashesInTheModel(t *testing.T) {
	if provider, model := splitModel("acme/vendor/model"); provider != "acme" || model != "vendor/model" {
		t.Fatalf("splitModel = %q, %q", provider, model)
	}
	if provider, model := splitModel("acme"); provider != "acme" || model != "" {
		t.Fatalf("splitModel(acme) = %q, %q", provider, model)
	}
}
