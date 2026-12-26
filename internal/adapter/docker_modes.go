package adapter

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/cmdprobe"
)

// The harness-docker modes beyond a turn (docs/design/harness-docker-run-command.md): a command run in the agent's container outside any
// turn (run_command), and the exec ID plus the probe that say whether a tool runs under a turn's harness (turn_activity).
const (
	// FeatureRunCommand is the launcher feature that runs HARNESS_DOCKER_RUN_COMMAND in the container instead of a harness.
	FeatureRunCommand = "run_command"
	// FeatureRunCommandForwardEnv is the launcher feature that hands a command
	// run the variables named in HARNESS_DOCKER_FORWARD_ENV (`docker exec -e
	// NAME`); an older launcher hands a command none.
	FeatureRunCommandForwardEnv = "run_command_forward_env"
	// FeatureTurnActivity is the launcher feature that prints a launch's exec ID (on request) and answers HARNESS_DOCKER_PROBE for it.
	FeatureTurnActivity = "turn_activity"
	// DockerReportExecIDEnv asks a launcher with turn_activity to print its exec ID line on stderr; without it nothing is printed.
	DockerReportExecIDEnv = "HARNESS_DOCKER_REPORT_EXEC_ID"
	// DockerExecIDPrefix starts the line that carries the exec ID.
	DockerExecIDPrefix      = "HARNESS_DOCKER_EXEC_ID="
	FeatureSessionEndReport = "session_end_report"
	DockerStopGraceEnv      = "HARNESS_DOCKER_STOP_GRACE"
	DockerSessionEndPrefix  = "HARNESS_DOCKER_SESSION_END="
	DockerSessionEndFDEnv   = "HARNESS_DOCKER_SESSION_END_FD"
)

// dockerControlEnv are the launcher's mode switches: aimebu sets them itself where it means to, and never takes one from an owner's
// environment reference (one would turn a turn into a command, or a command into a probe).
var dockerControlEnv = map[string]bool{"HARNESS_DOCKER_RUN_COMMAND": true, "HARNESS_DOCKER_CWD": true, "HARNESS_DOCKER_EXIT_MARKER": true,
	"HARNESS_DOCKER_TIMEOUT_SECONDS": true, "HARNESS_DOCKER_PROBE": true, "HARNESS_DOCKER_SINCE": true, DockerReportExecIDEnv: true,
	DockerStopGraceEnv: true, DockerSessionEndFDEnv: true,
	"HARNESS_DOCKER_FORWARD_ENV": true, "HARNESS_DOCKER_PRINT_FEATURES": true, AgentKeyEnv: true}

// DockerControlEnvName says whether a variable is one of the launcher's mode switches (or the agent key), which an owner's environment
// reference may not set.
func DockerControlEnvName(name string) bool { return dockerControlEnv[name] }

// DockerControlEnv is the launcher's environment for anything that is not a turn (a feature probe, a command run, an activity probe): what
// the launcher itself needs on the host and the owner's environment references, minus the mode switches and the agent key. Nothing is
// forwarded into the container.
func DockerControlEnv(refs map[string]string) []string {
	kept := make(map[string]string, len(refs))
	for target, source := range refs {
		if !dockerControlEnv[target] {
			kept[target] = source
		}
	}
	return LauncherEnv(DockerBaseEnv(), kept)
}

// CheckDockerFeature refuses a launcher whose feature answer lacks a feature the tool depends on, with the way out in the message.
func CheckDockerFeature(features map[string]bool, tool, command, feature string) error {
	if !features[feature] {
		return fmt.Errorf("the Docker launcher %s is too old for %s: it does not %s (update harness-docker, then retry)", command, tool, featureDescription(feature))
	}
	return nil
}

// dockerFeatureTTL bounds how long a cached feature answer is trusted. The launcher's file identity catches a replaced launcher; the TTL
// catches one whose entry script is unchanged while a library it sources was updated underneath it.
const dockerFeatureTTL = 5 * time.Minute

type dockerFeatureEntry struct {
	identity string
	features map[string]bool
	at       time.Time
}

var dockerFeatureCache = struct {
	sync.Mutex
	entries map[string]dockerFeatureEntry
}{entries: map[string]dockerFeatureEntry{}}

