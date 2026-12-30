// Package opencode adapts one `opencode run` invocation to an aimebu turn.
//
// OpenCode allocates its own session ID (`ses_…`) on the first run, so like
// Codex the handle comes from the first event and later turns resume it with
// `-s`. The prompt goes in on standard input and the answer comes back as
// JSONL (`--format json`); a turn is terminal only when a step finishes with
// reason "stop" after text was produced and no error was reported.
//
// The Docker variant runs the same turn through the harness-docker launcher.
// OpenCode takes its configuration from the environment alone, and the
// launcher starts the harness in a container that does not inherit the
// supervisor's environment, so the variables that isolate the agent (its
// config document with the toolbox's bearer key, its state paths) are listed
// in HARNESS_DOCKER_FORWARD_ENV: the launcher then passes them by name, and
// the values never appear in an argument list. A launcher that cannot do that
// is refused before the turn runs.
package opencode

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/prompt"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

// SupportedVersion is the OpenCode release this adapter's event parsing and
// permission handling were verified against.
const SupportedVersion = "1.19.0"

type Adapter struct {
	Command     string
	Variant     string // "native" (the default) or "docker"
	RuntimeRoot string
	version     string
}

func New(runtimeRoot string) *Adapter { return &Adapter{Command: "opencode", RuntimeRoot: runtimeRoot} }

func NewDocker() *Adapter { return &Adapter{Command: "opencode-docker", Variant: "docker"} }

func (a *Adapter) variant() string {
	if a.Variant == "" {
		return "native"
	}
	return a.Variant
}

func (a *Adapter) CatalogIdentity() (string, string) { return "opencode", a.variant() }

func (a *Adapter) Catalog() []adapter.CatalogEntry {
	version := a.version
	if version == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, a.Command, "--version")
		cmd.Env = versionEnv()
		if a.variant() == "docker" {
			cmd.Env = append(adapter.DockerBaseEnv(), "OPENCODE_LAUNCH_FLAGS=")
		}
		out, err := cmdprobe.Output(cmd) // bounded by the deadline, not by helpers the launcher leaves behind
		if err != nil {
			return nil
		}
		version = strings.TrimSpace(string(out))
	}
	if version == "" {
		return nil
	}
	if a.variant() == "docker" {
		return []adapter.CatalogEntry{{Tool: "opencode", Version: version, Environment: adapter.Environment{Variant: "docker", OS: "linux", Container: true}}}
	}
	return []adapter.CatalogEntry{{Tool: "opencode", Version: version, Environment: adapter.Environment{Variant: "native", OS: runtime.GOOS}}}
}

// Capabilities claims nothing for the Docker variant: what the native adapter was verified for (read-only turns, cancel, cost) is not
// carried to a container until the opt-in live canary, AIMEBU_LIVE_OPENCODE_DOCKER=1, has shown it.
func (a *Adapter) Capabilities(version string, environment adapter.Environment) adapter.Capabilities {
	if version != SupportedVersion || environment.Variant != "native" || environment.OS != "linux" || a.variant() != "native" {
		return adapter.Capabilities{}
	}
	return adapter.Capabilities{NoActionMode: true, CompactionEvents: true, Cost: true, CancelConfirmed: true}
}

