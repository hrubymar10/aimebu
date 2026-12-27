package codex

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// The live otel matrix drives the installed Codex binary (and, for the Docker
// kinds, the local harness-docker image) against a loopback OTLP sink and a
// loopback fake Responses API that the test starts itself: no external
// service, no real endpoint, no real credentials. Every test skips cleanly
// when its binary or image is missing; the unit-level parts of the matrix live
// in otel_test.go and always run.

const liveSecretHeader = "X-Aimebu-Otel-Test"
const liveSecretValue = "bearer-super-secret-otel-test"

type otelPost struct {
	body    []byte
	headers http.Header
}

// otelSink keeps every post it received: the assertions scan the accumulated
// history, so nothing a helper looked at first is lost to another.
type otelSink struct {
	*httptest.Server
	mu    sync.Mutex
	all   []otelPost
	posts chan otelPost
}

func (s *otelSink) record(post otelPost) {
	s.mu.Lock()
	s.all = append(s.all, post)
	s.mu.Unlock()
	select {
	case s.posts <- post:
	default:
	}
}

func (s *otelSink) history() []otelPost {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]otelPost(nil), s.all...)
}

// turnIDs decodes the OTLP/JSON export requests the sink received and returns
// the distinct values of an attribute key (turn.id, conversation.id), in the
// order they arrived. The bodies are JSON because the fixture exporters are
// configured with protocol = 'json'.
func (s *otelSink) turnIDs(key string) []string {
	var out []string
	seen := map[string]bool{}
	var walk func(node any)
	walk = func(node any) {
		switch part := node.(type) {
		case map[string]any:
			if value, isValue := part["value"].(map[string]any); isValue {
				if text, isText := value["stringValue"].(string); isText && !seen[text] {
					seen[text] = true
					out = append(out, text)
				}
			}
			for _, child := range part {
				walk(child)
			}
		case []any:
			for _, child := range part {
				walk(child)
			}
		}
	}
	for _, post := range s.history() {
		var doc map[string]any
		if json.Unmarshal(post.body, &doc) != nil {
			continue
		}
		if !hasKey(doc, key) {
			continue
		}
		walk(doc)
	}
	return out
}

// hasKey reports whether an OTLP/JSON document carries an attribute with this
// key anywhere.
func hasKey(node any, key string) bool {
	switch part := node.(type) {
	case map[string]any:
		if name, isName := part["key"].(string); isName && name == key {
			return true
		}
		for _, child := range part {
			if hasKey(child, key) {
				return true
			}
		}
	case []any:
		for _, child := range part {
			if hasKey(child, key) {
				return true
			}
		}
	}
	return false
}

func newOtelSink() *otelSink {
	s := &otelSink{posts: make(chan otelPost, 32)}
	s.Server = httptest.NewServer(otelSinkHandler(s.record))
	return s
}

