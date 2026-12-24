package codex

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

type dockerWarningTransport struct{ events []*sentry.Event }

func (*dockerWarningTransport) Configure(sentry.ClientOptions)        {}
func (*dockerWarningTransport) Flush(time.Duration) bool              { return true }
func (*dockerWarningTransport) FlushWithContext(context.Context) bool { return true }
func (*dockerWarningTransport) Close()                                {}
func (t *dockerWarningTransport) SendEvent(event *sentry.Event)       { t.events = append(t.events, event) }

// ConfigReadResponse's Config definition is Codex 0.169's published config
// surface. Every field that can affect a turn must be denied or overridden;
// new fields remain warm-compatible at runtime but produce an unknown warning.
func TestWarmDockerSchemaConfigKeysClassified(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "config-read-0.169.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Version string   `json:"codex_version"`
		Schema  string   `json:"schema"`
		Keys    []string `json:"keys"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.Version != "0.169.0" || fixture.Schema != "ConfigReadResponse.Config" || len(fixture.Keys) == 0 {
		t.Fatalf("invalid pinned Codex schema fixture: %+v", fixture)
	}
	expected := fixture.Keys
	for _, key := range expected {
		if !warmDockerKnownAllowedKeys[key] && !warmDockerDenyKeys[key] && key != "model_reasoning_effort" {
			t.Errorf("Codex schema key %q has no warm classification", key)
		}
	}
	bin, err := exec.LookPath("codex")
	if err != nil {
		return // the pinned fixture was still checked above
	}
	home := t.TempDir()
	out := filepath.Join(t.TempDir(), "schema")
	cmd := exec.Command(bin, "app-server", "generate-json-schema", "--out", out)
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generate Codex schema: %v: %s", err, output)
	}
	data, err = os.ReadFile(filepath.Join(out, "v2", "ConfigReadResponse.json"))
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Definitions map[string]struct {
			Properties map[string]json.RawMessage `json:"properties"`
		} `json:"definitions"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, 0, len(schema.Definitions["Config"].Properties))
	for key := range schema.Definitions["Config"].Properties {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	pinned := make(map[string]bool, len(expected))
	for _, key := range expected {
		pinned[key] = true
	}
	for _, key := range keys {
		if !warmDockerKnownAllowedKeys[key] && !warmDockerDenyKeys[key] && !warmDockerFileStores[key] && key != "model_reasoning_effort" && key != "features" && key != "plugins" && key != "mcp_servers" {
			t.Errorf("Codex schema added an unclassified key %q", key)
		}
		delete(pinned, key)
	}
	if len(pinned) > 0 {
		t.Logf("installed Codex omits %d keys from the 0.169 schema: %v", len(pinned), pinned)
	}
}

func TestWarmDockerOtherKnownConfigKeysStayCold(t *testing.T) {
	for _, key := range []string{"openai_base_url", "default_permissions", "permissions", "agents", "skills", "hooks", "include_environment_context", "include_apps_instructions", "model_catalog_json", "plan_mode_reasoning_effort", "show_raw_agent_reasoning", "tool_output_token_limit"} {
		t.Run(key, func(t *testing.T) {
			home := t.TempDir()
			if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(key+" = true\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if _, _, err := warmDockerConfig(adapter.TurnSpec{LauncherCodexHome: home}); !errors.Is(err, adapter.ErrNoWarm) {
				t.Fatalf("host key %q must keep the Docker turn cold: %v", key, err)
			}
		})
	}
}