func (a *Adapter) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	docker := a.variant() == "docker"
	if (spec.Agent.Variant == "docker") != docker {
		return nil, fmt.Errorf("this adapter runs OpenCode in the %s variant, not %q", a.variant(), spec.Agent.Variant)
	}
	if err := adapter.RequireSpecFields(spec, false); err != nil {
		return nil, err
	}
	if !strings.Contains(spec.Agent.Model, "/") || strings.HasPrefix(spec.Agent.Model, "/") || strings.HasSuffix(spec.Agent.Model, "/") {
		return nil, fmt.Errorf("OpenCode model %q must be provider/model", spec.Agent.Model)
	}
	if spec.NativeSessionStarted && spec.NativeSessionHandle == "" {
		return nil, errors.New("resumed turn requires native session handle")
	}
	// A stored session directory that is gone, or that now resolves somewhere
	// else than this delivery's checkout, cannot be resumed: OpenCode would
	// come up with a session of its own instead of the stored one. The turn
	// starts fresh instead (no -s) and says so in its exit, which the server
	// answers with the native_session_reset notice. One fresh retry per
	// delivery: the store forgets the lost handle, so a repeat arrives as a
	// fresh turn with nothing to drop.
	recreated := spec.NativeSessionStarted && spec.NativeSessionCWD != "" &&
		sessionCwdLost(spec.NativeSessionCWD, spec.CheckoutPath)
	if recreated {
		spec.NativeSessionStarted = false
		spec.NativeSessionHandle = ""
	}
	if spec.Agent.Effort != nil {
		// OpenCode picks a reasoning effort with `run --variant <name>`, but the
		// variant names are model-specific and none are discovered yet, so the
		// catalog advertises no levels and an explicit preference is refused here,
		// before anything is built or the process starts (never silently clamped
		// or relabeled). The installed CLI's model listing does expose per-model
		// variants offline; wiring that discovery into the catalog is its own step.
		return nil, adapter.EffortRefusal("opencode", *spec.Agent.Effort)
	}
	runtimeDir, configHome, visibleRuntime, visibleCheckout, err := a.runtimeDirs(spec)
	if err != nil {
		return nil, err
	}
	normal := spec.Mode == adapter.ModeNormal
	var ownEnv []string // variables the person's own MCP servers read, passed through to a native turn
	config := baseConfig()
	if normal {
		endpoint, authorization, err := adapter.NativeMCP(spec.AgentTools, spec.Agent.ID)
		if docker {
			endpoint, authorization, err = adapter.DockerMCPAt(spec.AgentTools, spec.Agent.ID, spec.AgentServerURL)
		}
		if err != nil {
			return nil, err
		}
		if adapter.OffersAnswerTool("opencode", spec) {
			endpoint = adapter.AnswerToolEndpoint(endpoint, spec.TurnID)
		}
		servers := map[string]any{}
		// The person's own servers (see user_mcp.go); a container gets the remote ones only, since a command on the host is not in it.
		var entries map[string]json.RawMessage
		var envVars []string
		if !spec.IsolateUserMCP {
			entries, envVars = userMCPEntries(userConfigDir(), "aimebu")
			if docker {
				entries, envVars = remoteOnly(entries)
			}
		}
		for name, entry := range entries {
			servers[name] = entry
		}
		ownEnv = envVars
		servers["aimebu"] = map[string]any{
			"type": "remote", "url": endpoint, "headers": map[string]string{"Authorization": authorization}, "enabled": true}
		config["mcp"] = servers
		// The project's command guard: each pattern is its own `permission.bash` key, "deny", matched by OpenCode against the whole command
		// string exactly as the pattern was written (the dialect is the same anchored glob). A catch-all key would deny every command, and
		// OpenCode takes the last matching rule, so a project's own patterns are the only ones here. A denied call fails inside the tool, the
		// process is never started, and the model reads the shared refusal (internal/commandguard).
		permission := map[string]any{"external_directory": externalDirectoryPermission(spec, docker, visibleRuntime)}
		if bash := commandguard.OpenCodePermission(spec.Agent.CommandGuardPatterns); bash != nil {
			permission["bash"] = bash
		}
		config["permission"] = permission
	} else {
		// Diagnostic and correction turns may read but never act: the tools
		// that act are denied, which removes them from the model's tool list.
		config["permission"] = map[string]any{"bash": "deny", "edit": "deny", "webfetch": "deny", "external_directory": "deny"}
	}
	providerKeys, err := addCustomProviders(config, spec)
	if err != nil {
		return nil, err
	}
	if len(spec.Providers) > 0 {
		// A custom provider's models carry reduced windows (see ProviderDocument).
		// Pin the buffer OpenCode subtracts so compaction starts below each window.
		// `auto` stays the harness's own default (true); `prune` is left alone.
		config["compaction"] = map[string]any{"auto": true, "reserved": opencodeReservedTokens(spec.Providers)}
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return nil, err
	}
	input, err := turnInput(spec)
	if err != nil {
		return nil, err
	}
	// --pure keeps OpenCode from installing or loading external plugins, which
	// otherwise blocks a cold start on the network.
	args := []string{"run", "--pure", "--format", "json", "-m", spec.Agent.Model, "--dir", visibleCheckout}
	if spec.NativeSessionStarted {
		args = append(args, "-s", spec.NativeSessionHandle)
	}
	if normal {
		args = append(args, "--auto")
	}
	command := a.Command
	if spec.LauncherPath != "" {
		command = spec.LauncherPath
	}
	cmd := exec.Command(command, adapter.LauncherArgs(spec, args)...)
	cmd.Dir = spec.CheckoutPath
	// The prompt arrives on stdin, which must reach EOF: OpenCode appends piped
	// stdin to the message and otherwise waits for it forever.
	cmd.Stdin = bytes.NewReader(input)
	var activity *adapter.DockerActivity
	var identity *adapter.ContainerIdentity
	if docker {
		env, forwarded := dockerEnv(filepath.Join(visibleRuntime, "config"), filepath.Join(visibleRuntime, "opencode.db"), string(configJSON), append(providerKeys[:len(providerKeys):len(providerKeys)], ownEnv...), spec.LauncherEnvRefs)
		// An older launcher would run the harness without any of this: refuse it here, before the turn starts, not after a spawn that looked fine.
		// A slow host delays the probe, within its retry budget, instead of failing the turn (ProbedDockerFeatures).
		features, err := adapter.ProbedDockerFeatures(ctx, command, spec.LauncherArgs, spec.CheckoutPath, env)
		if err == nil {
			err = adapter.CheckDockerFeature(features, "OpenCode", command, adapter.FeatureForwardEnv)
		}
		if err != nil {
			return nil, err
		}
		cmd.Env = adapter.LauncherEnv(env, launcherRefs(spec.LauncherEnvRefs, forwarded))
		// OpenCode announces a tool only once it has finished: a launcher with turn_activity says, on request, which exec session is this
		// turn's, and is asked about it from the idle check (ToolProcessSince).
		if features[adapter.FeatureTurnActivity] {
			activity = &adapter.DockerActivity{Command: command, Args: append([]string(nil), spec.LauncherArgs...), Dir: spec.CheckoutPath,
				Env: adapter.DockerControlEnv(spec.LauncherEnvRefs)}
			activity.Bind(ctx)
			identity = &adapter.ContainerIdentity{}
			cmd.Env = append(cmd.Env, adapter.DockerReportExecIDEnv+"=1")
		}
	} else {
		cmd.Env = adapter.LauncherEnv(childEnv(configHome, filepath.Join(runtimeDir, "opencode.db"), string(configJSON), append(providerKeys[:len(providerKeys):len(providerKeys)], ownEnv...)), spec.LauncherEnvRefs)
	}
	cmd.Env = adapter.QuietEnv(cmd.Env, a.variant() == "docker")
	cmd.Env = adapter.GuardEnv(spec, cmd.Env, a.variant() == "docker", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// stdout and stderr are pipes we own (adapter.OwnStreams): cmd.Wait must reap the harness without waiting on, or closing, the read
	// ends the scan and the drain still use — a descendant that inherited a write end would otherwise hold the turn open past the harness's
	// own exit.
	stdout, stderr, start, err := adapter.OwnStreams(cmd)
	if err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		return nil, err
	}
	t := &turn{id: spec.TurnID, expectedSession: spec.NativeSessionHandle, started: spec.NativeSessionStarted,
		recreated: recreated,
		docker:    docker, activity: activity, identity: identity, cmd: cmd, events: make(chan adapter.Event, 64), done: make(chan struct{}), cancelCh: make(chan struct{}), stderrCapture: spec.StderrSink, conv: adapter.ConversationFor(spec)}
	if spec.Compaction != nil {
		reserved := opencodeReservedTokens(spec.Providers)
		layered := !adapter.IsDefaultCompactionSetting(spec.Compaction)
		for _, provider := range spec.Providers {
			for _, model := range provider.Models {
				if spec.Agent.Model != provider.ID+"/"+model.ID {
					continue
				}
				_, _, t.compactionThreshold = opencodeModelLimit(modelWindow(provider, model), modelOutput(provider, model), reserved, spec.Compaction, true)
				if layered && t.compactionThreshold > 0 {
					t.compactionSource = "setting_" + spec.Compaction.Source
				}
			}
		}
	}
	go func() {
		select {
		case <-ctx.Done():
			_ = t.Cancel()
		case <-t.done:
		}
	}()
	go t.run(stdout, stderr)
	if _, err := adapter.AwaitColdLauncherStart(ctx, t, identity); err != nil {
		return nil, err
	}
	return t, nil
}

