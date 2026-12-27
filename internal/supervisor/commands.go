package supervisor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/runtimeignore"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

const (
	// commandTailBytes is the tail of a job's output its wake note carries; the whole output stays in the log.
	commandTailBytes = 8 << 10
	// commandLogMaxBytes is what one job's log holds before the rest is dropped (and the note says so).
	commandLogMaxBytes = 10 << 20
	// commandKillGrace is how long a cancelled or timed-out command gets after SIGTERM before it is SIGKILLed.
	commandKillGrace = 8 * time.Second
	// commandEndWriteWait is how long a cancel of an ending job waits for the job's end frame write to return before its answer goes
	// out: the frame write itself is bounded by 5 s, the extra second covers the margin around it.
	commandEndWriteWait = 6 * time.Second
	// commandWaitPoll is how often a job this supervisor adopted after a restart is checked for its exit marker.
	commandWaitPoll = 2 * time.Second
	// commandMarkerPoll is how often a container command's own exit marker is checked while it runs.
	commandMarkerPoll = 250 * time.Millisecond
	// commandMarkerLinger is how long a container command's launcher may keep running after the command's own exit marker appeared. The
	// command's end is the marker; a launcher that lingers past it (a `docker exec` CLI client stuck on a loaded daemon) is cut loose
	// instead of holding the command to the launcher's exit and the command's timeout.
	commandMarkerLinger = 10 * time.Second
	// commandTimeLayout is the timestamp format the journal and the protocol share.
	commandTimeLayout = "2006-01-02T15:04:05.000000000Z"
)

// commandRunFeature is the harness-docker capability a Docker launcher must report before a command runs in its container.
const commandRunFeature = adapter.FeatureRunCommand

// Exit statuses of a Docker launcher in command mode (harness-docker's docs/lifecycle.md). 143 follows a TERM only once the launcher has
// confirmed the session in the container is gone; 125 says it could not confirm that. 126 without an exit marker is the launcher refusing
// the command before it ran, because the container still runs an image from before command runs.
const (
	dockerStopConfirmed = 128 + int(syscall.SIGTERM)
	dockerRefusedOld    = 126
)

// ErrCommandDockerImageTooOld is the end of a command a Docker launcher refused because its container runs an image from before command
// runs: nothing of the person's command ran.
var ErrCommandDockerImageTooOld = errors.New("the command never ran: the agent's harness container runs an image from before commands " +
	"outside a turn; rebuild the harness image (`bin/harness-docker-ctrl rebuild` in harness-docker), then retry")

// commandOutputGrace is how long a command's output is still read once its main process has exited, before what it left behind on the
// pipes is cut off from the log and the end is reported from the process's own status. A Docker launcher leaves host-side helpers holding
// its pipes (a `docker exec` client that outlived it); a native command may leave a descendant that escaped its process group (a daemon
// that called setsid). Without the grace their output holds the command's end — and a supervisor being replaced, its whole drain — for
// as long as they run.
const commandOutputGrace = 5 * time.Second

// commandFeatureTimeout bounds the feature probe of a Docker launcher: it prints its features before it touches Docker, but Codex's also
// reads the running container's configuration.
const commandFeatureTimeout = 10 * time.Second

// ErrCommandDockerUnsupported is what a supervisor says when the agent runs in Docker and its launcher cannot run a command in the
// container. It names the update, because that is what the person has to do.
var ErrCommandDockerUnsupported = errors.New("a command outside a turn for an agent in Docker needs a Docker launcher with the run_command " +
	"feature: run `HARNESS_DOCKER_PRINT_FEATURES=1 <launcher> --version`, and it must print `run_command`; update harness-docker, then retry")

// commandJob is one long command this supervisor runs for an agent, outside any turn. Its flags are written by the kill path and read when
// the process ends, so they are guarded.
type commandJob struct {
	mu       sync.Mutex
	spec     protocol.CommandSpec
	pid      int
	pidStart string
	started  time.Time
	logPath  string
	marker   string
	log      *commandLog
	timer    *time.Timer
	killed   bool
	timedOut bool
	// replaced says the kill was this supervisor's own exit while it is being replaced: the end is reported with exit code -1 and the
	// reason supervisor_replaced, so the agent is woken with it and can run the command again.
	replaced bool
	// adopted is a job of a dead predecessor: not this process's child, so it is watched rather than waited for, and its pid is checked
	// against pidStart before it is signalled (the pid may belong to another process by now).
	adopted bool
	// notOurs is set when a kill finds an adopted job's pid owned by another process: its watcher then reports it lost.
	notOurs bool
	// ending says the job's end has been journaled and is being written to the server: the process was already reaped, so a cancel,
	// a stop or a late timeout must signal nothing, and the job stays held (its claim) until the end frame was sent. endWritten,
	// created at markEnding and closed at endReported, lets a cancel answer wait for that write to return, so the server reads the
	// end frame before the cancel result.
	ending     bool
	endWritten chan struct{}
	// detachable says the command runs without this process (CommandLogger): a session of its own, its own log writer and exit marker.
	// A supervisor that exits leaves it running for its replacement to adopt. detached says this process let go of it: nothing of it is
	// reported or journaled here any more.
	detachable bool
	detached   bool
	// container says the process is a Docker launcher running the command in the agent's container: a kill is confirmed only by the
	// launcher's own exit status (or the command's exit marker), and a launcher that refused the command is not the command's end.
	container bool
	// lingerKilled says the launcher was cut loose because the command had already ended by its own exit marker and the launcher kept
	// running past commandMarkerLinger: the end is then the marker's exit code, not the kill's.
	lingerKilled bool
	// stall-watchdog state, guarded by mu like the kill flags: the threshold the server resolved (0 disables the watch), the output-growth
	// signature of the last poll, when the output last grew, and whether this episode's note has gone out.
	stallSeconds  int
	stallSig      string
	stallSampled  bool
	stallSince    time.Time
	stallNotified bool
}

func (j *commandJob) markKilled(timedOut bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.killed = true
	j.timedOut = j.timedOut || timedOut
}

func (j *commandJob) markDetached() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.detached = true
	if j.timer != nil {
		j.timer.Stop()
	}
}

func (j *commandJob) isDetached() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.detached
}

// markEnding takes the end report's claim on the job: the exit is already journaled, the end frame is being written, and the job is
// let go only once that write returned (failed or not — the journal replays a failed write). While it holds, the job is not leavable,
// so a retiring supervisor waits for the write instead of leaving an end it has already reported to a replacement.
func (j *commandJob) markEnding() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.ending = true
	if j.endWritten == nil {
		j.endWritten = make(chan struct{})
	}
}

func (j *commandJob) isEnding() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.ending
}

// endReported closes the claim: the end frame's write returned, so a cancel answered after this reads the row the end already
// landed in.
func (j *commandJob) endReported() {
	j.mu.Lock()
	ch := j.endWritten
	j.mu.Unlock()
	if ch != nil {
		close(ch)
	}
}

// waitEndingWritten waits for the end frame's write to return, at most the given timeout (the frame write's own timeout plus a
// margin). A job that is not ending, or whose claim was never taken, returns at once.
func (j *commandJob) waitEndingWritten(timeout time.Duration) {
	j.mu.Lock()
	ch := j.endWritten
	j.mu.Unlock()
	if ch == nil {
		return
	}
	select {
	case <-ch:
	case <-time.After(timeout):
	}
}

// leavable says the job does not hold a retiring supervisor: it runs without this process (see detachable), or it is a predecessor's this
// process only watches. A job whose end is being written holds the supervisor until the write returned (at most the 5 s frame-write
// timeout): its end was already journaled, and leaving it now would let a replacement adopt and report what this process is reporting.
func (j *commandJob) leavable() bool {
	if j.isEnding() {
		return false
	}
	return j.detachable || j.adopted
}

func (j *commandJob) markReplaced() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.replaced = true
}

