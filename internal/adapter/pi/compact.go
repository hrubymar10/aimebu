package pi

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

// piCompactNothingToCompact is Pi's own refusal when the stored session has nothing left to compact: the branch after
// the newest compaction holds no complete turn to summarize, so the refusal is structural and a retry cannot succeed
// (pi-coding-agent agent-session raises it as a plain error with no code, and the RPC events carry only this text).
const piCompactNothingToCompact = "Nothing to compact (session too small)"

// piCompactNothingPrefix is the prefix Pi's compaction_end event puts before the refusal's own message.
const piCompactNothingPrefix = "Compaction failed: "

// Compact requests manual compaction in a separate, tool-free Pi RPC process.
// Print-mode /compact is a model prompt and does not compact the session.
func (a *Adapter) Compact(ctx context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	if spec.Agent.ID == "" || spec.Agent.Model == "" || spec.NativeSessionHandle == "" || spec.CheckoutPath == "" {
		return adapter.Compaction{}, errors.New("agent ID, model, session ID, and checkout path required")
	}
	if a.variant() == "native" && !a.AllowNative {
		return adapter.Compaction{}, errors.New("native execution disabled; use the docker variant")
	}
	if a.variant() == "docker" {
		if err := adapter.DockerCheckout(spec.CheckoutPath); err != nil {
			return adapter.Compaction{}, err
		}
	}
	sum := sha256.Sum256([]byte(spec.Agent.ID))
	sessionDir := filepath.Join(runtimeignore.RuntimeSubdir(spec.CheckoutPath, "pi-sessions"), hex.EncodeToString(sum[:]))
	if err := adapter.ExcludeRuntimeState(spec.CheckoutPath); err != nil {
		return adapter.Compaction{}, err
	}
	// The session directory the harness process sees. A Docker turn's checkout is mirrored under another path, and the
	// compact's process runs there like the turn's does: a host path would name a directory the container does not have,
	// and Pi would start a new session instead of compacting the stored one.
	harnessSessionDir, err := adapter.VisiblePath(spec, sessionDir)
	if err != nil {
		return adapter.Compaction{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	command := a.Command
	if spec.LauncherPath != "" {
		command = spec.LauncherPath
	}
	// The compact process runs through the same launcher argv and environment
	// references the turn's does (Start in pi.go): an owner's launcher wrapper
	// must wrap it too, and an env value configured by reference is only found
	// there. A Docker turn's own variables stay protected (dockerLauncherRefs).
	args := []string{"--mode", "rpc", "--model", spec.Agent.Model,
		"--session-id", spec.NativeSessionHandle, "--session-dir", harnessSessionDir,
		"--no-tools", "--no-mcp", "--no-context-files", "--no-skills", "--no-approve"}
	cmd := exec.CommandContext(ctx, command, adapter.LauncherArgs(spec, args)...)
	cmd.Dir = spec.CheckoutPath
	if a.variant() == "docker" {
		env := append(childEnv(""), "PI_LAUNCH_FLAGS=")
		cmd.Env = adapter.LauncherEnv(env, dockerLauncherRefs(spec.LauncherEnvRefs))
	} else {
		cmd.Env = adapter.LauncherEnv(childEnv(""), spec.LauncherEnvRefs)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return adapter.Compaction{}, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return adapter.Compaction{}, err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return adapter.Compaction{}, err
	}
	if err := cmd.Start(); err != nil {
		return adapter.Compaction{}, err
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		done := make(chan struct{})
		go func() { _ = cmd.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			<-done
		}
	}()
	if capture := adapter.JoinWriters(spec.StderrSink); capture != nil {
		go io.Copy(capture, stderr)
	} else {
		go io.Copy(io.Discard, stderr)
	}
	if _, err := io.WriteString(stdin, `{"type":"compact"}`+"\n"); err != nil {
		return adapter.Compaction{}, err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		var event struct {
			Type         string `json:"type"`
			Command      string `json:"command"`
			Success      *bool  `json:"success"`
			Error        string `json:"error"`
			ErrorMessage string `json:"errorMessage"`
			Result       struct {
				TokensBefore         *int64 `json:"tokensBefore"`
				EstimatedTokensAfter *int64 `json:"estimatedTokensAfter"`
			} `json:"result"`
		}
		if json.Unmarshal(scanner.Bytes(), &event) != nil {
			continue
		}
		if event.Type == "response" && event.Command == "compact" && event.Success != nil && !*event.Success {
			return adapter.Compaction{}, compactRefusal(fmt.Errorf("Pi compact: %s", event.Error),
				event.Error == piCompactNothingToCompact)
		}
		if event.Type == "compaction_end" {
			if event.ErrorMessage != "" {
				return adapter.Compaction{}, compactRefusal(fmt.Errorf("Pi compact: %s", event.ErrorMessage),
					event.ErrorMessage == piCompactNothingPrefix+piCompactNothingToCompact)
			}
			if event.Result.TokensBefore == nil || event.Result.EstimatedTokensAfter == nil {
				return adapter.Compaction{}, errors.New("Pi compact returned no token counts")
			}
			return adapter.Compaction{PreTokens: *event.Result.TokensBefore, PostTokens: *event.Result.EstimatedTokensAfter}, nil
		}
	}
	if err := scanner.Err(); err != nil {
		return adapter.Compaction{}, err
	}
	if err := ctx.Err(); err != nil {
		return adapter.Compaction{}, err
	}
	return adapter.Compaction{}, errors.New("Pi compact ended without a result")
}

// compactRefusal tags a nothing-left-to-compact refusal with the adapter's sentinel for the reporting path; any other
// failure keeps its plain error, and every other compact failure still fails the start the way it always has.
func compactRefusal(wrapped error, nothingToCompact bool) error {
	if nothingToCompact {
		return adapter.ClassifyError(wrapped, adapter.ErrSessionUncompactable)
	}
	return wrapped
}