// The app-server ConfigReadResponse omits many config.toml inputs. This
// snapshot of ConfigToml fields from the Codex source keeps those inputs out
// of the unknown-key path, without requiring a particular installed version.
func TestWarmDockerConfigTomlFieldsClassified(t *testing.T) {
	for _, key := range strings.Fields(`
model daybreak review_model model_provider model_context_window model_auto_compact_token_limit
model_auto_compact_token_limit_scope model_post_turn_compact_threshold_percent approval_policy
approvals_reviewer auto_review browser_use computer_use shell_environment_policy allow_login_shell
allow_symlinked_codex_home sandbox_mode sandbox_workspace_write default_permissions permissions notify
instructions developer_instructions include_permissions_instructions include_apps_instructions
include_collaboration_mode_instructions include_environment_context include_environment_context_time
model_instructions_file compact_prompt forced_chatgpt_workspace_id forced_login_method
cli_auth_credentials_store mcp_servers mcp_enterprise_managed_auth mcp_oauth_credentials_store
mcp_oauth_callback_port mcp_oauth_callback_url mcp_optional_startup_grace_ms model_providers
project_doc_max_bytes project_doc_fallback_filenames tool_output_token_limit
background_terminal_max_timeout thread_unload_delay_secs js_repl_node_path js_repl_node_module_dirs
profile profiles history rollout_trace sqlite_home log_dir file_opener tui hide_agent_reasoning
show_raw_agent_reasoning model_reasoning_effort plan_mode_reasoning_effort model_reasoning_summary
model_verbosity model_catalog_json personality service_tier chatgpt_base_url apps_mcp_product_sku
responses responses_api_metadata orchestrator cloud openai_base_url audio
experimental_realtime_ws_base_url experimental_realtime_webrtc_call_base_url
experimental_realtime_ws_model realtime experimental_realtime_ws_backend_prompt
experimental_realtime_ws_startup_context experimental_realtime_start_instructions
experimental_thread_store_endpoint experimental_thread_store projects web_search tools
`) {
		if !warmDockerKnownAllowedKeys[key] && !warmDockerDenyKeys[key] && !warmDockerFileStores[key] && key != "model_reasoning_effort" && key != "features" && key != "plugins" && key != "mcp_servers" && !strings.HasPrefix(key, "experimental_") {
			t.Errorf("Codex ConfigToml field %q has no warm classification", key)
		}
	}
}