// settleReplaced marks the end of a command this supervisor killed on its way out while being replaced.
func (j *commandJob) settleReplaced(exit *protocol.CommandExit) {
	j.mu.Lock()
	replaced := j.replaced
	j.mu.Unlock()
	if !replaced || !exit.Killed || exit.TimedOut || exit.Refused != "" {
		return
	}
	code := -1
	exit.ExitCode, exit.Lost, exit.Reason = &code, false, protocol.CommandEndSupervisorReplaced
}

func (j *commandJob) markNotOurs() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.notOurs = true
}

func (j *commandJob) isNotOurs() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.notOurs
}

func (j *commandJob) flags() (killed, timedOut bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.killed, j.timedOut
}

// commandRunner holds the commands this supervisor runs now. It is process state; the journal holds the durable evidence.
type commandRunner struct {
	mu   sync.Mutex
	jobs map[string]*commandJob
}

func newCommandRunner() *commandRunner {
	return &commandRunner{jobs: map[string]*commandJob{}}
}

func (c *Client) hasActiveWork() bool {
	c.mu.Lock()
	active := len(c.active) > 0 || len(c.running) > 0
	runner := c.commands
	c.mu.Unlock()
	if active {
		return true
	}
	if runner != nil {
		runner.mu.Lock()
		active = len(runner.jobs) > 0
		runner.mu.Unlock()
	}
	if active || c.Journal == nil {
		return active
	}
	// A replacement supervisor also watches commands left by its predecessor;
	// those are journaled but are not children in its in-memory runner.
	open, err := c.Journal.OpenCommands(context.Background())
	return err != nil || len(open) > 0
}

// hasRetireBlockingWork is hasActiveWork for a supervisor that retires or is replaced: a turn holds it until its process frame was sent
// (a turn frees its agent's admission just before that send), a command only when it cannot be left to the replacement (its output passes
// through this process). The journal's open commands do not: the replacement adopts them.
func (c *Client) hasRetireBlockingWork() bool {
	c.mu.Lock()
	active := len(c.active) > 0 || len(c.running) > 0 || c.unreported.Load() > 0
	runner := c.commands
	c.mu.Unlock()
	if active || runner == nil {
		return active
	}
	runner.mu.Lock()
	defer runner.mu.Unlock()
	for _, job := range runner.jobs {
		if !job.leavable() {
			return true
		}
	}
	return false
}

// detachCommands lets go of every command this supervisor can leave to its replacement: its timer stops, its end is no longer reported or
// journaled here, and it stays open in the journal, where the replacement adopts it (reconcileCommands) and reports its real end.
func (c *Client) detachCommands() {
	runner := c.runner()
	runner.mu.Lock()
	var left []string
	for id, job := range runner.jobs {
		if job.leavable() {
			job.markDetached()
			delete(runner.jobs, id)
			left = append(left, id)
		}
	}
	runner.mu.Unlock()
	if len(left) > 0 {
		log.Printf("supervisor exit: %d command(s) left running for the replacement to adopt", len(left))
	}
}

// runner is the client's command table; a client built without NewClient gets one on first use.
func (c *Client) runner() *commandRunner {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.commands == nil {
		c.commands = newCommandRunner()
	}
	return c.commands
}

func (r *commandRunner) has(jobID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, found := r.jobs[jobID]
	return found
}

func (r *commandRunner) put(jobID string, job *commandJob) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.jobs[jobID] = job
}

func (r *commandRunner) drop(jobID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.jobs, jobID)
}

// putNew holds a job unless one with its id is already held: an adoption never replaces a command this process runs.
func (r *commandRunner) putNew(jobID string, job *commandJob) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, found := r.jobs[jobID]; found {
		return false
	}
	r.jobs[jobID] = job
	return true
}

// take lets go of exactly this job, and says whether it was still held: only the one that takes it reports its end.
func (r *commandRunner) take(jobID string, job *commandJob) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.jobs[jobID] != job {
		return false
	}
	delete(r.jobs, jobID)
	return true
}

func (r *commandRunner) get(jobID string) *commandJob {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.jobs[jobID]
}

// forAgent lists the ids of one agent's running commands.
func (r *commandRunner) forAgent(agentID string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	ids := []string{}
	for id, job := range r.jobs {
		if job.spec.AgentID == agentID {
			ids = append(ids, id)
		}
	}
	return ids
}

// commandErrorForView keeps host filesystem details in the supervisor's local
// log when the agent sees a mapped checkout. Native agents already see those
// paths and retain the detailed error in the response.
func (c *Client) commandErrorForView(err error, public string, mapped bool) error {
	if !mapped {
		return err
	}
	c.reportLocal(err)
	return errors.New(public)
}