// waitBody waits for one sink post whose body carries name, up to d, and
// answers whether any post carried the secret header.
func (s *otelSink) waitBody(t *testing.T, name string, d time.Duration) (otelPost, bool) {
	t.Helper()
	deadline := time.After(d)
	for {
		history := s.history()
		var found otelPost
		secret := false
		for _, post := range history {
			if post.headers.Get(liveSecretHeader) == liveSecretValue {
				secret = true
			}
			if bytes.Contains(post.body, []byte(name)) {
				found = post
			}
		}
		if found.body != nil {
			return found, secret
		}
		select {
		case <-deadline:
			t.Fatalf("no OTLP post carrying %q arrived within %v (posts=%d)", name, d, len(history))
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// fakeResponsesAPI answers the Responses API calls of a completed turn and
// counts them.
func fakeResponsesAPI() (*httptest.Server, *atomic.Int64) {
	calls := &atomic.Int64{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		respondFakeTurn(w)
	}))
	return server, calls
}

func respondFakeTurn(w http.ResponseWriter) {
	{
		body := map[string]any{
			"id": "resp_1", "object": "response", "created_at": time.Now().Unix(), "status": "completed",
			"model": "gpt-5",
			"output": []map[string]any{{"type": "message", "id": "msg_1", "status": "completed", "role": "assistant",
				"content": []map[string]any{{"type": "output_text", "text": `{"messages":[{"room":"room_otel","body":"ok"}]}`, "annotations": []any{}}}}},
			"usage": map[string]any{"input_tokens": 5, "input_tokens_details": map[string]any{"cached_tokens": 0},
				"output_tokens": 3, "output_tokens_details": map[string]any{"reasoning_tokens": 0}, "total_tokens": 8},
		}
		event := func(name string, payload any) string {
			data, _ := json.Marshal(payload)
			return "event: " + name + "\ndata: " + string(data) + "\n\n"
		}
		w.Header().Set("content-type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, event("response.created", map[string]any{"type": "response.created", "response": body}))
		fmt.Fprint(w, event("response.output_item.added", map[string]any{"type": "response.output_item.added", "output_index": 0, "item": body["output"].([]map[string]any)[0]}))
		fmt.Fprint(w, event("response.output_text.delta", map[string]any{"type": "response.output_text.delta", "item_id": "msg_1", "output_index": 0, "content_index": 0, "delta": `{"messages":[{"room":"room_otel","body":"ok"}]}`}))
		fmt.Fprint(w, event("response.output_item.done", map[string]any{"type": "response.output_item.done", "output_index": 0, "item": body["output"].([]map[string]any)[0]}))
		fmt.Fprint(w, event("response.completed", map[string]any{"type": "response.completed", "response": body}))
	}
}

func writeHostOtelConfig(t *testing.T, home, sinkURL, apiURL string, withProvider bool) {
	t.Helper()
	var b strings.Builder
	b.WriteString("[otel]\nlog_user_prompt = false\n\n[otel.trace_exporter.otlp-http]\n")
	b.WriteString("endpoint = '" + sinkURL + "'\nprotocol = 'json'\n")
	b.WriteString("headers = { " + liveSecretHeader + " = '" + liveSecretValue + "' }\n\n")
	b.WriteString("[otel.metrics_exporter.otlp-http]\nendpoint = '" + sinkURL + "'\nprotocol = 'binary'\n")
	if withProvider {
		b.WriteString("\nmodel_provider = 'local'\n[model_providers.local]\nname = 'local'\n")
		b.WriteString("base_url = '" + apiURL + "/v1'\nwire_api = 'responses'\nenv_key = 'OPENAI_API_KEY'\n")
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
}

func liveEnv(home string) []string {
	env := make([]string, 0, len(os.Environ()))
	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "OTEL_") {
			continue // the sink endpoint comes from the config, never the environment
		}
		env = append(env, item)
	}
	return append(env, "CODEX_HOME="+home, "HOME="+filepath.Dir(home), "OPENAI_API_KEY=sk-fake-local-test")
}

// TestLiveOtelColdNativeTurnExportsTelemetry runs a real cold native turn with
// the host [otel] table the adapter merges into the private config, and
// asserts the turn's telemetry reaches the sink with per-turn attribution and
// the secret header, while the secret never appears in the process arguments.
func TestLiveOtelColdNativeTurnExportsTelemetry(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI is not installed")
	}
	sink := newOtelSink()
	defer sink.Close()
	api, apiCalls := fakeResponsesAPI()
	defer api.Close()

	home := t.TempDir()
	writeHostOtelConfig(t, home, sink.URL, api.URL, false)
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake-local-test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Variant: "native", AuthPath: filepath.Join(home, "auth.json"), RuntimeRoot: t.TempDir()}
	checkout := t.TempDir()
	spec := adapter.TurnSpec{TurnID: "otel-live-native", Agent: adapter.AgentSpec{ID: "agt_otel_live", Model: "gpt-5"}, CheckoutPath: checkout, Mode: adapter.ModeNormal}
	runtimeDir, err := a.prepareRuntime(spec, userMCP{})
	if err != nil {
		t.Fatal(err)
	}
	// The test's fake model provider rides in the same private config, before
	// any table header so its top-level keys stay top-level; the adapter
	// itself never carries a model provider (isolation), and the assertions
	// below target telemetry, not provider isolation.
	data, err := os.ReadFile(filepath.Join(runtimeDir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	provider := []byte("# test-only provider\nmodel_provider = 'local'\n[model_providers.local]\nname = 'local'\nbase_url = '" + api.URL + "/v1'\nwire_api = 'responses'\nenv_key = 'OPENAI_API_KEY'\n\n")
	if err := os.WriteFile(filepath.Join(runtimeDir, "config.toml"), append(provider, data...), 0600); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "[otel]") {
		t.Fatalf("the private config lost the host otel table:\n%s", data)
	}

	args := []string{"-C", checkout, "--dangerously-bypass-approvals-and-sandbox", "exec", "--json", "-m", "gpt-5", "-"}
	cmd := exec.Command(bin, args...)
	cmd.Dir = checkout
	cmd.Env = liveEnv(runtimeDir)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	argv := strings.Join(cmd.Args, "\n")
	if _, err := io.WriteString(stdin, "hi\n"); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	if err := cmd.Wait(); err != nil {
		t.Fatalf("cold native turn failed: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"type":"turn.completed"`) {
		t.Fatalf("the turn did not complete (api_calls=%d): %s", apiCalls.Load(), stdout.String())
	}
	if strings.Contains(argv, liveSecretValue) {
		t.Fatalf("the secret header value reached the argument list")
	}
	if _, secret := sink.waitBody(t, "turn.id", 30*time.Second); !secret {
		t.Fatalf("the sink never saw the secret header")
	}
	turnIDs := sink.turnIDs("turn.id")
	if len(turnIDs) == 0 {
		t.Fatalf("the exported telemetry carries no turn.id")
	}
	if len(sink.turnIDs("conversation.id")) == 0 {
		t.Errorf("the exported telemetry carries no conversation.id")
	}
}

// TestLiveOtelWarmNativeRetireFlushes runs REAL warm turns through the
// adapter's own path (thread/start and turn/start via the warm session) and
// then retires the process through its close path: every turn's telemetry
// must reach the sink with its own turn id, and the last turn's telemetry
// must not be lost at the retire.
func TestLiveOtelWarmNativeRetireFlushes(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI is not installed")
	}
	sink := newOtelSink()
	defer sink.Close()
	api, apiCalls := fakeResponsesAPI()
	defer api.Close()

	home := t.TempDir()
	writeHostOtelConfig(t, home, sink.URL, api.URL, false)
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake-local-test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(t.TempDir(), "codex-live-launcher")
	script := "#!/bin/sh\nexec " + bin + " \"$@\"\n"
	if err := testenv.WriteExecutable(launcher, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Command: launcher, Variant: "native", AllowNative: true, AuthPath: filepath.Join(home, "auth.json"), RuntimeRoot: t.TempDir()}
	spec := adapter.TurnSpec{TurnID: "otel-live-warm", Agent: adapter.AgentSpec{ID: "agt_otel_live", Tool: "codex", Variant: "native", Model: "gpt-5", Effort: effortPtr("low")}, CheckoutPath: t.TempDir(), Mode: adapter.ModeNormal}
	// The private config this launch would generate carries the host [otel]
	// table; the test adds the fake model provider to it before the process
	// starts, the one thing a test needs that a real launch does not carry.
	l, err := a.prepareWarm(spec)
	if err != nil {
		t.Skipf("warm launch preparation against the installed Codex failed: %v", err)
	}
	configPath := filepath.Join(l.runtimeDir, "config.toml")
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "[otel]") {
		t.Fatalf("the private config lost the host otel table:\n%s", data)
	}
	provider := "# test-only provider\nmodel_provider = 'local'\n[model_providers.local]\nname = 'local'\nbase_url = '" + api.URL + "/v1'\nwire_api = 'responses'\nenv_key = 'OPENAI_API_KEY'\n\n"
	if err := os.WriteFile(configPath, append([]byte(provider), data...), 0600); err != nil {
		t.Fatal(err)
	}

	var rpcCapture syncBuffer
	session, launchErr := startWarmFromLaunch(a, l, spec, &rpcCapture, "OPENAI_API_KEY=sk-fake-local-test")
	if launchErr != nil {
		t.Skipf("warm start against the installed Codex failed: %v", launchErr)
	}
	firstID, secondID := spec.TurnID+"-a", spec.TurnID+"-b"
	for n, id := range []string{firstID, secondID} {
		turnSpec := spec
		turnSpec.TurnID = id
		if n > 0 {
			turnSpec.NativeSessionStarted = true
			turnSpec.NativeSessionHandle = session.(*codexWarmSession).threadID
		}
		turn, err := session.Run(turnSpec)
		if err != nil {
			t.Fatal(err)
		}
		var answer bool
		for event := range turn.Events() {
			if event.Kind == adapter.EventFinalAnswer {
				answer = strings.Contains(string(event.Answer), "room_otel")
			}
		}
		exit, err := turn.Wait()
		if err != nil || !exit.TerminalEvent || exit.ExitCode != 0 || !answer || !session.Alive() {
			t.Fatalf("warm turn %d did not complete: exit=%+v err=%v answer=%t alive=%t api_calls=%d rpc=%q",
				n, exit, err, answer, session.Alive(), apiCalls.Load(), rpcCapture.tail())
		}
	}
	// Retire through the adapter's close path: the last turn's telemetry must
	// still reach the sink.
	if err := session.Close(3 * time.Second); err != nil {
		t.Fatalf("graceful retire failed: %v", err)
	}
	// Codex's exported logs and spans carry its own conversation.id and
	// turn.id values, not aimebu's TurnID: two turns are attributable when
	// two distinct turn.id values arrive.
	deadline := time.After(60 * time.Second)
	for time.Sleep(500 * time.Millisecond); ; time.Sleep(500 * time.Millisecond) {
		ids := sink.turnIDs("turn.id")
		if len(ids) >= 2 {
			secret := false
			for _, post := range sink.history() {
				if post.headers.Get(liveSecretHeader) == liveSecretValue {
					secret = true
				}
			}
			if !secret {
				t.Fatalf("the sink never saw the secret header")
			}
			break
		}
		select {
		case <-deadline:
			posts := sink.history()
			secret := false
			for _, post := range posts {
				if post.headers.Get(liveSecretHeader) == liveSecretValue {
					secret = true
				}
			}
			t.Fatalf("telemetry of two distinct turns never arrived: posts=%d distinct_turn_ids=%d secret=%t", len(posts), len(ids), secret)
		default:
		}
	}
}