// runtimeDirs creates the agent's private state and reports the paths the harness process sees. The state lives under the
// supervisor's runtime root natively, and below the mirrored checkout for a container, which sees the checkout and nothing
// of the supervisor's root.
func (a *Adapter) runtimeDirs(spec adapter.TurnSpec) (runtimeDir, configHome, visibleRuntime, visibleCheckout string, err error) {
	sum := sha256.Sum256([]byte(spec.Agent.ID))
	docker := a.variant() == "docker"
	if docker {
		if err = adapter.DockerCheckout(spec.CheckoutPath); err != nil {
			return
		}
		runtimeDir = filepath.Join(runtimeignore.RuntimeSubdir(spec.CheckoutPath, "opencode"), hex.EncodeToString(sum[:]))
	} else {
		if a.RuntimeRoot == "" {
			err = errors.New("OpenCode runtime root required")
			return
		}
		runtimeDir = filepath.Join(a.RuntimeRoot, hex.EncodeToString(sum[:]))
	}
	configHome = filepath.Join(runtimeDir, "config")
	if err = os.MkdirAll(configHome, 0700); err != nil {
		return
	}
	if err = os.Chmod(runtimeDir, 0700); err != nil {
		return
	}
	visibleRuntime, visibleCheckout = runtimeDir, spec.CheckoutPath
	if docker {
		if visibleRuntime, err = adapter.VisiblePath(spec, runtimeDir); err != nil {
			return
		}
		if visibleCheckout, err = adapter.VisiblePath(spec, spec.CheckoutPath); err != nil {
			return
		}
	}
	return
}

// baseConfig is the private configuration an agent turn and an explicit compaction share.
func baseConfig() map[string]any {
	return map[string]any{
		"$schema":    "https://opencode.ai/config.json",
		"autoupdate": false,
		"share":      "disabled",
		// A new session otherwise makes an extra model call to title itself.
		"agent": map[string]any{"title": map[string]any{"disable": true}},
	}
}

// legacyOutputFor is the output contract without the submit_answer tool, for the role's schema.
func legacyOutputFor(dispatcher bool) string {
	return prompt.ReturnOneObject(dispatcher) + " For visual_plan blocks, data is a JSON-encoded object string; the server accepts and renders that object. " + prompt.HumanResponse("choices")
}

// turnDeltasFor is the instruction text for the role's output contract and schema.
func turnDeltasFor(dispatcher bool) prompt.Deltas {
	return prompt.Deltas{
		Opening:     "Complete this aimebu turn from the JSON below.",
		Role:        "Obey context.role_body.",
		Attachments: prompt.AttachmentGetTool,
		Output:      prompt.ReturnOneObject(dispatcher) + " End the turn by calling the aimebu submit_answer tool with that answer object. Pass every field required by its schema; use null when a field does not apply. If the tool is unavailable, return the JSON object as text. Answer schema: <json-schema>" + string(answer.SchemaFor(dispatcher)) + "</json-schema>. " + "For visual_plan blocks, data is a JSON-encoded object string; the server accepts and renders that object." + " " + prompt.HumanResponse("choices"),
		Ack:         prompt.AckByReaction + " Call aimebu_react with the message ID or number and one emoji.",
		Closing:     prompt.OutsideRoomContext,
	}
}

// turnPrompt is the shipped worker text; a turn whose context carries prompt overrides builds its own (see promptFor).
var turnPrompt = prompt.Build(turnDeltasFor(false))

// sessionCwdLost reports whether the directory a native session was started in
// no longer names that directory: the stored path does not resolve anymore, or
// it resolves somewhere else than this delivery's checkout. A checkout reached
// through another path — an alias, a symlinked parent — resolves to the same
// directory and still resumes. A checkout that does not resolve itself fails
// open: the turn resumes as it did before the stored directory existed.
func sessionCwdLost(stored, checkout string) bool {
	storedPath, err := filepath.EvalSymlinks(stored)
	if err != nil {
		return true
	}
	checkoutPath, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return false
	}
	return filepath.Clean(storedPath) != filepath.Clean(checkoutPath)
}

func promptFor(spec adapter.TurnSpec) string {
	deltas := turnDeltasFor(adapter.IsDispatcherTurn(spec))
	if !adapter.OffersAnswerTool("opencode", spec) {
		deltas.Output = legacyOutputFor(adapter.IsDispatcherTurn(spec))
	}
	return prompt.ForContext(deltas, prompt.Build(deltas), spec.ContextJSON)
}

func turnInput(spec adapter.TurnSpec) ([]byte, error) {
	input, err := json.Marshal(struct {
		TurnID       string          `json:"turn_id"`
		AgentID      string          `json:"agent_id"`
		Notes        json.RawMessage `json:"notes"`
		Context      json.RawMessage `json:"context"`
		AllowedTools []string        `json:"allowed_tools"`
	}{spec.TurnID, spec.Agent.ID, spec.NotesJSON, prompt.WithoutOverrides(spec.ContextJSON), spec.AllowedTools})
	if err != nil {
		return nil, err
	}
	return []byte(promptFor(spec) + string(input)), nil
}

// The environment variables a provider of OpenCode's own reads its key from (adapter.KnownProviderKeys). OpenCode takes credentials from its
// own auth.json (never read here) or from these, so only this bounded list reaches the child.