// commandStart starts one long command outside a turn. The result frame says whether it was accepted; the end arrives later as a
// CommandEnded frame.
func (c *Client) commandStart(ctx context.Context, spec protocol.CommandSpec) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.CommandStarted, ReqID: spec.JobID, JobID: spec.JobID,
		AgentID: spec.AgentID, Generation: spec.Generation}
	fail := func(err error) protocol.Frame {
		result.Result, result.Message = "error", err.Error()
		return result
	}
	c.mu.Lock()
	stopping := c.stopping
	c.mu.Unlock()
	if stopping {
		return fail(errors.New("supervisor is retiring"))
	}
	if spec.JobID == "" || !strings.HasPrefix(spec.JobID, "cmd_") || spec.AgentID == "" || spec.Cmd == "" {
		return fail(errors.New("job id, agent and cmd are required"))
	}
	if spec.CheckoutPath == "" || !filepath.IsAbs(spec.CheckoutPath) {
		return fail(errors.New("the agent's checkout is required"))
	}
	// The server names the checkout as it stored it, which may be spelled through a link; the command runs, and its
	// log is written, in the checkout's real folder. The log does not exist yet, so a server-provided log path spelled
	// under the stored checkout cannot be resolved as a whole: its checkout prefix is swapped onto the resolved folder.
	storedCheckout := spec.CheckoutPath
	spec.CheckoutPath = resolveBestEffort(spec.CheckoutPath)
	if strings.TrimSpace(spec.Cwd) == "" {
		spec.Cwd = "."
	}
	if strings.Contains(spec.Cwd, "\x00") {
		return fail(errors.New("cwd contains a NUL byte"))
	}
	if spec.StallSeconds < 0 {
		spec.StallSeconds = 0 // an older server sends none: it would not know what to do with a stall report
	}
	if spec.StallSeconds > protocol.CommandStallMax {
		spec.StallSeconds = protocol.CommandStallMax // a frame from a server without the bound would overflow time.Duration
	}
	if spec.TimeoutSeconds < 1 {
		spec.TimeoutSeconds = 3600
	}
	if spec.TimeoutSeconds > 6*3600 {
		spec.TimeoutSeconds = 6 * 3600
	}
	if spec.LogPath == "" {
		spec.LogPath = filepath.Join(runtimeignore.RuntimeSubdir(spec.CheckoutPath, "commands"), spec.JobID+".log")
	} else {
		spec.LogPath = swapCheckoutPrefix(storedCheckout, spec.CheckoutPath, spec.LogPath)
	}
	if !withinDir(spec.CheckoutPath, spec.LogPath) {
		return fail(errors.New("the job log must live inside the agent's checkout"))
	}
	// A command runs where the agent's own Bash runs: in its container for a Docker launcher, on this machine for a native one. The
	// container path is the wrapper's to provide, so a launcher that cannot run one is refused with what to update, and never falls back
	// to the host.
	visible := spec.CheckoutPath
	docker, err := c.commandLauncher(spec)
	if err != nil {
		public := "the agent's Docker launcher is unavailable on this machine"
		if spec.LauncherID == "" {
			public = "the agent's Docker harness is unavailable on this machine"
		}
		return fail(c.commandErrorForView(err, public, c.commandInContainer(spec)))
	}
	if docker != nil {
		probe, cancel := context.WithTimeout(ctx, commandFeatureTimeout)
		features, err := adapter.CachedDockerFeatures(probe, docker.command, docker.args, spec.CheckoutPath, adapter.DockerControlEnv(docker.refs))
		cancel()
		// A probe that fails now falls back to what the launcher said when its row was made; a launcher that cannot run the command still
		// fails it by itself, in the container, never on the host.
		if err != nil && !slices.Contains(docker.features, commandRunFeature) || err == nil && !features[commandRunFeature] {
			return fail(ErrCommandDockerUnsupported)
		}
		visible = docker.visible
	} else if spec.LauncherID != "" {
		if mapped, err := launcherCheckout(c.launcherRow(spec.LauncherID).LauncherDefinition, spec.CheckoutPath); err == nil {
			visible = mapped
		}
	}
	mapped := docker != nil || visible != spec.CheckoutPath
	// A mapped or containerized agent must not learn the host checkout path or
	// whether a symlink target exists outside its visible checkout.
	failCwd := func(err error) protocol.Frame {
		return fail(c.commandErrorForView(err, fmt.Sprintf("cwd must be an existing directory inside visible checkout root %q", visible), mapped))
	}
	spec.Cwd, err = resolveCommandCwd(spec.CheckoutPath, visible, spec.Cwd)
	if err != nil {
		return failCwd(err)
	}
	if c.runner().has(spec.JobID) {
		return fail(errors.New("that command is already running here"))
	}
	// Resolve the native cwd with an fd-relative walk and retain the directory
	// descriptor until after Start: where the platform allows it, the child is
	// started from the descriptor itself, so nothing is followed between the
	// final check and the start; where it does not, the pathname is re-checked
	// in the pre-start block below.
	workDir := ""
	var workFile *os.File
	var workRoot *os.Root
	pinnedStart := false
	if docker == nil {
		workRoot, workFile, err = openCommandDir(spec.CheckoutPath, spec.Cwd)
		if err != nil {
			return failCwd(err)
		}
		defer workRoot.Close()
		defer workFile.Close()
		if fdCwdUsable() {
			pinnedStart = true
			workDir = commandDirPath(workFile)
		} else {
			workDir = filepath.Join(spec.CheckoutPath, filepath.Clean(spec.Cwd))
		}
	}
	logger := ""
	if docker == nil && c.CommandLogger != nil {
		if path, err := c.CommandLogger(); err == nil && filepath.IsAbs(path) {
			logger = path
		} else {
			c.reportLocal(fmt.Errorf("job %s will not survive a supervisor swap: its log writer cannot be found: %v", spec.JobID, err))
		}
	}
	detachable := logger != ""
	var log *commandLog
	if detachable {
		err = createCommandLog(spec.LogPath)
	} else {
		log, err = openCommandLog(spec.LogPath)
	}
	if err != nil {
		return fail(c.commandErrorForView(fmt.Errorf("the job log could not be opened: %w", err), "the job log could not be opened", mapped))
	}
	specPath := adapter.TurnSpec{CheckoutPath: spec.CheckoutPath, VisibleCheckoutPath: visible}
	visibleLog, _ := adapter.VisiblePath(specPath, spec.LogPath)
	visibleCwd, _ := adapter.VisiblePath(specPath, filepath.Join(spec.CheckoutPath, spec.Cwd))
	marker := commandExitMarker(spec.LogPath)
	visibleMarker, _ := adapter.VisiblePath(specPath, marker)
	// A marker left at the path by an earlier run of the same job id must not end this run: only this run's command writes the marker
	// (before it exits), so anything already there is stale and goes. The removal walks .aimebu/commands through os.Root, like the log
	// itself: a marker outside the checkout is not removed.
	if err := removeCommandExitMarker(marker); err != nil && !os.IsNotExist(err) {
		return fail(c.commandErrorForView(fmt.Errorf("the command's exit marker could not be cleared: %w", err), "the command's exit marker could not be cleared", mapped))
	}
	// The wrapper writes its exit code beside the log before it exits: a supervisor that restarts (and cannot wait for a process it did not
	// start) still learns how the command ended.
	var cmd *exec.Cmd
	switch {
	case detachable:
		// The command's output goes to its own log writer, and the exit marker is put in place only after that writer has written the
		// last of it: a supervisor that reads the marker finds the whole log. The writer gets the main process's own exit marker so it
		// can stop waiting on a descendant that escaped the group 5 seconds after the main process ends, like a job this process waits for.
		wrapped := `rm -f "$1.part"; { ( eval "$3" ); printf %s "$?" > "$1.part"; } 2>&1 | "$4" command-log "$2" "$1.part"; mv -f "$1.part" "$1"; ` +
			`rc=$(cat "$1" 2>/dev/null); exit "${rc:-1}"`
		cmd = exec.Command("sh", "-c", wrapped, "sh", marker, spec.LogPath, spec.Cmd, logger)
		cmd.Dir = workDir
	case docker == nil:
		wrapped := `( eval "$2" ); rc=$?; printf %s "$rc" > "$1"; exit $rc`
		cmd = exec.Command("sh", "-c", wrapped, "sh", visibleMarker, spec.Cmd)
		cmd.Dir = workDir
		// The end is the main process's exit, not the last close of its output: a descendant that escaped the process group still holds the
		// pipes (the log's writer reads them) and must not hold the end, or a supervisor being replaced its whole drain.
		cmd.WaitDelay = commandOutputGrace
	default:
		cmd = dockerCommand(docker, spec, visibleMarker)
		// The launcher's exit is the command's end: a host-side process it left in its group (a `docker exec` client that outlived it) may
		// still hold the log's pipe, and must not hold the end with it.
		cmd.WaitDelay = commandOutputGrace
	}
	if docker == nil {
		// A native command sees what a harness turn sees of this process's environment, not the whole of it (the Docker launcher sets its own).
		// The frame's command_env_names adds the agent's project's names (docs/contract.md, command_run): the project's owner chose them, the
		// supervisor refuses a secret-looking one like an AIMEBU_COMMAND_ENV_PASS entry.
		environ := os.Environ()
		// The config file's command_env_pass joins the environment's own: the resolver answers the file's value only when the environment does not set it.
		if appconfig.SourceOf(adapter.CommandEnvPassVar) == appconfig.SourceFile {
			if value, ok := appconfig.LookupSet(adapter.CommandEnvPassVar); ok && value != "" {
				environ = append(environ, adapter.CommandEnvPassVar+"="+value)
			}
		}
		cmd.Env = adapter.NativeCommandEnv(environ, spec.CommandEnvNames)
	}
	// The command gets the same main-checkout git guard a harness turn gets (docs/adapter.md, adapter.CheckoutGuardEnv): a `git commit` or
	// `git checkout` inside a job must not move the main checkout either, and the guard's hooks and the checkout name need no credential.
	// The commit guard is not part of a job: its hooks authenticate as the agent, and a job gets none of the agent's keys (docs/contract.md,
	// command_run), so a commit made inside a command is not checked against the owner's prohibited-substring list.
	cmd.Env = adapter.GuardEnv(c.commandGuardSpec(spec, docker), cmd.Env, docker != nil, guardCommand(docker))
	cmd.Env = adapter.QuietEnv(cmd.Env, docker != nil)
	cmd.Env = adapter.MarkRunCommand(cmd.Env, docker != nil)
	if docker != nil {
		cmd.Env = exportForwardedEnv(cmd.Env)
	}
	if detachable {
		// A session of its own: the command is no part of this supervisor's, and outlives it.
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	} else {
		cmd.Stdout, cmd.Stderr = log, log
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	if workFile != nil {
		if c.commandBeforeStart != nil {
			c.commandBeforeStart()
		}
		if err := verifyCommandDir(workRoot, spec.CheckoutPath, spec.Cwd, workFile); err != nil {
			if log != nil {
				log.CloseTail()
			}
			return failCwd(err)
		}
		if c.commandAfterVerify != nil {
			c.commandAfterVerify()
		}
		if !pinnedStart {
			// The child cannot start from the pinned descriptor on this platform:
			// resolve the pathname once more and check it against the descriptor
			// immediately before Start. A swap in the window after this check
			// still reaches the child (docs/supervisor.md).
			real, err := commandDirRealPath(spec.CheckoutPath, workDir, workFile)
			if err != nil {
				if log != nil {
					log.CloseTail()
				}
				return failCwd(err)
			}
			cmd.Dir = real
		}
	}
	if err := cmd.Start(); err != nil {
		if log != nil {
			log.CloseTail()
		}
		return fail(c.commandErrorForView(fmt.Errorf("the command could not be started: %w", err), "the command could not be started", mapped))
	}
	job := &commandJob{spec: spec, pid: cmd.Process.Pid, started: time.Now(), logPath: spec.LogPath, marker: marker, log: log,
		container: docker != nil, detachable: detachable}
	if spec.StallSeconds > 0 {
		job.armStall(spec.StallSeconds, job.started)
	}
	// The start time tells this process from a later one that reuses its pid, for a supervisor that adopts the job after a restart.
	job.pidStart = c.identityOf(job.pid)
	already, err := c.Journal.RecordCommandStart(ctx, CommandStartRecord{JobID: spec.JobID, AgentID: spec.AgentID,
		Generation: spec.Generation, Pid: job.pid, PidStart: job.pidStart, Cmd: spec.Cmd, LogPath: spec.LogPath,
		StartedAt: job.started.UTC().Format(commandTimeLayout), TimeoutSeconds: spec.TimeoutSeconds, Container: job.container,
		StallSeconds: spec.StallSeconds})
	if err != nil || already {
		// No command runs without its journal record: kill it now rather than leave one this machine cannot account for.
		stopUnjournaled(job, cmd)
		if log != nil {
			log.CloseTail()
		}
		if err != nil {
			return fail(c.commandErrorForView(fmt.Errorf("the command's journal record could not be written: %w", err), "the command's journal record could not be written", mapped))
		}
		return fail(errors.New("that command is already journaled"))
	}
	c.runner().put(spec.JobID, job)
	job.timer = time.AfterFunc(time.Duration(spec.TimeoutSeconds)*time.Second, func() {
		c.commandKill(spec.JobID, true)
	})
	if docker != nil {
		// A container command's own exit marker is its end even while the launcher still runs: watch for it, and cut a launcher loose
		// that lingers past the marker (docs/supervisor.md, "Commands outside a turn").
		go func() {
			defer telemetry.Recover(ctx)
			c.watchCommandMarker(ctx, job)
		}()
	}
	go func() {
		defer telemetry.Recover(ctx)
		c.waitCommand(ctx, job, cmd)
	}()
	if spec.StallSeconds > 0 {
		go func() {
			defer telemetry.Recover(ctx)
			c.watchCommandStall(ctx, job)
		}()
	}
	result.Result = "ok"
	result.LogPath, result.VisibleLogPath, result.VisibleCwd = spec.LogPath, visibleLog, visibleCwd
	return result
}

