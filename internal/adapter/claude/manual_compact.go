package claude

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/harness"
)

// Compact resumes a session for one slash command without sending a model turn.
// A stream boundary is required to confirm that the command actually compacted.
func (a *Adapter) Compact(ctx context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	if spec.NativeSessionHandle == "" || !spec.NativeSessionStarted || spec.ForkSession {
		return adapter.Compaction{}, errors.New("explicit compaction needs a started native session")
	}
	l, err := a.prepare(spec, false)
	if err != nil {
		return adapter.Compaction{}, err
	}
	if l.sessionAt[1]-l.sessionAt[0] != 2 || l.args[l.sessionAt[0]] != "--resume" {
		return adapter.Compaction{}, errors.New("native session cannot be resumed for compaction")
	}
	args := adapter.LauncherArgs(spec, []string{"--resume", spec.NativeSessionHandle, "-p", "/compact", "--output-format", "stream-json", "--verbose"})
	if spec.Agent.Model != "" {
		args = append(args, "--model", spec.Agent.Model)
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, l.name, args...)
	cmd.Dir, cmd.Env, cmd.Stderr = l.dir, l.env, io.Discard
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return adapter.Compaction{}, err
	}
	if err := cmd.Start(); err != nil {
		return adapter.Compaction{}, err
	}
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
	var result adapter.Compaction
	confirmed := false
	quietResult := false
	assistantOutput := false
	for scanner.Scan() {
		event, ok := harness.ParseClaude(scanner.Bytes())
		if !ok {
			continue
		}
		if compact, ok := harness.ParseClaudeCompaction(event); ok {
			result = adapter.Compaction{PreTokens: compact.PreTokens, PostTokens: compact.PostTokens}
			confirmed = true
		}
		if event.Type == "assistant" {
			assistantOutput = true
		}
		if event.Type == "result" {
			var end struct {
				IsError bool   `json:"is_error"`
				Result  string `json:"result"`
			}
			if json.Unmarshal(event.Raw, &end) == nil && !end.IsError && end.Result == "" {
				quietResult = true
			}
		}
	}
	scanErr := scanner.Err()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return adapter.Compaction{}, ctx.Err()
	}
	if scanErr != nil {
		return adapter.Compaction{}, scanErr
	}
	if waitErr != nil {
		return adapter.Compaction{}, fmt.Errorf("explicit compaction process failed: %w", waitErr)
	}
	if !confirmed && (!quietResult || assistantOutput) {
		return adapter.Compaction{}, errors.New("explicit compaction was not confirmed by the stream")
	}
	return result, nil
}
