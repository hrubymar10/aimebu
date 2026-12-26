package adapter

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
	"github.com/hrubymar10/aimebu/v2/internal/worktree"
)

// DockerPreflight checks the requested checkout through the actual launcher.
// A bad mount fails the spawn instead of creating an uncertain first turn.
func DockerPreflight(tool, checkout string, launcherPath ...string) error {
	if tool != "claude" && tool != "codex" && tool != "pi" && tool != "opencode" && tool != "vibe" {
		return fmt.Errorf("unsupported Docker tool %q", tool)
	}
	if err := DockerCheckout(checkout); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	launcher := tool + "-docker"
	if len(launcherPath) > 0 && launcherPath[0] != "" {
		launcher = launcherPath[0]
	}
	if DockerNeedsForwardEnv(tool) {
		if err := RequireDockerFeature(ctx, tool, launcher, nil, checkout, os.Environ(), FeatureForwardEnv); err != nil {
			return err
		}
	}
	cmd := exec.CommandContext(ctx, launcher, "--version")
	cmd.Dir = checkout
	cmd.Env = append(os.Environ(), strings.ToUpper(tool)+"_LAUNCH_FLAGS=")
	out, err := cmdprobe.CombinedOutput(cmd) // a launcher that exits 0 and leaves a helper behind passed its preflight
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("Docker launcher preflight: %w", ctx.Err())
		}
		return fmt.Errorf("Docker launcher preflight: %s: %w", SanitizeStderr(string(out)), err)
	}
	return nil
}

// DockerBaseEnv is what a Docker launcher itself needs on the host: its search path, the user's home, the proxy and certificate settings, and
// the Docker client's own variables. Nothing of it reaches the harness: what the harness is to get is listed in HARNESS_DOCKER_FORWARD_ENV.
func DockerBaseEnv() []string {
	allowed := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "LANG": true, "LC_ALL": true, "LC_CTYPE": true,
		"TERM": true, "TMPDIR": true, "HTTPS_PROXY": true, "HTTP_PROXY": true, "NO_PROXY": true, "SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
		"DOCKER_HOST": true, "DOCKER_CONTEXT": true, "DOCKER_TLS_VERIFY": true, "DOCKER_CERT_PATH": true}
	out := []string{}
	for _, item := range os.Environ() {
		if key, _, ok := strings.Cut(item, "="); ok && allowed[key] {
			out = append(out, item)
		}
	}
	return out
}

// FeatureForwardEnv is the Docker launcher feature that hands the variables named in HARNESS_DOCKER_FORWARD_ENV to the harness.
const FeatureForwardEnv = "forward_env"

// FeatureClaudeHomeShared is the Docker launcher feature that says the container works in the host's Claude configuration directory, mounted
// at the same path, with the working folders mirrored as well: a Claude Code session made on either side is found, under the same folder name,
// from the other. Only the Claude launcher reports it, and a launcher that predates it does not: that means "unknown", never "shared".
const FeatureClaudeHomeShared = "claude_home_shared"

// DockerNeedsForwardEnv says whether a tool's Docker turns configure the harness through forwarded environment variables, which an older
// launcher would silently drop: the turn would then run without its isolated configuration or its toolbox.
func DockerNeedsForwardEnv(tool string) bool {
	return tool == "opencode" || tool == "vibe" || tool == "claude" || tool == "codex" || tool == "pi"
}

// AgentKeyEnv is the variable that carries an agent's key into a Docker harness. The key never appears in an argument list (ps shows those
// to every local user): the harness's MCP entry names this variable, and the launcher hands it over by name (HARNESS_DOCKER_FORWARD_ENV).
const AgentKeyEnv = "AIMEBU_AGENT_KEY"

// DockerAgentKeyEnv is the environment entry that gives a Docker harness the agent's key: the harness's MCP entry names AgentKeyEnv, and the
// launcher hands the variable over by name (AppendForwardEnv). The key never appears in an argument list (ps shows those to every local user).
func DockerAgentKeyEnv(authorization string) string {
	return AgentKeyEnv + "=" + strings.TrimPrefix(authorization, "Bearer ")
}

