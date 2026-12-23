package opencode

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// The Docker variant compacts through the launcher's command mode
// (docs/adapter.md, "OpenCode in Docker"): the adapter starts the launcher
// once, and one driver inside the container starts the private server, runs
// the same requests as the native compaction and prints one JSON result line.
// The driver's source is embedded here and handed to the container in a
// forwarded variable, so it never appears in an argument list; the container's
// shell expands the variable by name for `node -e`.
//
//go:embed compact_driver.js
var compactDriverSource string

const (
	// compactDriverEnv carries the driver source into the container.
	compactDriverEnv = "AIMEBU_OPENCODE_COMPACT_JS"
	// compactSessionEnv, compactProviderEnv, compactModelEnv and
	// compactDirectoryEnv carry what the summarize request needs. None of them
	// is secret, but they all ride the forward list, so the command line names
	// the driver variable and carries no value.
	compactSessionEnv   = "AIMEBU_OPENCODE_COMPACT_SESSION"
	compactProviderEnv  = "AIMEBU_OPENCODE_COMPACT_PROVIDER"
	compactModelEnv     = "AIMEBU_OPENCODE_COMPACT_MODEL"
	compactDirectoryEnv = "AIMEBU_OPENCODE_COMPACT_DIRECTORY"
	// compactDockerCommand is the one command the launcher runs in the
	// container: node reads the driver from the forwarded variable, by name.
	compactDockerCommand = `node -e "$AIMEBU_OPENCODE_COMPACT_JS"`
	// compactStopGrace is the short stop grace this one launcher run gives the
	// container session: a cancelled compaction ends the server quickly.
	compactStopGrace = "2"
	// compactKillGrace is how long the launcher's process group is given to end
	// on the terminate before it is killed: the launcher stops the in-container
	// server itself, which a plain kill of the launcher would leave running.
	compactKillGrace = 5 * time.Second
	// compactMaxForwarded is the launcher's own limit on HARNESS_DOCKER_FORWARD_ENV names.
	compactMaxForwarded = 64
)

// compactDriverNames are the variables the compaction adds to a Docker turn's
// forwarded environment, password first.
var compactDriverNames = []string{"OPENCODE_SERVER_PASSWORD", compactDriverEnv, compactSessionEnv,
	compactProviderEnv, compactModelEnv, compactDirectoryEnv}

// compactDockerResult is the one JSON line the driver prints. A line counts
// as a record only with the driver's own discriminator: an ok record carries
// ok=true with numeric before and after, an error record a non-empty error.
// Anything else the launcher or its container prints is not a result.
type compactDockerResult struct {
	Ok      *bool  `json:"ok,omitempty"`
	Before  *int64 `json:"before,omitempty"`
	After   *int64 `json:"after,omitempty"`
	Error   string `json:"error,omitempty"`
	Message string `json:"message,omitempty"`
}