func versionEnv() []string {
	return passThrough(map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "LC_ALL": true,
		"XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "XDG_STATE_HOME": true})
}

// childEnv keeps OpenCode's data directory (so it finds its own credentials)
// but gives the agent a private config directory, session database, and an
// inline config, so the user's global config, MCP servers, plugins, and
// instructions never reach an agent turn.
func childEnv(configHome, dbPath, configJSON string, extraKeys []string) []string {
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true,
		"LC_ALL": true, "LC_CTYPE": true, "TERM": true, "TMPDIR": true,
		"XDG_DATA_HOME": true, "XDG_CACHE_HOME": true, "XDG_STATE_HOME": true,
		"HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true}
	for _, key := range adapter.KnownProviderKeys {
		allowed[key] = true
	}
	for _, key := range extraKeys {
		allowed[key] = true
	}
	out := passThrough(allowed)
	return append(out,
		"XDG_CONFIG_HOME="+configHome,
		"OPENCODE_DB="+dbPath,
		"OPENCODE_CONFIG_CONTENT="+configJSON,
		"OPENCODE_DISABLE_AUTOUPDATE=1",
		"OPENCODE_DISABLE_PROJECT_CONFIG=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
	)
}

// dockerProtected are the variables a Docker turn sets itself. An owner's environment reference to one of them is ignored: it would
// replace the agent's config document or state paths, switch the launcher's flags back on, or change what the launcher forwards.
var dockerProtected = map[string]bool{"OPENCODE_DB": true, "OPENCODE_CONFIG_CONTENT": true, "XDG_CONFIG_HOME": true,
	"OPENCODE_DISABLE_AUTOUPDATE": true, "OPENCODE_DISABLE_PROJECT_CONFIG": true, "OPENCODE_DISABLE_CLAUDE_CODE": true,
	"OPENCODE_LAUNCH_FLAGS": true, "HARNESS_DOCKER_FORWARD_ENV": true, "HARNESS_DOCKER_PRINT_FEATURES": true}

// launcherRefs drops an owner's references to the variables the adapter sets, and to the ones it forwards: a reference to a provider key
// that is set on the host would otherwise swap that key's value for another variable's.
func launcherRefs(refs map[string]string, forwarded []string) map[string]string {
	named := make(map[string]bool, len(forwarded))
	for _, name := range forwarded {
		named[name] = true
	}
	kept := make(map[string]string, len(refs))
	for target, source := range refs {
		if !dockerProtected[target] && !named[target] && !adapter.DockerControlEnvName(target) {
			kept[target] = source
		}
	}
	return kept
}

// dockerEnv is the environment of the launcher for a Docker turn. The agent's configuration (the same document and private state paths a
// native turn gets, the paths seen from inside the container) and the provider keys that are set are listed in HARNESS_DOCKER_FORWARD_ENV,
// which makes the launcher pass them to the harness by name: their values are in this process's environment, never in an argument list.
// OPENCODE_LAUNCH_FLAGS is cleared because the launcher's built-in --auto comes before the subcommand and would start the interface
// instead of `run`; the adapter passes its own flags after `run`.
func dockerEnv(configHome, dbPath, configJSON string, extraKeys []string, refs map[string]string) (env, forwarded []string) {
	env = adapter.DockerBaseEnv()
	set := func(name, value string) {
		env = append(env, name+"="+value)
		forwarded = append(forwarded, name)
	}
	set("XDG_CONFIG_HOME", configHome)
	set("OPENCODE_DB", dbPath)
	set("OPENCODE_CONFIG_CONTENT", configJSON)
	set("OPENCODE_DISABLE_AUTOUPDATE", "1")
	set("OPENCODE_DISABLE_PROJECT_CONFIG", "1")
	set("OPENCODE_DISABLE_CLAUDE_CODE", "1")
	for _, key := range adapter.KnownProviderKeys {
		if value := os.Getenv(key); value != "" {
			set(key, value)
		}
	}
	// The key variables of a custom provider are forwarded by name like the others; where the owner's launcher references another variable
	// for one, that variable's value is the key.
	for _, key := range extraKeys {
		if value := adapter.EnvValue(key, refs); value != "" && !forwardedName(forwarded, key) {
			set(key, value)
		}
	}
	return append(env, "HARNESS_DOCKER_FORWARD_ENV="+strings.Join(forwarded, ","), "OPENCODE_LAUNCH_FLAGS="), forwarded
}

func forwardedName(forwarded []string, name string) bool {
	for _, item := range forwarded {
		if item == name {
			return true
		}
	}
	return false
}

// addCustomProviders puts the custom providers of the turn into the agent's private config document and returns the names of their key
// variables. A provider's key is only ever written as the reference {env:NAME}, which OpenCode resolves itself from its environment: the
// value is never part of the document, the argument list or a log. A provider whose key variable is not set where the turn runs is refused
// before anything starts, naming the variable, instead of failing later with the endpoint's 401.
func addCustomProviders(config map[string]any, spec adapter.TurnSpec) ([]string, error) {
	if len(spec.Providers) == 0 {
		return nil, nil
	}
	document, keys, err := providerDocumentForTurn(spec.Providers, spec.Agent.Model, spec.Compaction)
	if err != nil {
		return nil, err
	}
	for _, p := range spec.Providers {
		if p.KeyEnv != "" && adapter.EnvValue(p.KeyEnv, spec.LauncherEnvRefs) == "" {
			return nil, fmt.Errorf("custom provider %q: the key variable %s is not set on this machine", p.ID, p.KeyEnv)
		}
	}
	config["provider"] = document
	return keys, nil
}

// opencodeDefaultOutputTokens is OpenCode's own default assumption about a model's output limit (its fallback when a model declares
// none), written here so a model whose delivery declared no token limits still gets a complete `limit` block.
const opencodeDefaultOutputTokens = 32000

// opencodeReservedTokens is shared by every model in a turn. Keep OpenCode's
// default buffer unless a small declared window needs a smaller one.
func opencodeReservedTokens(providers []adapter.CustomProvider) int64 {
	reserved := adapter.OpencodeCompactionInputLimit() - adapter.CompactionTriggerTokens
	for _, provider := range providers {
		if provider.ContextTokens > 0 {
			reserved = min(reserved, reservedFor(provider.ContextTokens))
		}
		for _, model := range provider.Models {
			if window := modelWindow(provider, model); window > 0 {
				reserved = min(reserved, reservedFor(window))
			}
		}
	}
	return reserved
}

func reservedFor(window int) int64 {
	buffer := adapter.CompactionTriggerFor(int64(window)) / 4
	if buffer < 1 {
		buffer = 1
	}
	return buffer
}

// modelWindow is the context window of one model: the window the config declares for the model wins, then the provider-wide one, and 0
// when neither declares one (a turn then uses the fallback compaction point).
func modelWindow(p adapter.CustomProvider, m adapter.CustomProviderModel) int {
	if m.ContextTokens > 0 {
		return m.ContextTokens
	}
	return p.ContextTokens
}

// modelOutput is the output limit of one model on the same terms as modelWindow.
func modelOutput(p adapter.CustomProvider, m adapter.CustomProviderModel) int {
	if m.OutputTokens > 0 {
		return m.OutputTokens
	}
	return p.OutputTokens
}

// inputLimit is the reduced context and input window for a declared model.
// For an unknown window, retain the incident-based fallback.
func inputLimit(contextTokens int, reserved int64) int64 {
	if contextTokens > 0 {
		return adapter.CompactionTriggerFor(int64(contextTokens))
	}
	return adapter.CompactionTriggerTokens + reserved
}

// ProviderDocument is the "provider" section of an OpenCode config for custom providers, and the names of their key variables. The key is
// only the reference {env:NAME}. Anything a config built from a delivery must not trust is refused: the server checks it when it saves a
// provider, and this checks again because the providers arrive over the wire.
func ProviderDocument(providers []adapter.CustomProvider) (document map[string]any, keys []string, err error) {
	return providerDocumentForTurn(providers, "", nil)
}

// opencodeModelLimit returns the limit.context and limit.input ceiling written for one model, its limit.output, and
// the compaction threshold OpenCode derives from them (limit.input minus compaction.reserved). A layered compaction
// setting that applies to the model sets the ceiling to the resolved threshold plus the shared buffer, capped so the
// ceiling stays below the declared context window and leaves room for the model's output limit; the cap also lowers
// the reported threshold. A percentage with no window resolves to no threshold and leaves the ceiling as it is. An
// unknown window gets no cap.
func opencodeModelLimit(window, output int, reserved int64, setting *adapter.CompactionSetting, selected bool) (limit, outputLimit, threshold int64) {
	if output <= 0 {
		output = opencodeDefaultOutputTokens
	}
	out := int64(output)
	limit = inputLimit(window, reserved)
	threshold = limit - reserved
	if setting != nil && !adapter.IsDefaultCompactionSetting(setting) && selected {
		trigger := adapter.ResolveCompactionSetting(setting, int64(window))
		if trigger <= 0 {
			threshold = 0
		} else {
			limit = trigger + reserved
			if window > 0 {
				maxLimit := int64(window) - out
				if out > int64(window)/2 {
					maxLimit = int64(window) / 2
				}
				if limit > maxLimit {
					limit = maxLimit
				}
			}
			threshold = limit - reserved
		}
	}
	if out > limit {
		out = limit
	}
	return limit, out, threshold
}

// providerDocumentForTurn builds the provider section for a turn, changing the selected model's limits when a layered
// compaction setting applies to it: limit.input is set to the resolved trigger plus the shared buffer OpenCode subtracts,
// so the harness auto-compacts at the resolved threshold, capped below the declared window to leave room for the output
// limit. The unchanged instance default leaves the limits as they are.
func providerDocumentForTurn(providers []adapter.CustomProvider, selected string, setting *adapter.CompactionSetting) (document map[string]any, keys []string, err error) {
	document = map[string]any{}
	reserved := opencodeReservedTokens(providers)
	for _, p := range providers {
		if p.ID == "" || strings.Contains(p.ID, "/") {
			return nil, nil, fmt.Errorf("custom provider id %q is not usable", p.ID)
		}
		if p.NPM != adapter.CustomProviderNPM {
			return nil, nil, fmt.Errorf("custom provider %q names package %q: only %s is allowed", p.ID, p.NPM, adapter.CustomProviderNPM)
		}
		if !strings.HasPrefix(p.BaseURL, "https://") && !strings.HasPrefix(p.BaseURL, "http://") {
			return nil, nil, fmt.Errorf("custom provider %q has no usable base URL", p.ID)
		}
		options := map[string]any{"baseURL": p.BaseURL}
		if p.KeyEnv != "" {
			if adapter.ProtectedKeyEnv(p.KeyEnv) {
				return nil, nil, fmt.Errorf("custom provider %q: %s is a variable the harness uses itself and cannot hold a key", p.ID, p.KeyEnv)
			}
			options["apiKey"] = "{env:" + p.KeyEnv + "}"
			keys = append(keys, p.KeyEnv)
		}
		models := map[string]any{}
		for _, m := range p.Models {
			model := map[string]any{"name": m.Name}
			window, output, _ := opencodeModelLimit(modelWindow(p, m), modelOutput(p, m), reserved, setting, selected == p.ID+"/"+m.ID)
			// OpenCode auto-compacts at limit.input - compaction.reserved.
			model["limit"] = map[string]any{"context": window, "output": output, "input": window}
			models[m.ID] = model
		}
		name := p.Name
		if name == "" {
			name = p.ID
		}
		document[p.ID] = map[string]any{"npm": p.NPM, "name": name, "options": options, "models": models}
	}
	return document, keys, nil
}

func passThrough(allowed map[string]bool) []string {
	out := []string{}
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if ok && allowed[key] {
			out = append(out, item)
		}
	}
	return out
}

