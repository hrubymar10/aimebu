// Package codex adapts one Codex CLI exec invocation to an aimebu turn.
package codex

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/prompt"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
	"github.com/hrubymar10/aimebu/v2/internal/harness"
	"github.com/hrubymar10/aimebu/v2/internal/pricing"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

type Adapter struct {
	Command       string
	AllowNative   bool
	Variant       string
	RuntimeRoot   string
	AuthPath      string
	version       string
	stderrCapture io.Writer
	stdoutCapture io.Writer
	// compactWait and compactWindow shorten the compaction's budget and its
	// post-budget confirmation grace in tests; zero keeps the defaults.
	compactWait   time.Duration
	compactWindow time.Duration
}

// compactionBudget bounds one manual compaction's wait.
func (a *Adapter) compactionBudget() time.Duration {
	if a.compactWait > 0 {
		return a.compactWait
	}
	return compactTimeout
}

// compactionGrace bounds the confirmation that follows the budget.
func (a *Adapter) compactionGrace() time.Duration {
	if a.compactWindow > 0 {
		return a.compactWindow
	}
	return compactConfirmGrace
}

func New(runtimeRoot string) *Adapter {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		if userHome, err := os.UserHomeDir(); err == nil {
			home = filepath.Join(userHome, ".codex")
		}
	}
	return &Adapter{Command: "codex", Variant: "native", AllowNative: true, RuntimeRoot: runtimeRoot, AuthPath: filepath.Join(home, "auth.json")}
}

func NewDocker() *Adapter { return &Adapter{Command: "codex-docker", Variant: "docker"} }

func (a *Adapter) variant() string {
	if a.Variant == "" {
		return "native"
	}
	return a.Variant
}

func (a *Adapter) CatalogIdentity() (string, string) { return "codex", a.variant() }

func (a *Adapter) Catalog() []adapter.CatalogEntry {
	version := a.version
	if version == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, a.Command, "--version")
		cmd.Env = childEnv("")
		if a.variant() == "docker" {
			cmd.Env = append(cmd.Env, "CODEX_LAUNCH_FLAGS=")
		}
		out, err := cmdprobe.Output(cmd) // bounded by the deadline, not by helpers the launcher leaves behind
		if err != nil {
			return nil
		}
		version = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "codex-cli "))
	}
	if version == "" {
		return nil
	}
	osName := runtime.GOOS
	if a.variant() == "docker" {
		osName = "linux"
	}
	return []adapter.CatalogEntry{{Tool: "codex", Version: version, Environment: adapter.Environment{Variant: a.variant(), OS: osName, Container: a.variant() == "docker"}}}
}

func (a *Adapter) Capabilities(version string, environment adapter.Environment) adapter.Capabilities {
	if version != "0.162.1" || environment.Variant != a.variant() || environment.OS != "linux" {
		return adapter.Capabilities{}
	}
	return adapter.Capabilities{SchemaFlag: true, CancelConfirmed: a.variant() == "native"}
}