// compactDocker compacts a session whose database lives in the agent's
// container. The launcher is probed for its command mode first; an older one
// is refused before anything starts.
func (a *Adapter) compactDocker(ctx context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	providerID, modelID := splitModel(spec.Agent.Model)
	if providerID == "" || modelID == "" {
		return adapter.Compaction{}, fmt.Errorf("OpenCode model %q must be provider/model", spec.Agent.Model)
	}
	_, _, visibleRuntime, visibleCheckout, err := a.runtimeDirs(spec)
	if err != nil {
		return adapter.Compaction{}, err
	}
	config, keys, err := compactConfig(spec)
	if err != nil {
		return adapter.Compaction{}, err
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return adapter.Compaction{}, err
	}
	password, err := serverPassword()
	if err != nil {
		return adapter.Compaction{}, err
	}
	command := a.Command
	if spec.LauncherPath != "" {
		command = spec.LauncherPath
	}
	probeCtx, cancelProbe := context.WithTimeout(ctx, 10*time.Second)
	features, err := adapter.CachedDockerFeatures(probeCtx, command, spec.LauncherArgs, spec.CheckoutPath,
		adapter.DockerControlEnv(spec.LauncherEnvRefs))
	cancelProbe()
	if err != nil {
		return adapter.Compaction{}, err
	}
	if err := adapter.CheckDockerFeature(features, "OpenCode", command, adapter.FeatureRunCommand); err != nil {
		return adapter.Compaction{}, err
	}
	if err := adapter.CheckDockerFeature(features, "OpenCode", command, adapter.FeatureRunCommandForwardEnv); err != nil {
		return adapter.Compaction{}, err
	}
	// The same environment a Docker turn builds, with the same visible runtime
	// paths, plus what the driver needs: the fresh server password, the driver
	// source and the summarize arguments. Every value rides the forward list;
	// the command line names the driver variable, never a value.
	env, forwarded := dockerEnv(filepath.Join(visibleRuntime, "config"), filepath.Join(visibleRuntime, "opencode.db"),
		string(configJSON), keys, spec.LauncherEnvRefs)
	if len(forwarded)+len(compactDriverNames) > compactMaxForwarded {
		return adapter.Compaction{}, fmt.Errorf("the Docker launcher forward list holds %d names and the compaction driver needs %d more; it forwards at most %d",
			len(forwarded), len(compactDriverNames), compactMaxForwarded)
	}
	for _, name := range compactDriverNames {
		env = append(env, name+"="+compactDriverValue(name, password, providerID, modelID, spec.NativeSessionHandle, visibleCheckout))
	}
	env = adapter.AppendForwardEnv(env, compactDriverNames...)
	env = append(env, "HARNESS_DOCKER_RUN_COMMAND="+compactDockerCommand, "HARNESS_DOCKER_CWD=",
		"HARNESS_DOCKER_STOP_GRACE="+compactStopGrace,
		"HARNESS_DOCKER_TIMEOUT_SECONDS="+strconv.Itoa(int(compactTimeout.Seconds())))
	// The same reference filter a Docker turn applies: an owner's reference to
	// a variable the adapter sets itself (the turn environment, the driver
	// variables) or to one already forwarded is dropped, so it can never
	// replace what the compaction was given.
	env = adapter.LauncherEnv(env, launcherRefs(spec.LauncherEnvRefs,
		append(append([]string(nil), forwarded...), compactDriverNames...)))
	env = adapter.QuietEnv(env, true)
	if count := forwardedNames(env); count > compactMaxForwarded {
		return adapter.Compaction{}, fmt.Errorf("the Docker launcher forward list holds %d names with the compaction driver's; it forwards at most %d",
			count, compactMaxForwarded)
	}
	return runCompactDriver(ctx, spec, command, env)
}

// compactDriverValue answers the value of one of the compaction's own
// variables.
func compactDriverValue(name, password, providerID, modelID, session, visibleCheckout string) string {
	switch name {
	case "OPENCODE_SERVER_PASSWORD":
		return password
	case compactDriverEnv:
		return compactDriverSource
	case compactSessionEnv:
		return session
	case compactProviderEnv:
		return providerID
	case compactModelEnv:
		return modelID
	case compactDirectoryEnv:
		return visibleCheckout
	}
	return ""
}

// forwardedNames counts the names of the forward list one environment carries.
func forwardedNames(env []string) int {
	for _, item := range env {
		list, ok := strings.CutPrefix(item, "HARNESS_DOCKER_FORWARD_ENV=")
		if !ok {
			continue
		}
		count := 0
		for _, name := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
			if name != "" {
				count++
			}
		}
		return count
	}
	return 0
}