// watchCommandMarker ends a container command on its own exit marker while its launcher still runs: the command writes the marker before
// it exits, and a launcher that lingers past it (a `docker exec` CLI client stuck on a loaded daemon) must not hold the command to the
// launcher's exit or the command's timeout. Only a marker with a code in it counts (readExitMarker, as the adopted-job path reads it);
// one without, or one left by an earlier run (cleared at the start), ends nothing. After the marker the launcher gets
// commandMarkerLinger to exit on its own; past that it is cut loose, TERM alone first, the group's SIGKILL after the grace, and the end
// is reported from the marker. A cancel, stop or timeout that wins the race keeps the old end.
func (c *Client) watchCommandMarker(ctx context.Context, job *commandJob) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(commandMarkerPoll):
		}
		if code, found := readExitMarker(job.marker); !found || code < 0 {
			continue
		}
		deadline := time.Now().Add(commandMarkerLinger)
		for commandProcessAlive(job.pid) && time.Now().Before(deadline) {
			time.Sleep(commandMarkerPoll)
		}
		if !commandProcessAlive(job.pid) {
			return // the launcher exited on its own: waitCommand reports it as usual
		}
		job.mu.Lock()
		if job.killed || job.lingerKilled {
			job.mu.Unlock()
			return
		}
		job.lingerKilled = true
		if job.timer != nil {
			job.timer.Stop()
		}
		job.mu.Unlock()
		// The command has ended; only its launcher lingers. TERM alone first (as on a cancel), the group's SIGKILL after the grace.
		_ = syscall.Kill(job.pid, syscall.SIGTERM)
		deadline = time.Now().Add(commandKillGrace)
		for commandProcessAlive(job.pid) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		if commandProcessAlive(job.pid) {
			_ = adapter.SignalGroup(job.pid, syscall.SIGKILL, func() bool { return false })
		}
		return
	}
}

// waitCommand reaps one command, journals how it ended and reports it to the server.
func (c *Client) waitCommand(ctx context.Context, job *commandJob, cmd *exec.Cmd) {
	err := cmd.Wait()
	if job.isDetached() {
		return // left to the replacement, which reports its end from the exit marker
	}
	killed, timedOut := job.flags()
	exit := protocol.CommandExit{JobID: job.spec.JobID, AgentID: job.spec.AgentID, Generation: job.spec.Generation,
		StartedAt: job.started.UTC().Format(commandTimeLayout), Killed: killed, TimedOut: timedOut}
	if job.lingerKilled {
		if code, found := readExitMarker(job.marker); found && code >= 0 {
			// The command ended by its own exit marker while its launcher lingered; the launcher was cut loose, and the marker's code is
			// the command's end, not the kill's. The launcher never got to report its own exit here: the marker is the one source of
			// the code on this path.
			value := code
			exit.ExitCode = &value
			exit.Killed, exit.TimedOut = false, false
		}
		exit.Reason = "the launcher lingered past the command's exit marker and was cut loose; the command's own exit code stands"
	}
	// The marker corrects nothing here: a launcher that exits on its own reports its own status, whatever the marker says (a launcher
	// or transport failure after the command finished must not become reported success), and the marker's code is used only on the
	// cut-loose path above, where the launcher never got to report. The adopted-job path (watchAdoptedCommand) reads the marker itself.
	if exit.ExitCode == nil {
		var exitErr *exec.ExitError
		switch {
		case err == nil:
			code := 0
			exit.ExitCode = &code
		case errors.As(err, &exitErr):
			code := exitErr.ExitCode()
			exit.ExitCode = &code
		case errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState != nil:
			// The process ended, but something it left behind still held its output (a launcher's or a survivor's pipes): its status stands.
			code := cmd.ProcessState.ExitCode()
			exit.ExitCode = &code
		default:
			exit.Lost = true
		}
	}
	if job.container {
		settleContainerExit(job, &exit)
	}
	job.settleReplaced(&exit)
	c.finishCommand(ctx, job, exit)
}

// settleContainerExit reads a Docker launcher's exit status for what it says about the command in the container. A kill is confirmed only
// by 143 (the launcher ended the session and saw it gone) or by the command's own exit marker; anything else (125, a SIGKILL after the
// grace, a launcher killed before it could trap the signal) may have left the command running. 126 with no marker is the launcher refusing
// the command before it ran, not the command's exit code.
func settleContainerExit(job *commandJob, exit *protocol.CommandExit) {
	_, marked := readExitMarker(job.marker)
	if exit.Killed {
		if !marked && (exit.ExitCode == nil || *exit.ExitCode != dockerStopConfirmed) {
			exit.Unconfirmed = true
		}
		return
	}
	if !marked && exit.ExitCode != nil && *exit.ExitCode == dockerRefusedOld {
		exit.ExitCode = nil
		exit.Refused = ErrCommandDockerImageTooOld.Error()
	}
}

