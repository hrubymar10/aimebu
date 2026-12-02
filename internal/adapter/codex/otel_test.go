package codex

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestOtelDockerArgsCarriesHostTable(t *testing.T) {
	table := map[string]any{
		"log_user_prompt": true,
		"trace_exporter": map[string]any{
			"otlp-http": map[string]any{
				"endpoint": "http://127.0.0.1:4318",
				"protocol": "binary",
				"headers":  map[string]any{"Authorization": "Bearer super-secret"},
			},
		},
		"metrics_exporter": "statsig",
	}
	args, headersEnv, err := otelDockerCodexArgs(table)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\n")
	for _, want := range []string{
		`otel.log_user_prompt=true`,
		`otel.trace_exporter.otlp-http.endpoint="http://host.docker.internal:4318"`,
		`otel.trace_exporter.otlp-http.protocol="binary"`,
		`otel.metrics_exporter="statsig"`,
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing override %q in %s", want, joined)
		}
	}
	// Each override rides in its own "-c", value pair: a bare value would be
	// a positional argument Codex cannot read.
	for _, override := range []string{"otel.log_user_prompt=true", `otel.trace_exporter.otlp-http.endpoint="http://host.docker.internal:4318"`, `otel.metrics_exporter="statsig"`} {
		if !strings.Contains(joined, "\n-c\n"+override+"\n") && !strings.HasPrefix(joined, "-c\n"+override+"\n") {
			t.Errorf("override %q is not preceded by -c in %s", override, joined)
		}
	}
	if strings.Contains(joined, "super-secret") {
		t.Errorf("a header value reached the argument list: %s", joined)
	}
	if headersEnv["OTEL_EXPORTER_OTLP_TRACES_HEADERS"] != "Authorization=Bearer super-secret" {
		t.Fatalf("trace headers env = %q", headersEnv)
	}
	if len(headersEnv) != 1 {
		t.Fatalf("metrics exporter has no headers and must set none: %q", headersEnv)
	}
}

func TestOtelDockerArgsRefusesUncarryableKeys(t *testing.T) {
	if _, _, err := otelDockerCodexArgs(map[string]any{"has.dot": true}); err == nil {
		t.Fatal("a key with a dot must not be carried")
	}
	if _, _, err := otelDockerCodexArgs(map[string]any{"span_attributes": map[string]any{"nested": []string{"a"}}}); err == nil {
		t.Fatal("an array value must not be carried")
	}
	// A scalar headers value would reach the argument list through the leaf
	// path: refused, so the whole table is carried not at all.
	scalar := map[string]any{"trace_exporter": map[string]any{
		"otlp-http": map[string]any{
			"endpoint": "http://127.0.0.1:4318", "protocol": "binary",
			"headers": liveSecretHeader + "=" + liveSecretValue,
		}}}
	if _, _, err := otelDockerCodexArgs(scalar); err == nil {
		t.Fatal("a scalar headers value must not be carried")
	}
	// A comma in a header value would split the name=value list.
	comma := map[string]any{"trace_exporter": map[string]any{
		"otlp-http": map[string]any{
			"endpoint": "http://127.0.0.1:4318", "protocol": "binary",
			"headers": map[string]any{"X-A": "a,b"}}}}
	if _, _, err := otelDockerCodexArgs(comma); err == nil {
		t.Fatal("a header value with a comma must not be carried")
	}
	// The legacy exporter field has no signal of its own: headers under it
	// cannot be attributed to a collector, so the table is not carried.
	legacy := map[string]any{"exporter": map[string]any{
		"otlp-http": map[string]any{
			"endpoint": "http://127.0.0.1:4318", "protocol": "binary",
			"headers": map[string]any{"X-A": "b"}}}}
	if _, _, err := otelDockerCodexArgs(legacy); err == nil {
		t.Fatal("headers under the legacy exporter field must not be carried")
	}
}

// Unlike a config.toml, which Codex reads with a warning and defaults, an
// invalid -c value kills the process at startup: an exporter value the
// installed Codex does not know must not be carried.
func TestOtelDockerArgsRefusesUnknownExporterValues(t *testing.T) {
	for name, table := range map[string]map[string]any{
		"scalar":          {"trace_exporter": "bogus"},
		"variant":         {"metrics_exporter": map[string]any{"bogus": map[string]any{}}},
		"no-endpoint":     {"trace_exporter": map[string]any{"otlp-http": map[string]any{"protocol": "binary"}}},
		"no-protocol":     {"trace_exporter": map[string]any{"otlp-http": map[string]any{"endpoint": "http://127.0.0.1:4318"}}},
		"bad-protocol":    {"trace_exporter": map[string]any{"otlp-http": map[string]any{"endpoint": "http://127.0.0.1:4318", "protocol": "bogus"}}},
		"header-not-text": {"exporter": map[string]any{"otlp-http": map[string]any{"endpoint": "http://127.0.0.1:4318", "protocol": "binary", "headers": map[string]any{"X-A": 5}}}},
	} {
		if _, _, err := otelDockerCodexArgs(table); err == nil {
			t.Errorf("%s: an exporter value Codex would refuse must not be carried", name)
		}
	}
	ok := map[string]any{
		"trace_exporter":   map[string]any{"otlp-http": map[string]any{"endpoint": "http://127.0.0.1:4318", "protocol": "json"}},
		"metrics_exporter": "statsig",
		"exporter":         map[string]any{"statsig": nil},
		"bogus_unknown":    true,
	}
	if _, _, err := otelDockerCodexArgs(ok); err != nil {
		t.Fatalf("a table Codex accepts must be carried: %v", err)
	}
}