// AppendForwardEnv adds names to the HARNESS_DOCKER_FORWARD_ENV list in env, creating the list when there is none. An entry already in env
// keeps its names first and each new name is added once, so the launcher reads one list: a second entry would win silently and drop the
// names an earlier one carried, and the harness would then miss what was dropped. With no names to add, env is returned unchanged.
func AppendForwardEnv(env []string, names ...string) []string {
	const key = "HARNESS_DOCKER_FORWARD_ENV="
	at, have := -1, []string(nil)
	for i, item := range env {
		if list, ok := strings.CutPrefix(item, key); ok {
			at = i
			for _, name := range strings.Split(list, ",") {
				if name != "" {
					have = append(have, name)
				}
			}
			break
		}
	}
	merged := false
	for _, name := range names {
		if name == "" {
			continue
		}
		seen := false
		for _, item := range have {
			if item == name {
				seen = true
				break
			}
		}
		if !seen {
			have = append(have, name)
			merged = true
		}
	}
	if at < 0 {
		if len(have) == 0 {
			return env
		}
		return append(env, key+strings.Join(have, ","))
	}
	if merged {
		env[at] = key + strings.Join(have, ",")
	}
	return env
}

// ErrDockerUnavailable means a harness start failed because the host's Docker daemon is not running. That is an
// environment condition of the machine, not a defect of the program, so the start failure it causes is skipped at
// the reporting choke point by the error kind alone (never by matching the message text there). The supervisor's
// start-failure handler marks the error when its daemon check says the daemon is down (client.go:
// markDockerDownStart); the sentinel lives here, in the adapter package, beside the launcher concepts it names.
var ErrDockerUnavailable = errors.New("Docker daemon unavailable")

// ErrHarnessContainerTimeout means the harness layer command (the private Pi agent directory in a container, run
// outside a turn) did not answer within the adapter's layer budget. It is a transient environment condition, not a
// defect: the supervisor retries this start once and only then reports it. The sentinel is wrapped at the producer
// (internal/adapter/pi/layer.go, layerAgentDir) and matched by error kind.
var ErrHarnessContainerTimeout = errors.New("harness container timed out")

// ErrLauncherProbeTimeout means a Docker turn's feature probe did not answer within its retry budget
// (ProbedDockerFeatures): the host was too slow to answer, not the launcher broken. The start-failure report carries
// the error's text as the reason, so the recovery names the cause and the elapsed time; classification and any retry
// decision match the sentinel with errors.Is, never the message text.
var ErrLauncherProbeTimeout = errors.New("the host was too slow to answer the Docker launcher feature probe")

// ErrLauncherKilled means the harness launcher command ended on a signal rather than exiting on its own. The
// supervisor records it as its own start-failure category, by error kind; a parent cancellation or deadline is
// never classified as this (the layer checks the parent context first).
var ErrLauncherKilled = errors.New("harness launcher was killed")

// ErrHarnessImageOutdated means the harness container refused a command run outside a turn with exit 126 and no
// exit marker: the image predates command runs. The layer already knows this condition from the exit code and the
// marker, so the reporting path classifies it by error kind and never by matching the launcher's message.
var ErrHarnessImageOutdated = errors.New("harness image is outdated")

// ErrContextOverflowCompactionFailed means a stored session exceeded the model's declared context window and the
// pre-turn compaction refused or failed to compact it. The adapter knows this condition at the producer
// (internal/adapter/pi/session_context.go, oversizeSessionError), so the reporting path matches the error kind.
var ErrContextOverflowCompactionFailed = errors.New("context overflow compaction failed")

// ErrSessionUncompactable means the stored session's own compaction refused because nothing is left to compact: the
// branch after the newest compaction holds no complete turn Pi could summarize ("Nothing to compact (session too
// small)"), so the refusal is structural and a retry cannot succeed. The adapter knows this condition at the producer
// (internal/adapter/pi/compact.go, the parsed compact RPC events), so the reporting path matches the error kind: the
// automatic pre-turn check treats the refusal as a no-op success and keeps the session, and an explicit compact reports
// it local-only.
var ErrSessionUncompactable = errors.New("stored session cannot be compacted")

// classified pairs an error with a sentinel kind so errors.Is(err, kind) matches while the error's own message
// and cause chain stay unchanged. Producers use ClassifyError for a condition they already know at the boundary;
// the reporting path classifies by the kind, never by matching message text.
type classified struct {
	err  error
	kind error
}

func (e *classified) Error() string   { return e.err.Error() }
func (e *classified) Unwrap() []error { return []error{e.err, e.kind} }