// launcherProbeKey resolves the launcher's path, its file identity and the cache key its probe answers are kept
// under: an empty identity disables the keyed state (the cache and the last-known-good fallback) for the launcher.
func launcherProbeKey(command string, args []string) (path, identity, key string) {
	path = command
	if !filepath.IsAbs(path) {
		if found, err := exec.LookPath(command); err == nil {
			path = found
		}
	}
	identity = launcherIdentity(path)
	return path, identity, path + "\x00" + strings.Join(args, "\x00")
}

// cachedDockerFeaturesLookup returns the cached feature answer of one launcher when it is still fresh.
func cachedDockerFeaturesLookup(identity, key string) (map[string]bool, bool) {
	if identity == "" {
		return nil, false
	}
	dockerFeatureCache.Lock()
	defer dockerFeatureCache.Unlock()
	entry, found := dockerFeatureCache.entries[key]
	if found && entry.identity == identity && time.Since(entry.at) < dockerFeatureTTL {
		return maps.Clone(entry.features), true
	}
	return nil, false
}

// storeDockerFeatureCache records a fresh feature answer in the TTL cache.
func storeDockerFeatureCache(identity, key string, features map[string]bool) {
	if identity == "" {
		return
	}
	dockerFeatureCache.Lock()
	dockerFeatureCache.entries[key] = dockerFeatureEntry{identity: identity, features: maps.Clone(features), at: time.Now()}
	dockerFeatureCache.Unlock()
}

// CachedDockerFeatures is DockerFeatures asked once per launcher and binary: the answer is kept per command and arguments, for as long as
// the launcher file is the same one (device, inode, size and modification time) and at most dockerFeatureTTL. A failed probe is not kept.
func CachedDockerFeatures(ctx context.Context, command string, args []string, dir string, env []string) (map[string]bool, error) {
	_, identity, key := launcherProbeKey(command, args)
	if features, ok := cachedDockerFeaturesLookup(identity, key); ok {
		launcherProbeRemember(identity, key, features) // a successful probe, cached or fresh, refreshes the last-known-good
		return features, nil
	}
	features, err := DockerFeatures(ctx, command, args, dir, env)
	if err != nil {
		return nil, err
	}
	launcherProbeRemember(identity, key, features)
	storeDockerFeatureCache(identity, key, features)
	return features, nil
}

// The feature probe a Docker turn's start runs (the pi, vibe and opencode adapters) bounds one attempt with
// LauncherProbeAttempt and, when the launcher does not answer within it, asks again with a back-off until
// LauncherProbeBudget has passed: a host whose disk I/O a heavy run saturates delays the launcher's own
// `docker exec` by seconds, and a turn that would start must not fail for it. The numbers are variables beside
// dockerFeatureTTL so a test can shrink them. The budget is deliberately under half of the supervisor's own
// start-retry window (internal/supervisor, startRetryLimit, 60 s): the probe-timeout sentinel is a transient
// state there, so a failed start is started again within that window, and the wait from the first transient
// failure stays under startRetryLimit + startRetryMax + LauncherProbeBudget + LauncherProbeAttempt +
// cmdprobe.Grace (see start_retry.go for the two layers, the grace and the worst case from the turn's start).
// The whole stays far inside the two minutes a person would take to notice, and an answer the launcher row
// reported at inspect time covers the first turn without any probe wait at all (SeedLauncherProbeLastGood).
var (
	// LauncherProbeAttempt bounds one probe attempt at a turn's start.
	LauncherProbeAttempt = 10 * time.Second
	// LauncherProbeBackoff is the pause after the first unanswered attempt; it doubles up to LauncherProbeBackoffMax.
	LauncherProbeBackoff = 2 * time.Second
	// LauncherProbeBackoffMax caps the doubling of the back-off.
	LauncherProbeBackoffMax = 8 * time.Second
	// LauncherProbeBudget is the whole wait for the launcher's answer, attempts and pauses together: two 10 s
	// attempts with a 2 s pause between them, and at most LauncherProbeBudget+LauncherProbeAttempt for one start.
	LauncherProbeBudget = 24 * time.Second
	// LauncherProbeMaxAttempts caps how often the probe is asked within the budget.
	LauncherProbeMaxAttempts = 4
)