// finishCommand writes the end of one command this process started and reports it. The end is journaled before the job is let go, so a
// reconnect in between finds it either held or ended, never open and unheld (which would adopt it a second time).
func (c *Client) finishCommand(ctx context.Context, job *commandJob, exit protocol.CommandExit) {
	exit.EndedAt = time.Now().UTC().Format(commandTimeLayout)
	if job.log != nil {
		tail, written, truncated := job.log.CloseTail()
		exit.LogBytes, exit.TailTruncated, exit.Tail = written, truncated, adapter.RedactSecrets(tail)
	} else if tail, size, _, err := tailFile(job.logPath, commandTailBytes); err == nil {
		// Its own log writer wrote the log: the tail is read from the file, and the log was cut when it reached the cap.
		exit.LogBytes, exit.TailTruncated, exit.Tail = size, size >= commandLogMaxBytes, adapter.RedactSecrets(tail)
	}
	if job.timer != nil {
		job.timer.Stop()
	}
	if err := c.Journal.RecordCommandExit(context.WithoutCancel(ctx), exit); err != nil {
		c.report("a command's end could not be journaled", fmt.Errorf("job %s: %w", exit.JobID, err))
	}
	// The job is held until its end frame was written: taking it here would open the window a cancel falls into (it would answer
	// not_running while the end is still on the wire, and the server would then drop the real end for an inferred lost). The end is
	// journaled first, the frame sent second, the job released third; a failed send still releases, the journal replays it.
	job.markEnding()
	c.reportCommand(exit)
	// The end frame's write returned: a cancel answered from here on reads the row the end already landed in, not a still-running one.
	job.endReported()
	c.runner().take(exit.JobID, job)
}

// recordCommandEnd journals one end and sends it; the journal keeps it until the server acknowledges it.
func (c *Client) recordCommandEnd(ctx context.Context, exit protocol.CommandExit) {
	if err := c.Journal.RecordCommandExit(ctx, exit); err != nil {
		c.report("a command's end could not be journaled", fmt.Errorf("job %s: %w", exit.JobID, err))
	}
	c.reportCommand(exit)
}

// reportCommand sends one command's end to the server.
func (c *Client) reportCommand(exit protocol.CommandExit) {
	if c.commandSink != nil {
		c.commandSink(exit)
		return
	}
	if err := c.sendCurrent(context.Background(), protocol.Frame{V: protocol.Version, Type: protocol.CommandEnded,
		AgentID: exit.AgentID, Generation: exit.Generation, JobID: exit.JobID, CommandExit: &exit}); err != nil {
		c.report("a command's end could not be sent", fmt.Errorf("job %s: %w", exit.JobID, err))
	}
}

// commandKill ends one running command: SIGTERM for its process group, SIGKILL after a grace. A timeout is a kill too, and says so. An
// adopted job whose pid now belongs to another process is not signalled: its watcher reports it lost.
func (c *Client) commandKill(jobID string, timedOut bool) {
	job := c.runner().get(jobID)
	if job == nil {
		return
	}
	if job.isEnding() {
		// The process was already reaped: its pid may belong to another process by now, and its end is on the wire. A late timeout or a
		// stop that lands here signals nothing.
		return
	}
	if job.adopted && !c.sameCommandProcess(job) {
		job.markNotOurs()
		return
	}
	job.markKilled(timedOut)
	notReaped := func() bool { return false }
	if job.container {
		// The launcher alone gets the TERM: it ends the session in the container and exits 143 only once that is confirmed. Its own
		// `docker exec` client must stay up meanwhile; the SIGKILL below, after the grace, takes the whole group.
		_ = syscall.Kill(job.pid, syscall.SIGTERM)
	} else {
		_ = adapter.SignalGroup(job.pid, syscall.SIGTERM, notReaped)
	}
	deadline := time.Now().Add(commandKillGrace)
	for commandProcessAlive(job.pid) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if commandProcessAlive(job.pid) {
		_ = adapter.SignalGroup(job.pid, syscall.SIGKILL, notReaped)
	}
}

// commandReplace ends one running command because this supervisor is being replaced: the kill of commandKill, with an end that says so
// (exit code -1, reason supervisor_replaced).
func (c *Client) commandReplace(jobID string) {
	if job := c.runner().get(jobID); job != nil {
		job.markReplaced()
	}
	c.commandKill(jobID, false)
}

// stopUnjournaled ends a command whose start could not be journaled, before the start is reported failed. A native one is killed with its
// group. A Docker launcher may already have started the command in the container, out of reach of a host signal: it gets the TERM alone
// first, as on a cancel, so it ends the session there, and its group is killed only after the grace.
func stopUnjournaled(job *commandJob, cmd *exec.Cmd) {
	notReaped := func() bool { return false }
	if !job.container {
		_ = adapter.SignalGroup(job.pid, syscall.SIGKILL, notReaped)
		_ = cmd.Wait()
		return
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	_ = syscall.Kill(job.pid, syscall.SIGTERM)
	select {
	case <-done:
	case <-time.After(commandKillGrace):
		_ = adapter.SignalGroup(job.pid, syscall.SIGKILL, notReaped)
		<-done
	}
}

// commandCancel ends one running command: the process is signalled, and its end arrives as a CommandEnded frame like any other. A job
// whose end is already being written (finishCommand holds it until then) has had its process reaped: it is answered ok and signalled
// never, the real end follows on the wire.
func (c *Client) commandCancel(jobID string) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.CommandCancelResult, ReqID: jobID, JobID: jobID}
	job := c.runner().get(jobID)
	if job == nil {
		result.Result, result.Message = protocol.CommandCancelNotRunning, "no such command is running here"
		return result
	}
	if job.isEnding() {
		// The end frame is on the wire: wait for its write to return before answering, so the server reads the end first and the cancel
		// result describes the ended row instead of a running one. The write is bounded (commandEndWriteWait covers its own timeout),
		// and on a stalled write the answer still goes out after it.
		job.waitEndingWritten(c.endWriteWait())
		result.Result = "ok"
		return result
	}
	go func() {
		defer telemetry.Recover(context.Background())
		c.commandKill(jobID, false)
	}()
	result.Result = "ok"
	return result
}

// endWriteWait is how long a cancel of an ending job waits for the end frame's write; tests shorten it (endWriteWaitOverride).
func (c *Client) endWriteWait() time.Duration {
	if c.endWriteWaitOverride > 0 {
		return c.endWriteWaitOverride
	}
	return commandEndWriteWait
}

// commandLogTail answers a CommandLogRead frame with the end of one job's log, bounded.
func (c *Client) commandLogTail(reqID, logPath string, maxBytes int) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.CommandLogResult, ReqID: reqID, LogPath: logPath}
	if maxBytes < 1 || maxBytes > 1<<20 {
		maxBytes = 64 << 10
	}
	data, _, truncated, err := tailFile(logPath, maxBytes)
	if err != nil {
		result.Result, result.Message = "error", err.Error()
		return result
	}
	result.Result = "ok"
	result.Log, result.LogTruncated = adapter.RedactSecrets(data), truncated
	return result
}

// reconcileCommands adopts the commands the journal still lists as open and this process does not run: those of a dead predecessor. It
// runs with every connection, so a command this process runs (or one it already adopted) is left alone. An adopted job is held like any
// other, so a cancel, a stop of its agent and its timeout reach it; it is watched rather than waited for (it is not this process's child).
// One whose exit marker says how it ended is reported with that exit code; one whose process is gone, or whose pid now belongs to another
// process (its start time differs from the journaled one), and left no marker is reported lost.
func (c *Client) reconcileCommands(ctx context.Context) {
	open, err := c.Journal.OpenCommandStarts(ctx)
	if err != nil {
		c.report("the journal's open commands could not be read", err)
		return
	}
	for _, item := range open {
		if c.runner().has(item.JobID) {
			continue
		}
		job := &commandJob{spec: protocol.CommandSpec{JobID: item.JobID, AgentID: item.AgentID, Generation: item.Generation,
			TimeoutSeconds: item.TimeoutSeconds}, pid: item.Pid, pidStart: item.PidStart, marker: commandExitMarker(item.LogPath),
			logPath: item.LogPath, adopted: true, container: item.Container}
		if started, err := time.Parse(commandTimeLayout, item.StartedAt); err == nil {
			job.started = started
		} else {
			job.started = time.Now()
		}
		// Its end may have been journaled since the list was read (this process's own command ending just now): nothing to adopt.
		if ended, err := c.Journal.HasCommandExit(ctx, item.JobID); err != nil || ended {
			continue
		}
		if !c.runner().putNew(item.JobID, job) {
			continue
		}
		timeout := time.Duration(item.TimeoutSeconds) * time.Second
		if item.TimeoutSeconds <= 0 {
			timeout = 6 * time.Hour // a record from before timeouts were journaled: the longest any job may ask for
		}
		jobID := item.JobID
		job.mu.Lock()
		job.timer = time.AfterFunc(max(time.Until(job.started.Add(timeout)), 0), func() { c.commandKill(jobID, true) })
		job.mu.Unlock()
		if item.StallSeconds > 0 {
			// The job's own clock is unknown before its adoption (the log may have grown right up to the swap): measure silence from adoption.
			job.armStall(item.StallSeconds, time.Now())
			go func() {
				defer telemetry.Recover(ctx)
				c.watchCommandStall(ctx, job)
			}()
		}
		go func() {
			defer telemetry.Recover(ctx)
			c.watchAdoptedCommand(ctx, job)
		}()
	}
}