type turn struct {
	compactionThreshold int64
	compactionSource    string
	lastOutput          atomic.Int64 // unix nanos of the last stdout line
	id, expectedSession string
	started             bool
	// recreated says the turn was delivered as a resumed one but runs fresh:
	// the stored session directory was gone (Start), so the handle was dropped.
	recreated bool
	docker    bool
	// activity answers ToolProcessSince for a Docker turn whose launcher has turn_activity; nil otherwise.
	activity       *adapter.DockerActivity
	identity       *adapter.ContainerIdentity
	cmd            *exec.Cmd
	events         chan adapter.Event
	done           chan struct{}
	mu             sync.Mutex
	cancel         bool
	cancelSignaled bool
	// cancelCh is closed exactly once when the turn is asked to end (Cancel, or the Start context's end through it):
	// the scan's Finish waits on it instead of the cap while a handler is inside Emit, so a cancelled turn's end does
	// not hang on a consumer that never drains.
	cancelCh chan struct{}
	stopOnce sync.Once
	reap     adapter.Reaper // set as soon as the process has been waited for, before the exit is reported
	// scanGate is the turn's stdout scan, stored by run as soon as the scan exists (adapter.StdoutScan): emit consults
	// it, and run seals it right before the exit record, so nothing queues behind that record.
	scanGate atomic.Pointer[adapter.StdoutScan]
	exit     adapter.ExitInfo
	err      error
	next     int
	// stderrCapture receives the harness's stderr as it is written (the per-agent output log); see adapter.TurnSpec.StderrSink.
	stderrCapture io.Writer
	// conv is the turn's conversation log (nil when it has none); see adapter.TurnSpec.ConversationSink.
	conv *adapter.Conversation
}

// LastOutput is when the harness last wrote any stdout line, parsed or not,
// which the supervisor's idle deadline counts as liveness.
func (t *turn) LastOutput() time.Time { return time.Unix(0, t.lastOutput.Load()) }

func (t *turn) Container() (string, bool) {
	if t.identity == nil {
		return "", false
	}
	return t.identity.Container()
}

// ToolProcessSince says whether a tool call is running: OpenCode reports a tool part only once it has finished (its JSON output has no
// event for the start), so a long silent command is visible only as a process under the harness that began after its last output. A Docker
// turn runs its tools in a container, out of reach of the process table: its launcher is asked instead when it has turn_activity, and
// otherwise it reports nothing.
func (t *turn) ToolProcessSince(since time.Time) bool {
	if t.cmd.Process == nil || t.reap.Reaped() {
		return false
	}
	if t.docker {
		return t.activity != nil && t.activity.Busy(since)
	}
	return adapter.ToolProcessSince(t.cmd.Process.Pid, since)
}

func (t *turn) Events() <-chan adapter.Event { return t.events }

// ProcessIdentity is the process this turn created: the harness itself, or the launcher that runs it in a container. The process leads its
// own group (Setpgid, where the command is built), so the group's id is the pid.
func (t *turn) ProcessIdentity() (pid, pgid int) {
	if t.cmd == nil || t.cmd.Process == nil {
		return 0, 0
	}
	pid = t.cmd.Process.Pid
	return pid, pid
}