// ClassifyError tags err with kind for errors.Is without changing err's message or its wrapped chain.
func ClassifyError(err, kind error) error {
	if err == nil || kind == nil || errors.Is(err, kind) {
		return err
	}
	return &classified{err: err, kind: kind}
}

// DockerFeatureReport is the launcher's one cached probe answer. CodexHome is
// present only when the launcher can read the running container's CODEX_HOME.
type DockerFeatureReport struct {
	Features  map[string]bool
	CodexHome string
}

// DockerProbe asks a Docker launcher for features and, for Codex, the actual
// container home. Older launchers answer --version with no recognized lines.
func DockerProbe(ctx context.Context, command string, args []string, dir string, env []string) (DockerFeatureReport, error) {
	probe := exec.CommandContext(ctx, command, append(append([]string(nil), args...), "--version")...)
	probe.Dir = dir
	probe.Env = append(append([]string(nil), env...), "HARNESS_DOCKER_PRINT_FEATURES=1")
	out, err := cmdprobe.CombinedOutput(probe)
	if err != nil {
		if ctx.Err() != nil {
			return DockerFeatureReport{}, fmt.Errorf("Docker launcher feature probe: %w", ctx.Err())
		}
		return DockerFeatureReport{}, fmt.Errorf("Docker launcher feature probe: %s: %w", SanitizeStderr(string(out)), err)
	}
	report := DockerFeatureReport{Features: map[string]bool{}}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if home, ok := strings.CutPrefix(line, "codex_home="); ok && filepath.IsAbs(home) {
			report.CodexHome = filepath.Clean(home)
		} else if line != "" && featureName.MatchString(line) {
			report.Features[line] = true
		}
	}
	return report, nil
}

// DockerFeatures is the feature-only view used by ordinary preflight.
func DockerFeatures(ctx context.Context, command string, args []string, dir string, env []string) (map[string]bool, error) {
	report, err := DockerProbe(ctx, command, args, dir, env)
	return report.Features, err
}

var featureName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// RequireDockerFeature refuses a launcher that lacks a feature the tool depends on, with the way out in the message.
func RequireDockerFeature(ctx context.Context, tool, command string, args []string, dir string, env []string, feature string) error {
	features, err := DockerFeatures(ctx, command, args, dir, env)
	if err != nil {
		return err
	}
	return CheckDockerFeature(features, tool, command, feature)
}

func featureDescription(feature string) string {
	if feature == FeatureForwardEnv {
		return "forward environment variables to the harness (HARNESS_DOCKER_FORWARD_ENV)"
	}
	return "support " + feature
}

// DockerCheckout keeps generated turn files below the mirrored checkout.
// The launcher itself rejects a cwd that is not mounted in its container.
func DockerCheckout(checkout string) error {
	if !filepath.IsAbs(checkout) {
		return errors.New("Docker checkout path must be absolute")
	}
	info, err := os.Stat(checkout)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("Docker checkout path is not a directory")
	}
	path := filepath.Join(checkout, ".aimebu")
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err = os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s must be a real directory", path)
	}
	return ExcludeRuntimeState(checkout)
}

// ExcludeRuntimeState keeps an agent's runtime state (.aimebu/: session transcripts, generated configs) out of the repository's index, so an
// agent's `git add -A && git push` cannot publish it. The exclude file is the repository's own (info/exclude, shared by its worktrees), which
// no commit carries. A folder that is not a git checkout has nothing to exclude it from and is left alone.
func ExcludeRuntimeState(checkout string) error {
	if err := runtimeignore.Ensure(checkout); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := worktree.GitCommand(ctx, checkout, "rev-parse", "--path-format=absolute", "--git-common-dir")
	out, err := cmdprobe.Output(cmd)
	if err != nil {
		return nil // not a git checkout (or git is not here): nothing to exclude it from
	}
	// The repository's shared directory (the same for a linked worktree), and the exclude file named under it here rather than by git, whose own
	// answer for the file would already be the target of a link.
	common := strings.TrimSpace(string(out))
	if common == "" || !filepath.IsAbs(common) {
		return nil
	}
	exclude := filepath.Join(common, "info", "exclude")
	// The repository's own file, in a folder an agent can write to when it is mounted into its container: a link there would make this append the
	// line to whatever the link names, so a link is refused and the file is opened without following one.
	if info, err := os.Lstat(exclude); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a link; refusing to write the exclude line through it", exclude)
	}
	data, err := os.ReadFile(exclude)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == ".aimebu/" {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(exclude), 0755); err != nil {
		return err
	}
	file, err := os.OpenFile(exclude, os.O_CREATE|os.O_APPEND|os.O_WRONLY|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	line := ".aimebu/\n"
	if len(data) > 0 && !strings.HasSuffix(string(data), "\n") {
		line = "\n" + line
	}
	_, err = file.WriteString(line)
	return err
}