func (a *Adapter) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	if a.variant() == "native" && !a.AllowNative {
		return nil, errors.New("native execution disabled; use the docker variant")
	}
	if err := adapter.RequireSpecFields(spec, false); err != nil {
		return nil, err
	}
	if spec.NativeSessionStarted && spec.NativeSessionHandle == "" {
		return nil, errors.New("resumed turn requires native session handle")
	}
	if a.variant() == "docker" {
		if err := adapter.DockerCheckout(spec.CheckoutPath); err != nil {
			return nil, err
		}
	}
	if a.variant() == "native" && a.RuntimeRoot == "" {
		return nil, errors.New("Codex runtime root required")
	}
	// The person's own MCP servers, read once for the turn: the tables for the private config and the variables to pass go together.
	var own userMCP
	if a.variant() == "native" && spec.Mode == adapter.ModeNormal && !spec.IsolateUserMCP {
		own = readUserMCP(a.AuthPath)
	}
	runtimeDir, err := a.prepareRuntime(spec, own)
	if err != nil {
		return nil, err
	}
	// The command guard rides a per-turn PreToolUse hook (commandguard.go): the override that installs it is a global flag, before the exec
	// subcommand, and a hook outside the person's config is untrusted, so a guarded turn bypasses hook trust for itself.
	guardArgs, _, guardInstalled, err := a.commandGuard(spec, runtimeDir)
	if err != nil {
		return nil, err
	}
	input, err := turnInput(spec)
	if err != nil {
		return nil, err
	}
	visibleCheckout, err := adapter.VisiblePath(spec, spec.CheckoutPath)
	if err != nil {
		return nil, err
	}
	args := []string{"-C", visibleCheckout}
	var agentKey []string
	var forwardNames []string // the names a Docker launcher hands the harness by name, beside the key (none natively)
	var otelEnv []string      // the host otel headers, for a container by name, never in the argument list
	if a.variant() == "native" && spec.Mode == adapter.ModeNormal && spec.AgentTools != nil {
		// The private config names the variable (env_vars), and the key itself is only in this process's environment.
		agentKey = []string{adapter.AgentKeyEnv + "=" + spec.AgentTools.Key}
	}
	if a.variant() == "docker" && spec.Mode == adapter.ModeNormal {
		endpoint, header, err := adapter.DockerMCPAt(spec.AgentTools, spec.Agent.ID, spec.AgentServerURL)
		if err != nil {
			return nil, err
		}
		// The key is read from the forwarded variable, never put in the argument list (ps shows those to every local user).
		agentKey = []string{adapter.DockerAgentKeyEnv(header)}
		forwardNames = []string{adapter.AgentKeyEnv}
		config := "mcp_servers.aimebu_docker={url=" + strconv.Quote(endpoint) + ",bearer_token_env_var=" + strconv.Quote(adapter.AgentKeyEnv) + "}"
		// The person's own remote servers, as overrides of their own (the container's config.toml is ignored, see below), then aimebu's own two
		// entries, last, so nothing before them can replace either.
		if !spec.IsolateUserMCP {
			for _, override := range userDockerOverrides() {
				args = append(args, "-c", override)
			}
		}
		args = append(args, "-c", `mcp_servers.aimebu={command="true",enabled=false}`, "-c", config)
	}
	// The person's own telemetry, in every mode: --ignore-user-config would
	// drop it, so the [otel] table is rebuilt as overrides, with loopback
	// endpoints rewritten to the address the container reaches the host on and
	// the header values in an environment variable instead of the argument
	// list. A correction or diagnostic turn carries the table too: the
	// collector sees every turn kind (docs/adapter.md, "A host `otel` table is
	// carried"). A table that cannot be carried whole is carried not at all:
	// a partial one could point telemetry at the wrong place.
	if a.variant() == "docker" {
		if table, ok := a.otelForTurn(spec); ok {
			otelArgs, otelHeaders, err := otelDockerCodexArgs(table)
			if err != nil {
				log.Printf("codex: the [otel] table of the host config is not carried: %v", err)
			} else {
				args = append(args, otelArgs...)
				for variable, value := range otelHeaders {
					forwardNames = append(forwardNames, variable)
					otelEnv = append(otelEnv, variable+"="+value)
				}
				sort.Strings(otelEnv)
				sort.Strings(forwardNames)
			}
		}
	}
	configPath := compactionConfigPath(a.variant(), spec, a.AuthPath)
	if spec.Mode == adapter.ModeNormal {
		args = append(args, compactionArgs(compactionLimitForTurn(spec, configPath))...)
		args = append(args, guardArgs...)
		if guardInstalled {
			args = append(args, "--dangerously-bypass-hook-trust")
		}
		args = append(args, "-c", "compact_prompt="+strconv.Quote(prompt.CompactInstructions))
		args = append(args, "--dangerously-bypass-approvals-and-sandbox")
	} else {
		args = append(args, "-a", "never", "-s", "read-only")
	}
	if spec.Agent.Effort != nil {
		// A cold exec turn passes the effort as a config override, beside the MCP
		// ones above (a global -c before the exec subcommand). An effort the
		// harness cannot pass is refused here, before the process starts; the warm
		// session's turn/start carries the same refusal (warm_turn.go).
		if !adapter.EffortSupported("codex", *spec.Agent.Effort) {
			return nil, adapter.EffortRefusal("codex", *spec.Agent.Effort)
		}
		args = append(args, "-c", `model_reasoning_effort="`+*spec.Agent.Effort+`"`)
	}
	args = append(args, "exec")
	// Keep the container's mounted auth.json, but never load its user's MCPs.
	// This is an exec flag rather than a global Codex flag.
	if a.variant() == "docker" {
		args = append(args, "--ignore-user-config")
	}
	if spec.NativeSessionStarted {
		args = append(args, "resume")
	}
	schemaFile := filepath.Join(runtimeDir, "schema.json")
	schemaPath, err := adapter.VisiblePath(spec, schemaFile)
	if err != nil {
		return nil, err
	}
	args = append(args, "--json", "-m", spec.Agent.Model, "--output-schema", schemaPath)
	if spec.NativeSessionStarted {
		args = append(args, spec.NativeSessionHandle)
	}
	args = append(args, "-")
	command := a.Command
	if spec.LauncherPath != "" {
		command = spec.LauncherPath
	}
	cmd := exec.Command(command, adapter.LauncherArgs(spec, args)...)
	cmd.Dir = spec.CheckoutPath
	if a.variant() == "docker" {
		cmd.Env = append(childEnv(""), "CODEX_LAUNCH_FLAGS=")
	} else {
		cmd.Env = childEnv(runtimeDir, own.envVars...) // what the person's own MCP servers ask Codex to hand them
	}
	cmd.Env = adapter.AppendForwardEnv(adapter.LauncherEnv(cmd.Env, spec.LauncherEnvRefs), forwardNames...)
	cmd.Env = append(cmd.Env, agentKey...)
	cmd.Env = append(cmd.Env, otelEnv...)
	var identity *adapter.ContainerIdentity
	if a.variant() == "docker" && spec.LauncherReportsContainer {
		identity = &adapter.ContainerIdentity{}
		cmd.Env = append(cmd.Env, adapter.DockerReportExecIDEnv+"=1")
	}
	cmd.Env = adapter.QuietEnv(cmd.Env, a.variant() == "docker")
	cmd.Env = adapter.GuardEnv(spec, cmd.Env, a.variant() == "docker", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// stdout and stderr are pipes we own (adapter.OwnStreams): cmd.Wait must reap the harness without waiting on, or closing, the
	// read ends the scan and the drain still use — a descendant that inherited a write end would otherwise hold the turn open past
	// the harness's own exit.
	stdout, stderr, start, err := adapter.OwnStreams(cmd)
	if err != nil {
		return nil, err
	}
	// A shared checkout can be cleaned between preparation and process launch.
	// Restore a missing schema at the last point before the CLI reads it.
	if err := ensureSchema(schemaFile, codexSchemaFor(spec)); err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		return nil, err
	}
	rolloutHome := runtimeDir
	if a.variant() == "docker" {
		rolloutHome = ""
		if spec.LauncherCodexHome != "" && filepath.IsAbs(spec.LauncherCodexHome) {
			rolloutHome = spec.LauncherCodexHome
		}
	}
	t := &turn{id: spec.TurnID, model: spec.Agent.Model, expectedSession: spec.NativeSessionHandle, started: spec.NativeSessionStarted, cmd: cmd, events: make(chan adapter.Event, 128), done: make(chan struct{}), cancelCh: make(chan struct{}), stderrCapture: adapter.JoinWriters(a.stderrCapture, spec.StderrSink), stdoutCapture: a.stdoutCapture, conv: adapter.ConversationFor(spec), codexHome: rolloutHome, identity: identity}
	if limit := compactionLimitForTurn(spec, configPath); limit > 0 {
		t.compactionLimit = &limit
		t.compactionSource = "setting_" + spec.Compaction.Source
	}
	go func() { _, _ = stdin.Write(input); _ = stdin.Close() }()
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