// launcherProbeLastGood keeps the last answer each launcher gave the probe, keyed like dockerFeatureCache and valid
// only while the launcher file is the same one (launcherIdentity), with no TTL: it is the fallback for a turn whose
// probe budget ran out, not a cache. A successful probe refreshes it, the launcher row's answer seeds it at inspect
// time (SeedLauncherProbeLastGood), and a failed one never removes it.
var launcherProbeLastGood = struct {
	sync.Mutex
	entries map[string]lastGoodFeatureEntry
}{entries: map[string]lastGoodFeatureEntry{}}

type lastGoodFeatureEntry struct {
	identity string
	features map[string]bool
}

// SeedLauncherProbeLastGood records a launcher row's feature answer as the probe's last-known-good, so a turn whose
// probe budget runs out before the launcher has ever answered a probe of ours can still start (the supervisor seeds
// it when it inspects the launcher, launcher.go probeLauncherFeatures). The probe's answer does not depend on the
// environment it was asked with — the launcher answers from its own script before it touches Docker — so the key,
// the launcher's resolved path and the row's arguments, is the same one a turn's probe uses (ApplyLauncher puts the
// row's command and args in the turn spec). It feeds the fallback only, never the TTL cache.
func SeedLauncherProbeLastGood(command string, args []string, features map[string]bool) {
	_, identity, key := launcherProbeKey(command, args)
	if features == nil {
		features = map[string]bool{}
	}
	launcherProbeRemember(identity, key, features)
}

// ProbedDockerFeatures is the feature probe of a Docker turn's start, on the shared cached path: a fresh answer
// within dockerFeatureTTL is returned without asking (as CachedDockerFeatures does for the supervisor's own probes),
// and a stale or missing one is probed for. Each attempt is bounded by LauncherProbeAttempt; only an attempt that
// ran out of its own time (a context deadline) is retried, with a back-off, until LauncherProbeBudget has passed or
// LauncherProbeMaxAttempts attempts have been made — a launcher that answers with an error, or whose parent context
// is already over, fails at once. When the budget is exhausted and the same launcher file answered an earlier probe
// (or its row reported the answer at inspect time), that last-known-good answer is used, with a logged warning;
// otherwise the failure wraps ErrLauncherProbeTimeout with the elapsed time, whose text the start-failure report
// carries as the reason. A caller context that ends with the last attempt ends the wait with that error instead:
// no probe timeout of ours and no last-known-good answer for a turn that is already over.
func ProbedDockerFeatures(ctx context.Context, command string, args []string, dir string, env []string) (map[string]bool, error) {
	_, identity, key := launcherProbeKey(command, args)
	if features, ok := cachedDockerFeaturesLookup(identity, key); ok {
		launcherProbeRemember(identity, key, features) // a successful probe, cached or fresh, refreshes the last-known-good
		return features, nil
	}
	start := time.Now()
	attempts := 0
	var lastErr error
	for {
		if ctx.Err() != nil && attempts > 0 {
			return nil, lastErr // the turn itself is ending: a retry is moot
		}
		attempt, cancel := context.WithTimeout(ctx, LauncherProbeAttempt)
		features, err := DockerFeatures(attempt, command, args, dir, env)
		cancel()
		attempts++
		if err == nil {
			launcherProbeRemember(identity, key, features)
			storeDockerFeatureCache(identity, key, features)
			return features, nil
		}
		lastErr = err
		if !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		pause := LauncherProbeBackoff
		for i := 1; i < attempts; i++ {
			if pause *= 2; pause > LauncherProbeBackoffMax {
				pause = LauncherProbeBackoffMax
				break
			}
		}
		if attempts >= LauncherProbeMaxAttempts || time.Since(start)+pause >= LauncherProbeBudget {
			break
		}
		timer := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, lastErr
		case <-timer.C:
		}
	}
	if ctx.Err() != nil {
		// The caller's own context ended with the last attempt: the wait ends with that error, never with a probe
		// timeout of ours and never with a last-known-good answer (a cancelled or expired turn context must not
		// become a probe-timeout recovery, or be answered at all).
		return nil, lastErr
	}
	if identity != "" {
		launcherProbeLastGood.Lock()
		entry, found := launcherProbeLastGood.entries[key]
		launcherProbeLastGood.Unlock()
		if found && entry.identity == identity {
			log.Printf("adapter: the Docker launcher %s did not answer its feature probe within %s (%d attempts); using its last-known-good answer",
				command, time.Since(start).Round(time.Second), attempts)
			return maps.Clone(entry.features), nil
		}
	}
	return nil, fmt.Errorf("%w after %s and %d attempts: %w", ErrLauncherProbeTimeout,
		time.Since(start).Round(time.Millisecond), attempts, lastErr)
}