// runCompactDriver starts the launcher in command mode and reads the driver's
// one result line. A cancel terminates the launcher's process group, which the
// launcher answers by stopping the container session itself; the kill comes
// only after the grace, never as the first answer (the in-container server
// would outlive it).
func runCompactDriver(ctx context.Context, spec adapter.TurnSpec, command string, env []string) (adapter.Compaction, error) {
	ctx, cancel := context.WithTimeout(ctx, compactTimeout)
	defer cancel()
	cmd := exec.Command(command, adapter.LauncherArgs(spec, nil)...)
	cmd.Dir = spec.CheckoutPath
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A descendant that holds the output pipe must not hold the end: Wait stops
	// waiting for the copy after the delay.
	cmd.WaitDelay = 10 * time.Second
	var tail adapter.StderrTail
	cmd.Stderr = &tail
	// The one result line is read through Wait itself: Wait closes the pipe and
	// finishes the copy before it returns, so the buffer is complete when the
	// answer is parsed.
	output := newTailBuffer(64 * 1024)
	cmd.Stdout = output
	if err := cmd.Start(); err != nil {
		return adapter.Compaction{}, fmt.Errorf("the OpenCode Docker compaction driver could not be started: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	waitErr := waitCompactLauncherEnd(ctx, cmd, done, compactKillGrace)
	if errors.Is(waitErr, context.Canceled) || errors.Is(waitErr, context.DeadlineExceeded) {
		return adapter.Compaction{}, waitErr
	}
	// A non-zero exit is mapped by exit code below; any other wait failure is
	// the launcher itself failing.
	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		return adapter.Compaction{}, fmt.Errorf("the OpenCode Docker compaction launcher failed: %w (its last output: %s)", waitErr, strings.TrimSpace(tail.String()))
	}
	return compactDriverAnswer(cmd, string(output.data), tail.String())
}

// compactDriverAnswer parses the driver's one result line and, only when there
// is none, falls back to the launcher's exit code. The line is the source of
// truth: an error record is that error whatever the exit was, and an ok record
// with a non-zero exit is still an error naming both. Exit 143 without a line
// is the launcher's own stopped exit; 125 says it could not confirm that the
// container session ended; 126 says the image's session wrapper predates
// command mode.
func compactDriverAnswer(cmd *exec.Cmd, output, stderr string) (adapter.Compaction, error) {
	code := 0
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	var result compactDockerResult
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(line, "{") {
			continue
		}
		result = compactDockerResult{}
		if err := json.Unmarshal([]byte(line), &result); err != nil {
			continue
		}
		if result.Error != "" {
			return adapter.Compaction{}, fmt.Errorf("OpenCode Docker compaction failed (%s): %s", result.Error, result.Message)
		}
		// Only the driver's own record is a result: an ok record says so and
		// carries both counts; a stray JSON line the container printed falls
		// through to the exit code.
		if result.Ok == nil || !*result.Ok || result.Before == nil || result.After == nil {
			continue
		}
		if code != 0 {
			return adapter.Compaction{}, fmt.Errorf("the OpenCode Docker compaction driver reported %s and ended with exit %d", line, code)
		}
		return adapter.Compaction{PreTokens: *result.Before, PostTokens: *result.After}, nil
	}
	switch code {
	case 0:
		return adapter.Compaction{}, fmt.Errorf("the OpenCode Docker compaction driver printed no result line: %s", strings.TrimSpace(output))
	case 125:
		return adapter.Compaction{}, errors.New("the OpenCode Docker compaction ended with exit 125: the launcher could not confirm that the container session ended; it may still run")
	case 126:
		return adapter.Compaction{}, errors.New("the OpenCode Docker compaction ended with exit 126: the harness container's session wrapper cannot run commands; rebuild it with bin/harness-docker-ctrl rebuild")
	case 143:
		return adapter.Compaction{}, errors.New("the OpenCode Docker compaction was stopped (exit 143)")
	default:
		if code < 0 {
			return adapter.Compaction{}, fmt.Errorf("the OpenCode Docker compaction launcher was killed by a signal (exit %d): %s", code, strings.TrimSpace(stderr))
		}
		return adapter.Compaction{}, fmt.Errorf("the OpenCode Docker compaction launcher ended with exit %d: %s", code, strings.TrimSpace(stderr))
	}
}

// waitCompactLauncherEnd waits for the launcher's end or the context. The
// launcher's end can be observed while the context is already done: the
// context's own cause is what the caller classifies, so it wins over the
// launcher's exit.
func waitCompactLauncherEnd(ctx context.Context, cmd *exec.Cmd, done <-chan error, grace time.Duration) error {
	select {
	case waitErr := <-done:
		// The launcher's end is the one value the channel carries, so it is
		// drained here, and the launcher itself is already reaped: there is
		// nothing left to stop, and a stop would wait on the drained channel
		// forever.
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		return waitErr
	case <-ctx.Done():
		stopLauncher(cmd, done, grace)
		return ctx.Err()
	}
}

// stopLauncher ends the launcher's process group: a terminate first, so the
// launcher can stop the container session it started, and a kill after the
// grace only when it did not end.
func stopLauncher(cmd *exec.Cmd, done <-chan error, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(grace):
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
	}
}

// tailBuffer keeps the last bytes written to it, so the driver's one result
// line survives a launcher that prints more ahead of it.
type tailBuffer struct {
	data  []byte
	limit int
}

func newTailBuffer(limit int) *tailBuffer { return &tailBuffer{limit: limit} }

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.data = append(b.data, p...)
	if len(b.data) > b.limit {
		b.data = append(b.data[:0], b.data[len(b.data)-b.limit:]...)
	}
	return len(p), nil
}