// turnDeltasFor is the instruction text ahead of the turn JSON on standard input, with the role's output contract.
func turnDeltasFor(dispatcher bool) prompt.Deltas {
	return prompt.Deltas{
		Opening:     "Complete this aimebu turn from the JSON below.",
		Role:        "Obey context.role_body.",
		Attachments: prompt.AttachmentGetTool,
		Output:      prompt.ReturnOneObject(dispatcher) + " " + "For visual_plan blocks, data is a JSON-encoded object string; the server accepts and renders that object." + " " + prompt.HumanResponse("choices"),
		Ack:         prompt.AckByReaction + " Call mcp__aimebu__react with the message ID or number and one emoji.",
		Closing:     prompt.OutsideRoomContext,
	}
}

// turnPrompt is the shipped worker text; a turn whose context carries prompt overrides builds its own (see promptFor).
var turnPrompt = prompt.Build(turnDeltasFor(false))

func promptFor(spec adapter.TurnSpec) string {
	deltas := turnDeltasFor(adapter.IsDispatcherTurn(spec))
	if spec.Agent.Variant == "docker" {
		deltas.Ack = prompt.AckByReaction + " Call mcp__aimebu_docker__react with the message ID or number and one emoji."
	}
	return prompt.ForContext(deltas, prompt.Build(deltas), spec.ContextJSON)
}

// keepAliveText is the instruction of a keep-alive turn: in the turn's JSON, after the unchanged instruction text, so everything a real turn sends
// ahead of it (and the arguments of the process) stays the same.
func keepAliveText(spec adapter.TurnSpec) string {
	if !spec.KeepAlive {
		return ""
	}
	return "This is a cache keep-alive, not work. Reply with an empty messages array and do nothing else: no commands, no messages."
}

// KeepAliveTool says this adapter can run a keep-alive turn (adapter.KeepAliver).
func (a *Adapter) KeepAliveTool() string { return "codex" }

func turnInput(spec adapter.TurnSpec) ([]byte, error) {
	data, err := json.Marshal(struct {
		TurnID       string          `json:"turn_id"`
		AgentID      string          `json:"agent_id"`
		Notes        json.RawMessage `json:"notes"`
		Context      json.RawMessage `json:"context"`
		AllowedTools []string        `json:"allowed_tools"`
		KeepAlive    string          `json:"keep_alive,omitempty"`
	}{spec.TurnID, spec.Agent.ID, spec.NotesJSON, prompt.WithoutOverrides(spec.ContextJSON), spec.AllowedTools, keepAliveText(spec)})
	if err != nil {
		return nil, err
	}
	return []byte(promptFor(spec) + string(data)), nil
}

