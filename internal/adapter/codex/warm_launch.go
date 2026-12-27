package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/prompt"
)

var _ adapter.WarmAdapter = (*Adapter)(nil)

type warmLaunch struct {
	command, dir, runtimeDir, visibleCheckout, model string
	args, env                                        []string
	config                                           []byte
	key                                              string
	authPath                                         string
	compactionConfig                                 string
	containerized                                    bool
	otel                                             bool   // the launch carries the host [otel] telemetry settings
	guardDigest                                      string // the command-guard hook the launch installs, in its fingerprint
}

// prepareWarm uses the same private Codex home and bridge configuration as
// exec. Session IDs and turn input are deliberately absent from the launch.
func (a *Adapter) prepareWarm(spec adapter.TurnSpec) (warmLaunch, error) {
	if spec.Mode != adapter.ModeNormal || spec.ForkSession {
		return warmLaunch{}, adapter.ErrNoWarm
	}
	if a.variant() == "native" && !a.AllowNative {
		return warmLaunch{}, errors.New("native execution disabled; use the docker variant")
	}
	if err := adapter.RequireSpecFields(spec, false); err != nil {
		return warmLaunch{}, err
	}
	if spec.NativeSessionStarted && spec.NativeSessionHandle == "" {
		return warmLaunch{}, errors.New("resumed turn requires native session handle")
	}
	if a.variant() == "native" && a.RuntimeRoot == "" {
		return warmLaunch{}, errors.New("Codex runtime root required")
	}
	if a.variant() == "docker" {
		if err := adapter.DockerCheckout(spec.CheckoutPath); err != nil {
			return warmLaunch{}, err
		}
	}
	authPath := a.AuthPath
	if a.variant() == "docker" {
		authPath = a.WarmAuthPath(spec)
		if authPath == "" {
			return warmLaunch{}, fmt.Errorf("%w: Docker Codex home was not reported by the launcher", adapter.ErrNoWarm)
		}
	} else if authPath == "" {
		authPath = hostCodexAuthPath(spec)
	}
	if err := warmAuthAllowed(authPath, spec); err != nil {
		return warmLaunch{}, err
	}
	var own userMCP
	if a.variant() == "native" {
		own = readUserMCP(a.AuthPath)
	}
	runtimeDir, err := a.prepareRuntime(spec, own)
	if err != nil {
		return warmLaunch{}, err
	}
	// The command guard rides a per-turn PreToolUse hook (commandguard.go), installed with the runtime above; its override is a global flag,
	// before the app-server subcommand, like every other one here.
	guardArgs, guardDigest, _, err := a.commandGuard(spec, runtimeDir)
	if err != nil {
		return warmLaunch{}, err
	}
	visible, err := adapter.VisiblePath(spec, spec.CheckoutPath)
	if err != nil {
		return warmLaunch{}, err
	}
	l := warmLaunch{dir: spec.CheckoutPath, runtimeDir: runtimeDir, visibleCheckout: visible,
		model: spec.Agent.Model, containerized: a.variant() == "docker" || spec.LauncherContainerized}
	l.command = a.Command
	if spec.LauncherPath != "" {
		l.command = spec.LauncherPath
	}
	if a.variant() == "docker" {
		l.authPath = authPath
		config, overrides, err := warmDockerConfig(spec)
		if err != nil {
			return warmLaunch{}, err
		}
		l.config = config
		endpoint, header, err := adapter.DockerMCPAt(spec.AgentTools, spec.Agent.ID, spec.AgentServerURL)
		if err != nil {
			return warmLaunch{}, err
		}
		l.key = adapter.DockerAgentKeyEnv(header)
		l.env = append(childEnv(""), "CODEX_LAUNCH_FLAGS=")
		for _, override := range overrides {
			l.args = append(l.args, "-c", override)
		}
		l.args = append(l.args, "-c", "compact_prompt="+strconv.Quote(prompt.CompactInstructions))
		l.args = append(l.args, "-c", `mcp_servers.aimebu={command="true",enabled=false}`, "-c",
			"mcp_servers.aimebu_docker={url="+strconv.Quote(endpoint)+",bearer_token_env_var="+strconv.Quote(adapter.AgentKeyEnv)+"}")
		l.args = append(l.args, guardArgs...)
	} else {
		l.authPath = a.AuthPath
		l.env = childEnv(runtimeDir, own.envVars...)
		data, err := os.ReadFile(filepath.Join(runtimeDir, "config.toml"))
		if err != nil {
			return warmLaunch{}, err
		}
		l.config = data
		l.args = append(l.args, guardArgs...)
		if spec.AgentTools != nil {
			l.key = adapter.AgentKeyEnv + "=" + spec.AgentTools.Key
		}
	}
	l.compactionConfig = compactionConfigPath(a.variant(), spec, authPath)
	l.args = append(l.args, compactionArgs(compactionLimitForTurn(spec, l.compactionConfig))...)
	l.guardDigest = guardDigest
	if _, ok := a.otelForTurn(spec); ok {
		l.otel = true
	}
	l.args = append(l.args, "app-server")
	l.args = adapter.LauncherArgs(spec, l.args)
	l.env = adapter.LauncherEnv(l.env, spec.LauncherEnvRefs)
	// Set last, so an owner's environment reference cannot replace the key the
	// harness reads by name; the forwarding list that carries its name merges
	// into one entry, so an owner's own list is kept instead of overwritten.
	if l.key != "" {
		l.env = append(l.env, l.key)
		if a.variant() == "docker" {
			l.env = adapter.AppendForwardEnv(l.env, adapter.AgentKeyEnv)
		}
	}
	l.env = adapter.QuietEnv(l.env, a.variant() == "docker")
	l.env = adapter.GuardEnv(spec, l.env, a.variant() == "docker", l.command)
	return l, nil
}