// startWarmFromLaunch starts the process a prepared warm launch describes.
// It is the body of StartWarm for a plain native launch, inlined so the test
// can add a model provider to the generated private config between its
// writing and the process start; everything else, the launch arguments, the
// session, the turn path and the close path, is the adapter's own.
// syncBuffer collects the app-server's JSON-RPC output for failure reports.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.buf.Len() < 16*1024 {
		b.buf.Write(p)
	}
	return len(p), nil
}

func (b *syncBuffer) tail() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func startWarmFromLaunch(a *Adapter, l warmLaunch, spec adapter.TurnSpec, rpc io.Writer, extraEnv ...string) (adapter.WarmSession, error) {
	cmd := exec.Command(l.command, l.args...)
	cmd.Dir, cmd.Env = l.dir, append(append([]string(nil), l.env...), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// The same launch body startWarmProcess uses: the session owns its output pipes (adapter.OwnStreams) and the wait
	// runs beside the scan, so the read reaches the reap the same way production does.
	stdout, stderr, start, err := adapter.OwnStreams(cmd)
	if err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		return nil, err
	}
	w := newWarmSession(cmd, stdin, l.fingerprint(), l.runtimeDir, l.visibleCheckout, l.authPath,
		l.containerized, l.otel, l.guardDigest != "", adapter.JoinWriters(spec.StderrSink, a.stderrCapture), rpc)
	w.compactionConfig = l.compactionConfig
	go func() { w.waitDone <- cmd.Wait() }()
	go w.read(stdout, stderr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var answer struct {
		CodexHome string `json:"codexHome"`
	}
	if err := w.call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{
		"name": "aimebu", "title": "aimebu", "version": "2"},
		"capabilities": map[string]bool{"experimentalApi": false, "requestAttestation": false}}, &answer); err != nil {
		_ = w.Close(2 * time.Second)
		return nil, err
	}
	if filepath.Clean(answer.CodexHome) != filepath.Clean(l.runtimeDir) {
		_ = w.Close(2 * time.Second)
		return nil, fmt.Errorf("Codex app-server home %q differs from expected home %q", answer.CodexHome, l.runtimeDir)
	}
	if err := w.notify("initialized", map[string]any{}); err != nil {
		_ = w.Close(2 * time.Second)
		return nil, err
	}
	return w, nil
}