// sameCommandProcess says whether an adopted job's pid is still its own process: alive, and started when the journal says it was. A
// record without a start time (from a supervisor that did not keep one) is taken at its pid.
func (c *Client) sameCommandProcess(job *commandJob) bool {
	if !commandProcessAlive(job.pid) {
		return false
	}
	return job.pidStart == "" || c.identityOf(job.pid) == job.pidStart
}

func (c *Client) watchAdoptedCommand(ctx context.Context, job *commandJob) {
	// The pid is checked against its start time once, here: after that, the process is polled for being alive, and its exit marker read.
	alive := c.sameCommandProcess(job)
	for {
		if code, found := readExitMarker(job.marker); found {
			exit := protocol.CommandExit{JobID: job.spec.JobID, AgentID: job.spec.AgentID, Generation: job.spec.Generation}
			if code >= 0 {
				value := code
				exit.ExitCode = &value
			} else {
				exit.Lost = true
			}
			c.finishAdoptedCommand(ctx, job, exit)
			return
		}
		if job.isDetached() {
			return // this supervisor exits: its replacement watches the command
		}
		if !alive || job.isNotOurs() || !commandProcessAlive(job.pid) {
			c.finishAdoptedCommand(ctx, job, protocol.CommandExit{JobID: job.spec.JobID, AgentID: job.spec.AgentID,
				Generation: job.spec.Generation, Lost: true})
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(commandWaitPoll):
		}
	}
}

// finishAdoptedCommand ends a job this supervisor found running after a restart. Its log is the file the previous one wrote; its tail is
// read from there, and the end is reported like any other. A job this supervisor killed (a cancel, a stop, its timeout) says so, as the
// marker of a killed wrapper is never written. Only the holder of the job reports it, once.
func (c *Client) finishAdoptedCommand(ctx context.Context, job *commandJob, exit protocol.CommandExit) {
	job.mu.Lock()
	if job.timer != nil {
		job.timer.Stop()
	}
	job.mu.Unlock()
	if killed, timedOut := job.flags(); killed {
		exit.Killed, exit.TimedOut = true, timedOut
		if exit.ExitCode == nil {
			exit.Lost = false
			// A launcher this process did not start leaves no exit status to read: without the command's marker, nothing confirms
			// that the command in the container is gone.
			exit.Unconfirmed = job.container
		}
	}
	if exit.Lost && exit.ExitCode == nil {
		// Its process went without leaving an exit code: it died with a supervisor that was replaced (or crashed).
		code := -1
		exit.ExitCode, exit.Reason = &code, protocol.CommandEndLostInSwap
	}
	job.settleReplaced(&exit)
	if tail, written, truncated, err := tailFile(job.logPath, commandTailBytes); err == nil {
		exit.LogBytes, exit.TailTruncated, exit.Tail = written, truncated, adapter.RedactSecrets(tail)
	}
	exit.StartedAt = job.started.UTC().Format(commandTimeLayout)
	// The same hold as finishCommand: the job stays claimed while its end is written, so a cancel in between is answered ok instead of
	// not_running, and the job is let go once the write returned. HasCommandExit is checked under the claim, so an end journaled by the
	// process that ran the command is dropped here and not reported twice.
	job.markEnding()
	if ended, err := c.Journal.HasCommandExit(ctx, exit.JobID); err == nil && ended {
		job.endReported()
		c.runner().take(exit.JobID, job)
		return // already ended and journaled by the process that ran it
	}
	c.recordCommandEnd(context.WithoutCancel(ctx), exit)
	// The end frame's write returned: a cancel answered from here on reads the row the end already landed in.
	job.endReported()
	c.runner().take(exit.JobID, job)
}

// killAgentCommands ends the commands one agent has running: a stopped agent has nothing of its own left on the machine. Each kill waits up
// to its grace for the process group to go, so it runs aside from the caller (the frame loop).
func (c *Client) killAgentCommands(agentID string) {
	for _, jobID := range c.runner().forAgent(agentID) {
		go func() {
			defer telemetry.Recover(context.Background())
			c.commandKill(jobID, false)
		}()
	}
}

// commandExitMarker is the file a command writes its exit code to before it exits: the proof of an end for a supervisor that cannot wait
// for the process.
func commandExitMarker(logPath string) string { return logPath + ".exit" }

func readExitMarker(path string) (int, bool) {
	file, err := openCommandsFile(path, os.O_RDONLY|syscall.O_NONBLOCK, false)
	if err != nil {
		return 0, false
	}
	defer file.Close()
	data, err := io.ReadAll(file)
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return 0, false
	}
	code, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		return -1, true
	}
	return code, true
}

func commandProcessAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// resolveCommandCwd translates an absolute cwd from the launcher's visible
// checkout into the machine's checkout, then resolves both sides before
// checking containment. The result is a relative path for either runner.
func resolveCommandCwd(checkout, visible, requested string) (string, error) {
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return "", fmt.Errorf("checkout %q cannot be resolved: %w", checkout, err)
	}
	path := requested
	if filepath.IsAbs(requested) {
		// A mapped launcher shows a different absolute path to the agent.
		// Translate only paths under that visible checkout.
		if visible != checkout {
			rel, relErr := filepath.Rel(visible, requested)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return "", fmt.Errorf("cwd %q resolves to %q outside checkout root %q (visible root %q)", requested, filepath.Clean(requested), root, visible)
			}
			path = filepath.Join(checkout, rel)
		}
	} else {
		if !withinDir(checkout, filepath.Join(checkout, requested)) {
			return "", fmt.Errorf("cwd %q resolves to %q outside checkout root %q", requested, filepath.Join(checkout, requested), root)
		}
		path = filepath.Join(checkout, requested)
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", fmt.Errorf("cwd %q (resolved request %q) cannot be resolved against checkout root %q: %w", requested, path, root, err)
	}
	if !withinDir(root, resolved) {
		return "", fmt.Errorf("cwd %q resolves to %q outside checkout root %q", requested, resolved, root)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("cwd %q resolves to %q, which is not a directory inside checkout root %q", requested, resolved, root)
	}
	rel, err := filepath.Rel(root, resolved)
	if err != nil {
		return "", err
	}
	return rel, nil
}

func commandCwdRefusal(checkout, cwd string, cause error) error {
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		root = checkout
	}
	requested := cwd
	if !filepath.IsAbs(requested) {
		requested = filepath.Join(checkout, cwd)
	}
	resolved, err := filepath.EvalSymlinks(requested)
	if err != nil {
		resolved = filepath.Clean(requested)
	}
	return fmt.Errorf("cwd %q cannot be opened (resolved path %q, checkout root %q): %w", cwd, resolved, root, cause)
}

// openCommandDir pins the native cwd with an fd-relative walk (os.Root, an
// openat walk under the hood): every component is resolved against the
// checkout's own descriptor, so a symlink can only resolve inside the checkout
// and the returned descriptor is the directory the command runs in. The root
// stays open until after the pre-start recheck.
func openCommandDir(checkout, cwd string) (*os.Root, *os.File, error) {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, nil, commandCwdRefusal(checkout, cwd, err)
	}
	dir, err := root.Open(filepath.Clean(cwd))
	if err != nil {
		root.Close()
		return nil, nil, commandCwdRefusal(checkout, cwd, err)
	}
	info, err := dir.Stat()
	if err != nil || !info.IsDir() {
		dir.Close()
		root.Close()
		return nil, nil, commandCwdRefusal(checkout, cwd, errors.New("cwd must be a directory inside the agent's checkout"))
	}
	return root, dir, nil
}