func TestWarmDockerDisablesUncarriedHostMCPServers(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	spec := adapter.TurnSpec{LauncherCodexHome: home}
	path := filepath.Join(home, "config.toml")
	if err := os.WriteFile(path, []byte("[mcp_servers.local]\ncommand = 'true'\n[mcp_servers.remote]\nurl = 'https://example.com/mcp'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	config, overrides, err := warmDockerConfig(spec)
	if err != nil || len(config) == 0 {
		t.Fatalf("Docker config %v", err)
	}
	all := strings.Join(overrides, "\n")
	if !strings.Contains(all, "mcp_servers.local.enabled=false") || !strings.Contains(all, "mcp_servers.remote={url=") {
		t.Fatalf("MCP overrides: %q", all)
	}
	if err := os.WriteFile(path, []byte("[mcp_servers.'has.dot']\ncommand = 'true'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := warmDockerConfig(spec); !errors.Is(err, adapter.ErrNoWarm) {
		t.Fatalf("unsafe name was allowed: %v", err)
	}
}

func TestWarmDockerDeclinesHostTurnOverrides(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	spec := adapter.TurnSpec{LauncherCodexHome: home}
	path := filepath.Join(home, "config.toml")
	for key, config := range map[string]string{
		"model_provider":           `model_provider = "custom"`,
		"developer_instructions":   `developer_instructions = "different instructions"`,
		"instructions_file":        `instructions_file = "/tmp/extra.md"`,
		"notify":                   `notify = ["echo", "turn"]`,
		"hide_agent_reasoning":     `hide_agent_reasoning = true`,
		"model_verbosity":          `model_verbosity = "high"`,
		"web_search":               `web_search = "live"`,
		"output_schema":            `output_schema = "/tmp/schema.json"`,
		"profile":                  `profile = "private"`,
		"model_providers":          `[model_providers.custom]` + "\nname = 'Custom'\nbase_url = 'https://example.com'\n",
		"approval_policy":          `model = 'gpt-6-sol'` + "\napproval_policy = 'never'\n",
		"sandbox_mode":             `sandbox_mode = 'danger-full-access'`,
		"sandbox_workspace_write":  `[sandbox_workspace_write]` + "\nnetwork_access = true\n",
		"shell_environment_policy": `[shell_environment_policy]` + "\ninherit = 'all'\n",
		"chatgpt_base_url":         `chatgpt_base_url = 'https://example.com'`,
		"profiles":                 `[profiles.dev]` + "\nmodel = 'gpt-6-sol'\n",
		"experimental_new_tool":    `experimental_new_tool = true`,
	} {
		if err := os.WriteFile(path, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		_, _, err := warmDockerConfig(spec)
		if !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), `host config key "`+key+`" changes turn behavior or isolation`) {
			t.Fatalf("host override %q did not force cold mode: %v", config, err)
		}
	}
	for key, config := range map[string]string{
		"features": "[features]\nunverified_feature = true\n",
	} {
		if err := os.WriteFile(path, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		_, _, err := warmDockerConfig(spec)
		if !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), `host feature "unverified_feature" has no verified cold default`) {
			t.Fatalf("behavior key %q did not force cold with its own reason: %v", key, err)
		}
	}
	for _, config := range []string{
		"[plugins.'bad name@market']\nenabled = true\n",
		"[plugins.'has.dot@market']\nenabled = true\n",
		"[plugins._default]\nenabled = false\nunknown = true\n",
		"[plugins._default]\nunknown = true\n",
		"plugins = 'not a table'\n",
	} {
		if err := os.WriteFile(path, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := warmDockerConfig(spec); !errors.Is(err, adapter.ErrNoWarm) {
			t.Fatalf("unsafe plugin or malformed table allowed: %v", err)
		}
	}
	for _, key := range []string{"cli_auth_credentials_store", "mcp_oauth_credentials_store"} {
		for _, value := range []string{"auto", "keyring"} {
			if err := os.WriteFile(path, []byte(key+` = "`+value+`"`), 0600); err != nil {
				t.Fatal(err)
			}
			_, _, err := warmDockerConfig(spec)
			if !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), `host config key "`+key+`" must be file`) {
				t.Fatalf("%s=%s: %v", key, value, err)
			}
		}
	}
	// Keys Codex writes itself, or that only touch the terminal UI, must not force every warm Docker turn cold.
	harmless := "model = 'gpt-6-sol'\nfile_opener = 'cursor'\ncli_auth_credentials_store = 'file'\nmcp_oauth_credentials_store = 'file'\n[projects.'/work/repo']\ntrust_level = 'trusted'\n[notice]\nhide_full_access_warning = true\n[tui]\nnotifications = true\n[history]\npersistence = 'none'\n[desktop]\n"
	if err := os.WriteFile(path, []byte(harmless), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := warmDockerConfig(spec); err != nil {
		t.Fatalf("trust, notice and UI settings should still allow warm mode: %v", err)
	}
	if err := os.WriteFile(path, []byte("model = 'gpt-6-sol'\n[mcp_servers.remote]\nurl = 'https://example.com/mcp'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := warmDockerConfig(spec); err != nil {
		t.Fatalf("model and safe MCP settings should still allow warm mode: %v", err)
	}
}

func TestWarmDockerNeutralizesOrdinaryHostConfig(t *testing.T) {
	home := t.TempDir()
	config := `model = "gpt-6-sol"
model_reasoning_effort = "high"
cli_auth_credentials_store = "file"
mcp_oauth_credentials_store = "file"

[features]
js_repl = true
plugins = false
remote_plugin = false

[desktop]
mac-menu-bar-enabled = true
git-pull-request-merge-method = "squash"
git-show-sidebar-pr-icons = true
[tui]
screen_reader_detection_done = true
[tui.model_availability_nux]
"gpt-5.5" = 1
"gpt-6-astra" = 2
"gpt-6.1-sol" = 3
[notice.model_migrations]
"gpt-5.5" = "gpt-6-sol"
[projects."/tmp/example-project"]
trust_level = "trusted"
[mcp_servers.local]
command = "true"
[mcp_servers.remote]
url = "https://example.invalid/mcp"
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	_, overrides, err := warmDockerConfig(adapter.TurnSpec{LauncherCodexHome: home})
	if err != nil {
		t.Fatalf("ordinary host config ran cold: %v", err)
	}
	all := strings.Join(overrides, "\n")
	for _, want := range []string{"features.js_repl=false", "features.plugins=true", "features.remote_plugin=true", "mcp_servers.local.enabled=false", "mcp_servers.remote={url="} {
		if !strings.Contains(all, want) {
			t.Errorf("missing neutral override %q in %s", want, all)
		}
	}
	if strings.Contains(all, "personality=") || strings.Contains(all, "plugins._default") {
		t.Fatalf("warm overrides changed a cold default: %s", all)
	}
}

func TestWarmDockerAllowsDeprecatedPersonalityAndOrdinaryHostKeys(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	spec := adapter.TurnSpec{LauncherCodexHome: home}
	config := `model = "gpt-6-sol"
model_reasoning_effort = "high"
personality = "friendly"
cli_auth_credentials_store = "file"
mcp_oauth_credentials_store = "file"
[projects."/work/repo"]
trust_level = "trusted"
[mcp_servers.local]
command = "true"
[tui]
notifications = true
[marketplaces.account]
url = "https://example.com"
[plugins."sample@catalog"]
enabled = true
[desktop]
[features]
js_repl = false
[notice]
hide_full_access_warning = true
`
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	_, overrides, err := warmDockerConfig(spec)
	if err != nil {
		t.Fatalf("ordinary host keys prevented warm mode: %v", err)
	}
	all := strings.Join(overrides, "\n")
	if !strings.Contains(all, "mcp_servers.local.enabled=false") || !strings.Contains(all, "plugins.sample@catalog.enabled=false") {
		t.Fatalf("tool overrides missing: %s", all)
	}
}

// resetWarmDockerUnknown clears the process-global once-per-agent state so a
// test passes under -count>1; it restores nothing because each test starts clean.
func resetWarmDockerUnknown(t *testing.T) {
	t.Helper()
	clear := func() {
		warmDockerUnknownSaid.Range(func(k, _ any) bool { warmDockerUnknownSaid.Delete(k); return true })
		telemetry.ResetCaptured()
	}
	clear()
	t.Cleanup(clear)
}

func TestWarmDockerUnknownKeyWarnsOncePerAgent(t *testing.T) {
	resetWarmDockerUnknown(t)
	home := t.TempDir()
	path := filepath.Join(home, "config.toml")
	if err := os.WriteFile(path, []byte("new_cosmetic_setting = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	spec := adapter.TurnSpec{LauncherCodexHome: home, Agent: adapter.AgentSpec{ID: "agent-one"}, StderrSink: &log}
	withoutSink := spec
	withoutSink.StderrSink = nil
	if _, _, err := warmDockerConfig(withoutSink); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, _, err := warmDockerConfig(spec); err != nil {
			t.Fatal(err)
		}
	}
	if count := strings.Count(log.String(), "new_cosmetic_setting"); count != 1 {
		t.Fatalf("unknown key logged %d times: %q", count, log.String())
	}
}

func TestWarmDockerUnknownKeyReportsOneWarning(t *testing.T) {
	resetWarmDockerUnknown(t)
	transport := &dockerWarningTransport{}
	reporter, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test"}, transport)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(reporter.Close)
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("future_view_setting = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	spec := adapter.TurnSpec{LauncherCodexHome: home, Agent: adapter.AgentSpec{ID: "agent-one"}}
	for i := 0; i < 2; i++ {
		if _, _, err := warmDockerConfig(spec); err != nil {
			t.Fatal(err)
		}
	}
	if len(transport.events) != 1 || transport.events[0].Level != sentry.LevelWarning ||
		len(transport.events[0].Fingerprint) != 1 || transport.events[0].Fingerprint[0] != "codex-warm-unknown:future_view_setting" {
		t.Fatalf("unknown-key warnings = %+v", transport.events)
	}
}

func TestWarmDockerDisablesConfiguredPlugins(t *testing.T) {
	home := t.TempDir()
	config := `model = "gpt-6-sol"
model_reasoning_effort = "high"
cli_auth_credentials_store = "file"
mcp_oauth_credentials_store = "file"
[features]
js_repl = true
plugins = false
remote_plugin = false
[desktop]
mac_menu_bar_enabled = true
[tui]
notifications = true
[notice]
hide_full_access_warning = true
[projects."/tmp/example"]
trust_level = "trusted"
[mcp_servers.local]
command = "true"
[marketplaces.example-internal]
source_type = "local"
source = "/tmp/example-market"
[plugins."documents@openai-primary-runtime"]
enabled = true
[plugins."browser@openai-bundled"]
enabled = false
[plugins."example-architect@example-internal"]
enabled = true
`
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	_, overrides, err := warmDockerConfig(adapter.TurnSpec{LauncherCodexHome: home})
	if err != nil {
		t.Fatalf("ordinary plugin and marketplace config ran cold: %v", err)
	}
	joined := strings.Join(overrides, "\n")
	for _, id := range []string{"documents@openai-primary-runtime", "browser@openai-bundled", "example-architect@example-internal"} {
		want := `plugins.` + id + `.enabled=false`
		if !strings.Contains(joined, want) {
			t.Errorf("missing override %q in %s", want, joined)
		}
	}
	if !strings.Contains(joined, "features.plugins=true") {
		t.Fatalf("plugin feature changed from the cold default: %s", joined)
	}
}

func TestWarmDockerPluginOverridesReachCodexConfig(t *testing.T) {
	bin, err := exec.LookPath("codex")
	if err != nil {
		t.Skip("Codex CLI is not installed")
	}
	home := t.TempDir()
	ids := []string{"documents@openai-primary-runtime", "browser@openai-bundled", "example-architect@example-internal"}
	var config strings.Builder
	config.WriteString("[features]\nplugins = true\n")
	for _, id := range ids {
		config.WriteString("[plugins.\"" + id + "\"]\nenabled = true\n")
	}
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte(config.String()), 0600); err != nil {
		t.Fatal(err)
	}
	_, overrides, err := warmDockerConfig(adapter.TurnSpec{LauncherCodexHome: home})
	if err != nil {
		t.Fatal(err)
	}
	args := make([]string, 0, len(overrides)*2+1)
	for _, override := range overrides {
		args = append(args, "-c", override)
	}
	args = append(args, "app-server")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home, "HOME="+t.TempDir())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	if _, err := fmt.Fprint(stdin, "{\"id\":1,\"method\":\"initialize\",\"params\":{\"clientInfo\":{\"name\":\"probe\",\"title\":\"probe\",\"version\":\"1\"},\"capabilities\":{\"experimentalApi\":false}}}\n"); err != nil {
		t.Fatal(err)
	}
	scanner := bufio.NewScanner(stdout)
	initialized := false
	for scanner.Scan() {
		line := scanner.Text()
		var frame struct {
			ID    int `json:"id"`
			Error *struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
			Result struct {
				Config struct {
					Plugins map[string]struct {
						Enabled bool `json:"enabled"`
					} `json:"plugins"`
				} `json:"config"`
			} `json:"result"`
		}
		if json.Unmarshal([]byte(line), &frame) != nil {
			continue
		}
		if frame.Error != nil {
			t.Fatalf("Codex app-server request %d returned JSON-RPC error %d: %s", frame.ID, frame.Error.Code, frame.Error.Message)
		}
		if frame.ID == 1 && !initialized {
			initialized = true
			if _, err := fmt.Fprint(stdin, "{\"method\":\"initialized\",\"params\":{}}\n{\"id\":2,\"method\":\"config/read\",\"params\":{}}\n"); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if frame.ID != 2 {
			continue
		}
		if len(frame.Result.Config.Plugins) != len(ids) {
			t.Fatalf("Codex parsed phantom plugin keys: %#v", frame.Result.Config.Plugins)
		}
		for _, id := range ids {
			entry, ok := frame.Result.Config.Plugins[id]
			if !ok || entry.Enabled {
				t.Fatalf("Codex did not disable %q: %#v", id, frame.Result.Config.Plugins)
			}
		}
		return
	}
	scanErr := scanner.Err()
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	t.Fatalf("Codex app-server omitted config/read response (initialized=%t, deadline=%v, scan=%v, stderr=%q)", initialized, ctx.Err(), scanErr, stderr.String())
}

func TestWarmDockerResetsPluginDefault(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("[plugins._default]\nenabled = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	_, overrides, err := warmDockerConfig(adapter.TurnSpec{LauncherCodexHome: home})
	if err != nil || !strings.Contains(strings.Join(overrides, "\n"), "plugins._default.enabled=true") {
		t.Fatalf("plugin default was not reset: %v, %q", err, overrides)
	}
}

// A Docker warm launch hands the launcher the same two variables a cold turn
// does: the agent's key and the forwarding list that names it. The launcher
// forwards what HARNESS_DOCKER_FORWARD_ENV names, so without the list the
// container's Codex finds bearer_token_env_var unset and silently starts no
// aimebu MCP server at all. An owner's environment reference may bring its own
// forwarding list; the names must merge into one entry, because a second entry
// would win silently and drop the other names.
func TestWarmDockerCarriesTheKeyAndItsForwardList(t *testing.T) {
	home := t.TempDir()
	auth := filepath.Join(home, "auth.json")
	if err := os.WriteFile(auth, []byte(`{"auth_mode":"chatgptAuthTokens","tokens":{"access_token":"token","account_id":"account"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OWNER_FORWARD_LIST", "CODEX_HOME")
	a := NewDocker()
	spec := adapter.TurnSpec{TurnID: "turn", Agent: adapter.AgentSpec{ID: "agt_warm", Tool: "codex", Variant: "docker", Model: "gpt-6-sol"},
		CheckoutPath: t.TempDir(), Mode: adapter.ModeNormal,
		AgentTools:        &adapter.AgentToolsAccess{AgentID: "agt_warm", ServerURL: "http://127.0.0.1:9897", Key: "aak_secret", Command: "/usr/bin/aimebu"},
		LauncherCodexHome: home}
	launch, err := a.prepareWarm(spec)
	if err != nil {
		t.Fatal(err)
	}
	key, lists := 0, []string(nil)
	for _, item := range launch.env {
		switch {
		case item == "AIMEBU_AGENT_KEY=aak_secret":
			key++
		case strings.HasPrefix(item, "HARNESS_DOCKER_FORWARD_ENV="):
			lists = append(lists, strings.TrimPrefix(item, "HARNESS_DOCKER_FORWARD_ENV="))
		}
	}
	if key != 1 || len(lists) != 1 {
		t.Fatalf("the launcher needs the key once and exactly one forwarding list, got key %d and lists %q", key, lists)
	}
	if lists[0] != "AIMEBU_AGENT_KEY,GIT_CONFIG_COUNT,AIMEBU_GUARD_CHECKOUT,AIMEBU_GUARD_SHIMDIR,AIMEBU_COMMIT_GUARD_URL,GIT_CONFIG_KEY_0,GIT_CONFIG_VALUE_0,GIT_CONFIG_KEY_1,GIT_CONFIG_VALUE_1,GIT_CONFIG_KEY_2,GIT_CONFIG_VALUE_2,GIT_CONFIG_KEY_3,GIT_CONFIG_VALUE_3,GIT_CONFIG_KEY_4,GIT_CONFIG_VALUE_4,GIT_CONFIG_KEY_5,GIT_CONFIG_VALUE_5,GIT_CONFIG_KEY_6,GIT_CONFIG_VALUE_6,GIT_CONFIG_KEY_7,GIT_CONFIG_VALUE_7" {
		t.Fatalf("the forwarding list must name the key, got %q", lists[0])
	}
	spec.LauncherEnvRefs = map[string]string{"HARNESS_DOCKER_FORWARD_ENV": "OWNER_FORWARD_LIST"}
	launch, err = a.prepareWarm(spec)
	if err != nil {
		t.Fatal(err)
	}
	ownerKey, ownerLists := 0, []string(nil)
	for _, item := range launch.env {
		switch {
		case item == "AIMEBU_AGENT_KEY=aak_secret":
			ownerKey++
		case strings.HasPrefix(item, "HARNESS_DOCKER_FORWARD_ENV="):
			ownerLists = append(ownerLists, strings.TrimPrefix(item, "HARNESS_DOCKER_FORWARD_ENV="))
		}
	}
	if ownerKey != 1 || len(ownerLists) != 1 {
		t.Fatalf("an owner's list must merge, not duplicate: key %d, lists %q", ownerKey, ownerLists)
	}
	if ownerLists[0] != "CODEX_HOME,AIMEBU_AGENT_KEY,GIT_CONFIG_COUNT,AIMEBU_GUARD_CHECKOUT,AIMEBU_GUARD_SHIMDIR,AIMEBU_COMMIT_GUARD_URL,GIT_CONFIG_KEY_0,GIT_CONFIG_VALUE_0,GIT_CONFIG_KEY_1,GIT_CONFIG_VALUE_1,GIT_CONFIG_KEY_2,GIT_CONFIG_VALUE_2,GIT_CONFIG_KEY_3,GIT_CONFIG_VALUE_3,GIT_CONFIG_KEY_4,GIT_CONFIG_VALUE_4,GIT_CONFIG_KEY_5,GIT_CONFIG_VALUE_5,GIT_CONFIG_KEY_6,GIT_CONFIG_VALUE_6,GIT_CONFIG_KEY_7,GIT_CONFIG_VALUE_7" {
		t.Fatalf("the merged list must keep the owner's names and the key's name, got %q", ownerLists[0])
	}
}

func TestDockerWarmUsesOnlyReportedCodexHome(t *testing.T) {
	reported := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	auth := filepath.Join(reported, "auth.json")
	if err := os.WriteFile(auth, []byte(`{"auth_mode":"chatgptAuthTokens","tokens":{"access_token":"token","account_id":"account"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	a := NewDocker()
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{Tool: "codex", Variant: "docker"}, LauncherCodexHome: reported}
	if got := a.WarmAuthPath(spec); got != auth {
		t.Fatalf("auth path = %q, want %q", got, auth)
	}
	if err := warmAuthAllowed(a.WarmAuthPath(spec), spec); err != nil {
		t.Fatalf("reported login: %v", err)
	}
	spec.LauncherCodexHome = ""
	if got := a.WarmAuthPath(spec); got != "" {
		t.Fatalf("missing report used %q", got)
	}
	if _, _, err := warmDockerConfig(spec); !errors.Is(err, adapter.ErrNoWarm) {
		t.Fatalf("missing report allowed warm config: %v", err)
	}
	spec.TurnID, spec.Agent.ID, spec.Agent.Model, spec.CheckoutPath, spec.Mode = "turn", "agent", "model", reported, adapter.ModeNormal
	if _, err := a.WarmFingerprint(spec); !errors.Is(err, adapter.ErrNoWarm) || !strings.Contains(err.Error(), "not reported") {
		t.Fatalf("missing report did not force cold with a reason: %v", err)
	}
}