// DockerMCP turns the turn's own agent access into an HTTP MCP endpoint and bearer. Docker turns pass the endpoint inline and the key in a
// forwarded variable, so no key-bearing file enters a checkout.
func DockerMCP(access *AgentToolsAccess, agentID string) (endpoint, authorization string, err error) {
	return DockerMCPAt(access, agentID, "")
}

func DockerMCPAt(access *AgentToolsAccess, agentID, visibleServerURL string) (endpoint, authorization string, err error) {
	endpoint, authorization, err = agentHTTPMCP(access, agentID, visibleServerURL == "")
	if err != nil || visibleServerURL == "" {
		return endpoint, authorization, err
	}
	visible, err := url.Parse(visibleServerURL)
	if err != nil || (visible.Scheme != "http" && visible.Scheme != "https") || visible.Hostname() == "" {
		return "", "", errors.New("invalid launcher agent server URL")
	}
	visible.Path = "/api/agent/mcp"
	visible.RawQuery, visible.Fragment = "", ""
	return visible.String(), authorization, nil
}

// NativeMCP validates the same access without rewriting the server address for a container.
func NativeMCP(access *AgentToolsAccess, agentID string) (endpoint, authorization string, err error) {
	return agentHTTPMCP(access, agentID, false)
}

func agentHTTPMCP(access *AgentToolsAccess, agentID string, docker bool) (endpoint, authorization string, err error) {
	if access == nil {
		return "", "", errors.New("normal turn requires agent tools access")
	}
	env := map[string]string{"AIMEBU_URL": access.ServerURL, "AIMEBU_AGENT_ID": access.AgentID, AgentKeyEnv: access.Key}
	if env["AIMEBU_AGENT_ID"] != agentID || !strings.HasPrefix(env[AgentKeyEnv], "aak_") {
		return "", "", errors.New("invalid agent tools access")
	}
	u, err := url.Parse(env["AIMEBU_URL"])
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.Hostname() == "" {
		return "", "", errors.New("invalid aimebu server URL")
	}
	if docker && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1") {
		port := u.Port()
		u.Host = "host.docker.internal"
		if port != "" {
			u.Host += ":" + port
		}
	}
	u.Path = "/api/agent/mcp"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), "Bearer " + env[AgentKeyEnv], nil
}

// BridgeEntry is the stdio MCP entry of `aimebu agent-tools` for a native turn: the server address, the agent's id and the rest of the bridge's
// environment, but never the key. The key is NamedKey in the entry's environment, which the harness expands (or forwards) from its own, where
// the turn put it, so it is in neither the entry nor any file. Workdir, when set, is the agent's workspace (the bridge runs next to it), where
// attachment_get saves a file it cannot return inline.
func BridgeEntry(access *AgentToolsAccess, agentID, namedKey, workdir string) (command string, args []string, env map[string]string, err error) {
	if access == nil {
		return "", nil, nil, errors.New("normal turn requires agent tools access")
	}
	if _, _, err := agentHTTPMCP(access, agentID, false); err != nil {
		return "", nil, nil, err
	}
	if !filepath.IsAbs(access.Command) {
		return "", nil, nil, errors.New("invalid agent tools access")
	}
	env = map[string]string{"AIMEBU_URL": access.ServerURL, "AIMEBU_AGENT_ID": access.AgentID}
	for name, value := range access.Env {
		env[name] = value
	}
	if namedKey != "" {
		env[AgentKeyEnv] = namedKey
	}
	if workdir != "" {
		if !filepath.IsAbs(workdir) {
			return "", nil, nil, errors.New("invalid agent workspace")
		}
		env[agenttools.WorkdirEnv] = workdir
	}
	return access.Command, []string{"agent-tools"}, env, nil
}