// verifyCommandDir reopens the cwd through the same root and compares it with
// the descriptor held since the first walk: a component swapped for a symlink
// or another directory after the walk is refused.
func verifyCommandDir(root *os.Root, checkout, cwd string, opened *os.File) error {
	fresh, err := root.Open(filepath.Clean(cwd))
	if err != nil {
		return commandCwdRefusal(checkout, cwd, errors.New("cwd changed or left the agent's checkout before command start"))
	}
	defer fresh.Close()
	info, err := fresh.Stat()
	if err != nil || !info.IsDir() {
		return commandCwdRefusal(checkout, cwd, errors.New("cwd changed before command start"))
	}
	openedInfo, err := opened.Stat()
	if err != nil || !os.SameFile(openedInfo, info) {
		return commandCwdRefusal(checkout, cwd, errors.New("cwd changed before command start"))
	}
	return nil
}

// fdCwdUsable reports once, by a real chdir in a child, whether a path under
// the fd directory can serve as a working directory: Linux resolves
// /proc/self/fd, while macOS refuses /dev/fd with ENOTDIR and needs the
// pathname fallback. Tests replace the variable to exercise the fallback on
// every platform.
var fdCwdUsable = sync.OnceValue(func() bool {
	dir, err := os.MkdirTemp("", "aimebu-fdcwd")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	probe := exec.Command("sh", "-c", ":")
	probe.Dir = path.Join(fdDirRoot(), strconv.Itoa(int(f.Fd())))
	return probe.Run() == nil
})

// commandDirPath starts the child from the pinned descriptor instead of a
// pathname: the kernel resolves /proc/self/fd (Linux) or /dev/fd (the other
// Unix releases) to the directory the descriptor holds, so no path component
// is followed again between the final check and the child's chdir.
func commandDirPath(dir *os.File) string {
	return path.Join(fdDirRoot(), strconv.Itoa(int(dir.Fd())))
}

func fdDirRoot() string {
	if runtime.GOOS == "linux" {
		return "/proc/self/fd"
	}
	return "/dev/fd"
}

// commandDirRealPath resolves the fallback pathname once more, immediately
// before Start, and checks it against the descriptor pinned at the first walk:
// a component swapped for a symlink or another directory after the walk is
// refused. The window between this check and the child's chdir stays open on
// platforms where the descriptor itself cannot serve as the cwd; the pinned
// start closes it where that works.
func commandDirRealPath(checkout, dir string, pinned *os.File) (string, error) {
	root, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		return "", commandCwdRefusal(checkout, dir, err)
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil || !withinDir(root, real) {
		return "", commandCwdRefusal(checkout, dir, errors.New("cwd changed or left the agent's checkout before command start"))
	}
	info, err := os.Stat(real)
	if err != nil || !info.IsDir() {
		return "", commandCwdRefusal(checkout, dir, errors.New("cwd changed before command start"))
	}
	pinnedInfo, err := pinned.Stat()
	if err != nil || !os.SameFile(pinnedInfo, info) {
		return "", commandCwdRefusal(checkout, dir, errors.New("cwd changed before command start"))
	}
	return real, nil
}