func childEnv(runtimeDir string, extra ...string) []string {
	extra = adapter.UserEnvNames(extra)
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true,
		"LC_ALL": true, "LC_CTYPE": true, "TERM": true, "TMPDIR": true, "OPENAI_API_KEY": true,
		"OPENAI_BASE_URL": true, "HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true,
		"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
		"DOCKER_HOST": true, "DOCKER_CONTEXT": true, "DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true}
	for _, name := range extra {
		allowed[name] = true
	}
	out := []string{}
	for _, item := range os.Environ() {
		key, _, ok := strings.Cut(item, "=")
		if ok && allowed[key] {
			out = append(out, item)
		}
	}
	// The adapter's own value is written last, so nothing before it can replace it.
	if runtimeDir != "" {
		out = append(out, "CODEX_HOME="+runtimeDir)
	}
	return out
}

var dispatcherResponseSchema = []byte(`{"type":"object","additionalProperties":false,"required":["messages"],"properties":{"messages":{"type":"array","maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["room","body","reply_to","attachments","ask","handoff","outcome","force","visual_plan","appendix_pages","needs_attention","proposed_answers","open_questions","expects_replies"],"properties":{"room":{"type":"string"},"body":{"type":"string"},"reply_to":{"type":["string","null"],"description":"Use a delivered note's no or message_id, or one verified with message_get; otherwise null. Never invent a number."},"attachments":{"type":["array","null"],"items":{"type":"string"}},"ask":{"type":["object","null"],"additionalProperties":false,"required":["kind","text","options","free_text"],"properties":{"kind":{"type":"string","enum":["question","approval"]},"text":{"type":"string"},"options":{"type":["array","null"],"description":"For a blocking ask with known choices, include 2-8 concrete options; do not leave this empty.","items":{"type":"string"}},"free_text":{"type":["boolean","null"]}}},"handoff":{"type":["boolean","null"]},"outcome":{"type":["string","null"],"enum":["done","partial","failed",null],"description":"If a required command fails and prevents completion, hand off with outcome failed and explain the cause in the body."},"force":{"type":["boolean","null"]},"visual_plan":{"type":["array","null"],"maxItems":80,"items":{"type":"object","additionalProperties":false,"required":["id","type","title","data","order"],"properties":{"id":{"type":["string","null"]},"type":{"type":"string"},"title":{"type":["string","null"]},"data":{"type":"string"},"order":{"type":["integer","null"]}}}},"appendix_pages":{"type":["array","null"],"maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["title","body"],"properties":{"title":{"type":["string","null"]},"body":{"type":"string"}}}},"needs_attention":{"type":["boolean","null"]},"proposed_answers":{"type":["array","null"],"maxItems":4,"description":"For a nonblocking human response, set needs_attention true and offer 2-4 concrete choices; do not combine with ask or open_questions.","items":{"type":"string"}},"open_questions":{"type":["array","null"],"maxItems":10,"items":{"type":"object","additionalProperties":false,"required":["question","description","options"],"properties":{"question":{"type":"string"},"description":{"type":["string","null"]},"options":{"type":"array","minItems":2,"maxItems":8,"items":{"type":"string"}}}}},"expects_replies":{"type":["array","null"],"description":"Dispatchers only: on an assignment message, the distinct agent IDs expected to reply; each must be a current non-self, non-lead member addressed in this room. Otherwise null.","items":{"type":"string"}}}}}}}`)

var responseSchema = schemaWithoutExpectsReplies(dispatcherResponseSchema)

// schemaWithoutExpectsReplies derives the worker schema from the dispatcher schema: expects_replies is absent from its required list and properties.
func schemaWithoutExpectsReplies(full []byte) []byte {
	var doc map[string]any
	if err := json.Unmarshal(full, &doc); err != nil {
		panic(err)
	}
	messages := doc["properties"].(map[string]any)["messages"].(map[string]any)
	items := messages["items"].(map[string]any)
	required := items["required"].([]any)
	filtered := make([]any, 0, len(required))
	for _, field := range required {
		if field != "expects_replies" {
			filtered = append(filtered, field)
		}
	}
	items["required"] = filtered
	delete(items["properties"].(map[string]any), "expects_replies")
	data, err := json.Marshal(doc)
	if err != nil {
		panic(err)
	}
	return data
}

// codexSchemaFor returns the per-turn output schema: diagnostic, dispatcher, or worker.
func codexSchemaFor(spec adapter.TurnSpec) []byte {
	if spec.Mode == adapter.ModeDiagnostic {
		return diagnosticSchema
	}
	if adapter.IsDispatcherTurn(spec) {
		return dispatcherResponseSchema
	}
	return responseSchema
}

var diagnosticSchema = []byte(`{"type":"object","additionalProperties":false,"required":["messages","reconciliation"],"properties":{"messages":{"type":"array","maxItems":0,"items":{"type":"object","additionalProperties":false,"required":["room","body"],"properties":{"room":{"type":"string"},"body":{"type":"string"}}}},"reconciliation":{"type":"object","additionalProperties":false,"required":["status","findings"],"properties":{"status":{"type":"string","enum":["clean","uncertain"]},"findings":{"type":"array","items":{"type":"string"}}}}}}`)