func (t *turn) Cancel() error {
	t.activity.Stop() // a probe in flight answers nothing a cancelled turn needs
	select {
	case <-t.done:
		return nil
	default:
	}
	// The channel is closed before the reaped check: a cancel that arrives after the process has been reaped leaves
	// nothing to signal, but the scan's wait inside Emit — a handler queueing the turn's output into a full event
	// channel with no deadline — is still bounded by the turn's own cancel, and the supervisor's timeout and stall
	// paths cancel exactly there.
	t.signalStop()
	t.mu.Lock()
	if t.reap.Reaped() { // nothing left to cancel, and no intent to record for a process that ended by itself
		t.mu.Unlock()
		return nil
	}
	t.cancel = true
	if t.cancelSignaled || t.cmd.Process == nil {
		t.mu.Unlock()
		return nil
	}
	err := adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGTERM, t.reap.Reaped)
	if err == nil {
		t.cancelSignaled = true
	}
	t.mu.Unlock()
	if err != nil {
		return err
	}
	go adapter.KillAfter(t.cmd.Process.Pid, 5*time.Second, t.done, t.reap.Reaped)
	return nil
}

// Terminate asks the turn's process group to end (SIGTERM) and waits up to grace for it to go on its own; only then is it
// killed. A launcher in a container traps the signal, ends the session in the container and exits 143 once it is gone,
// which is how a caller tells a confirmed end from a kill. It records the cancel intent like Cancel and returns whether
// the process ended on the terminate.
func (t *turn) Terminate(grace time.Duration) bool {
	t.activity.Stop()
	select {
	case <-t.done:
		return true
	default:
	}
	t.signalStop()
	t.mu.Lock()
	if t.reap.Reaped() {
		t.mu.Unlock()
		return true
	}
	t.cancel = true
	if t.cmd.Process == nil {
		t.mu.Unlock()
		return false
	}
	t.cancelSignaled = true
	t.mu.Unlock()
	_ = adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGTERM, t.reap.Reaped)
	select {
	case <-t.done:
		return true
	case <-time.After(grace):
	}
	_ = adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGKILL, t.reap.Reaped)
	return false
}

// signalStop closes the turn's cancelCh exactly once: the turn has been asked to end, so the scan's wait inside Emit is
// bounded by the turn's own cancel rather than the cap.
func (t *turn) signalStop() { t.stopOnce.Do(func() { close(t.cancelCh) }) }

// stop ends OpenCode's process group like Cancel, but records no cancel intent: the turn is not cancelled, it has its answer.
func (t *turn) stop() {
	t.mu.Lock()
	reaped := t.reap.Reaped()
	t.mu.Unlock()
	if reaped || t.cmd.Process == nil {
		return
	}
	_ = adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGTERM, t.reap.Reaped)
	go adapter.KillAfter(t.cmd.Process.Pid, 5*time.Second, t.done, t.reap.Reaped)
}

// answerToolName is how OpenCode names the answer tool in its events.
func answerToolName(name string) bool {
	return name == "mcp__aimebu__submit_answer" || name == "aimebu_submit_answer"
}

// toolResultText renders an MCP tool result the way the conversation log does: the text blocks of a content list, or the raw JSON.
func toolResultText(raw json.RawMessage) string {
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(raw, &result) == nil && len(result.Content) > 0 {
		var parts []string
		for _, block := range result.Content {
			if block.Text != "" {
				parts = append(parts, block.Text)
			}
		}
		return strings.Join(parts, "\n")
	}
	return adapter.ConversationJSON(raw)
}

func (t *turn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exit, t.err
}

// ocTokens is the per-message token usage OpenCode reports on a step, a summary message or an explicit compaction marker.
type ocTokens struct {
	Input     *int64 `json:"input"`
	Output    *int64 `json:"output"`
	Reasoning *int64 `json:"reasoning"`
	Cache     struct {
		Read  *int64 `json:"read"`
		Write *int64 `json:"write"`
	} `json:"cache"`
}

func (t ocTokens) usable() bool {
	return t.Input != nil || t.Output != nil || t.Reasoning != nil || t.Cache.Read != nil || t.Cache.Write != nil
}

// contextSize is what the next request of the session would carry: input, output, reasoning, cache reads and cache writes, the same
// sum compact.go measures through OpenCode's message endpoint.
func (t ocTokens) contextSize() int64 {
	value := func(p *int64) int64 {
		if p == nil {
			return 0
		}
		return *p
	}
	return value(t.Input) + value(t.Output) + value(t.Reasoning) + value(t.Cache.Read) + value(t.Cache.Write)
}

type ocEvent struct {
	Type      string   `json:"type"`
	SessionID string   `json:"sessionID"`
	Summary   bool     `json:"summary"`
	Tokens    ocTokens `json:"tokens"`
	Message   struct {
		Role    string `json:"role"`
		Summary bool   `json:"summary"`
	} `json:"message"`
	Info struct {
		Role    string   `json:"role"`
		Summary bool     `json:"summary"`
		Tokens  ocTokens `json:"tokens"`
	} `json:"info"`
	Part struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Reason  string `json:"reason"`
		CallID  string `json:"callID"`
		Tool    string `json:"tool"`
		Summary bool   `json:"summary"`
		State   struct {
			Status string          `json:"status"`
			Input  json.RawMessage `json:"input"`
			Output json.RawMessage `json:"output"`
		} `json:"state"`
		Tokens ocTokens `json:"tokens"`
		Cost   *float64 `json:"cost"`
	} `json:"part"`
	Error struct {
		Name string `json:"name"`
		Data struct {
			Message    string `json:"message"`
			StatusCode int    `json:"statusCode"`
		} `json:"data"`
	} `json:"error"`
}

// nativeCompaction reports an assistant summary or an explicit in-stream compaction marker for this session. The stream's marker is
// checked before the synthetic step-drop rule.
func nativeCompaction(e ocEvent) bool {
	typ := strings.ToLower(e.Type)
	if typ == "message_end" || typ == "turn_end" {
		role := e.Message.Role
		if role == "" {
			role = e.Info.Role
		}
		if role != "" && !strings.EqualFold(role, "assistant") {
			return false
		}
		if e.Summary || e.Part.Summary || e.Message.Summary || e.Info.Summary {
			return true
		}
		partType := strings.ToLower(e.Part.Type)
		return strings.Contains(partType, "compact") || partType == "summary" || partType == "summarized"
	}
	if strings.Contains(typ, "compact") {
		return true
	}
	switch typ {
	case "summarize", "summary", "summarized", "summary_end":
		return true
	}
	return false
}

func (e ocEvent) contextTokens() (int64, bool) {
	for _, tokens := range []ocTokens{e.Part.Tokens, e.Tokens, e.Info.Tokens} {
		if tokens.usable() {
			return tokens.contextSize(), true
		}
	}
	return 0, false
}

// usageTotals sums the steps of one turn: a tool-using turn is several steps.
type usageTotals struct {
	in, out               int64
	cacheRead, cacheWrite int64
	haveRead, haveWrite   bool
	cost                  float64
	haveCost              bool // some step reported a cost; none means the cost is unknown, not zero
	contextNow            int64
	seen                  bool
}