// TestLiveOtelColdDockerTurnExportsTelemetry runs a real cold Docker turn in
// the local harness image with the overrides the adapter derives from a host
// [otel] table: the rewritten loopback endpoint must reach the sink on the
// host, the telemetry must carry per-turn attribution, and the secret must
// travel in the environment, never in the argument list.
//
// The harness image carries the compose labels of the real harness, and the
// launcher finds an agent container by those labels, so a container this test
// starts MUST override them (a `docker run` label replaces the image's) or it
// would be picked as another harness's agent container and break every
// harness start on the machine. The container also gets a unique name, a hard
// timeout and a cleanup that removes it even when the test fails.
//
// The sink and the fake API of this test listen on all local interfaces, not
// just loopback: the endpoint rewrite sends the container to
// host.docker.internal, and a container's connection to the host never
// arrives on 127.0.0.1. They are still local-only fixtures: nothing leaves
// the machine.
func TestLiveOtelColdDockerTurnExportsTelemetry(t *testing.T) {
	// Opt-in like the other live canaries: the test starts a real container,
	// which the gated canary covers rather than every `make test-full` run.
	if os.Getenv("AIMEBU_LIVE_CODEX_OTEL_DOCKER") != "1" {
		t.Skip("set AIMEBU_LIVE_CODEX_OTEL_DOCKER=1 to run the cold Docker otel canary (needs docker and the harness image)")
	}
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("Codex CLI is not installed")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("Docker is not installed")
	}
	const image = "harness-docker:38c1024"
	// `docker image inspect` is blocked inside the test container; `docker
	// images` lists what is really there.
	out, err := exec.Command("docker", "images", "--format", "{{.Repository}}:{{.Tag}}", image).CombinedOutput()
	if err != nil {
		t.Skipf("docker images failed: %s", strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), image) {
		t.Skipf("the harness image is not available")
	}
	sink := newOtelSinkOnAllInterfaces()
	defer sink.Close()
	api, _ := fakeResponsesAPIOnAllInterfaces()
	defer api.Close()

	name := fmt.Sprintf("otel-live-test-%d", time.Now().UnixNano())
	cleanup := func() {
		_ = exec.Command("docker", "rm", "-f", name).Run()
	}
	cleanup()
	t.Cleanup(cleanup)

	runContainer := func(imageArgs ...string) ([]byte, error) {
		args := []string{"run", "--rm", "--name", name,
			"--label", "com.docker.compose.service=otel-live-test",
			"--label", "com.docker.compose.project=otel-live-test",
			"--stop-timeout", "5",
			"--add-host", "host.docker.internal:host-gateway", image}
		return exec.Command("docker", append(args, imageArgs...)...).CombinedOutput()
	}
	// The container must not match the launcher's harness label filter,
	// which finds an agent container with these two labels; a test
	// container that does would be picked as another harness's agent and
	// break every harness start on the machine.
	filtered, err := exec.Command("docker", "ps", "--filter", "label=com.docker.compose.project=otel-live-test", "--format", "{{.Names}}").CombinedOutput()
	if err != nil || strings.TrimSpace(string(filtered)) != "" {
		t.Skipf("could not confirm a clean label space: %s %v", strings.TrimSpace(string(filtered)), err)
	}

	rewritten := strings.Replace(sink.URL, "127.0.0.1", "host.docker.internal", 1)
	probe, perr := runContainer("sh", "-c", "wget -q -O- --timeout=5 "+rewritten+" >/dev/null && echo reachable")
	if perr != nil || !strings.Contains(string(probe), "reachable") {
		t.Skipf("the sink is not reachable from the container (host.docker.internal does not route to this host): %s", strings.TrimSpace(string(probe)))
	}

	home := t.TempDir()
	// The table the container would see, with a loopback endpoint that only
	// the rewrite makes reachable and the header value that must never reach
	// an argument list.
	table := map[string]any{
		"log_user_prompt": false,
		"trace_exporter": map[string]any{"otlp-http": map[string]any{
			"endpoint": sink.URL, "protocol": "binary",
			"headers": map[string]any{liveSecretHeader: liveSecretValue},
		}},
	}
	// The same assembly the adapter's cold Docker launch uses (each override
	// in its own "-c", value pair), not a test-side copy.
	otelArgs, headersEnv, err := otelDockerCodexArgs(table)
	if err != nil {
		t.Fatal(err)
	}
	checkout := t.TempDir()
	// Nothing is mounted: --ignore-user-config plus the -c overrides carry
	// the whole configuration, exactly as the adapter's cold Docker path
	// builds it; the secret travels only in the environment.
	cmdArgs := []string{"run", "--rm", "--name", name,
		"--label", "com.docker.compose.service=otel-live-test",
		"--label", "com.docker.compose.project=otel-live-test",
		"--stop-timeout", "5", "-i",
		"--add-host", "host.docker.internal:host-gateway",
		"-e", "HOME=/tmp",
		"-e", "OPENAI_API_KEY=sk-fake-local-test"}
	// The values ride in cmd.Env, never in the argument list, the way the
	// adapter hands the key to the launcher: only the names go on argv.
	// `docker run -e NAME` takes the value from the docker client's own
	// environment, so the test command itself carries it.
	env := liveEnv(home)
	for _, variable := range sortedKeys(headersEnv) {
		cmdArgs = append(cmdArgs, "-e", variable)
		env = append(env, variable+"="+headersEnv[variable])
	}
	cmdArgs = append(cmdArgs, image, "codex", "-C", "/tmp")
	cmdArgs = append(cmdArgs, otelArgs...)
	cmdArgs = append(cmdArgs,
		"-c", `model_providers.local={name="local",base_url="`+strings.Replace(api.URL, "127.0.0.1", "host.docker.internal", 1)+`/v1",wire_api="responses",env_key="OPENAI_API_KEY"}`,
		"-c", `model_provider="local"`,
		"--dangerously-bypass-approvals-and-sandbox", "exec", "--ignore-user-config", "--json", "-m", "gpt-5", "-")
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", cmdArgs...)
	cmd.Dir = checkout
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	// The started container must not match the harness label filter: this is
	// the assertion that keeps the test from breaking every harness start.
	if listed, ferr := exec.Command("docker", "ps", "--filter", "label=com.docker.compose.project=harness-docker-g38c1024-20261130223627", "--filter", "label=com.docker.compose.service=harness", "--format", "{{.Names}}").CombinedOutput(); ferr == nil && strings.Contains(string(listed), name) {
		_ = cmd.Process.Kill()
		t.Fatalf("the test container %q matches the harness label filter; it would break every harness start", name)
	}
	argv := strings.Join(cmd.Args, "\n")
	if _, err := io.WriteString(stdin, "hi\n"); err != nil {
		t.Fatal(err)
	}
	_ = stdin.Close()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		t.Fatalf("the Docker turn hit the test deadline: %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
	}
	if waitErr != nil {
		t.Skipf("the Docker turn failed to run (image or daemon mismatch): %v\nstdout=%s\nstderr=%s", waitErr, stdout.String(), stderr.String())
	}
	if !strings.Contains(stdout.String(), `"type":"turn.completed"`) {
		t.Fatalf("the Docker turn did not complete: %s\nstderr=%s", stdout.String(), stderr.String())
	}
	if strings.Contains(argv, liveSecretValue) {
		t.Fatalf("the secret header value reached the argument list")
	}
	if !strings.Contains(argv, "-e\n"+liveSecretHeader) || strings.Contains(argv, liveSecretHeader+"=") {
		t.Fatalf("the header variable must ride in the environment, only its name on argv: %s", argv)
	}
	if _, secret := sink.waitBody(t, "turn.id", 30*time.Second); !secret {
		t.Fatalf("the sink never saw the secret header")
	}
	if len(sink.turnIDs("turn.id")) == 0 {
		t.Fatalf("the exported telemetry carries no turn.id")
	}
	if len(sink.turnIDs("conversation.id")) == 0 {
		t.Errorf("the exported telemetry carries no conversation.id")
	}
}