// ForgetAgent deletes the generated config that holds the agent's key. The next start writes it again.
func (a *Adapter) ForgetAgent(agentID string) {
	if a.RuntimeRoot == "" {
		return
	}
	hash := sha256.Sum256([]byte(agentID))
	_ = os.Remove(filepath.Join(a.RuntimeRoot, hex.EncodeToString(hash[:]), "config.toml"))
}

// SweepKeys deletes every generated config under the runtime root. An older supervisor wrote the agent's key into one; the next turn of an
// agent writes its config again, without a key.
func (a *Adapter) SweepKeys() {
	if a.RuntimeRoot == "" {
		return
	}
	matches, _ := filepath.Glob(filepath.Join(a.RuntimeRoot, "*", "config.toml"))
	for _, path := range matches {
		_ = os.Remove(path)
	}
}

func (a *Adapter) prepareRuntime(spec adapter.TurnSpec, own userMCP) (string, error) {
	hash := sha256.Sum256([]byte(spec.Agent.ID))
	root := a.RuntimeRoot
	if a.variant() == "docker" {
		root = runtimeignore.RuntimeSubdir(spec.CheckoutPath, "codex-schemas")
	}
	dir := filepath.Join(root, hex.EncodeToString(hash[:]))
	if err := os.MkdirAll(dir, 0700); err != nil {
		return "", err
	}
	if err := os.Chmod(dir, 0700); err != nil {
		return "", err
	}
	if err := removeStaleCommandGuardRules(dir); err != nil {
		return "", err
	}
	if a.variant() == "native" && a.AuthPath != "" {
		if _, err := os.Stat(a.AuthPath); err == nil {
			link := filepath.Join(dir, "auth.json")
			if target, err := os.Readlink(link); err == nil && target != a.AuthPath {
				return "", fmt.Errorf("Codex auth link points to unexpected path")
			} else if os.IsNotExist(err) {
				if err := os.Symlink(a.AuthPath, link); err != nil {
					return "", err
				}
			} else if err != nil {
				return "", err
			}
		} else if !os.IsNotExist(err) {
			return "", err
		}
	}
	if err := writePrivate(filepath.Join(dir, "schema.json"), codexSchemaFor(spec)); err != nil {
		return "", err
	}
	if _, _, _, err := a.commandGuard(spec, dir); err != nil {
		return "", err
	}
	if a.variant() == "docker" {
		// A Docker turn's CODEX_HOME is the container's own (--ignore-user-config keeps its config out), so the generated per-agent directory
		// here is only the turn's schema and file drop: there is no CODEX_HOME on this machine to write a rules file into.
		return dir, nil
	}
	config, err := codexConfig(spec)
	if err != nil {
		return "", err
	}
	if own.tables != "" {
		// The person's own MCP servers, next to aimebu's entry, which is the only one under that name (see user_mcp.go).
		config = append(config, []byte("\n# the person's own MCP servers, copied from their Codex config\n"+own.tables)...)
	}
	if fragment := a.otelNativeFragment(spec); fragment != "" {
		// The person's own [otel] table: a native turn runs with this private
		// CODEX_HOME, so without the copy their collector would never see a
		// native turn's telemetry. Header values stay in this 0600 file, out
		// of the process list.
		config = append(config, []byte("\n# the person's own telemetry settings, copied from their Codex config\n"+fragment)...)
	}
	configPath := filepath.Join(dir, "config.toml")
	if existing, err := os.ReadFile(configPath); err == nil && string(existing) == string(config) {
		return dir, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if err := writePrivate(configPath, config); err != nil {
		return "", err
	}
	return dir, nil
}

func codexConfig(spec adapter.TurnSpec) ([]byte, error) {
	if spec.Mode != adapter.ModeNormal || spec.AgentTools == nil {
		return []byte("# aimebu private Codex runtime\n"), nil
	}
	command, args, env, err := adapter.BridgeEntry(spec.AgentTools, spec.Agent.ID, "", spec.CheckoutPath)
	if err != nil {
		return nil, err
	}
	var b strings.Builder
	b.WriteString("compact_prompt = ")
	b.WriteString(strconv.Quote(prompt.CompactInstructions))
	b.WriteString("\n")
	b.WriteString("[mcp_servers.aimebu]\ncommand = ")
	b.WriteString(strconv.Quote(command))
	b.WriteString("\nargs = [")
	for i, arg := range args {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(strconv.Quote(arg))
	}
	// The key is not in this file: Codex hands the bridge the variable of that name from its own environment.
	b.WriteString("]\nenv_vars = [" + strconv.Quote(adapter.AgentKeyEnv) + "]\n[mcp_servers.aimebu.env]\n")
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b.WriteString(name)
		b.WriteString(" = ")
		b.WriteString(strconv.Quote(env[name]))
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

func writePrivate(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".aimebu-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if err := tmp.Chmod(0600); err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func ensureSchema(path string, schema []byte) error {
	data, err := os.ReadFile(path)
	if err == nil && string(data) == string(schema) {
		return nil
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	return writePrivate(path, schema)
}

type turn struct {
	compactionLimit            *int64
	compactionSource           string
	lastOutput                 atomic.Int64 // unix nanos of the last stdout line
	id, model, expectedSession string
	started                    bool
	cmd                        *exec.Cmd
	events                     chan adapter.Event
	done                       chan struct{}
	mu                         sync.Mutex
	cancel                     bool
	// cancelCh is closed exactly once when the turn is asked to end (Cancel, Terminate, Kill, or the Start context's
	// end through Cancel): the scan's Finish waits on it instead of the cap while a handler is inside Emit, so a
	// cancelled turn's end does not hang on a consumer that never drains.
	cancelCh chan struct{}
	stopOnce sync.Once
	reap     adapter.Reaper // set as soon as the process has been waited for, before the exit is reported
	// scanGate is the turn's stdout scan, stored by run as soon as the scan exists (adapter.StdoutScan): emit consults
	// it, and run seals it right before the exit record, so nothing queues behind that record.
	scanGate      atomic.Pointer[adapter.StdoutScan]
	exit          adapter.ExitInfo
	err           error
	next          int
	stderrCapture io.Writer
	stdoutCapture io.Writer
	conv          *adapter.Conversation // the turn's conversation log, nil when it has none
	codexHome     string                // private CODEX_HOME, or the Docker launcher's reported home
	identity      *adapter.ContainerIdentity
}

// LastOutput is when the harness last wrote any stdout line, parsed or not.
// The supervisor's idle deadline counts it as liveness, so a long generation
// that only streams partial output is not mistaken for a stall.
func (t *turn) LastOutput() time.Time { return time.Unix(0, t.lastOutput.Load()) }

func (t *turn) Container() (string, bool) {
	if t.identity == nil {
		return "", false
	}
	return t.identity.Container()
}

func (t *turn) Events() <-chan adapter.Event { return t.events }

// ProcessIdentity is the harness process this turn runs in. The process leads its own group (Setpgid, where the command is built), so the
// group's id is the pid.
func (t *turn) ProcessIdentity() (pid, pgid int) {
	if t.cmd == nil || t.cmd.Process == nil {
		return 0, 0
	}
	pid = t.cmd.Process.Pid
	return pid, pid
}

func (t *turn) Cancel() error {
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
	t.mu.Unlock()
	if t.cmd.Process == nil {
		return nil
	}
	if err := adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGTERM, t.reap.Reaped); err != nil {
		return err
	}
	go func() {
		select {
		case <-t.done:
		case <-time.After(5 * time.Second):
			_ = t.Kill()
		}
	}()
	return nil
}

// Terminate asks the turn's process group to end (SIGTERM) and waits up to grace for it to go on its own; only then is it killed. A launcher in a
// container traps the signal, ends the session in the container and exits 143 once it is gone, which is how a caller tells a confirmed end from a
// kill, and without this the supervisor could only Cancel a containerized ping (a kill of the wrapper after five seconds, which confirms nothing). It
// records the cancel intent like Cancel and returns whether the process ended on the terminate.
func (t *turn) Terminate(grace time.Duration) bool {
	select {
	case <-t.done:
		return true
	default:
	}
	// The channel is closed before the reaped check, for the same reason Cancel's is: the scan's wait inside Emit is
	// bounded by the turn's own cancel whatever the order of the reap and the terminate.
	t.signalStop()
	t.mu.Lock()
	if t.reap.Reaped() {
		t.mu.Unlock()
		return true
	}
	t.cancel = true
	t.mu.Unlock()
	if t.cmd.Process != nil {
		_ = adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGTERM, t.reap.Reaped)
	}
	select {
	case <-t.done:
		return true
	case <-time.After(grace):
	}
	if t.cmd.Process != nil {
		_ = adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGKILL, t.reap.Reaped)
	}
	return false
}