func (u *usageTotals) add(e ocEvent) {
	u.seen = true
	tokens := e.Part.Tokens
	if tokens.Input != nil {
		u.in += *tokens.Input
	}
	if tokens.Output != nil {
		u.out += *tokens.Output
	}
	if tokens.Cache.Read != nil {
		u.cacheRead, u.haveRead = u.cacheRead+*tokens.Cache.Read, true
	}
	if tokens.Cache.Write != nil {
		u.cacheWrite, u.haveWrite = u.cacheWrite+*tokens.Cache.Write, true
	}
	if tokens.usable() {
		u.contextNow = tokens.contextSize()
	} else {
		u.contextNow = 0
	}
	if e.Part.Cost != nil {
		u.cost += *e.Part.Cost
		u.haveCost = true
	}
}

// scanState is what one pass over the harness's stdout JSONL produced: the answer candidate, an accepted submit_answer input, the
// summed usage, the session and step state, and the scan error if any. The scan goroutine fills it; run turns it into the turn's
// outcome once the process has been reaped and the stream is finished or abandoned.
type scanState struct {
	candidate, submitted []byte
	usage                usageTotals
	lastError            string
	sessionSeen, stopped bool
	accepted             bool
	scanError            error
}

// stdoutScanner carries the scan's own state beside it: the compaction peak the synthetic rule compares each step against (reset
// after an emission), the suppression flag the stream's own compaction marker sets, the session the stream named first, and
// whether the accepting step's usage has been taken already.
type stdoutScanner struct {
	state              scanState
	peak               int64
	suppressSynthetic  bool
	firstSession       string
	acceptingStepUsage bool
}

// scanLine handles one line of the harness's stdout for the scan goroutine: the events of the stream, the conversation log, and
// the per-line state the turn's outcome is computed from once the scan ends.
func (t *turn) scanLine(s *stdoutScanner, line []byte) {
	state := &s.state
	t.lastOutput.Store(time.Now().UnixNano())
	var event ocEvent
	if json.Unmarshal(line, &event) != nil {
		if len(bytes.TrimSpace(line)) > 0 {
			t.conv.Event("(not an event)")
		}
		return
	}
	if state.accepted {
		if event.Type == "step_finish" && !s.acceptingStepUsage {
			state.usage.add(event)
			s.acceptingStepUsage = true
		}
		return
	}
	if event.Type == "tool_use" {
		// OpenCode reports a tool part once, already finished; the log keeps it even when the turn ends on this call.
		transcribeTool(t.conv, line)
	}
	if event.SessionID != "" {
		switch {
		case t.started && event.SessionID != t.expectedSession, state.sessionSeen && event.SessionID != s.firstSession:
			state.scanError = errors.New("OpenCode session ID changed")
			return
		case !state.sessionSeen:
			state.sessionSeen, s.firstSession = true, event.SessionID
			if !t.started {
				// A recreated turn vouches for its own fresh session: the marker
				// lets the server record the new handle and directory in place of
				// the lost ones instead of refusing the differing handle.
				t.emit(adapter.Event{Kind: adapter.EventNativeSessionStarted, NativeSessionHandle: event.SessionID, NativeSessionRecreated: t.recreated})
			}
		}
	}
	if nativeCompaction(event) {
		pre := s.peak
		if pre <= 0 {
			pre = state.usage.contextNow
		}
		post, _ := event.contextTokens()
		t.emit(adapter.Event{Kind: adapter.EventCompaction, Compaction: &adapter.Compaction{PreTokens: pre, PostTokens: post}})
		s.peak = post
		s.suppressSynthetic = true
	}
	switch event.Type {
	case "step_start":
		// Only the final step's text is the answer; earlier steps narrate.
		state.candidate, state.stopped = nil, false
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type})
	case "text":
		// A step's reply can arrive as several text parts; they are the
		// consecutive pieces of one message, so they join without a separator.
		if event.Part.Text != "" {
			state.candidate = append(state.candidate, event.Part.Text...)
		}
		t.conv.Assistant(event.Part.Text)
	case "tool_use":
		if answerToolName(event.Part.Tool) {
			if event.Part.State.Status == "completed" && len(event.Part.State.Input) > 0 && validAnswer(event.Part.State.Input) {
				state.submitted = append([]byte(nil), event.Part.State.Input...)
			}
			// An OpenCode worker that is told "End the turn now." may keep calling the tool (empty answers every few seconds until
			// the turn limit), so acceptance ends the turn here instead of waiting for OpenCode to stop.
			if event.Part.State.Status == "completed" && state.submitted != nil && state.sessionSeen &&
				toolResultText(event.Part.State.Output) == agenttools.AnswerAccepted {
				state.accepted = true
				t.stop()
			}
		}
		name, command := adapter.ToolOverview(event.Part.Tool, adapter.ToolArgsSummary(event.Part.State.Input))
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type, Tools: []adapter.ToolEvent{{ID: event.Part.CallID, Name: name, Command: command}, {ID: event.Part.CallID, Done: true}}})
	case "step_finish":
		state.usage.add(event)
		state.stopped = event.Part.Reason == "stop"
		now, usable := event.contextTokens()
		if !usable {
			now = state.usage.contextNow
		}
		if s.suppressSynthetic {
			s.suppressSynthetic = false
			if now > s.peak {
				s.peak = now
			}
		} else if now > 0 && s.peak > 0 && now*10 <= s.peak*7 {
			t.emit(adapter.Event{Kind: adapter.EventCompaction, Compaction: &adapter.Compaction{PreTokens: s.peak, PostTokens: now}})
			s.peak = now
		} else if now > s.peak {
			s.peak = now
		}
	case "error":
		state.lastError = formatError(event)
		t.conv.Error(state.lastError)
	default:
		t.conv.Event(event.Type)
	}
}

