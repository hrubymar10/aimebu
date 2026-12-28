// Package pi adapts one Pi print invocation to an aimebu turn.
package pi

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
	"regexp"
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

type Adapter struct {
	Command     string
	Variant     string
	AllowNative bool
	RuntimeRoot string
	version     string
	// stdoutCapture receives the harness's stdout lines as they are scanned, before they are parsed (a test seam; nil in
	// production, copied into the turn); see turn.stdoutCapture.
	stdoutCapture io.Writer
}

func New(runtimeRoot string) *Adapter {
	return &Adapter{Command: "pi", Variant: "native", AllowNative: true, RuntimeRoot: runtimeRoot}
}

func NewDocker() *Adapter { return &Adapter{Command: "pi-docker", Variant: "docker"} }

func (a *Adapter) variant() string {
	if a.Variant == "" {
		return "native"
	}
	return a.Variant
}

func (a *Adapter) CatalogIdentity() (string, string) { return "pi", a.variant() }

func (a *Adapter) Catalog() []adapter.CatalogEntry {
	version := a.version
	if version == "" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, a.Command, "--version")
		if a.variant() == "docker" {
			cmd.Env = append(childEnv(""), "PI_LAUNCH_FLAGS=")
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
	osName := runtime.GOOS
	if a.variant() == "docker" {
		osName = "linux"
	}
	return []adapter.CatalogEntry{{Tool: "pi", Version: version, Environment: adapter.Environment{Variant: a.variant(), OS: osName, Container: a.variant() == "docker"}}}
}

func (a *Adapter) Capabilities(version string, environment adapter.Environment) adapter.Capabilities {
	if version != "1.1.0" || environment.Variant != a.variant() || environment.OS != "linux" {
		return adapter.Capabilities{}
	}
	return adapter.Capabilities{NoActionMode: true, CompactionEvents: true, Cost: true, CancelConfirmed: a.variant() == "native"}
}

// ForgetAgent deletes the generated MCP config that holds the agent's key. The next start writes it again.
func (a *Adapter) ForgetAgent(agentID string) {
	if a.RuntimeRoot == "" {
		return
	}
	sum := sha256.Sum256([]byte(agentID))
	_ = os.Remove(filepath.Join(a.RuntimeRoot, hex.EncodeToString(sum[:]), "mcp.json"))
}

// SweepKeys deletes every generated MCP config under the runtime root. An older supervisor wrote the agent's key into one; the next turn of an
// agent writes its config again, which names a variable instead of holding the key.
func (a *Adapter) SweepKeys() {
	if a.RuntimeRoot == "" {
		return
	}
	matches, _ := filepath.Glob(filepath.Join(a.RuntimeRoot, "*", "mcp.json"))
	for _, path := range matches {
		_ = os.Remove(path)
	}
}