func (l warmLaunch) fingerprint() string {
	h := sha256.New()
	add := func(value string) { fmt.Fprintf(h, "%d:%s\n", len(value), value) }
	add(l.command)
	add(l.dir)
	add(l.visibleCheckout)
	add(l.model)
	add(l.authPath)
	// The hook override in the args carries the script's path, not its content or the snapshot's, so a changed guard would look like no change:
	// the digest of what was installed is folded in, so a changed guard ends the warm process instead of outliving its turn.
	add("command-guard:" + l.guardDigest)
	for _, arg := range l.args {
		add(arg)
	}
	env := append([]string(nil), l.env...)
	sort.Strings(env)
	for _, item := range env {
		if item == l.key && l.key != "" {
			sum := sha256.Sum256([]byte(item))
			item = strings.SplitN(item, "=", 2)[0] + "=sha256:" + hex.EncodeToString(sum[:8])
		}
		add(item)
	}
	h.Write(l.config)
	return hex.EncodeToString(h.Sum(nil))
}

func (a *Adapter) WarmFingerprint(spec adapter.TurnSpec) (string, error) {
	l, err := a.prepareWarm(spec)
	if err != nil {
		return "", err
	}
	return l.fingerprint(), nil
}

// StartWarm launches JSON-RPC over stdio. A failed handshake leaves no live
// process behind and lets the supervisor run the same turn through exec.
func (a *Adapter) StartWarm(ctx context.Context, spec adapter.TurnSpec) (adapter.WarmSession, error) {
	l, err := a.prepareWarm(spec)
	if err != nil {
		return nil, err
	}
	w, err := a.startWarmProcess(ctx, spec, l)
	if err != nil {
		return nil, err
	}
	initCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var answer struct {
		CodexHome string `json:"codexHome"`
	}
	err = w.call(initCtx, "initialize", map[string]any{"clientInfo": map[string]string{
		"name": "aimebu", "title": "aimebu", "version": "2"},
		"capabilities": map[string]bool{"experimentalApi": false, "requestAttestation": false}}, &answer)
	expectedHome := l.runtimeDir
	if a.variant() == "docker" {
		expectedHome = filepath.Dir(l.authPath)
	}
	if err == nil && filepath.Clean(answer.CodexHome) != filepath.Clean(expectedHome) {
		err = fmt.Errorf("Codex app-server home %q differs from expected home %q", answer.CodexHome, expectedHome)
	}
	if err == nil {
		err = w.notify("initialized", map[string]any{})
	}
	if err == nil {
		if spec.Agent.Effort != nil {
			// The same refusal the turn start makes (warm_turn.go), made here:
			// an effort the harness cannot pass must end the launch before the
			// process is kept warm, not after — and through the failed-launch
			// path below, like any other refused launch.
			if !adapter.EffortSupported("codex", *spec.Agent.Effort) {
				err = adapter.EffortRefusal("codex", *spec.Agent.Effort)
			} else {
				// The preference wins on every turn/start (warm_turn.go), so the
				// model/list default is never sent: an agent with an effort needs
				// no list round-trip, and a model the installed Codex cannot
				// describe offline still warms.
				w.defaultEffort = *spec.Agent.Effort
			}
		} else {
			w.defaultEffort, err = w.modelDefaultEffort(initCtx, spec.Agent.Model)
		}
	}
	if err != nil {
		// A failed launch exported nothing: no turn ran, so Codex's exporter has
		// no turn telemetry to flush. Close with the caller's grace — letting
		// the idle check below extend it to otelFlushGrace (warm_session.go's
		// Close, which applies only while no turn is running) would hold the
		// cold fallback for a flush that cannot exist.
		w.otel = false
		_ = w.Close(2 * time.Second)
		w.mu.Lock()
		code := w.exitCode
		w.mu.Unlock()
		// Only while the launcher has not reported an exec ID: after that a container ran, and exit 2 is the harness's own.
		if id, _ := w.container.Container(); spec.LauncherReportsSessionEnd && w.reap.Reaped() && code == 2 && w.container != nil && id == "" {
			return nil, fmt.Errorf("%w: session end fd was rejected", adapter.ErrWarmLaunch)
		}
		return nil, err
	}
	return w, nil
}