func (t *turn) run(stdout, stderr io.ReadCloser) {
	defer close(t.events)
	defer close(t.done)
	defer t.activity.Stop()
	var tail adapter.StderrTail
	output := io.Writer(&tail)
	if capture := adapter.JoinWriters(t.stderrCapture); capture != nil {
		output = io.MultiWriter(&tail, capture)
	}
	stderrDone := make(chan struct{})
	stderrProgress := make(chan struct{}, 1)
	filtered := t.identity.FilterWithActivity(output, t.activity) // the launcher's exec ID line is the activity's and the container identity's, not the harness's output
	go func() {
		defer close(stderrDone)
		adapter.CopyStderr(filtered, stderr, stderrProgress)
		_ = filtered.Close()
	}()

	// The JSONL scan runs beside the wait, not before it (adapter.ScanStdout): OpenCode may exit while a descendant that inherited
	// stdout still holds the pipe open, and waiting for EOF before cmd.Wait would hold the turn — and the agent — open with it.
	// run reaps the process first, then gives the scan a drain grace to finish the lines it can still read; on timeout the helper
	// closes the read end under the scanner. A forced close is the end of the stream, not a scan error, so an answer parsed before
	// it stays terminal.
	var scanner stdoutScanner
	scan := adapter.ScanStdout(stdout, t.cmd.Process.Pid, t.reap.Reaped, func(line []byte) {
		t.scanLine(&scanner, line)
	})
	t.scanGate.Store(scan)
	waitErr := t.cmd.Wait()
	t.reap.MarkReaped()
	scanError := scan.Finish(stdout, adapter.StdoutGrace, t.cancelCh)
	// The scan has ended — its last handler call has returned — before any scan state is read or written: an abandoned
	// handler can still be writing scanner.state, including its own scanError (adapter.StdoutScan.Done).
	<-scan.Done()
	if scanError != nil {
		scanner.state.scanError = scanError
	}
	if scanner.state.submitted != nil {
		scanner.state.candidate = scanner.state.submitted
	}
	terminal := scanner.state.sessionSeen && scanner.state.stopped && scanner.state.candidate != nil && scanner.state.lastError == "" && scanner.state.scanError == nil
	if scanner.state.accepted {
		scanner.state.candidate = scanner.state.submitted
		terminal = scanner.state.scanError == nil
	}
	// What the steps cost is known whether or not the turn finished; one that did not is recorded as partial, so a failed or killed turn's
	// spend still counts against the limits.
	if scanner.state.usage.seen {
		in, out := scanner.state.usage.in, scanner.state.usage.out
		total := scanner.state.usage.contextNow
		spent := &adapter.Usage{TokensIn: &in, TokensOut: &out, ContextUsed: &total, Partial: !terminal}
		if t.compactionThreshold > 0 {
			spent.CompactionThreshold = &t.compactionThreshold
			spent.CompactionThresholdSource = t.compactionSource
		}
		if scanner.state.usage.haveCost {
			cost := scanner.state.usage.cost
			spent.CostEstimate = &cost
		}
		if scanner.state.usage.haveRead {
			spent.TokensCacheRead = &scanner.state.usage.cacheRead
		}
		if scanner.state.usage.haveWrite {
			spent.TokensCacheWrite = &scanner.state.usage.cacheWrite
		}
		t.emit(adapter.Event{Kind: adapter.EventUsage, Usage: spent})
	}
	if terminal {
		t.emit(adapter.Event{Kind: adapter.EventFinalAnswer, Answer: scanner.state.candidate})
	}
	// The harness has exited, so its stderr is complete; a descendant that inherited the pipe may still hold it open. The drain is
	// bounded once the process has been reaped (adapter.DrainStderr): what the harness wrote is still drained, what a descendant
	// writes after it is not waited for.
	adapter.DrainStderr(stderrDone, stderr, stderrProgress, adapter.StderrGrace)
	exit := adapter.ExitInfo{TerminalEvent: terminal}
	if waitErr != nil && !scanner.state.accepted { // our own SIGTERM after the acceptance is how the turn ends, not a failure
		if status, ok := waitErr.(*exec.ExitError); ok {
			exit.ExitCode = status.ExitCode()
		} else {
			exit.ExitCode = 1
		}
	}
	// A started turn that died before OpenCode said anything about a session
	// never reached the stored thread: its exit says the session was lost, so
	// the server forgets the handle and the notes come back for one fresh
	// retry (a repeat is a fresh turn and fails normally). Only a plain exit 1
	// counts: a signal means the turn was killed, not that the resume failed.
	if t.started && !scanner.state.accepted && !scanner.state.sessionSeen {
		if status, ok := waitErr.(*exec.ExitError); ok && status.ExitCode() == 1 {
			exit.SessionRecreated = true
		}
	}
	exit.SessionRecreated = exit.SessionRecreated || t.recreated
	if !terminal {
		exit.StderrTail = tail.String()
		if scanner.state.lastError != "" {
			exit.ErrorEvent = adapter.SanitizeStderr("OpenCode error: " + scanner.state.lastError)
		}
	}
	t.mu.Lock()
	exit.CancelIntent = t.cancel
	t.exit, t.err = exit, scanner.state.scanError
	t.mu.Unlock()
	// The scan is sealed before the exit record is queued (adapter.StdoutScan.Seal): a handler the cap cut loose can
	// keep running, but its emissions are dropped from here on, so nothing queues behind the exit record whatever it
	// does. Queueing the exit record still needs a consumer that drains the events channel — the helper bounds the
	// scan and the drains it owns, not this send.
	scan.Seal()
	t.emitExit(adapter.Event{Kind: adapter.EventProcessExit, Exit: &exit})
	// An abandoned scan's last handler may still be parked in emit: the exit record queued behind it stays last, and the
	// deferred close of the events channel must not run until that send has returned (adapter.StdoutScan.Done).
	<-scan.Done()
}

// formatError renders an error event as "Name (HTTP 429): message" so the
// provider's own words, which the server matches usage-limit wording against,
// and its status code both reach the evidence.
func formatError(e ocEvent) string {
	name := e.Error.Name
	if name == "" {
		name = "error"
	}
	if e.Error.Data.StatusCode != 0 {
		name = fmt.Sprintf("%s (HTTP %d)", name, e.Error.Data.StatusCode)
	}
	if e.Error.Data.Message == "" {
		return name
	}
	return name + ": " + e.Error.Data.Message
}

// emit queues an event, unless the stdout scan has been sealed (adapter.StdoutScan.Seal): run seals the scan right
// before it emits the exit record, and an emission the seal drops can never queue behind that record, whatever a
// handler the cap cut loose goes on to do. An emission the gate runs holds the scan's lock while it queues, so it
// lands wholly before the exit record or not at all.
func (t *turn) emit(event adapter.Event) {
	if gate := t.scanGate.Load(); gate != nil {
		gate.Emit(func() { t.enqueue(event) })
		return
	}
	t.enqueue(event)
}

// emitExit queues the exit record itself: the seal exists to guard it, so it bypasses the gate.
func (t *turn) emitExit(event adapter.Event) {
	t.enqueue(event)
}

// enqueue assigns the event its source id and queues it.
func (t *turn) enqueue(event adapter.Event) {
	t.mu.Lock()
	if event.SourceEventID == "" {
		event.SourceEventID = fmt.Sprintf("%s:%04d", t.id, t.next)
		t.next++
	}
	t.mu.Unlock()
	t.events <- event
}

// validAnswer is the toolbox's own check: a call it rejected still reads as completed to the harness, so only an input that parses is adopted.
func validAnswer(input []byte) bool {
	_, err := answer.Parse(input, false)
	return err == nil
}