func withinDir(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// swapCheckoutPrefix rewrites a path spelled under a checkout's stored spelling onto the checkout's resolved folder: a
// job log does not exist yet, so its whole path resolves nowhere and only the checkout prefix can be swapped. A path
// outside the stored checkout is returned as it is.
func swapCheckoutPrefix(stored, resolved, path string) string {
	prefix := filepath.Clean(stored) + string(filepath.Separator)
	if !strings.HasPrefix(filepath.Clean(path)+string(filepath.Separator), prefix) {
		return path
	}
	return filepath.Join(resolved, strings.TrimPrefix(filepath.Clean(path), filepath.Clean(stored)))
}

// commandGuardSpec is the turn-like spec the command's git guard is built from (adapter.CheckoutGuardEnv, docs/adapter.md): the agent's id
// as a normal turn's, the checkout as this machine sees it, and for a Docker job the launcher's command, arguments and environment
// references plus the checkout as the container sees it, so the hook's AIMEBU_GUARD_CHECKOUT is the path git inside the container runs
// under and the git version is probed in that container, once per launcher, like a turn's. The spec has no agent tools access, so the
// commit guard is never set for a command: a job carries no agent key.
func (c *Client) commandGuardSpec(spec protocol.CommandSpec, docker *commandDocker) adapter.TurnSpec {
	guard := adapter.TurnSpec{Agent: adapter.AgentSpec{ID: spec.AgentID, Tool: spec.Tool, Variant: spec.Variant, LauncherID: spec.LauncherID},
		Mode: adapter.ModeNormal, CheckoutPath: spec.CheckoutPath}
	guard.AgentIsLead = spec.AgentIsLead
	// A job carries no role, and its frame no reviewer flag (docs/contract.md, command_run); the agent's own deliveries do, so the guard of a
	// job follows what the agent's last admitted delivery said (noteReviewer). An agent this supervisor has no delivery for (a turn that began
	// on the instance a supervisor swap replaced, or a restart) is guarded as a reviewer until its first delivery here: the reviewer's hook
	// only refuses ref moves outside the agent's own checkout, so the cost is a scratch `git worktree add` refused for a short while, and
	// the gain is that a reviewer's job can never slip through the gap.
	if reviewer, known := c.reviewerAgents.Load(spec.AgentID); !known || reviewer.(bool) {
		guard.AgentIsReviewer = true
	}
	// The own-worktree fact follows the same source, with the frame's field (a newer server's explicit answer) winning over the
	// last admitted delivery's: the frame's field and the delivery's are each a tri-state, and only a present value reaches the
	// guard environment. No delivery here, or one from an older server that named no field, leaves the variable unset — the
	// guard's permissive fallback, the state an older server's worker always ran in; a false sets the variable to 0 and a true
	// (the reviewer's own-worktree exemption needs an explicit 1) to 1.
	if spec.AgentOwnWorktree != nil {
		guard.AgentOwnWorktree = spec.AgentOwnWorktree
	} else if own, known := c.ownWorktreeAgents.Load(spec.AgentID); known {
		if p, isBool := own.(*bool); isBool {
			guard.AgentOwnWorktree = p
		}
	}
	if docker != nil {
		guard.LauncherPath = docker.command
		guard.LauncherArgs = append([]string(nil), docker.args...)
		guard.LauncherEnvRefs = docker.refs
		guard.LauncherContainerized = true
		guard.VisibleCheckoutPath = docker.visible
	}
	return guard
}

// guardCommand is the Docker launcher a command's guard probe runs as, or empty for a native one (the host's own git is probed).
func guardCommand(docker *commandDocker) string {
	if docker == nil {
		return ""
	}
	return docker.command
}

// commandDocker is the Docker launcher a command runs through: the agent's own, as its turns run it.
type commandDocker struct {
	command string
	args    []string
	refs    map[string]string
	// features is what the launcher said when its row was made: the fallback when the probe cannot be asked now.
	features []string
	// visible is the checkout as the container sees it.
	visible string
}

// commandLauncher says how one agent's command runs: nil for this machine (a native launcher, or an agent with none), the Docker launcher
// otherwise. An agent whose launcher is not here, or whose Docker harness is unavailable, is refused: it never falls back to the host.
func (c *Client) commandLauncher(spec protocol.CommandSpec) (*commandDocker, error) {
	if spec.LauncherID != "" {
		row := c.launcherRow(spec.LauncherID)
		if row.ID == "" {
			return nil, errors.New("the agent's launcher is not configured on this machine")
		}
		if !row.Containerized {
			return nil, nil
		}
		if row.ResolvedCommand == "" {
			reason := row.UnavailableReason
			if reason == "" {
				reason = "its command was not found"
			}
			return nil, fmt.Errorf("the agent's Docker launcher is unavailable on this machine: %s", reason)
		}
		visible, err := launcherCheckout(row.LauncherDefinition, spec.CheckoutPath)
		if err != nil {
			return nil, err
		}
		return &commandDocker{command: row.ResolvedCommand, args: append([]string(nil), row.Args...), refs: row.EnvRefs,
			features: row.Features, visible: visible}, nil
	}
	if spec.Variant != "docker" {
		return nil, nil
	}
	c.mu.Lock()
	row := c.harnessRow(harnessKey(spec.Tool, "docker"))
	c.mu.Unlock()
	if !row.Available {
		reason := row.UnavailableReason
		if reason == "" {
			reason = "this machine does not list it"
		}
		return nil, fmt.Errorf("the agent's Docker harness is unavailable on this machine: %s", reason)
	}
	command := row.LauncherPath
	if command == "" {
		command = spec.Tool + "-docker"
	}
	return &commandDocker{command: command, visible: spec.CheckoutPath}, nil
}

// commandInContainer says whether a command would run through a Docker launcher, whose feature probe may take a while: its start is then
// answered aside from the frame loop.
func (c *Client) commandInContainer(spec protocol.CommandSpec) bool {
	if spec.LauncherID != "" {
		return c.launcherRow(spec.LauncherID).Containerized
	}
	return spec.Variant == "docker"
}

// dockerCommand is the launcher in command mode (docs/design/harness-docker-run-command.md): the command line goes in
// HARNESS_DOCKER_RUN_COMMAND, by name only, and like a native one it writes its exit code to the marker before it exits. The working
// directory is relative to the checkout, from which the launcher is run. The quiet-hours variables and the main-checkout git guard
// (AIMEBU_GUARD_CHECKOUT and the guard's git config, see commandGuardSpec) are named in HARNESS_DOCKER_FORWARD_ENV and also exported at the
// start of the command line (exportForwardedEnv), because harness-docker forwards nothing to a command; no agent key or toolbox is passed
// to a command, so the commit guard is not among them.
func dockerCommand(docker *commandDocker, spec protocol.CommandSpec, marker string) *exec.Cmd {
	line := "aimebu_exit_marker=" + shellQuote(marker) + "; ( eval " + shellQuote(spec.Cmd) + ` ); rc=$?; printf %s "$rc" > "$aimebu_exit_marker"; exit $rc`
	cwd := spec.Cwd
	if cwd == "." {
		cwd = ""
	}
	cmd := exec.Command(docker.command, docker.args...)
	cmd.Dir = spec.CheckoutPath
	cmd.Env = append(adapter.DockerControlEnv(docker.refs), "HARNESS_DOCKER_RUN_COMMAND="+line, "HARNESS_DOCKER_CWD="+cwd,
		"HARNESS_DOCKER_EXIT_MARKER="+marker, "HARNESS_DOCKER_TIMEOUT_SECONDS="+strconv.Itoa(spec.TimeoutSeconds))
	return cmd
}

// exportForwardedEnv makes a Docker job's environment arrive inside the container. harness-docker hands a command no forwarded variable
// (bin/lib/launch.sh, command mode: "A command gets the session variables and nothing else"), so every variable HARNESS_DOCKER_FORWARD_ENV
// names, with the value env gives it, is also exported at the start of the command line in HARNESS_DOCKER_RUN_COMMAND, quoted for sh: the
// quiet-hours schedule, the main-checkout guard's variables and git config, and whatever is added to the list later. The list stays the one
// source. A name the launcher itself refuses to forward (HARNESS_DOCKER_*) and a name with no value are skipped; the values are never logged.
func exportForwardedEnv(env []string) []string {
	const forwardKey, commandKey = "HARNESS_DOCKER_FORWARD_ENV=", "HARNESS_DOCKER_RUN_COMMAND="
	values := map[string]string{}
	var list string
	command := -1
	for i, item := range env {
		if v, ok := strings.CutPrefix(item, forwardKey); ok {
			list = v
		} else if strings.HasPrefix(item, commandKey) {
			command = i
		} else if name, value, ok := strings.Cut(item, "="); ok {
			values[name] = value
		}
	}
	if command < 0 {
		return env
	}
	var exports strings.Builder
	shimDir := false
	for _, name := range strings.FieldsFunc(list, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' }) {
		value, ok := values[name]
		if !ok || strings.HasPrefix(name, "HARNESS_DOCKER_") || !validEnvName(name) {
			continue
		}
		if name == adapter.ShimDirEnvName {
			shimDir = true
			continue
		}
		exports.WriteString("export " + name + "=" + shellQuote(value) + "; ")
	}
	// The git guard's shim (docs/adapter.md, "Main-checkout guard") reaches a Docker job as a PATH prefix on the command line, not as an
	// exported variable: a launcher's session refuses to forward PATH, and the value has to prefix the container's own PATH, which only
	// the shell evaluating the command line inside the container knows.
	if shimDir {
		if dir, ok := values[adapter.ShimDirEnvName]; ok {
			exports.WriteString("export PATH=" + shellQuote(dir) + ":\"$PATH\"; ")
		}
	}
	out := append([]string(nil), env...)
	out[command] = commandKey + exports.String() + strings.TrimPrefix(env[command], commandKey)
	return out
}

func validEnvName(name string) bool {
	for i, r := range name {
		if !(r == '_' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || i > 0 && r >= '0' && r <= '9') {
			return false
		}
	}
	return name != ""
}

// shellQuote makes one word of a value for sh: single quotes, with each quote in it closed, escaped and reopened.
func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

// reportCommands sends the server a CommandReport every CommandReportInterval: the commands this supervisor runs and the ends it still owes. A job
// the server holds as running that a fresh report does not list is one whose end can never arrive, so the server closes it as lost.
func (c *Client) reportCommands(ctx context.Context, conn *websocket.Conn) {
	interval := c.CommandReportInterval
	if interval <= 0 {
		interval = protocol.CommandReportEvery
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		frame, err := c.commandReportFrame(ctx)
		if err != nil {
			continue // the next report tries again; a missing report only delays the server's sweep
		}
		if c.send(ctx, conn, frame) != nil {
			return
		}
	}
}

// commandReportFrame is one CommandReport: the jobs this supervisor's journal holds as running, and the ids of the ends it still owes the
// server (a job whose end the server has not acknowledged is not lost, however late the acknowledgement).
func (c *Client) commandReportFrame(ctx context.Context) (protocol.Frame, error) {
	open, err := c.Journal.OpenCommands(ctx)
	if err != nil {
		return protocol.Frame{}, err
	}
	exits, err := c.Journal.PendingCommandExits(ctx)
	if err != nil {
		return protocol.Frame{}, err
	}
	owed := make([]protocol.CommandExit, 0, len(exits))
	for _, exit := range exits {
		owed = append(owed, protocol.CommandExit{JobID: exit.JobID, AgentID: exit.AgentID, Generation: exit.Generation})
	}
	return protocol.Frame{V: protocol.Version, Type: protocol.CommandReport, MachineID: c.MachineID, CommandOpen: open, CommandExits: owed}, nil
}

// noteReviewer records whether a delivery names its agent a reviewer (the flag the server decides by role lineage, or the role key in the
// turn context when the field is absent: adapter.IsReviewerRole), and whether it says the agent's checkout is its own agent-worktree folder
// (the deliver's agent_checkout_is_own_worktree; an older server sends none and the fact is not re-decided), so the git guard environment of
// that agent's run_command jobs, which have neither, is the reviewer's hook too (a reviewer's job must not move a ref in the worker's
// worktree any more than its turn may) and names the own-worktree fact.
func (c *Client) noteReviewer(delivery protocol.Delivery, spec adapter.TurnSpec) {
	c.reviewerAgents.Store(delivery.AgentID, delivery.AgentIsReviewer || adapter.IsReviewerRole(adapter.RoleOf(spec)))
	c.ownWorktreeAgents.Store(delivery.AgentID, delivery.AgentOwnWorktree)
}