func (t *turn) Kill() error {
	select {
	case <-t.done:
		return nil
	default:
	}
	// The channel is closed before the reaped check, for the same reason Cancel's is: the scan's wait inside Emit is
	// bounded by the turn's own cancel whatever the order of the reap and the kill.
	t.signalStop()
	t.mu.Lock()
	if t.reap.Reaped() {
		t.mu.Unlock()
		return nil
	}
	t.cancel = true
	t.mu.Unlock()
	if t.cmd.Process == nil {
		return nil
	}
	return adapter.SignalGroup(t.cmd.Process.Pid, syscall.SIGKILL, t.reap.Reaped)
}

// signalStop closes the turn's cancelCh exactly once: the turn has been asked to end, so the scan's wait inside Emit is
// bounded by the turn's own cancel rather than the cap.
func (t *turn) signalStop() { t.stopOnce.Do(func() { close(t.cancelCh) }) }

func (t *turn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exit, t.err
}

// codexScan carries what one pass over the harness's stdout produced, beside the state the scan's own loop needs: the answer
// candidate, whether the turn completed or failed, a non-transient error event waiting for what follows it, the thread the
// stream named, the usage the turn.completed events reported, and the logical scan error a changed thread ID sets.
type codexScan struct {
	candidate    []byte
	completed    bool
	failed       bool
	pendingError json.RawMessage // a non-transient error event: fatal unless turn.completed follows it
	errorEvent   string
	sawThread    bool
	threadID     string
	pendingUsage []*adapter.Usage
	scanError    error
}