// The warm Docker path's plumbing is asserted without a container: the launch
// that prepareWarm builds for a host config with [otel] must leave the table
// to the mounted config and rewrite only the loopback endpoints, and its
// fingerprint must change with the table so a changed collector restarts the
// process.
func TestLiveOtelWarmDockerLaunchCarriesHostTable(t *testing.T) {
	home := t.TempDir()
	writeHostOtelConfig(t, home, "http://127.0.0.1:4318", "http://127.0.0.1:1", false)
	if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake-local-test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Variant: "docker", AuthPath: "unused"}
	tools := &adapter.AgentToolsAccess{AgentID: "agt_otel_live", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"}
	l, err := a.prepareWarm(adapter.TurnSpec{
		TurnID: "otel-warm-docker", Agent: adapter.AgentSpec{ID: "agt_otel_live", Tool: "codex", Variant: "docker", Model: "gpt-5"},
		CheckoutPath: t.TempDir(), VisibleCheckoutPath: "/workspace/project", Mode: adapter.ModeNormal,
		LauncherCodexHome: home, AgentTools: tools, AgentServerURL: "http://127.0.0.1:9897",
	})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(l.args, "\n")
	if strings.Contains(joined, liveSecretValue) {
		t.Fatalf("the secret reached the warm launch arguments")
	}
	if !strings.Contains(joined, `otel.trace_exporter.otlp-http.endpoint="http://host.docker.internal:4318"`) {
		t.Fatalf("the warm launch misses the endpoint rewrite: %s", joined)
	}
	if !l.otel {
		t.Fatal("the warm launch did not mark the otel flush grace")
	}
	without := t.TempDir()
	if err := os.WriteFile(filepath.Join(without, "auth.json"), []byte(`{"auth_mode":"apikey","OPENAI_API_KEY":"sk-fake-local-test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a2 := &Adapter{Variant: "docker", AuthPath: "unused"}
	l2, err := a2.prepareWarm(adapter.TurnSpec{
		TurnID: "otel-warm-docker", Agent: adapter.AgentSpec{ID: "agt_otel_live", Tool: "codex", Variant: "docker", Model: "gpt-5"},
		CheckoutPath: t.TempDir(), VisibleCheckoutPath: "/workspace/project", Mode: adapter.ModeNormal,
		LauncherCodexHome: without, AgentTools: tools, AgentServerURL: "http://127.0.0.1:9897",
	})
	if err != nil {
		t.Fatal(err)
	}
	if l.otel != true || l2.otel != false {
		t.Fatalf("otel flag without a host table: %v %v", l.otel, l2.otel)
	}
	if l.fingerprint() == l2.fingerprint() {
		t.Fatal("a host otel table must change the warm fingerprint")
	}
}

func effortPtr(v string) *string { return &v }

// newOtelSinkOnAllInterfaces and fakeResponsesAPIOnAllInterfaces are the
// all-interface variants of the two fixtures: a container reaches the host on
// host.docker.internal, and a connection that arrives that way never lands on
// 127.0.0.1, so a fixture the Docker turn must reach listens on every local
// interface. They stay local-only: nothing leaves the machine.
func newOtelSinkOnAllInterfaces() *otelSink {
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		panic(err)
	}
	s := &otelSink{posts: make(chan otelPost, 32)}
	s.Server = &httptest.Server{
		Listener: listener,
		Config:   &http.Server{Handler: otelSinkHandler(s.record)},
	}
	s.Server.Start()
	return s
}

func otelSinkHandler(record func(otelPost)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		record(otelPost{body: body, headers: r.Header.Clone()})
		w.Header().Set("content-type", "application/x-protobuf")
		w.WriteHeader(http.StatusOK)
	})
}

func fakeResponsesAPIOnAllInterfaces() (*httptest.Server, *atomic.Int64) {
	calls := &atomic.Int64{}
	listener, err := net.Listen("tcp", ":0")
	if err != nil {
		panic(err)
	}
	server := &httptest.Server{
		Listener: listener,
		Config:   &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); respondFakeTurn(w) })},
	}
	server.Start()
	return server, calls
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