// launcherProbeRemember refreshes the last-known-good answer of one launcher after a successful probe.
func launcherProbeRemember(identity, key string, features map[string]bool) {
	if identity == "" {
		return
	}
	launcherProbeLastGood.Lock()
	launcherProbeLastGood.entries[key] = lastGoodFeatureEntry{identity: identity, features: maps.Clone(features)}
	launcherProbeLastGood.Unlock()
}

// launcherIdentity names one version of a launcher file; empty when it cannot be read, which disables the cache for it.
func launcherIdentity(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	identity := fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		identity += fmt.Sprintf(":%d:%d", stat.Dev, stat.Ino)
	}
	return identity
}

// dockerExecToken is the shape of an exec ID harness-docker prints: <container id>:<session id>. The probe refuses any other.
var dockerExecToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*:[A-Za-z0-9_-]+$`)

// ValidDockerExecID says whether a token has the exec ID's shape (and a sane length).
func ValidDockerExecID(token string) bool {
	return len(token) <= 256 && dockerExecToken.MatchString(token)
}

// DockerActivity asks a Docker launcher whether a tool runs under the harness of one turn (turn_activity). The launcher prints the turn's
// exec ID on stderr at the start, before any harness output; ExecIDFilter takes it from there and Busy hands it back on the probe.
type DockerActivity struct {
	Command string
	Args    []string
	Dir     string
	// Env is the launcher's environment for the probe (DockerControlEnv): no forwarded variable and no agent key.
	Env []string
	// Timeout bounds one probe; zero means dockerActivityTimeout.
	Timeout time.Duration

	mu    sync.Mutex
	token string
	// ctx is the turn's (Bind): a cancelled turn interrupts a probe in flight instead of holding its watch loop for the probe's timeout.
	ctx  context.Context
	stop context.CancelFunc
}

// Bind ties the probes to a turn's context; Stop (a cancel, the turn's end) interrupts one in flight. Call it before the turn starts.
func (d *DockerActivity) Bind(ctx context.Context) {
	if d == nil {
		return
	}
	d.ctx, d.stop = context.WithCancel(ctx)
}

// Stop interrupts a probe in flight and answers every later one as not busy. Safe on a nil or unbound activity.
func (d *DockerActivity) Stop() {
	if d != nil && d.stop != nil {
		d.stop()
	}
}

// dockerActivityTimeout bounds one probe: the launcher answers in well under a second, and the idle check waits for it.
const dockerActivityTimeout = 5 * time.Second

// Token is the exec ID the launcher printed, empty until it has.
func (d *DockerActivity) Token() string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.token
}

func (d *DockerActivity) setToken(token string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.token == "" {
		d.token = token
	}
}

// Busy asks the launcher whether a process under the turn's harness began at or after since (less its two seconds). busy and starting (the
// session's `docker exec` is still pending) are activity; idle, and any failure (no token yet, an unknown or ended token, a timeout), is
// not: the idle deadline then keeps its old meaning, it never guesses.
func (d *DockerActivity) Busy(since time.Time) bool {
	token := d.Token()
	if token == "" {
		return false
	}
	timeout := d.Timeout
	if timeout <= 0 {
		timeout = dockerActivityTimeout
	}
	parent := d.ctx
	if parent == nil {
		parent = context.Background()
	}
	if parent.Err() != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	answer, err := ProbeDockerActivity(ctx, d.Command, d.Args, d.Dir, d.Env, token, since)
	return err == nil && (answer == "busy" || answer == "starting")
}

// ProbeDockerActivity runs `HARNESS_DOCKER_PROBE=<token> HARNESS_DOCKER_SINCE=<unix seconds> <launcher>` and returns its answer: busy,
// idle or starting. Anything else is an error.
func ProbeDockerActivity(ctx context.Context, command string, args []string, dir string, env []string, token string, since time.Time) (string, error) {
	if !ValidDockerExecID(token) {
		return "", errors.New("malformed exec ID")
	}
	seconds := max(since.Unix(), 0)
	probe := exec.CommandContext(ctx, command, args...)
	probe.Dir = dir
	probe.Env = append(append([]string(nil), env...), "HARNESS_DOCKER_PROBE="+token, "HARNESS_DOCKER_SINCE="+strconv.FormatInt(seconds, 10))
	out, err := cmdprobe.Output(probe)
	if err != nil {
		return "", fmt.Errorf("Docker activity probe: %w", err)
	}
	answer := strings.TrimSpace(string(out))
	switch answer {
	case "busy", "idle", "starting", "ended":
		return answer, nil
	}
	return "", fmt.Errorf("Docker activity probe: unexpected answer %q", SanitizeStderr(answer))
}

// execIDScanLimit is how much of the stderr is searched for the exec ID line: the launcher prints it before `docker exec` starts, so it
// is among the first lines or not there at all.
const execIDScanLimit = 64 << 10

// ExecIDFilter passes a launcher's stderr on to dst, except the exec ID line, which it hands to the activity. Close flushes a last line
// without a newline.
type ExecIDFilter struct {
	dst      io.Writer
	activity *DockerActivity
	identity *ContainerIdentity
	buf      []byte
	scanned  int
	done     bool
}

// Filter wraps dst so the exec ID line is taken out of the launcher's stderr. A nil activity returns dst unchanged (as an io.WriteCloser
// whose Close does nothing).
func (d *DockerActivity) Filter(dst io.Writer) io.WriteCloser {
	if d == nil {
		return nopWriteCloser{dst}
	}
	return &ExecIDFilter{dst: dst, activity: d}
}

type nopWriteCloser struct{ io.Writer }

func (nopWriteCloser) Close() error { return nil }

func (f *ExecIDFilter) Write(p []byte) (int, error) {
	if f.done {
		_, _ = f.dst.Write(p)
		return len(p), nil
	}
	f.buf = append(f.buf, p...)
	for !f.done {
		end := bytes.IndexByte(f.buf, '\n')
		if end < 0 {
			if len(f.buf) > 4096 { // a line this long is no exec ID line
				f.done = true
			}
			break
		}
		line := f.buf[:end+1]
		kind, token, _ := parseDockerReportLine(bytes.TrimRight(line, "\r\n"))
		if kind == "exec" {
			f.activity.setToken(token)
			if f.identity != nil {
				container, _, _ := strings.Cut(token, ":")
				f.identity.mu.Lock()
				f.identity.token = token
				f.identity.confirmEndLocked()
				if ValidDockerContainerID(container) {
					f.identity.id = container
				}
				f.done = true
				f.identity.mu.Unlock()
			} else {
				f.done = true
			}
		} else if kind == "end" && f.identity != nil {
			// Stderr is shared with docker exec; only the private fd is proof.
		} else {
			_, _ = f.dst.Write(line)
			f.scanned += len(line)
			f.done = f.scanned >= execIDScanLimit && (f.identity == nil || f.identity.Token() == "")
		}
		f.buf = append(f.buf[:0], f.buf[end+1:]...)
	}
	if f.done && len(f.buf) > 0 {
		_, _ = f.dst.Write(f.buf)
		f.buf = nil
	}
	return len(p), nil
}

// parseDockerReportLine is the single parser for the launcher's exec identity
// and session end records. Unrecognized records are passed through unchanged.
func parseDockerReportLine(line []byte) (kind, token, how string) {
	if value, ok := bytes.CutPrefix(line, []byte(DockerExecIDPrefix)); ok && ValidDockerExecID(string(value)) {
		return "exec", string(value), ""
	}
	if value, ok := bytes.CutPrefix(line, []byte(DockerSessionEndPrefix)); ok {
		parts := bytes.Fields(value)
		if len(parts) == 2 && ValidDockerExecID(string(parts[0])) {
			return "end", string(parts[0]), string(parts[1])
		}
		return "end", "", ""
	}
	return "", "", ""
}

// Close writes out what is still held (a last line without a newline).
func (f *ExecIDFilter) Close() error {
	if len(f.buf) > 0 && !bytes.HasPrefix(f.buf, []byte(DockerSessionEndPrefix)) {
		_, _ = f.dst.Write(f.buf)
		f.buf = nil
	}
	f.done = true
	return nil
}