// scanLine handles one line of the harness's stdout for the scan goroutine: the events of the stream, the conversation log, and
// the per-line state the turn's outcome is computed from once the scan ends.
func (t *turn) scanLine(s *codexScan, line []byte) {
	t.lastOutput.Store(time.Now().UnixNano())
	if t.stdoutCapture != nil {
		_, _ = t.stdoutCapture.Write(line)
		_, _ = t.stdoutCapture.Write([]byte{'\n'})
	}
	event, known := harness.ParseCodex(line)
	if !known {
		if t.conv.Active() && len(bytes.TrimSpace(line)) > 0 {
			if event.Type == "" {
				t.conv.Event("(not an event)")
			} else {
				t.conv.Event(event.Type)
			}
		}
		return
	}
	switch event.Type {
	case "thread.compacted":
		t.emit(adapter.Event{Kind: adapter.EventCompaction, Compaction: &adapter.Compaction{}})
	case "thread.started":
		id := harness.CodexThreadID(event)
		if id == "" || t.started && id != t.expectedSession || s.sawThread && id != s.threadID {
			s.scanError = fmt.Errorf("Codex thread ID missing or changed")
			return
		}
		if s.sawThread {
			return
		}
		s.sawThread = true
		s.threadID = id
		if !t.started {
			t.emit(adapter.Event{Kind: adapter.EventNativeSessionStarted, NativeSessionHandle: id})
		}
	case "turn.started":
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type})
	case "item.started", "item.updated", "item.completed":
		if event.Type != "item.updated" {
			transcribeItem(t.conv, event.Type, itemOf(event.Raw), event.Type == "item.completed")
		}
		if text, ok := harness.CodexAgentMessage(event); ok {
			s.candidate = append(s.candidate[:0], text...)
		} else {
			activity := adapter.Event{Kind: adapter.EventActivity, Summary: event.Type}
			if id, tool := harness.CodexToolItem(event); tool && event.Type != "item.updated" {
				entry := adapter.ToolEvent{ID: id, Done: event.Type == "item.completed"}
				if !entry.Done {
					if _, name, input, ok := toolDetail(itemOf(event.Raw)); ok {
						entry.Name, entry.Command = adapter.ToolOverview(name, adapter.ToolArgsSummary(input))
					}
				}
				activity.Tools = []adapter.ToolEvent{entry}
			}
			t.emit(activity)
		}
	case "turn.completed":
		s.completed = true
		if s.pendingError != nil {
			// The turn went on to complete: the error was a notice, not its end.
			transcribeNotice(t.conv, s.pendingError, true)
			s.pendingError = nil
		}
		input, output := harness.CodexUsage(event)
		cached := harness.CodexCachedInput(event)
		written := harness.CodexCacheWrite(event)
		consistent := input != nil && *input >= 0
		if consistent {
			shares := int64(0)
			if cached != nil {
				shares += *cached
			}
			if written != nil {
				shares += *written
			}
			consistent = shares >= 0 && shares <= *input
		}
		// Codex reports input_tokens as the whole input, cached part included (cached_input_tokens is a share of it, as in the
		// Responses API it passes through). Cache writes are another share. Split the three categories so a cost estimate and
		// usage view do not count either cache share as ordinary input as well.
		if input != nil && (cached != nil || written != nil) {
			fresh := *input
			if cached != nil {
				fresh -= *cached
			}
			if written != nil {
				fresh -= *written
			}
			fresh = max(fresh, 0)
			input = &fresh
		}
		usage := &adapter.Usage{TokensIn: input, TokensOut: output, TokensCacheRead: cached, TokensCacheWrite: written}
		usage.CompactionThreshold, usage.CompactionThresholdSource = t.compactionLimit, t.compactionSource
		if consistent {
			// The figures are the thread's running totals, not one request's own: whether that request crossed the model's
			// long-prompt threshold is unknown, so the estimate prices them at the base rate and stays an estimate. The store
			// charges each turn the difference from the session's previous total, and totals priced at the base rate on both
			// sides keep every difference a turn's own spend instead of repricing the whole history at the long rates.
			if cost := pricing.EstimateAtBaseRate(t.model, input, output, cached, written); cost != nil {
				usage.CostEstimate, usage.CostSource = cost, "estimated"
			}
		}
		// exec reports the thread's running totals in turn.completed.usage, not the turn's own: the figures include every earlier
		// turn of a resumed thread (the same totals the warm path baselines against), so the store subtracts the session's previous
		// totals. A thread's first turn is its own usage, and marking it cumulative too seeds the store's baseline with it.
		usage.TokensCumulative = true
		if usage.CostEstimate != nil {
			usage.CostCumulative = true
		}
		s.pendingUsage = append(s.pendingUsage, usage)
	case "turn.failed":
		s.failed = true
		s.errorEvent = adapter.SanitizeStderr(string(event.Raw))
		transcribeFailure(t.conv, event.Raw)
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type})
	case "error":
		// Codex prints "Reconnecting... N/5" as an error while it retries; that, or any error a turn.completed follows, must not
		// withhold the answer. A transient notice is a warning at once; another error waits for what follows.
		s.errorEvent = adapter.SanitizeStderr(string(event.Raw))
		if transientError(failureMessage(event.Raw)) {
			transcribeNotice(t.conv, event.Raw, true)
		} else {
			if s.pendingError != nil {
				transcribeFailure(t.conv, s.pendingError)
			}
			s.pendingError = append(json.RawMessage(nil), event.Raw...)
		}
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type})
	}
}