func TestOtelWarmDockerArgsRewritesOnlyEndpoints(t *testing.T) {
	table := map[string]any{
		"log_user_prompt": true,
		"trace_exporter": map[string]any{
			"otlp-http": map[string]any{
				"endpoint": "http://127.0.0.1:4318",
				"headers":  map[string]any{"Authorization": "Bearer super-secret"},
			},
		},
	}
	args, err := otelWarmDockerArgs(table)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, "\n")
	if joined != `otel.trace_exporter.otlp-http.endpoint="http://host.docker.internal:4318"` {
		t.Fatalf("warm docker overrides = %q", joined)
	}
	remote := map[string]any{"trace_exporter": map[string]any{"otlp-http": map[string]any{"endpoint": "https://collector.example.com/v1/traces"}}}
	if args, err = otelWarmDockerArgs(remote); err != nil || len(args) != 0 {
		t.Fatalf("a remote endpoint must not be overridden: %q %v", args, err)
	}
}

func TestOtelHeadersEnv(t *testing.T) {
	got := otelHeadersEnv(map[string]any{"Authorization": "Bearer k", "X-Other": "v"})
	if got != "Authorization=Bearer k,X-Other=v" {
		t.Fatalf("headers env = %q", got)
	}
	if otelHeadersEnv(nil) != "" || otelHeadersEnv(map[string]any{"X-Num": 5}) != "" {
		t.Fatal("empty or non-string headers must give no env value")
	}
}

// Each exporter's headers reach only that signal's collector: the trace
// exporter's headers go to OTEL_EXPORTER_OTLP_TRACES_HEADERS, the metrics
// exporter's to _METRICS_HEADERS (verified against the installed Codex).
func TestOtelDockerArgsSplitsHeadersPerSignal(t *testing.T) {
	table := map[string]any{
		"trace_exporter": map[string]any{"otlp-http": map[string]any{
			"endpoint": "http://127.0.0.1:4318", "protocol": "binary",
			"headers": map[string]any{"Authorization": "Bearer trace-secret"}}},
		"metrics_exporter": map[string]any{"otlp-http": map[string]any{
			"endpoint": "http://127.0.0.1:4319", "protocol": "binary",
			"headers": map[string]any{"Authorization": "Bearer metrics-secret"}}},
	}
	_, headersEnv, err := otelDockerCodexArgs(table)
	if err != nil {
		t.Fatal(err)
	}
	if headersEnv["OTEL_EXPORTER_OTLP_TRACES_HEADERS"] != "Authorization=Bearer trace-secret" {
		t.Fatalf("trace headers = %q", headersEnv)
	}
	if headersEnv["OTEL_EXPORTER_OTLP_METRICS_HEADERS"] != "Authorization=Bearer metrics-secret" {
		t.Fatalf("metrics headers = %q", headersEnv)
	}
}

func TestOtelVisibleEndpoint(t *testing.T) {
	for _, want := range []struct{ in, out string }{
		{"http://127.0.0.1:4318", "http://host.docker.internal:4318"},
		{"http://localhost:4318/v1/traces", "http://host.docker.internal:4318/v1/traces"},
		{"http://[::1]:4318", "http://host.docker.internal:4318"},
		{"https://collector.example.com", "https://collector.example.com"},
		{"not a url", "not a url"},
	} {
		if got := otelVisibleEndpoint(want.in); got != want.out {
			t.Errorf("otelVisibleEndpoint(%q) = %q, want %q", want.in, got, want.out)
		}
	}
}

func TestOtelNativeFragment(t *testing.T) {
	fragment, err := otelTOMLFragment(map[string]any{"log_user_prompt": true})
	if err != nil {
		t.Fatal(err)
	}
	if fragment != "[otel]\nlog_user_prompt = true\n" {
		t.Fatalf("fragment = %q", fragment)
	}
	if fragment, err = otelTOMLFragment(map[string]any{}); err != nil || fragment != "" {
		t.Fatalf("empty table fragment = %q %v", fragment, err)
	}
}