// startWarmProcess starts the prepared app-server and its readers without
// sending a request. StartWarm and manual compaction share it so both get the
// same process group, container end report and captured stderr.
func (a *Adapter) startWarmProcess(ctx context.Context, spec adapter.TurnSpec, l warmLaunch) (*codexWarmSession, error) {
	cmd := exec.CommandContext(ctx, l.command, l.args...)
	cmd.Dir, cmd.Env = l.dir, l.env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var container *adapter.ContainerIdentity
	var endRead, endWrite *os.File
	defer func() {
		if endRead != nil {
			_ = endRead.Close()
		}
		if endWrite != nil {
			_ = endWrite.Close()
		}
	}()
	if l.containerized && spec.LauncherReportsContainer {
		// Asked of the process only, not of the fingerprint: what the launcher prints about itself changes nothing the harness is started with.
		container = &adapter.ContainerIdentity{}
		cmd.Env = append(cmd.Env[:len(cmd.Env):len(cmd.Env)], adapter.DockerReportExecIDEnv+"=1")
		if spec.LauncherReportsSessionEnd {
			cmd.Env = append(cmd.Env, adapter.DockerStopGraceEnv+"=2")
			var err error
			endRead, endWrite, err = container.AttachEndReport(cmd)
			if err != nil {
				return nil, err
			}
		}
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	// The session owns its output pipes the way a turn does (adapter.OwnStreams): the wait then reaps the process without
	// closing a read end the scan still reads, and runs beside the scan, so a descendant that inherited a pipe cannot
	// turn the session's end into a hang.
	stdout, stderr, start, err := adapter.OwnStreams(cmd)
	if err != nil {
		return nil, err
	}
	if err := start(); err != nil {
		return nil, err
	}
	if endWrite != nil {
		_ = endWrite.Close()
		endWrite = nil
		go container.ReadEndReport(endRead)
		endRead = nil
	}
	w := newWarmSession(cmd, stdin, l.fingerprint(), l.runtimeDir, l.visibleCheckout, l.authPath,
		l.containerized, l.otel, l.guardDigest != "", adapter.JoinWriters(spec.StderrSink, a.stderrCapture), a.stdoutCapture)
	w.compactionConfig = l.compactionConfig
	w.container = container
	go func() { w.waitDone <- cmd.Wait() }()
	go w.read(stdout, stderr)
	return w, nil
}