func (t *turn) run(stdout, stderr io.ReadCloser) {
	var tail adapter.StderrTail
	output := io.Writer(&tail)
	if t.stderrCapture != nil {
		output = io.MultiWriter(&tail, t.stderrCapture)
	}
	stderrDone := make(chan struct{})
	stderrProgress := make(chan struct{}, 1)
	filtered := t.identity.Filter(output)
	go func() {
		defer close(stderrDone)
		adapter.CopyStderr(filtered, stderr, stderrProgress)
		_ = filtered.Close()
	}()
	// The scan runs beside the wait, not before it (adapter.ScanStdout): Codex may exit while a descendant that inherited stdout
	// still holds the pipe open, and waiting for EOF before cmd.Wait would hold the turn — and the agent — open with it. run reaps
	// the process first, then gives the scan a drain grace to finish the lines it can still read; on timeout the helper closes the
	// read end under the scanner. A forced close is the end of the stream, not a scan error, so an answer parsed before it stays
	// terminal.
	var s codexScan
	scan := adapter.ScanStdout(stdout, t.cmd.Process.Pid, t.reap.Reaped, func(line []byte) {
		t.scanLine(&s, line)
	})
	t.scanGate.Store(scan)
	waitErr := t.cmd.Wait()
	t.reap.MarkReaped()
	scanError := scan.Finish(stdout, adapter.StdoutGrace, t.cancelCh)
	// The scan has ended — its last handler call has returned — before any scan state is read or written: an abandoned
	// handler can still be writing codexScan (adapter.StdoutScan.Done).
	<-scan.Done()
	if scanError != nil {
		s.scanError = scanError
	}
	if s.pendingError != nil {
		s.failed = true
		transcribeFailure(t.conv, s.pendingError)
	}
	if len(s.pendingUsage) > 0 {
		if s.threadID != "" && t.codexHome != "" && s.scanError == nil {
			used, window := codexRolloutContext(t.codexHome, s.threadID)
			for _, usage := range s.pendingUsage {
				usage.ContextUsed, usage.ContextWindow = used, window
			}
		}
		for _, usage := range s.pendingUsage {
			t.emit(adapter.Event{Kind: adapter.EventUsage, Usage: usage})
		}
	}
	terminal := s.sawThread && s.completed && !s.failed && s.candidate != nil && s.scanError == nil
	if terminal {
		t.emit(adapter.Event{Kind: adapter.EventFinalAnswer, Answer: s.candidate})
	}
	// The harness has exited, so its stderr is complete; a descendant that inherited the pipe may still hold it open. The drain is
	// bounded once the process has been reaped (adapter.DrainStderr): what the harness wrote is still drained, what a descendant
	// writes after it is not waited for.
	adapter.DrainStderr(stderrDone, stderr, stderrProgress, adapter.StderrGrace)
	exit := adapter.ExitInfo{TerminalEvent: terminal}
	if waitErr != nil {
		if status, ok := waitErr.(*exec.ExitError); ok {
			exit.ExitCode = status.ExitCode()
		} else {
			exit.ExitCode = 1
		}
	}
	if !terminal {
		exit.StderrTail = tail.String()
		exit.ErrorEvent = s.errorEvent
	}
	t.mu.Lock()
	exit.CancelIntent = t.cancel
	t.exit, t.err = exit, s.scanError
	t.mu.Unlock()
	// The scan is sealed before the exit record is queued (adapter.StdoutScan.Seal): a handler the cap cut loose can
	// keep running, but its emissions are dropped from here on, so nothing queues behind the exit record whatever it
	// does. Queueing the exit record still needs a consumer that drains the events channel — the helper bounds the
	// scan and the drains it owns, not this send.
	scan.Seal()
	t.emitExit(adapter.Event{Kind: adapter.EventProcessExit, Exit: &exit})
	// An abandoned scan's last handler may still be parked in emit: the exit record queued behind it stays last, and the
	// events channel is closed only once that send has returned (adapter.StdoutScan.Done).
	<-scan.Done()
	close(t.events)
	close(t.done)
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