// The table a turn carries comes from the home its kind knows: the launcher
// reported home for Docker, the native login's home otherwise.
func TestOtelHostConfigPath(t *testing.T) {
	docker := &Adapter{Variant: "docker"}
	if table := readOtelTable("/nonexistent/home/config.toml"); table != nil {
		t.Fatalf("a missing file must carry nothing: %v", table)
	}
	table, ok := docker.otelForTurn(adapter.TurnSpec{LauncherCodexHome: ""})
	if ok || table != nil {
		t.Fatalf("a Docker turn without a reported home must carry nothing: %v %v", table, ok)
	}
	native := &Adapter{Variant: "native", AuthPath: ""}
	if _, ok := native.otelForTurn(adapter.TurnSpec{}); ok {
		t.Fatal("a native turn without an auth path must carry nothing")
	}
}

// A native turn runs with a private CODEX_HOME, so the person's [otel] table
// must be copied into the generated config.toml, cold and warm alike.
func TestOtelNativePrivateConfigCarriesHostTable(t *testing.T) {
	home := t.TempDir()
	auth := filepath.Join(home, "auth.json")
	if err := os.WriteFile(auth, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[otel]\nlog_user_prompt = true\n\n[otel.trace_exporter.otlp-http]\nendpoint = 'http://127.0.0.1:4318'\nprotocol = 'binary'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	a := &Adapter{Variant: "native", AuthPath: auth, RuntimeRoot: t.TempDir()}
	spec := adapter.TurnSpec{TurnID: "otel-native", Agent: adapter.AgentSpec{ID: "agt_otel", Model: "gpt-6-sol"}, Mode: adapter.ModeNormal}
	dir, err := a.prepareRuntime(spec, userMCP{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[otel]", "log_user_prompt = true", "[otel.trace_exporter.otlp-http]", "endpoint = 'http://127.0.0.1:4318'"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("private config misses %q:\n%s", want, data)
		}
	}
	// A home without [otel] leaves the private config without telemetry settings.
	other := t.TempDir()
	otherAuth := filepath.Join(other, "auth.json")
	if err := os.WriteFile(otherAuth, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	a2 := &Adapter{Variant: "native", AuthPath: otherAuth, RuntimeRoot: t.TempDir()}
	dir2, err := a2.prepareRuntime(spec, userMCP{})
	if err != nil {
		t.Fatal(err)
	}
	data2, err := os.ReadFile(filepath.Join(dir2, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data2), "[otel]") {
		t.Fatalf("private config invented telemetry settings:\n%s", data2)
	}
}

// The Docker warm path must carry a host [otel] table instead of refusing it,
// with loopback endpoints rewritten; a value that is not a table, or a key the
// command line cannot carry, still refuses the warm turn.
func TestWarmDockerCarriesHostOtel(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	spec := adapter.TurnSpec{LauncherCodexHome: home}
	path := filepath.Join(home, "config.toml")
	config := "[otel]\nlog_user_prompt = true\n\n[otel.trace_exporter.otlp-http]\nendpoint = 'http://127.0.0.1:4318'\nprotocol = 'binary'\n"
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	_, overrides, err := warmDockerConfig(spec)
	if err != nil {
		t.Fatalf("host otel config must not force the turn cold: %v", err)
	}
	joined := strings.Join(overrides, "\n")
	if !strings.Contains(joined, `otel.trace_exporter.otlp-http.endpoint="http://host.docker.internal:4318"`) {
		t.Fatalf("missing endpoint rewrite in %s", joined)
	}
	if strings.Contains(joined, "log_user_prompt") {
		t.Fatalf("warm docker must carry the table as written, not as overrides: %s", joined)
	}
	if err := os.WriteFile(path, []byte("otel = 'enabled'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := warmDockerConfig(spec); !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), `host config key "otel" is not a table`) {
		t.Fatalf("scalar otel value did not force cold mode: %v", err)
	}
	if err := os.WriteFile(path, []byte("[otel]\n'has.dot' = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := warmDockerConfig(spec); !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), "cannot be given to a container safely") {
		t.Fatalf("uncarryable otel key did not force cold mode: %v", err)
	}
}

// A cold Docker turn runs --ignore-user-config, so the host [otel] table is
// rebuilt as -c overrides and the header values travel in the forwarded
// OTEL_EXPORTER_OTLP_HEADERS variable: never in the argument list, which ps
// shows to every local user.
func TestOtelColdDockerLaunchCarriesHostTable(t *testing.T) {
	for _, tc := range []struct {
		name          string
		mode          adapter.Mode
		agentTools    bool
		wantKeyEnv    bool
		wantMCPServer bool
	}{
		{name: "normal", mode: adapter.ModeNormal, agentTools: true, wantKeyEnv: true, wantMCPServer: true},
		// A correction turn is read-only, but its telemetry is the person's
		// all the same: the collector sees every turn kind (docs/adapter.md).
		{name: "correction", mode: adapter.ModeCorrection, agentTools: false, wantKeyEnv: false, wantMCPServer: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			home := filepath.Join(root, "codexhome")
			if err := os.MkdirAll(home, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[otel]\nlog_user_prompt = false\n\n[otel.trace_exporter.otlp-http]\nendpoint = 'http://127.0.0.1:4318'\nprotocol = 'binary'\nheaders = { "+liveSecretHeader+" = '"+liveSecretValue+"' }\n"), 0600); err != nil {
				t.Fatal(err)
			}
			var config *adapter.AgentToolsAccess
			if tc.agentTools {
				config = &adapter.AgentToolsAccess{AgentID: "agt_test", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"}
			}
			path := filepath.Join(root, "codex-docker")
			argsPath, envPath := filepath.Join(root, "args"), filepath.Join(root, "env")
			script := "#!/bin/sh\nprintf '%s\\n' \"$AIMEBU_AGENT_KEY\" \"$HARNESS_DOCKER_FORWARD_ENV\" \"OTEL_EXPORTER_OTLP_TRACES_HEADERS=$OTEL_EXPORTER_OTLP_TRACES_HEADERS\" > " + envPath + "\nprintf '%s\\n' \"$CODEX_LAUNCH_FLAGS\" \"$@\" > " + argsPath + "\ncat >/dev/null\nprintf '%s\\n' '{\"type\":\"thread.started\",\"thread_id\":\"thread-1\"}' '{\"type\":\"item.completed\",\"item\":{\"type\":\"agent_message\",\"text\":\"{\\\"messages\\\":[]}\"}}' '{\"type\":\"turn.completed\"}'\n"
			if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			a := &Adapter{Command: path, Variant: "docker"}
			spec := adapter.TurnSpec{TurnID: "otel-docker", Agent: adapter.AgentSpec{ID: "agt_test", Tool: "codex", Variant: "docker", Model: "gpt-6-sol"}, CheckoutPath: root, VisibleCheckoutPath: "/workspace/project", Mode: tc.mode, AgentTools: config, LauncherCodexHome: home, NotesJSON: json.RawMessage(`[]`)}
			turn, err := a.Start(context.Background(), spec)
			if err != nil {
				t.Fatal(err)
			}
			for range turn.Events() {
			}
			if _, err := turn.Wait(); err != nil {
				t.Fatalf("turn wait: %v", err)
			}
			args, err := os.ReadFile(argsPath)
			if err != nil {
				t.Fatal(err)
			}
			joined := string(args)
			for _, want := range []string{
				`otel.trace_exporter.otlp-http.endpoint="http://host.docker.internal:4318"`,
				`otel.trace_exporter.otlp-http.protocol="binary"`,
				"otel.log_user_prompt=false",
			} {
				if !strings.Contains(joined, want) {
					t.Fatalf("missing %q in %q", want, joined)
				}
			}
			// Each otel override must be preceded by -c in the assembled launch
			// arguments (the assembly Adapter.Start builds, not a test-side copy).
			for _, override := range []string{"otel.trace_exporter.otlp-http.endpoint=\"http://host.docker.internal:4318\"", "otel.trace_exporter.otlp-http.protocol=\"binary\"", "otel.log_user_prompt=false"} {
				if !strings.Contains(joined, "\n-c\n"+override+"\n") && !strings.HasPrefix(joined, "-c\n"+override+"\n") {
					t.Fatalf("override %q is not preceded by -c in %q", override, joined)
				}
			}
			if strings.Contains(joined, liveSecretValue) {
				t.Fatalf("the otel header value is in the argument list, which ps shows to every local user: %q", joined)
			}
			// The read-only modes get no MCP wiring of their own; only the mode
			// decides that, never the otel carry.
			if tc.wantMCPServer != strings.Contains(joined, "mcp_servers.aimebu_docker=") {
				t.Fatalf("mcp_servers.aimebu_docker presence %t does not match the mode %s: %q", tc.wantMCPServer, tc.mode, joined)
			}
			env, err := os.ReadFile(envPath)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(env), "OTEL_EXPORTER_OTLP_TRACES_HEADERS="+liveSecretHeader+"="+liveSecretValue) {
				t.Fatalf("the otel headers must travel in the trace signal's variable: %q", env)
			}
			if tc.wantKeyEnv != strings.Contains(string(env), "AIMEBU_AGENT_KEY") {
				t.Fatalf("AIMEBU_AGENT_KEY presence %t does not match the mode %s: %q", tc.wantKeyEnv, tc.mode, env)
			}
		})
	}
}
