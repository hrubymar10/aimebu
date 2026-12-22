package pi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
)

// layerScript builds a Docker turn's private Pi agent directory inside the container. Pi reads its providers, models, login, settings and
// packages from PI_CODING_AGENT_DIR, so pointing it at a directory holding only mcp.json leaves it with no model. Every entry of the container's
// own agent directory except mcp.json (written by the adapter, and the one thing the turn replaces) and sessions (the turn has its own
// --session-dir) is linked into the private one. A link, not a copy: Pi writes auth.json through a link (a refreshed login stays in the one
// file), and packages and caches stay shared. The directory is the one the container itself runs with, so no host path is guessed; and the
// links are rebuilt each turn, so an entry that appeared or vanished since the last one is followed.
const layerScript = `dst=$1
src="${PI_CODING_AGENT_DIR:-$HOME/.pi/agent}"
[ -d "$src" ] || { echo "no Pi agent directory at $src" >&2; exit 3; }
[ "$src" != "$dst" ] || { echo "the private Pi agent directory is the container's own" >&2; exit 4; }
mkdir -p "$dst" || exit 5
# The compaction launch configuration is merged on the host from the container's own settings.json and models.json (a container path
# cannot be read from the host), so both are copied out for it first. Best effort: a missing file leaves the host to skip the override.
mkdir -p "$dst/.aimebu-probe" 2>/dev/null && cp "$src/settings.json" "$src/models.json" "$dst/.aimebu-probe/" 2>/dev/null
for l in "$dst"/* "$dst"/.[!.]*; do
  if [ -L "$l" ] && [ ! -e "$l" ]; then rm -f "$l" || exit 5; fi
done
for e in "$src"/* "$src"/.[!.]*; do
  [ -e "$e" ] || [ -L "$e" ] || continue
  b=${e##*/}
  case "$b" in mcp.json|sessions) continue ;; esac
  if [ -e "$dst/$b" ] && [ ! -L "$dst/$b" ]; then continue; fi
  ln -sfn "$e" "$dst/$b" || exit 6
done
`

// layerAgentDir runs layerScript through the launcher's command mode (HARNESS_DOCKER_RUN_COMMAND), in the checkout, with nothing forwarded
// into the container: no key, no toolbox. dir is the private directory as the container sees it. The run writes its exit code to a marker, as
// the supervisor's commands do, so that a 126 without one (the launcher refusing a container image from before command runs) is told from the
// script's own failure. A real file or directory already in the private directory under a linked entry's name is left alone, like a native
// turn's; only links are replaced.
//
// layerTimeout bounds the run. 60 s is kept: a cold first start of a harness-docker generation needs a container start and a few file links,
// and a run that took the whole minute twice in a row (about a minute apart, while Docker also answered nothing in time) is a daemon that is
// not answering, which a longer wait would only delay; the error says so instead. Tests shorten it.
var layerTimeout = 60 * time.Second

func layerAgentDir(ctx context.Context, command string, args []string, checkout, dir string, refs map[string]string) error {
	parent := ctx
	ctx, cancel := context.WithTimeout(parent, layerTimeout)
	defer cancel()
	marker := filepath.Join(filepath.Dir(dir), filepath.Base(dir)+".layer-exit")
	hostMarker := filepath.Join(runtimeignore.RuntimeSubdir(checkout, "pi"), filepath.Base(marker))
	_ = os.Remove(hostMarker)
	line := "aimebu_exit_marker=" + shellQuote(marker) + "; ( sh -c " + shellQuote(layerScript) + " sh " + shellQuote(dir) + ` ); rc=$?; printf %s "$rc" > "$aimebu_exit_marker"; exit $rc`
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir = checkout
	cmd.Env = append(adapter.DockerControlEnv(refs), "HARNESS_DOCKER_RUN_COMMAND="+line, "HARNESS_DOCKER_CWD=",
		"HARNESS_DOCKER_EXIT_MARKER="+hostMarker)
	out, err := cmdprobe.CombinedOutput(cmd)
	if err != nil {
		reason := adapter.SanitizeStderr(string(out))
		// Check the parent first: its cancellation, or a parent deadline that came first, is not the layer's own
		// timeout and not a killed launcher. The child context also reports DeadlineExceeded for its own deadline.
		if parentErr := parent.Err(); parentErr != nil {
			if reason != "" {
				return fmt.Errorf("Pi Docker agent directory: %s: %w", reason, parentErr)
			}
			return fmt.Errorf("Pi Docker agent directory: %w", parentErr)
		}
		var exit *exec.ExitError
		if _, marked := os.Stat(hostMarker); errors.As(err, &exit) && exit.ExitCode() == 126 && marked != nil {
			message := errors.New("Pi Docker agent directory: the harness container cannot run commands outside a turn; rebuild the harness image (`bin/harness-docker-ctrl rebuild` in harness-docker), then retry")
			return adapter.ClassifyError(message, adapter.ErrHarnessImageOutdated)
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			message := fmt.Sprintf("Pi Docker agent directory: the harness container did not answer within %g s (a fresh harness-docker generation may still be starting, or Docker is busy); retry", layerTimeout.Seconds())
			return adapter.ClassifyError(errors.New(message), adapter.ErrHarnessContainerTimeout)
		}
		killed := false
		if errors.As(err, &exit) {
			if status, ok := exit.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
				killed = true
			} else if exit.ExitCode() == -1 {
				killed = true
			}
		}
		if reason == "" {
			wrapped := fmt.Errorf("Pi Docker agent directory: %w", err)
			if killed {
				return adapter.ClassifyError(wrapped, adapter.ErrLauncherKilled)
			}
			return wrapped
		}
		wrapped := fmt.Errorf("Pi Docker agent directory: %s: %w", reason, err)
		if killed {
			return adapter.ClassifyError(wrapped, adapter.ErrLauncherKilled)
		}
		return wrapped
	}
	return nil
}

// shellQuote makes one word of a value for sh: single quotes, with each quote in it closed, escaped and reopened.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// nativeLinked are the files of the person's own agent directory a native turn sees: the providers and models they defined, and their login.
// Their settings, extensions and packages stay out (the Ollama Cloud extension is loaded explicitly, see ollamaCloudExtension).
var nativeLinked = []string{"models.json", "auth.json"}

// linkUserFiles links each named file of the person's agent directory into a native turn's private one, replacing a link left by an earlier
// turn. A file the person does not have is skipped, and so is a source that is the private directory itself. Pi writes auth.json through a
// link, so a refreshed login lands in the person's own file.
func linkUserFiles(dir, source string, names ...string) error {
	if filepath.Clean(source) == filepath.Clean(dir) {
		return nil
	}
	for _, name := range names {
		target := filepath.Join(source, name)
		link := filepath.Join(dir, name)
		if info, err := os.Lstat(link); err == nil {
			if info.Mode()&os.ModeSymlink == 0 {
				continue // a real file is the adapter's own, not a stale link
			}
			if err := os.Remove(link); err != nil {
				return err
			}
		}
		if _, err := os.Stat(target); err != nil {
			continue
		}
		if err := os.Symlink(target, link); err != nil {
			return err
		}
	}
	return nil
}