func (a *Adapter) Start(ctx context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	if a.variant() == "native" && !a.AllowNative {
		return nil, errors.New("native execution disabled; use the docker variant")
	}
	if err := adapter.RequireSpecFields(spec, true); err != nil {
		return nil, err
	}
	if a.variant() == "docker" {
		if err := adapter.DockerCheckout(spec.CheckoutPath); err != nil {
			return nil, err
		}
	}
	sum := sha256.Sum256([]byte(spec.Agent.ID))
	sessionDir := filepath.Join(runtimeignore.RuntimeSubdir(spec.CheckoutPath, "pi-sessions"), hex.EncodeToString(sum[:]))
	if err := os.MkdirAll(sessionDir, 0700); err != nil {
		return nil, err
	}
	if err := adapter.ExcludeRuntimeState(spec.CheckoutPath); err != nil {
		return nil, err
	}
	visibleSessionDir, err := adapter.VisiblePath(spec, sessionDir)
	if err != nil {
		return nil, err
	}
	input, err := turnInput(spec)
	if err != nil {
		return nil, err
	}
	args := []string{"-p", "--mode", "json", "--model", spec.Agent.Model, "--session-id", spec.NativeSessionHandle,
		"--session-dir", visibleSessionDir, "--no-context-files", "--no-skills", "--no-approve"}
	if spec.Agent.Effort != nil {
		// An effort the harness cannot pass is refused here, before the process
		// starts (never silently clamped or relabeled). Pi itself may still clamp
		// the requested level to the model: what the launch passed is the requested
		// level, and the snapshot never claims the provider accepted it.
		if !adapter.EffortSupported("pi", *spec.Agent.Effort) {
			return nil, adapter.EffortRefusal("pi", *spec.Agent.Effort)
		}
		args = append(args, "--thinking", *spec.Agent.Effort)
	}
	command := a.Command
	if spec.LauncherPath != "" {
		command = spec.LauncherPath
	}
	var declaredWindow int64    // the model's declared context window, 0 when the catalog names none
	var appliedCompaction int64 // the threshold written into Pi's override, 0 when Pi keeps its own
	requestExecID := spec.LauncherReportsContainer
	var identity *adapter.ContainerIdentity
	var agentDir string
	var visibleAgentDir string // what the launcher's container sees, for a Docker turn
	var ownEnv []string        // variables the person's own MCP servers read, passed through to a native turn
	var endpoint string
	if spec.Mode == adapter.ModeNormal {
		// mcp__* names every MCP tool: Pi keeps an unmatched MCP tool registered but
		// inactive, and a direct one is never declared to the model until the allowlist
		// matches it (checked in Pi 1.1.0 and 1.6.0). The person's own servers are
		// exposed through codemode, which stays registered without being declared.
		tools := []string{"read", "bash", "edit", "write", "grep", "find", "ls", "mcp__*"}
		if a.variant() == "docker" {
			// The container runs the person's own Pi configuration, which may load the pi-mcp-adapter package instead of Pi's built-in MCP
			// support. The adapter names a server's tools <server>_<tool> (aimebu_run_command), not mcp__<server>__<tool>, so the
			// allowlist must match both spellings or the toolbox is connected but hidden from the model (observed live).
			tools = append(tools, "aimebu_*")
			// The aimebu entry reaches the container as a private mcp.json under the
			// mirrored checkout, in an agent directory that links the container's own
			// (models, login, packages) beside it; its header names the key's variable, which the launcher
			// hands over by name (HARNESS_DOCKER_FORWARD_ENV), so the key is in neither
			// argv nor a file.
			agentDir = filepath.Join(runtimeignore.RuntimeSubdir(spec.CheckoutPath, "pi"), hex.EncodeToString(sum[:]))
			if err := os.MkdirAll(agentDir, 0700); err != nil {
				return nil, err
			}
			if err := os.Chmod(agentDir, 0700); err != nil {
				return nil, err
			}
			if visibleAgentDir, err = adapter.VisiblePath(spec, agentDir); err != nil {
				return nil, err
			}
			// The server address as the container sees it: loopback becomes host.docker.internal.
			var aerr error
			endpoint, _, aerr = adapter.DockerMCPAt(spec.AgentTools, spec.Agent.ID, spec.AgentServerURL)
			if aerr != nil {
				return nil, aerr
			}
			// The launcher must hand the configuration and the key to the harness by name;
			// an older one would start Pi without either. A slow host delays the probe,
			// within its retry budget, instead of failing the turn (ProbedDockerFeatures).
			features, probeErr := adapter.ProbedDockerFeatures(ctx, command, spec.LauncherArgs, spec.CheckoutPath, adapter.DockerBaseEnv())
			if probeErr == nil {
				probeErr = adapter.CheckDockerFeature(features, "Pi", command, adapter.FeatureForwardEnv)
			}
			if probeErr == nil {
				probeErr = adapter.CheckDockerFeature(features, "Pi", command, adapter.FeatureRunCommand)
			}
			if probeErr != nil {
				return nil, probeErr
			}
			if features[adapter.FeatureTurnActivity] {
				requestExecID = true
			}
			// Pi's models, login and packages live in the agent directory, which this turn replaces: link the container's own entries in.
			if err := layerAgentDir(ctx, command, spec.LauncherArgs, spec.CheckoutPath, visibleAgentDir, dockerLauncherRefs(spec.LauncherEnvRefs)); err != nil {
				return nil, err
			}
			// The compaction launch configuration, merged from the container's own settings and models (see the probe copy in the layer).
			declaredWindow, appliedCompaction = applyCompactionConfigFromProbe(agentDir, spec.Agent.Model, spec.Compaction)
		} else {
			if a.RuntimeRoot == "" {
				return nil, errors.New("Pi runtime root required")
			}
			agentDir = filepath.Join(a.RuntimeRoot, hex.EncodeToString(sum[:]))
			if err := os.MkdirAll(agentDir, 0700); err != nil {
				return nil, err
			}
			if err := os.Chmod(agentDir, 0700); err != nil {
				return nil, err
			}
			// The private directory would otherwise hide the person's providers and login: a model that only their
			// models.json defines would be "not found". Those two files are linked in; nothing else of theirs is.
			if err := linkUserFiles(agentDir, userAgentDir(), nativeLinked...); err != nil {
				return nil, err
			}
			// The compaction launch configuration, from the person's models.json (linked above); their settings stay out.
			declaredWindow, appliedCompaction = applyCompactionConfig(agentDir, userAgentDir(), spec.Agent.Model, spec.Compaction)
			var aerr error
			endpoint, _, aerr = adapter.NativeMCP(spec.AgentTools, spec.Agent.ID)
			if aerr != nil {
				return nil, aerr
			}
		}
		// The person's own servers (see user_mcp.go), then aimebu's entry, which replaces one of that name.
		servers := map[string]any{}
		var own map[string]json.RawMessage
		var envVars []string
		if !spec.IsolateUserMCP {
			own, envVars = userMCPServers(userAgentDir(), "aimebu", spec.NativeSessionHandle, a.variant() == "docker")
		}
		for name, entry := range own {
			servers[name] = entry
		}
		ownEnv = envVars
		if len(own) > 0 {
			// A server of the person's is exposed through Pi's codemode tool unless its entry says otherwise, and the allowlist must name it.
			tools = append(tools, "codemode")
		}
		if adapter.OffersAnswerTool("pi", spec) {
			endpoint = adapter.AnswerToolEndpoint(endpoint, spec.TurnID)
		}
		servers["aimebu"] = map[string]any{"url": endpoint, "headers": map[string]string{"Authorization": "Bearer ${" + adapter.AgentKeyEnv + "}"}, "exposure": "direct"}
		config, err := json.Marshal(map[string]any{"mcpServers": servers})
		if err != nil {
			return nil, err
		}
		if err := writePrivate(filepath.Join(agentDir, "mcp.json"), config); err != nil {
			return nil, err
		}
		// The project's command guard: one generated extension, loaded explicitly, that blocks a matching bash tool call with the shared refusal
		// and gives every bash call a default timeout when the model named none. It is written on every turn that acts (a correction or
		// diagnostic turn may not run bash at all), into the private agent directory, so a changed setting reaches the next turn even in a warm
		// process; the Docker layer leaves a real file there alone (internal/commandguard).
		guardArgs, err := writeCommandGuardExtension(spec, agentDir)
		if err != nil {
			return nil, err
		}
		args = append(args, guardArgs...)
		// The bounded Ollama Cloud model is supplied by the user's installed
		// provider extension. Load only that extension into this private Pi
		// agent directory; do not import the user's other packages.
		if a.variant() != "docker" {
			if extension := ollamaCloudExtension(); extension != "" {
				args = append(args, "--extension", extension)
			}
		}
		args = append(args, "--tools", strings.Join(tools, ","))
	} else {
		// A restricted turn (a correction or a diagnostic) resumes the same stored session, so the oversized-session check
		// reads the same catalog a normal native turn's compaction override comes from. A Docker turn's catalog lives in
		// the container and is read only by a normal turn's layer step, so its window stays unknown here.
		if a.variant() == "native" {
			if models, err := os.ReadFile(filepath.Join(userAgentDir(), "models.json")); err == nil {
				declaredWindow, _, _ = declaredModel(models, spec.Agent.Model)
			}
		}
		args = append(args, "--tools", "read,grep,find,ls", "--no-mcp")
	}
	// A stored native session larger than the model's declared context window never fits: Pi ends such a turn silently
	// (exit 0, no answer, no provider error — the oversized-session incident). Before the turn starts, the session is
	// compacted with the same explicit Compact operation a turn marked compact_session gets, in its own tool-free process
	// while no turn of the session runs. A compact that fails leaves the stored session unusable, so the turn is not
	// started: the start failure's evidence names the stored size and the declared window and classifies as a context
	// overflow, so the agent continues on a fresh native session with the overflow handoff, the way it continues an
	// overflow the harness itself reported. The nothing-left-to-compact refusal is the exception: nothing is left to
	// compact, so the refusal is a no-op success and the turn starts on the original stored session without a
	// precompaction event. A session whose size or whose declared window is unknown skips the check; the
	// named silent-exit evidence ("Pi exited 0 before the end of a model turn") is the backstop.
	var preCompaction *adapter.Compaction
	if spec.NativeSessionStarted && spec.NativeSessionHandle != "" && declaredWindow > 0 {
		if used, ok := storedSessionTokens(sessionDir, spec.NativeSessionHandle); ok && used > declaredWindow {
			compaction, compactErr := a.Compact(ctx, spec)
			switch {
			case errors.Is(compactErr, adapter.ErrSessionUncompactable):
			case compactErr != nil:
				return nil, oversizeSessionError(used, declaredWindow, compactErr)
			default:
				preCompaction = &compaction
			}
		}
	}
	cmd := exec.Command(command, adapter.LauncherArgs(spec, args)...)
	// Pi print mode accepts a prompt from piped stdin. Keep large batches out
	// of argv, where Linux caps each argument at 128 KiB.
	cmd.Stdin = bytes.NewReader(input)
	cmd.Dir = spec.CheckoutPath
	if a.variant() == "docker" {
		// The launcher's environment, not the harness's: it carries the configuration
		// directory and the key only as variables the launcher forwards by name, so
		// neither value can appear in argv. An owner's reference to one of these names
		// configures the launcher, not the agent, and is ignored.
		env := childEnv("")
		env = append(env, "PI_LAUNCH_FLAGS=", "PI_CODING_AGENT_DIR="+visibleAgentDir,
			adapter.AgentKeyEnv+"="+spec.AgentTools.Key)
		if requestExecID {
			identity = &adapter.ContainerIdentity{}
			env = append(env, adapter.DockerReportExecIDEnv+"=1")
		}
		// One list names everything the launcher hands over by name; the key's name merges into it.
		env = adapter.AppendForwardEnv(env, "PI_CODING_AGENT_DIR", adapter.AgentKeyEnv)
		cmd.Env = adapter.LauncherEnv(env, dockerLauncherRefs(spec.LauncherEnvRefs))
	} else {
		cmd.Env = childEnv(agentDir, ownEnv...)
		cmd.Env = adapter.LauncherEnv(cmd.Env, spec.LauncherEnvRefs)
		if agentDir != "" && spec.AgentTools != nil {
			// mcp.json names the variable in aimebu's Authorization header (Pi expands it), so the key is only in this process's environment.
			cmd.Env = append(cmd.Env, adapter.AgentKeyEnv+"="+spec.AgentTools.Key)
		}
	}
	cmd.Env = adapter.QuietEnv(cmd.Env, a.variant() == "docker")
	cmd.Env = adapter.GuardEnv(spec, cmd.Env, a.variant() == "docker", command)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// stdout and stderr are pipes we own (adapter.OwnStreams): cmd.Wait must reap the harness without waiting on, or closing, the
	// read ends the scan and the drain still use — a descendant that inherited a write end would otherwise hold the turn open past
	// the harness's own exit.
	stdout, stderr, start, err := adapter.OwnStreams(cmd)
	if err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		return nil, err
	}
	t := &turn{id: spec.TurnID, expectedSession: spec.NativeSessionHandle, started: spec.NativeSessionStarted, resumedSession: spec.NativeSessionStarted,
		cmd: cmd, events: make(chan adapter.Event, 128), done: make(chan struct{}), cancelCh: make(chan struct{}), stderrCapture: spec.StderrSink, stdoutCapture: a.stdoutCapture, conv: adapter.ConversationFor(spec), identity: identity}
	if appliedCompaction > 0 && spec.Compaction != nil {
		t.compactionThreshold = appliedCompaction
		t.compactionSource = "setting_" + spec.Compaction.Source
	}
	if preCompaction != nil {
		t.emit(adapter.Event{Kind: adapter.EventCompaction, SourceEventID: spec.TurnID + ":precompact", Compaction: preCompaction,
			Summary: fmt.Sprintf("session compacted before the turn (%d → %d tokens); the stored session exceeded the model's declared window",
				preCompaction.PreTokens, preCompaction.PostTokens)})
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

// commandGuardExtensionFile is the name the generated command-guard extension has in the private agent directory: a real file there, not a
// directory entry the Docker layer links from the container's own agent directory, so the person's extensions are neither replaced nor hidden.
const commandGuardExtensionFile = "aimebu-command-guard.ts"

// writeCommandGuardExtension writes the guard extension into the private agent directory and returns the --extension arguments that load it, as
// the harness has to see the path (a Docker turn's container may see the checkout, and this directory, under another prefix). It is written
// even for a project with no pattern: the extension's default bash timeout is the other half of the guard (internal/commandguard).
func writeCommandGuardExtension(spec adapter.TurnSpec, agentDir string) ([]string, error) {
	if agentDir == "" {
		return nil, nil
	}
	host := filepath.Join(agentDir, commandGuardExtensionFile)
	if err := writePrivate(host, []byte(commandguard.PiExtension(spec.Agent.CommandGuardPatterns))); err != nil {
		return nil, err
	}
	visible, err := adapter.VisiblePath(spec, host)
	if err != nil {
		return nil, err
	}
	return []string{"--extension", visible}, nil
}

func ollamaCloudExtension() string {
	root := os.Getenv("PI_CODING_AGENT_DIR")
	if root == "" {
		if home, err := os.UserHomeDir(); err == nil {
			root = filepath.Join(home, ".pi", "agent")
		}
	}
	path := filepath.Join(root, "git", "github.com", "fgrehm", "pi-ollama-cloud", "index.ts")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
		return path
	}
	return ""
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

// legacyOutputFor is the output contract without the submit_answer tool, for the role's schema.
func legacyOutputFor(dispatcher bool) string {
	return prompt.ReturnOneObject(dispatcher) + " Visual plan blocks have type, optional title, and JSON data; appendix pages have optional title and Markdown body. " + prompt.HumanResponse("choices")
}

// turnDeltasFor is the instruction text for the role's output contract and schema.
func turnDeltasFor(dispatcher bool) prompt.Deltas {
	return prompt.Deltas{
		Opening:     "Complete this aimebu turn from the JSON below.",
		Role:        "Obey context.role_body.",
		Attachments: "use attachment_get when available. In Pi Docker, fetch an attachment ID from attachment_access.base_url plus the ID with an Authorization: Bearer header using attachment_access.bearer. Download only when needed to your own temporary directory; never echo the bearer.",
		Output:      prompt.ReturnOneObject(dispatcher) + " End the turn by calling the aimebu submit_answer tool with that answer object. Pass every field required by its schema; use null when a field does not apply. If the tool is unavailable, return the JSON object as text. Answer schema: <json-schema>" + string(answer.SchemaFor(dispatcher)) + "</json-schema>. " + "Visual plan blocks have type, optional title, and JSON data; appendix pages have optional title and Markdown body." + " " + prompt.HumanResponse("choices"),
		Ack:         "Acknowledge only with a reaction when available; never send acknowledgement-only or status-only messages. Call mcp__aimebu__react with the message ID or number and one emoji.",
		Closing:     prompt.OutsideRoomContext,
	}
}

// turnPrompt is the shipped worker text; a turn whose context carries prompt overrides builds its own (see promptFor).
var turnPrompt = prompt.Build(turnDeltasFor(false))

func promptFor(spec adapter.TurnSpec) string {
	dispatcher := adapter.IsDispatcherTurn(spec)
	deltas := turnDeltasFor(dispatcher)
	if spec.Agent.Variant == "docker" {
		deltas.Ack = "Acknowledge only with a reaction when available; never send acknowledgement-only or status-only messages. In Docker, call whichever reaction tool appears in your toolbox: mcp__aimebu__react or aimebu_react. Pass the message ID or number and one emoji."
	}
	if !adapter.OffersAnswerTool("pi", spec) {
		deltas.Output = legacyOutputFor(dispatcher)
	}
	return prompt.ForContext(deltas, prompt.Build(deltas), spec.ContextJSON)
}

func turnInput(spec adapter.TurnSpec) ([]byte, error) {
	var access map[string]string
	if spec.AttachmentBaseURL != "" && spec.AttachmentBearer != "" {
		access = map[string]string{"base_url": spec.AttachmentBaseURL, "bearer": spec.AttachmentBearer}
	}
	input, err := json.Marshal(struct {
		TurnID           string            `json:"turn_id"`
		Notes            json.RawMessage   `json:"notes"`
		Context          json.RawMessage   `json:"context"`
		AllowedTools     []string          `json:"allowed_tools"`
		AttachmentAccess map[string]string `json:"attachment_access,omitempty"`
	}{spec.TurnID, spec.NotesJSON, prompt.WithoutOverrides(spec.ContextJSON), spec.AllowedTools, access})
	if err != nil {
		return nil, err
	}
	return []byte(promptFor(spec) + string(input)), nil
}

func childEnv(agentDir string, extra ...string) []string {
	extra = adapter.UserEnvNames(extra)
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true,
		"LC_ALL": true, "LC_CTYPE": true, "TERM": true, "TMPDIR": true, "OLLAMA_API_KEY": true,
		"HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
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
	if agentDir != "" {
		out = append(out, "PI_CODING_AGENT_DIR="+agentDir)
	}
	return out
}

// dockerLauncherRefs drops an owner's references to the variables a Docker turn sets itself: its launch flags, the configuration directory and
// the key it forwards, and the launcher's own mode switches. A reference to one of them would configure the agent, or swap the agent's key for
// another variable's value, instead of configuring the launcher.
func dockerLauncherRefs(refs map[string]string) map[string]string {
	protected := map[string]bool{"PI_LAUNCH_FLAGS": true, "PI_CODING_AGENT_DIR": true}
	kept := make(map[string]string, len(refs))
	for target, source := range refs {
		if !protected[target] && !adapter.DockerControlEnvName(target) {
			kept[target] = source
		}
	}
	return kept
}

type turn struct {
	lastOutput          atomic.Int64 // unix nanos of the last stdout line
	id, expectedSession string
	started             bool
	resumedSession      bool
	cmd                 *exec.Cmd
	events              chan adapter.Event
	done                chan struct{}
	mu                  sync.Mutex
	cancel              bool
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
	// stdoutCapture receives each stdout line before scanLine parses it (a test seam, nil unless a test set it on the
	// Adapter); a test holds the scan at the final answer line through it, before the line is handled.
	stdoutCapture io.Writer
	// conv is the turn's conversation log (nil when it has none); see adapter.TurnSpec.ConversationSink.
	conv                *adapter.Conversation
	identity            *adapter.ContainerIdentity
	compactionThreshold int64
	compactionSource    string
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
	go adapter.KillAfter(t.cmd.Process.Pid, 5*time.Second, t.done, t.reap.Reaped)
	return nil
}

// Terminate asks the turn's process group to end (SIGTERM) and waits up to grace for it to go on its own; only then is it
// killed. A launcher in a container traps the signal, ends the session in the container and exits 143 once it is gone,
// which is how a caller tells a confirmed end from a kill. It records the cancel intent like Cancel and returns whether
// the process ended on the terminate.
func (t *turn) Terminate(grace time.Duration) bool {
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

// signalStop closes the turn's cancelCh exactly once: the turn has been asked to end, so the scan's wait inside Emit is
// bounded by the turn's own cancel rather than the cap.
func (t *turn) signalStop() { t.stopOnce.Do(func() { close(t.cancelCh) }) }

// stop ends Pi's process group like Cancel, but records no cancel intent: the turn is not cancelled, it has its answer.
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

// replyShape says what an assistant message holds: "reasoning only" when it has thinking but neither text nor a tool call.
func replyShape(content json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	thinking, other := false, false
	for _, block := range blocks {
		switch {
		case block.Type == "thinking":
			thinking = true
		case block.Type == "text" && strings.TrimSpace(block.Text) == "":
		default:
			other = true
		}
	}
	if thinking && !other {
		return "reasoning only"
	}
	return ""
}

// answerToolName is how Pi names the answer tool in its events.
func answerToolName(name string) bool {
	return name == "mcp__aimebu__submit_answer" || name == "aimebu_submit_answer"
}

func (t *turn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.exit, t.err
}

// piScan carries what one pass over the harness's stdout produced, beside the state the scan's own loop needs: the answer
// candidate, an accepted submit_answer input and its per-call arguments, the newest provider failure, the session and turn
// state, and how the newest assistant message ended, for the evidence of an exit without an answer.
type piScan struct {
	candidate, submitted []byte
	toolArgs             map[string]json.RawMessage
	// lastError is the newest provider failure Pi reported. Pi retries
	// retryable failures itself and may exit 0 once the retries run out, so
	// without it the only evidence of a silent exit is an unrelated stderr
	// line.
	lastError                          string
	settled, aborted, sessionConfirmed bool
	sawTurnEnd                         bool
	// accepted is set when aimebu_submit_answer returned its acceptance: the answer is final, Pi is stopped, and what it prints while it
	// dies is ignored. lastStop describes the newest assistant message, for the evidence of an exit without an answer.
	accepted            bool
	lastStop, lastShape string
	// erroredNoMessage records that the newest assistant message ended with a
	// provider error that carried no error message: no auto-retry event named
	// a failure either, so lastError stays empty and the exit would otherwise
	// end without any provider-error label. erroredMessageHadText says whether
	// that message carried any text, for the label's wording.
	erroredNoMessage, erroredMessageHadText bool
}

// scanLine handles one line of the harness's stdout for the scan goroutine: the events of the stream, the conversation log, and
// the per-line state the turn's outcome is computed from once the scan ends.
func (t *turn) scanLine(s *piScan, line []byte) {
	t.lastOutput.Store(time.Now().UnixNano())
	if t.stdoutCapture != nil {
		_, _ = t.stdoutCapture.Write(line)
		_, _ = t.stdoutCapture.Write([]byte{'\n'})
	}
	var event piEvent
	if json.Unmarshal(line, &event) != nil {
		if len(bytes.TrimSpace(line)) > 0 {
			t.conv.Event("(not an event)")
		}
		return
	}
	transcribe(t.conv, event, line)
	if s.accepted {
		return
	}
	switch event.Type {
	case "session":
		if event.ID != t.expectedSession {
			return
		}
		s.sessionConfirmed = true
		if !t.started {
			t.started = true
			t.emit(adapter.Event{Kind: adapter.EventNativeSessionStarted, NativeSessionHandle: event.ID})
		}
	case "auto_retry_start":
		if event.ErrorMessage != "" {
			s.lastError = event.ErrorMessage
		}
	case "auto_retry_end":
		switch {
		case event.Success != nil && *event.Success:
			s.lastError = ""
			// The retry recovered: an unnamed provider error before it no
			// longer describes the turn, so the exit drops the generic
			// provider-error label with it.
			s.erroredNoMessage, s.erroredMessageHadText = false, false
		case event.FinalError != "":
			s.lastError = event.FinalError
		}
	case "message_end", "turn_end":
		if event.Message.Role == "assistant" && event.Message.StopReason == "error" && event.Message.ErrorMessage != "" {
			s.lastError = event.Message.ErrorMessage
		}
		if event.Message.Role == "assistant" {
			s.lastShape = replyShape(event.Message.Content)
			s.lastStop = event.Message.StopReason
			s.erroredNoMessage = event.Message.StopReason == "error" && event.Message.ErrorMessage == ""
			s.erroredMessageHadText = assistantText(event.Message.Content) != ""
			if event.Type == "turn_end" {
				s.sawTurnEnd = true
			}
			// A provider-error assistant message is not an answer, even when
			// partial streamed text reached it: adopting that text would
			// deliver a truncated reply as the final answer and swallow the
			// provider failure. A reasoning-only message (thinking but no
			// text and no tool call) drops the candidate too: the stale text
			// of an earlier message must not hide the reasoning-only silent
			// exit that the final message names. An empty final message is
			// left alone — the earlier text stays deliverable, as today.
			if event.Message.StopReason == "error" || s.lastShape == "reasoning only" {
				s.candidate = nil
			} else if text := assistantText(event.Message.Content); text != "" {
				s.candidate = []byte(text)
			}
			if event.Type == "turn_end" {
				t.emitUsage(event.Message.Usage)
			}
		}
	case "agent_settled":
		s.settled, s.aborted = true, event.Aborted
	case "tool_execution_start":
		if answerToolName(event.ToolName) {
			s.toolArgs[event.ToolCallID] = append(json.RawMessage(nil), event.Args...)
		}
		name, command := adapter.ToolOverview(event.ToolName, adapter.ToolArgsSummary(event.Args))
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type, Tools: []adapter.ToolEvent{{ID: event.ToolCallID, Name: name, Command: command}}})
	case "tool_execution_end":
		if args, ok := s.toolArgs[event.ToolCallID]; ok {
			if !event.IsError && len(args) > 0 && validAnswer(args) {
				s.submitted = append([]byte(nil), args...)
			}
			delete(s.toolArgs, event.ToolCallID)
		}
		// A Pi worker that is told "End the turn now." may keep calling the tool (empty answers every few seconds until the turn
		// limit), so acceptance ends the turn here instead of waiting for Pi to stop.
		if answerToolName(event.ToolName) && !event.IsError && s.submitted != nil && s.sessionConfirmed {
			var tool struct {
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(line, &tool) == nil && resultText(tool.Result) == agenttools.AnswerAccepted {
				s.accepted = true
				t.stop()
			}
		}
		t.emit(adapter.Event{Kind: adapter.EventActivity, Summary: event.Type, Tools: []adapter.ToolEvent{{ID: event.ToolCallID, Done: true}}})
	case "compaction_end":
		if !event.Aborted && event.Result.TokensBefore != nil && event.Result.EstimatedTokensAfter != nil {
			t.emit(adapter.Event{Kind: adapter.EventCompaction, Compaction: &adapter.Compaction{
				PreTokens: *event.Result.TokensBefore, PostTokens: *event.Result.EstimatedTokensAfter}})
		}
	default:
		if event.Type == "turn_start" {
			activity := adapter.Event{Kind: adapter.EventActivity, Summary: event.Type}
			switch event.Type {
			case "tool_execution_start":
				activity.Tools = []adapter.ToolEvent{{ID: event.ToolCallID}}
			case "tool_execution_end":
				activity.Tools = []adapter.ToolEvent{{ID: event.ToolCallID, Done: true}}
			}
			t.emit(activity)
		}
	}

}

func (t *turn) run(stdout, stderr io.ReadCloser) {
	defer close(t.events)
	defer close(t.done)
	var tail adapter.StderrTail
	output := io.Writer(&tail)
	if capture := adapter.JoinWriters(t.stderrCapture); capture != nil {
		output = io.MultiWriter(&tail, capture)
	}
	stderrDone := make(chan struct{})
	stderrProgress := make(chan struct{}, 1)
	filtered := t.identity.Filter(output)
	go func() {
		defer close(stderrDone)
		adapter.CopyStderr(filtered, stderr, stderrProgress)
		_ = filtered.Close()
	}()
	// The scan runs beside the wait, not before it (adapter.ScanStdout): Pi may exit while a descendant that inherited stdout
	// still holds the pipe open, and waiting for EOF before cmd.Wait would hold the turn — and the agent — open with it. run reaps
	// the process first, then gives the scan a drain grace to finish the lines it can still read; on timeout the helper closes the
	// read end under the scanner. A forced close is the end of the stream, not a scan error, so an answer parsed before it stays
	// terminal.
	s := &piScan{toolArgs: make(map[string]json.RawMessage)}
	scan := adapter.ScanStdout(stdout, t.cmd.Process.Pid, t.reap.Reaped, func(line []byte) {
		t.scanLine(s, line)
	})
	t.scanGate.Store(scan)
	waitErr := t.cmd.Wait()
	t.reap.MarkReaped()
	scanError := scan.Finish(stdout, adapter.StdoutGrace, t.cancelCh)
	// The scan has ended — its last handler call has returned — before any scan state is read: an abandoned handler
	// (cut at the cap, or its settle) can still be writing what the handler paths own, and the classification below
	// reads it (adapter.StdoutScan.Done).
	<-scan.Done()
	if s.submitted != nil {
		s.candidate = s.submitted
	}
	terminal := s.sessionConfirmed && s.sawTurnEnd && s.settled && !s.aborted && s.candidate != nil && scanError == nil
	if s.accepted {
		s.candidate = s.submitted
		terminal = scanError == nil
	}
	if terminal {
		t.emit(adapter.Event{Kind: adapter.EventFinalAnswer, Answer: s.candidate})
	}
	// The harness has exited, so its stderr is complete; a descendant that inherited the pipe may still hold it open. The drain is
	// bounded once the process has been reaped (adapter.DrainStderr): what the harness wrote is still drained, what a descendant
	// writes after it is not waited for.
	adapter.DrainStderr(stderrDone, stderr, stderrProgress, adapter.StderrGrace)
	exit := adapter.ExitInfo{TerminalEvent: terminal}
	if waitErr != nil && !s.accepted { // our own SIGTERM after the acceptance is how the turn ends, not a failure
		if status, ok := waitErr.(*exec.ExitError); ok {
			exit.ExitCode = status.ExitCode()
		} else {
			exit.ExitCode = 1
		}
	}
	if !terminal {
		exit.StderrTail = withoutSessionNotice(tail.String())
		if s.lastError != "" {
			exit.ErrorEvent = adapter.SanitizeStderr("Pi provider error: " + s.lastError)
		} else if s.erroredNoMessage {
			// The newest assistant message ended with a provider error that named
			// no error message and no retry named one either: the exit keeps a
			// provider-error label anyway, a generic one when the message carries
			// no text to quote.
			if s.erroredMessageHadText {
				exit.ErrorEvent = adapter.SanitizeStderr("Pi provider error: the provider ended the assistant message with an error but reported no error message; its partial text is not the answer")
			} else {
				exit.ErrorEvent = adapter.SanitizeStderr("Pi provider error: the provider ended the assistant message with an error but reported no error message")
			}
		} else if exit.ExitCode == 0 && !s.sawTurnEnd {
			exit.ErrorEvent = adapter.SilentExitMarker + "Pi exited 0 before the end of a model turn (no turn_end event, no provider error)"
		} else if exit.ExitCode == 0 && s.lastShape == "reasoning only" {
			// Pi's agent loop ends a run when an assistant message holds no tool call, and reports no error for it: the provider
			// finished the stream with only reasoning (a stream cut without finish_reason is an error in Pi, so it would be lastError).
			exit.ErrorEvent = adapter.SanitizeStderr(adapter.SilentExitMarker + "Pi model ended the turn with a reasoning-only reply: no text, no tool call (stop reason: " + s.lastStop + ")")
		}
	}
	// Pi prints this notice for a fresh start too. Only a turn that was asked to
	// resume a native session has lost context when Pi creates it again.
	if t.resumedSession && strings.Contains(tail.String(), "Warning: No project session found with id '"+t.expectedSession+"'; creating a new session") {
		exit.SessionRecreated = true
	}
	t.mu.Lock()
	exit.CancelIntent = t.cancel
	t.exit, t.err = exit, scanError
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

// by id. Every fresh turn prints it, so keeping it only misleads whoever reads
// the evidence of a failed turn.
var sessionNotice = regexp.MustCompile(`(?m)^Warning: No project session found with id '[^']*'; creating a new session with that id\.?[ \t]*\r?\n?`)

func withoutSessionNotice(stderr string) string {
	return strings.TrimSpace(sessionNotice.ReplaceAllString(stderr, ""))
}

type piEvent struct {
	Type       string          `json:"type"`
	ID         string          `json:"id"`
	ToolCallID string          `json:"toolCallId"`
	ToolName   string          `json:"toolName"`
	Args       json.RawMessage `json:"args"`
	IsError    bool            `json:"isError"`
	Aborted    bool            `json:"aborted"`
	// ErrorMessage is set on auto_retry_start (the failure being retried);
	// FinalError and Success describe how auto_retry_end ended.
	ErrorMessage string `json:"errorMessage"`
	FinalError   string `json:"finalError"`
	Success      *bool  `json:"success"`
	Message      struct {
		Role         string          `json:"role"`
		Content      json.RawMessage `json:"content"`
		Usage        piUsage         `json:"usage"`
		StopReason   string          `json:"stopReason"`
		ErrorMessage string          `json:"errorMessage"`
	} `json:"message"`
	Result struct {
		TokensBefore         *int64 `json:"tokensBefore"`
		EstimatedTokensAfter *int64 `json:"estimatedTokensAfter"`
	} `json:"result"`
}

type piUsage struct {
	Input      *int64 `json:"input"`
	Output     *int64 `json:"output"`
	CacheRead  *int64 `json:"cacheRead"`
	CacheWrite *int64 `json:"cacheWrite"`
	Cost       struct {
		Total *float64 `json:"total"`
	} `json:"cost"`
}

func assistantText(raw json.RawMessage) string {
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var text strings.Builder
	for _, block := range blocks {
		if block.Type == "text" {
			text.WriteString(block.Text)
		}
	}
	return text.String()
}

func (t *turn) emitUsage(usage piUsage) {
	if usage.Input == nil && usage.Output == nil && usage.Cost.Total == nil {
		return
	}
	t.emit(adapter.Event{Kind: adapter.EventUsage, Usage: &adapter.Usage{
		TokensIn: usage.Input, TokensOut: usage.Output, TokensCacheRead: usage.CacheRead, TokensCacheWrite: usage.CacheWrite, CostEstimate: usage.Cost.Total, CompactionThreshold: positiveThreshold(t.compactionThreshold), CompactionThresholdSource: t.compactionSource}})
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

// validAnswer is the toolbox's own check: only an input that parses is adopted, so a rejected call falls back to the text candidate.
func validAnswer(input []byte) bool {
	_, err := answer.Parse(input, false)
	return err == nil
}

func positiveThreshold(n int64) *int64 {
	if n <= 0 {
		return nil
	}
	return &n
}
