package supervisor

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/pathlist"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/tlsclient"
)

// unrecordedExit is a turn exit whose journal write failed: enough to write the row again and to report the frame to the server once it is written.
type unrecordedExit struct {
	agentID    string
	generation int
	turnID     string
	exit       adapter.ExitInfo
}

// The journal write of a turn's exit is retried with this backoff before the exit is held for the background retry; both are package variables so tests can shorten them.
var (
	exitWriteAttempts    = 5
	exitWriteBackoff     = 200 * time.Millisecond
	unrecordedRetryEvery = 5 * time.Second
)

// The wait a drain timeout gives the turn goroutines it has just killed to journal their own exits, and the bound on the settle writes themselves; tests shorten both.
var (
	drainSettleGrace        = 2 * time.Second
	drainSettleWriteTimeout = 5 * time.Second
)

type Client struct {
	// commandBeforeStart is a test seam between cwd selection and the final check.
	commandBeforeStart func()
	// commandAfterVerify is a test seam between the final check and Start.
	commandAfterVerify func()
	// openConversationLog and beforeStartTurn are test seams for conversation ownership and stopped-before-start paths.
	openConversationLog func(string) (conversationLog, error)
	beforeStartTurn     func() error
	MachineID           string
	MachineKey          string
	ServerURL           string
	// AllowPlainHTTP lets this supervisor reach a server on another machine over plain http (the --insecure flag); without it only https, or this machine, is used.
	AllowPlainHTTP bool
	// OnTelemetry takes the server's telemetry settings (in hello_ack, and again whenever they change). Nil means this supervisor does not take them: it
	// then does not announce the capability.
	OnTelemetry             func(protocol.TelemetrySettings)
	quietWindowOriginal     string
	quietWindowExplicit     bool
	quietZoneOriginal       string
	quietZoneExplicit       bool
	HTTPClient              *http.Client
	SupervisorVersion       string
	EnvironmentFingerprint  string
	CapabilityReports       []protocol.CapabilityReport
	Harnesses               []protocol.HarnessRow
	Launchers               []protocol.LauncherRow
	harnessProbeDir         string
	harnessProbeMore        []string
	launcherReprobeInterval time.Duration
	codexHomeRetries        map[string]codexHomeRetry
	reprobeRunning          bool
	reprobeDone             chan struct{}
	// ConfigDir is the machine's aimebu config root; model detection uses a private detect/run-* folder unless the request names a folder.
	ConfigDir string
	// ClaudeConfigDir is where Claude Code keeps its sessions for a session scan; empty means CLAUDE_CONFIG_DIR, else ~/.claude (tests set it).
	ClaudeConfigDir string
	Journal         *Journal
	// AgentLogs holds what each agent's harness wrote to stderr, on this machine (supervisor/agent-logs/ beside the journal). The server
	// reads a bounded tail of it for an owner or admin; nothing else leaves the machine.
	AgentLogs *agentlog.Store
	// conversations are the conversation logs of the running turns, by turn id (*turnConversation).
	conversations sync.Map
	Adapter       adapter.Adapter
	PingInterval  time.Duration
	// CommandReportInterval is how often the command report goes out; zero is protocol.CommandReportEvery. NoCommandReport keeps the supervisor
	// silent, as a build from before the report is.
	CommandReportInterval time.Duration
	NoCommandReport       bool
	TurnLimits            TurnLimitOverrides
	ReconnectDelay        time.Duration
	HandshakeTimeout      time.Duration
	// IdleDisconnectLimit lets a detached supervisor retire after the server has
	// been absent for a long time. Zero keeps the standalone behavior.
	IdleDisconnectLimit time.Duration
	lastDisconnected    atomic.Int64
	// NoTurnInterrupt makes the client behave like a build from before turn_interrupt: it does not announce the frame and does not act
	// on one. Tests use it to stand in for the older supervisor a newer server finds running after an upgrade.
	NoTurnInterrupt bool
	// NoAttachmentSave makes the client behave like a build from before attachment_save, for the same kind of test.
	NoAttachmentSave bool
	// DiskFree reads a path's volume usage for the disk watchdog; nil uses freespace.Statfs (tests inject a source).
	DiskFree func(path string) (freespace.Usage, error)
	// DiskWorktreeMeasure measures one worktree for the disk watchdog; nil uses worktree.Inspect (tests inject a counter).
	DiskWorktreeMeasure func(ctx context.Context, root, name string) (int64, error)
	// DiskReadDir lists a worktrees directory for the disk watchdog; nil uses os.ReadDir (tests inject a counter).
	DiskReadDir func(dir string) ([]os.DirEntry, error)
	// DiskWatchInterval is the statfs-only cadence; zero is five minutes (tests shorten it).
	DiskWatchInterval time.Duration
	// DiskNow is the watchdog's clock; nil means time.Now.
	DiskNow         func() time.Time
	diskMu          sync.Mutex
	diskConfig      protocol.DiskWatchSettings
	diskConfigured  bool
	diskState       map[string]*diskVolumeWatchState
	diskWake        chan struct{}
	retireRequested atomic.Bool
	retired         atomic.Bool // Run ended because a retire request found nothing owed (FinishRetire removes the journal then)
	// DrainOnly marks an instance that only finishes the work a dead predecessor left in its journal: hello says so, so the server sends it nothing
	// new, and it retires as soon as its connection is up.
	DrainOnly            bool
	warmOrphansRechecked atomic.Bool
	warmOrphansMu        sync.Mutex
	warmOrphans          map[warmProcessKey]bool
	warmOrphanLog        func(string)
	DockerDaemonID       func() (string, error)
	// disconnectedDrops counts the sends that failed for want of a connection since the last one: the first is logged, the rest only
	// counted and summed up in one line when the connection is back (logDisconnectedDrops).
	disconnectedDrops atomic.Int64
	// unknownStarts logs a turn whose process lookup could not tell once per process run (the settlement runs once per start or drain
	// hello); the map never grows beyond the turns it named.
	unknownStarts      sync.Map
	shutdownRequested  atomic.Bool
	restartInterrupted atomic.Bool
	OnError            func(error)
	OnReady            func()
	writeMu            sync.Mutex
	detectMu           sync.Mutex
	mu                 sync.Mutex
	desired            map[string]protocol.DesiredAgent
	desiredTombstones  map[string]desiredTombstone
	active             map[string]string
	running            map[string]adapter.Turn
	pendingStopAck     map[string]protocol.Frame
	activeTurns        map[string]activeTurn     // the turn each agent was last admitted for (see turn_interrupt.go)
	turnInterrupts     map[string]*turnInterrupt // the interrupt asked for an agent's running turn
	// answerSubmitWaiters holds the answer_submit frames waiting for the server's receipt, keyed by their req_id; the
	// read loop's receipt case feeds them (see answer_submit.go).
	answerSubmitMu      sync.Mutex
	answerSubmitWaiters map[string]*answerSubmitWaiter
	agentKeys           map[string]string // each agent's key, in memory only (see agent_tools.go)
	reviewerAgents      sync.Map          // agent id -> bool: whether its last delivery named it a reviewer, for the git guard of its run_command jobs (see noteReviewer)
	ownWorktreeAgents   sync.Map          // agent id -> *bool: whether its last delivery said the checkout is its own agent-worktree folder (nil from an older server that names no field), for the guard env of its run_command jobs (see noteReviewer)
	telemetryEnv        map[string]string // the reporting variables the agent-tools bridge is started with (SetTelemetryEnv)
	currentConn         *websocket.Conn
	// connDone is closed when the connection in currentConn ends; each connection gets a fresh one, both guarded by mu. A warm claim captures it
	// (and the connection itself) when it starts, so a drop cuts the claim even when a reconnect replaces currentConn before its next poll (see
	// claimWarm). It is nil when there is no connection.
	connDone chan struct{}
	// serverWorktreeGuarded says the current connection's hello_ack advertised supports_worktree_guard: the server answers
	// the worktree_guard frame. It is read beside the connection state, so a guard never queries across a reconnect.
	serverWorktreeGuarded bool
	stopping              bool
	// refusedSettled holds the exits a terminal refusal (stale_generation, already_terminal) already settled, so the one log line per turn stays one across repeated
	// refusals of the same turn's frames.
	refusedSettled map[string]bool
	// deliveryRefusals counts, per turn ID, the distinct consecutive connections whose deliver frames of that turn were
	// refused (see handleDeliver). A turn refused on enough connections in a row is settled as failed instead of driving
	// the socket into a reconnect loop. Entries are small, one per refused turn, and go away when the turn is admitted or
	// settled; a turn that stops being refused leaves its entry behind until one of those happens.
	deliveryRefusals map[string]deliveryRefusal
	// unrecordedExits holds the exits whose journal write kept failing after the bounded retries (see holdUnrecordedExit): a background
	// retry writes them when the journal takes writes again, and a retiring instance counts them as work it still owes.
	unrecordedExits map[string]unrecordedExit
	// unrecordedStop ends the background retries of unrecordedExits; tests close it so no retry outlives them.
	unrecordedStop chan struct{}
	// recordExit is the one place a turn's exit reaches the journal; tests replace it to make the write fail.
	recordExit func(ctx context.Context, turnID string, exit adapter.ExitInfo) error
	turns      sync.WaitGroup
	// unreported counts the turns that left admission (c.active) but whose process frame was not sent yet: a supervisor retiring at idle
	// waits for them too, or it would close the socket between a turn's release and its exit (see runTurnRestartable).
	unreported atomic.Int64
	// Warm keeps an agent's harness process up for an idle window after a turn (see warm.go); the zero value is off.
	Warm         WarmConfig
	warmWarnings map[string]string               // last warm refusal per agent, guarded by mu
	warmRefusals map[string]protocol.WarmRefusal // last safe card reason per agent, guarded by mu
	// FreeMemory reports free and total memory for the warm memory guard; nil reads the system's (tests set it).
	FreeMemory func() (free, total int64, err error)
	// FreeDockerMemory reports the containers' use and the Docker host's total for the guard; nil asks docker (tests set it).
	FreeDockerMemory func() (used, total int64, err error)
	// ContainerState reports the state of the container with an ID ("" when Docker knows none) for a warm process whose end its launcher did
	// not confirm; nil asks docker (tests set it).
	ContainerState func(id string) (state string, err error)
	// ProcessStart reports a process's own start time for the warm journal; nil asks the system (tests set it).
	ProcessStart func(pid int) string
	// ProcessStartState reports a process's own start with three outcomes (StartKnown with the start string, StartGone, StartUnknown) for
	// the dead-turn settlement; nil asks the system (tests set it).
	ProcessStartState func(pid int) (ProcessStartState, string)
	// CommandLogger resolves, at each job's start, the absolute path of the program that writes a long command's log as a process of the
	// command's own (`aimebu command-log`, see CommandLogMain): set, a native command runs in a session of its own and writes its log and
	// exit marker without this process, so it survives this supervisor's exit and its replacement adopts it. Nil (or an error), the
	// output passes through this process as before.
	CommandLogger        func() (string, error)
	warmPool             *warmPool
	warmReports          chan struct{} // a change of the warm picture, to be reported
	warmReportMu         sync.Mutex    // build and send warm reports in sequence, including turn-end reports
	warmEndsMu           sync.Mutex
	warmEnds             map[string][]time.Time // when each agent's idle warm process last ended by itself, to escalate repeats within the hour
	warmUnkeptMu         sync.Mutex
	warmUnkept           []time.Time      // when a warm process on this machine last ended unconfirmed, to escalate repeats within the hour
	warmEndClock         func() time.Time // tests set it; nil means time.Now
	kaMu                 sync.Mutex
	ka                   map[string]*keepAliveEntry               // each agent's cache keep-alive (see keepalive.go)
	kaPause              keepAlivePause                           // what the server says to hold pings back for
	keepAliveSink        func(protocol.KeepAliveReport)           // tests see each ping's report here
	keepAliveScope       func(agentID, gen string, on bool) error // tests replace the server's answer to a ping's scope request (see keepAliveScopeCall)
	kaScopeMu            sync.Mutex
	kaStuck              map[string]chan struct{}                               // a ping that was told to end and is not confirmed gone yet, by agent (guarded by kaMu)
	kaScopePending       map[string]chan error                                  // scope requests waiting for the server's ack, by request id (nil: confirmed, the refusal error when refused)
	kaOwed               map[string]string                                      // agents whose ping's scope lift was not answered and is owed again, with the ping it is for (guarded by kaScopeMu)
	kaScopeLocks         map[string]*sync.Mutex                                 // one scope transition at a time per agent, held across the frame and its ack (guarded by kaScopeMu)
	kaUnconfirmed        atomic.Int64                                           // pings whose end was never confirmed and whose quarantine ran out (see keepAliveQuarantine)
	kaQuarantine         time.Duration                                          // tests shorten keepAliveQuarantine here; zero is the default
	warmSeq              atomic.Uint64                                          // the one counter that orders what the supervisor says of its running processes
	warmLive             atomic.Int64                                           // warm processes alive (counted from the start of one until its end is confirmed)
	warmClaim            func(ctx context.Context, seq uint64, count int) error // tests replace the server's answer to a warm claim (see claimWarm)
	warmEnded            func(agentID, reason string)                           // tests see the real end of a kept warm process here (see noteWarmEnded)
	processSink          func(turnID string, exit adapter.ExitInfo)             // tests see each turn's exit as it is sent to the server
	startFailureSent     func()                                                 // tests hold a failed start's goroutine here, after its exit frame went out and before handleDeliver's cleanup (see TestStartFailureReleaseKeepsTheFollowUpsSlot)
	startRetryBackoff    func()                                                 // tests see entry into a transient start's backoff before the wait (see start_retry.go)
	commands             *commandRunner                                         // long commands this supervisor runs outside turns (see commands.go)
	guardPending         map[string]chan protocol.Frame                         // worktree ownership checks asked of the server while holding the worktree lock
	commandSink          func(protocol.CommandExit)                             // tests see each command's end as it is sent to the server
	endWriteWaitOverride time.Duration                                          // tests shorten commandEndWriteWait here; zero is the default
	stallSink            func(protocol.CommandStall)                            // tests see each command's stall report as it is sent to the server
	toolStallSink        func(protocol.ToolStall)                               // tests see each turn's hung-tool report as it is sent to the server
	CommandStallInterval time.Duration                                          // tests shorten the stall watchdog's poll here; zero is the default
	kaRenewEvery         time.Duration                                          // tests shorten protocol.KeepAliveScopeRenewEvery here; zero is the default
	kaWaitTerminate      time.Duration                                          // tests shorten keepAliveWaitTerminate here; zero is the default
	kaLiftBackoff        time.Duration                                          // the wait between a real turn's lift tries; zero is the default (see keepAliveLiftForTurn)
	kaLiftRequeueWait    time.Duration                                          // how long a start waits after its lift tries ran out, before it tries once more; zero is the default (protocol.KeepAliveScopeTTL)
	warmNow              func() time.Time
	warmAfter            func(time.Duration, func()) *time.Timer
	// turnClockNow and turnClockAfter are the time a running turn's watchdog waits by; tests set them, nil means real time (the same
	// pattern as warmNow and warmAfter).
	turnClockNow    func() time.Time
	turnClockAfter  func(time.Duration) <-chan time.Time
	warmStuckWait   time.Duration        // tests shorten warmStuckWaitLimit here; zero is the default
	warmStuckPoll   time.Duration        // tests shorten warmStuckPollEvery here; zero is the default
	backgroundEnded func(agentID string) // tests see a harness's own background query that ended between turns here (see noteBackgroundEnded)
}

func NewClient(machineID, machineKey, serverURL string, journal *Journal, implementation adapter.Adapter) *Client {
	client := &Client{MachineID: machineID, MachineKey: machineKey, ServerURL: serverURL, HTTPClient: tlsclient.NewHTTPClient(0), SupervisorVersion: "aimebu-v2", Journal: journal, Adapter: implementation, PingInterval: 15 * time.Second, ReconnectDelay: time.Second, HandshakeTimeout: defaultHandshakeTimeout, launcherReprobeInterval: time.Minute, desired: make(map[string]protocol.DesiredAgent), active: make(map[string]string), running: make(map[string]adapter.Turn), unrecordedExits: make(map[string]unrecordedExit), unrecordedStop: make(chan struct{}), commands: newCommandRunner()}
	client.quietWindowOriginal, client.quietWindowExplicit = appconfig.LookupSet("AIMEBU_TEST_LOCK_QUIET")
	client.quietZoneOriginal, client.quietZoneExplicit = appconfig.LookupSet("AIMEBU_TEST_LOCK_QUIET_TZ")
	if journal != nil {
		client.recordExit = journal.RecordExitInfo
	}
	for _, item := range implementation.Catalog() {
		client.CapabilityReports = append(client.CapabilityReports, protocol.CapabilityReport{Tool: item.Tool, Version: item.Version, Environment: item.Environment, Flags: implementation.Capabilities(item.Version, item.Environment)})
	}
	client.Harnesses = defaultHarnesses()
	client.Warm = WarmConfigFromEnv(appconfig.Lookup)
	client.warmReports = make(chan struct{}, 1)
	if journal != nil && journal.path != "" {
		client.AgentLogs = agentlog.New(filepath.Join(filepath.Dir(journal.path), "agent-logs"))
	}
	return client
}

// errDockerOnly is what a supervisor says when the instance runs agents only in docker and the agent's launcher is native.
var errDockerOnly = errors.New("Only run agents in docker is on for this instance (Settings -> General), so a native launcher is refused: use a Docker launcher, or ask an admin to turn the setting off")

func (c *Client) refreshCapabilities() {
	fromRows, ok := c.Adapter.(interface {
		CapabilitiesFor(string, string, string, adapter.Environment) adapter.Capabilities
	})
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.Launchers) > 0 {
		reports := make([]protocol.CapabilityReport, 0, len(c.Launchers)+1)
		for _, row := range c.Launchers {
			if row.Version == "" {
				continue
			}
			underlying := "native"
			osName := runtime.GOOS
			if row.Containerized {
				underlying, osName = "docker", "linux"
			}
			base := adapter.Environment{Variant: underlying, OS: osName, Container: row.Containerized}
			alias := row.Name
			if alias == "harness-docker" {
				alias = "docker"
			}
			reports = append(reports, protocol.CapabilityReport{Tool: row.Tool, Version: row.Version,
				Environment: adapter.Environment{Variant: alias, OS: osName, Container: row.Containerized},
				Flags:       fromRows.CapabilitiesFor(row.Tool, underlying, row.Version, base)})
		}
		for _, report := range c.CapabilityReports {
			if report.Tool == "fake" {
				reports = append(reports, report)
			}
		}
		c.CapabilityReports = reports
		return
	}
	reports := make([]protocol.CapabilityReport, 0, len(c.Harnesses))
	listed := make(map[string]bool, len(c.Harnesses))
	for _, row := range c.Harnesses {
		listed[harnessKey(row.Tool, row.Variant)] = true
		if row.Version == "" {
			continue
		}
		environment := adapter.Environment{Variant: row.Variant, OS: runtime.GOOS, Container: row.Variant == "docker"}
		if environment.Container {
			environment.OS = "linux"
		}
		reports = append(reports, protocol.CapabilityReport{Tool: row.Tool, Version: row.Version, Environment: environment,
			Flags: fromRows.CapabilitiesFor(row.Tool, row.Variant, row.Version, environment)})
	}
	for _, report := range c.CapabilityReports {
		if !listed[harnessKey(report.Tool, report.Environment.Variant)] {
			reports = append(reports, report)
		}
	}
	c.CapabilityReports = reports
}

func (c *Client) capabilityReportsSnapshot() []protocol.CapabilityReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]protocol.CapabilityReport(nil), c.CapabilityReports...)
}

// reconnectHealthy is how long a connection must have lasted to count as one that worked; reconnectPersistent is how many failed attempts in a row are
// reported.
const (
	reconnectHealthy        = 30 * time.Second
	reconnectPersistent     = 5
	defaultHandshakeTimeout = 20 * time.Second
)

type desiredTombstone struct {
	Generation int
	DesiredRev int64
}

func (c *Client) handshakeTimeout() time.Duration {
	if c.HandshakeTimeout > 0 {
		return c.HandshakeTimeout
	}
	return defaultHandshakeTimeout
}

// reconnectOutage is how long a server unreachable (with the failures in a row) must last to be reported; a shorter outage only reaches the local log.
var reconnectOutage = 10 * time.Minute

func (c *Client) Run(ctx context.Context) error {
	c.SweepLegacyKeys()
	c.SweepWarmOrphans(ctx)
	// The turns the previous holder of this journal left running are settled before the first hello, each one only once its recorded
	// process identity has been checked (see settleDeadTurns): a hello never reports a dead predecessor's turn as running when the
	// journal can vouch for its process. Rows without an identity stay for the drain path, which settles them as it always has.
	if n, err := c.settleDeadTurns(ctx, false); err != nil {
		return fmt.Errorf("settle the turns the previous supervisor left running: %w", err)
	} else if n > 0 {
		log.Printf("supervisor startup: settled %d turn(s) whose supervisor died", n)
	}
	telemetry.Go(ctx, func() { c.sweepAgentLogs(ctx) })
	telemetry.Go(ctx, func() { c.warmGuard(ctx) })
	telemetry.Go(ctx, func() { c.pruneJournal(ctx) })
	failures := 0
	refusalsInARow := 0
	var outageSince time.Time
	outageReported := false
	started := time.Now()
	for {
		began := time.Now()
		err := c.RunOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		// A policy refusal of the hello (remote machines disabled) gets its own
		// exponential backoff, so a refused supervisor does not knock every
		// second; the count resets when a hello is admitted (any connection that
		// got past the hello clears it below via the healthy-connection reset).
		if refusal, ok := err.(helloRefusalError); ok && refusal.code == "remote_machines_disabled" {
			refusalsInARow++
			if sleepErr := helloRefusalSleep(ctx, helloRefusalBackoff(refusalsInARow-1)); sleepErr != nil {
				return nil
			}
			continue
		}
		refusalsInARow = 0
		if c.retireRequested.Load() && !c.retireOwes() {
			c.retired.Store(true)
			return nil
		}
		if c.IdleDisconnectLimit > 0 {
			last := started
			if stamp := c.lastDisconnected.Load(); stamp != 0 {
				last = time.Unix(0, stamp)
			}
			if time.Since(last) >= c.IdleDisconnectLimit && !c.hasActiveWork() {
				return nil
			}
		}
		// A connection that drops now and then is the network; one that cannot be had again and again is a fault worth a report (once a day, like every cause).
		if time.Since(began) > reconnectHealthy {
			failures = 0
		}
		failures++
		c.reportLocal(err)
		// A server that is down for a while (a deliberate stop, a deploy) is the network's business and only logged; one that stays unreachable past
		// reconnectOutage, with the failures in a row, is reported.
		if outageSince.IsZero() {
			outageSince = began
		}
		if failures == 1 && time.Since(began) > reconnectHealthy {
			outageSince, outageReported = time.Now(), false // a connection that worked ended: a new outage starts now
		}
		if failures >= reconnectPersistent && time.Since(outageSince) >= reconnectOutage && !outageReported {
			outageReported = true
			telemetry.ReportWarning(ctx, "supervisor", fmt.Errorf("the server connection failed %d times in a row: %w", failures, err))
		}
		delay := c.reconnectDelay()
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

// MarkRestartInterruption distinguishes an owner-requested immediate
// supervisor replacement from an ordinary stop of an agent. The affected
// turns get the existing one-time interrupted-turn continuation.
func (c *Client) MarkRestartInterruption() {
	c.restartInterrupted.Store(true)
}

func (c *Client) RunOnce(ctx context.Context) error {
	parsed, err := url.Parse(c.ServerURL)
	if err != nil {
		return err
	}
	if err := tlsclient.CheckTransport(c.ServerURL, c.AllowPlainHTTP); err != nil {
		return err
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return fmt.Errorf("invalid server URL scheme")
	}
	parsed.Path = "/api/machine"
	parsed.RawQuery = ""
	parsed.Fragment = ""
	header := http.Header{}
	header.Set("X-Machine-ID", c.MachineID)
	header.Set("Authorization", "Bearer "+c.MachineKey)
	dialCtx, cancelDial := context.WithTimeout(ctx, c.handshakeTimeout())
	conn, _, err := websocket.Dial(dialCtx, parsed.String(), &websocket.DialOptions{HTTPHeader: header, HTTPClient: c.HTTPClient})
	cancelDial()
	if err != nil {
		return err
	}
	defer func() { c.lastDisconnected.Store(time.Now().UnixNano()) }()
	defer func() {
		if ctx.Err() != nil {
			_ = conn.CloseNow()
			return
		}
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()
	probeCtx, cancelProbes := context.WithCancel(ctx)
	defer func() {
		cancelProbes()
		c.mu.Lock()
		done := c.reprobeDone
		c.mu.Unlock()
		if done != nil {
			<-done
		}
	}()
	conn.SetReadLimit(protocol.MaxMachineFrameBytes)
	agents, err := c.Journal.OpenTurns(ctx)
	if err != nil {
		return err
	}
	openCommands, err := c.Journal.OpenCommands(ctx)
	if err != nil {
		return err
	}
	commandExits, err := c.Journal.PendingCommandExits(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	for i := range agents {
		for j := range agents[i].OpenTurns {
			agents[i].OpenTurns[j].ProcessAlive = c.active[agents[i].AgentID] == agents[i].OpenTurns[j].TurnID
		}
	}
	c.mu.Unlock()
	if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: c.MachineID, JournalID: c.Journal.ID, DrainOnly: c.DrainOnly, SupervisorVersion: c.SupervisorVersion, SupervisorEnvironment: c.EnvironmentFingerprint, SupportsRetireAtIdle: true, SupportsPathProbe: true, SupportsDirectoryList: true, SupportsSessionScan: true, SupportsSessionFork: true, SupportsModelResume: true, SupportsSessionCopy: true, SupportsLegacySessionCopy: true, SupportsSessionAttribution: true, SupportsLaunchPath: true, SupportsWorktree: true, SupportsWorktreeOrphans: true, SupportsWorktreeCleanupGuard: true, SupportsWorktreeScratch: true, SupportsWorktreeGuard: true, SupportsWorktreeEnsureGuard: true, SupportsLaunchers: true, SupportsProviders: true, SupportsProviderIDs: true, SupportsDetect: true, SupportsDetectDir: true, SupportsAgentLogs: c.AgentLogs != nil, SupportsAgentLogSize: c.AgentLogs != nil, SupportsAgentConversationLog: c.AgentLogs != nil, SupportsAgentLogTurn: c.AgentLogs != nil, SupportsStopReplay: true, SupportsTurnInterrupt: !c.NoTurnInterrupt, SupportsToolProgress: true, SupportsEffort: true, SupportsAttachmentSave: !c.NoAttachmentSave, SupportsAttachmentPut: true, SupportsTelemetryConfig: c.OnTelemetry != nil, SupportsQuietHoursConfig: true, SupportsDiskWatch: true, QuietWindowOverride: c.quietWindowExplicit, QuietZoneOverride: c.quietZoneExplicit, QuietWindowValue: c.quietWindowOriginal, QuietZoneValue: c.quietZoneOriginal, SupportsAgentKeys: true, SupportsAgentKeysFrame: true, SupportsScopeRefusal: true, SupportsCommands: true, SupportsContainerCommands: true, SupportsCommandReport: !c.NoCommandReport, SupportsCommandEnvNames: true, SupportsHandoffOutcome: true, SupportsToolCatalogRev: true, SupportsCompactionSetting: true, SupportsCompactRequest: true, SupportsWarm: c.warmCapable(), SupportsAnswerSubmit: true, HeldKeys: c.heldKeys(), Capabilities: c.capabilityReportsSnapshot(), Harnesses: c.Harnesses, Agents: agents, CommandOpen: openCommands, CommandExits: commandExits}); err != nil {
		return err
	}
	ack, err := readFrame(ctx, conn)
	if err != nil {
		return err
	}
	if ack.Type == protocol.Error {
		// The server refused the hello (for example remote machines disabled in
		// v2.0): say what and why, so the supervisor's log names the switch.
		return helloRefusalError{code: ack.Code, message: ack.Message}
	}
	if ack.V != protocol.Version || ack.Type != protocol.HelloAck {
		return fmt.Errorf("expected hello_ack, got %q", ack.Type)
	}
	c.logDisconnectedDrops()
	// A retire request belongs to the previous server connection. The new
	// server sends another retire frame after this ack if it still needs one.
	if !c.DrainOnly && c.retireRequested.Swap(false) && !c.shutdownRequested.Load() {
		c.mu.Lock()
		c.stopping = false
		c.mu.Unlock()
	}
	// New keys first, before anything that could start a turn: an agent that lost its key with a restart gets another here.
	c.applyAgentKeys(ack.AgentKeys)
	c.mu.Lock()
	c.harnessProbeDir = ack.HarnessProbeDir
	c.harnessProbeMore = ack.HarnessProbeDirs
	// The server's definitions are authoritative after reconnect. Dropped
	// launchers must not remain selectable in this long-running process.
	c.Launchers = nil
	rows := append([]protocol.HarnessRow(nil), c.Harnesses...)
	c.mu.Unlock()
	for _, definition := range ack.LauncherDefinitions {
		if err := c.setLauncher(definition); err != nil {
			c.report("a launcher definition from the server was not applied", err)
		}
	}
	if !c.warmOrphansRechecked.Swap(true) {
		c.SweepWarmOrphans(ctx)
	}
	if ack.HarnessProbeDir != "" || len(ack.HarnessProbeDirs) > 0 {
		for _, row := range rows {
			if row.Variant == "docker" {
				if err := c.setHarness(row.HarnessSetting); err != nil {
					c.report("a harness setting was not applied", err)
				}
			}
		}
	}
	for _, setting := range ack.HarnessSettings {
		if err := c.setHarness(setting); err != nil {
			c.report("a harness setting from the server was not applied", err)
		}
	}
	if ack.Telemetry != nil && c.OnTelemetry != nil {
		c.OnTelemetry(*ack.Telemetry)
	}
	if ack.QuietHours != nil {
		c.applyQuietHours(*ack.QuietHours)
	}
	if ack.DiskWatch != nil {
		c.applyDiskWatchConfig(*ack.DiskWatch)
	}
	c.refreshCapabilities()
	if len(ack.LauncherDefinitions) > 0 {
		if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.LauncherStatus, Launchers: c.launcherRows(), Capabilities: c.capabilityReportsSnapshot()}); err != nil {
			return err
		}
	}
	if len(ack.HarnessSettings) > 0 || ack.HarnessProbeDir != "" || len(ack.HarnessProbeDirs) > 0 {
		if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.HarnessStatus, Harnesses: c.Harnesses, Capabilities: c.capabilityReportsSnapshot()}); err != nil {
			return err
		}
	}
	c.mu.Lock()
	c.currentConn = conn
	c.connDone = make(chan struct{})
	c.serverWorktreeGuarded = ack.SupportsWorktreeGuard
	stoppedTurns := []adapter.Turn{}
	present := make(map[string]bool, len(ack.Desired))
	for _, item := range ack.Desired {
		present[item.AgentID] = true
		c.desired[item.AgentID] = item
		if c.desiredTombstones != nil {
			delete(c.desiredTombstones, item.AgentID)
		}
		if item.Desired == "stopped" && c.running[item.AgentID] != nil {
			stoppedTurns = append(stoppedTurns, c.running[item.AgentID])
		}
	}
	type omittedAgent struct {
		agentID  string
		inFlight bool
	}
	var omitted []omittedAgent
	for id, old := range c.desired {
		if present[id] {
			continue
		}
		delete(c.desired, id)
		if c.desiredTombstones == nil {
			c.desiredTombstones = make(map[string]desiredTombstone)
		}
		if prev, ok := c.desiredTombstones[id]; !ok || old.Generation > prev.Generation || (old.Generation == prev.Generation && old.DesiredRev > prev.DesiredRev) {
			c.desiredTombstones[id] = desiredTombstone{Generation: old.Generation, DesiredRev: old.DesiredRev}
		}
		delete(c.pendingStopAck, id)
		c.clearTurnInterrupt(id)
		omitted = append(omitted, omittedAgent{agentID: id, inFlight: c.active[id] != "" || c.running[id] != nil})
	}
	listed := make(map[string]bool, len(ack.Desired))
	for _, item := range ack.Desired {
		listed[item.AgentID] = item.Desired != "stopped"
	}
	for id := range c.warmRefusals {
		if !listed[id] {
			delete(c.warmRefusals, id)
		}
	}
	c.mu.Unlock()
	for _, item := range omitted {
		c.killAgentCommands(item.agentID)
		if item.inFlight {
			c.keepAliveForget(item.agentID)
			c.retireWarm(item.agentID, omittedWarmEndReason)
			continue
		}
		if c.stopWarm(item.agentID, omittedWarmEndReason) {
			c.forgetAgentKey(item.agentID)
			continue
		}
		agentID := item.agentID
		c.stopWarmUntilGone(agentID, func() { c.forgetAgentKey(agentID) })
	}
	c.startLauncherReprobe(probeCtx)
	if c.warmCapable() {
		telemetry.Go(probeCtx, func() { c.sendWarmReports(probeCtx) })
		c.warmChanged() // the picture at connect: what a server that restarted does not know
	}
	// A ping's scope lift the last connection lost is owed: sent again now, so the agent's toolbox is not refused for as long as the server's own limit.
	telemetry.Go(probeCtx, func() { _ = c.keepAliveSettleLifts(probeCtx, "") })
	for _, turn := range stoppedTurns {
		_ = turn.Cancel()
	}
	defer func() {
		c.mu.Lock()
		if c.currentConn == conn {
			c.currentConn = nil
			if c.connDone != nil {
				close(c.connDone)
				c.connDone = nil
			}
		}
		c.mu.Unlock()
	}()
	for _, receipt := range ack.ResendReceipts {
		if err := c.Journal.RecordReceipt(ctx, receipt); err != nil {
			return err
		}
	}
	if err := c.settleUnknownTurns(ctx, ack); err != nil {
		return err
	}
	sessions, err := c.Journal.NativeSessionEvents(ctx)
	if err != nil {
		c.replayReadFailed(ctx, err)
		return err
	}
	for _, session := range sessions {
		if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.NativeSessionStarted,
			AgentID: session.AgentID, Generation: session.Generation, TurnID: session.TurnID,
			SourceEventID: session.SourceEventID, NativeSessionHandle: session.Handle, NativeSessionCWD: session.Cwd,
			NativeSessionRecreated: session.Recreated}); err != nil {
			return err
		}
	}
	// Usage and compaction sent while the socket was down were lost. Replay
	// them before the exits so the server's process acknowledgement still
	// follows every event of the turn.
	usage, err := c.Journal.PendingUsageEvents(ctx)
	if err != nil {
		c.replayReadFailed(ctx, err)
		return err
	}
	for _, pending := range usage {
		if err := c.send(ctx, conn, turnEventFrame(pending.AgentID, pending.Generation, pending.TurnID, pending.Event)); err != nil {
			return err
		}
	}
	if c.DrainOnly {
		// The holder that ran these turns is dead and a drain instance starts no process: a turn its journal still lists as running is
		// settled here, each one with its recorded process identity checked first (an orphan is terminated, a row without an identity is
		// ended as the drain always did). Ending them is what lets the journal become empty.
		if n, err := c.settleDeadTurns(ctx, true); err != nil {
			c.replayReadFailed(ctx, err)
			return err
		} else if n > 0 {
			log.Printf("supervisor drain: ended %d turn(s) whose supervisor died", n)
		}
	}
	exits, err := c.Journal.PendingExits(ctx)
	if err != nil {
		c.replayReadFailed(ctx, err)
		return err
	}
	for _, exit := range exits {
		if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: exit.AgentID, Generation: exit.Generation, TurnID: exit.TurnID, Exit: &exit.Exit}); err != nil {
			return err
		}
	}
	for _, exit := range commandExits {
		ending := exit
		if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.CommandEnded, AgentID: exit.AgentID, Generation: exit.Generation, JobID: exit.JobID, CommandExit: &ending}); err != nil {
			return err
		}
	}
	// The commands of a dead predecessor are watched until their end is known: one still running is not this process's child, so its exit
	// marker (or its disappearance) is the only proof of an end.
	c.reconcileCommands(ctx)
	pending, err := c.Journal.PendingAnswers(ctx)
	if err != nil {
		c.replayReadFailed(ctx, err)
		return err
	}
	for _, answer := range pending {
		if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Answer, AgentID: answer.AgentID, Generation: answer.Generation, TurnID: answer.TurnID, AnswerRev: answer.AnswerRev, Digest: answer.Digest, Candidate: string(answer.Candidate), AnswerTool: answer.AnswerTool}); err != nil {
			return err
		}
	}
	for _, delivery := range ack.Redeliver {
		if err := c.handleDeliver(ctx, conn, delivery); err != nil {
			return err
		}
	}
	if ack.DiskWatch != nil {
		// Only a server that sent the watchdog config (it announced support in hello_ack) gets the reports; an older or fake server
		// sees no new frame, and a supervisor whose server does not send the config keeps its behavior from before the watchdog.
		c.startDiskWatch(probeCtx, conn)
	}
	if c.OnReady != nil {
		c.OnReady()
	}
	if c.DrainOnly {
		c.beginRetire(ctx, conn, probeCtx)
	}
	interval := c.PingInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	pingCtx, pingCancel := context.WithCancel(ctx)
	defer pingCancel()
	go func() {
		defer telemetry.Recover(ctx)
		for {
			select {
			case <-pingCtx.Done():
				return
			case <-ticker.C:
				if c.send(pingCtx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ping, MachineID: c.MachineID}) != nil {
					return
				}
			}
		}
	}()
	if !c.NoCommandReport {
		go func() {
			defer telemetry.Recover(ctx)
			c.reportCommands(pingCtx, conn)
		}()
	}
	for {
		frame, err := readFrame(ctx, conn)
		if err != nil {
			return err
		}
		if frame.V != protocol.Version {
			return fmt.Errorf("unsupported protocol version %d", frame.V)
		}
		switch frame.Type {
		case protocol.RetireAtIdle:
			c.beginRetire(ctx, conn, probeCtx)
		case protocol.AgentKeys:
			c.applyAgentKeys(frame.AgentKeys)
		case protocol.TurnInterrupt:
			if c.NoTurnInterrupt {
				continue // a build from before the frame does not know its type
			}
			// Cutting a turn only signals its process (a terminate in a container runs in its own goroutine), so it is answered on this loop.
			result := protocol.Frame{V: protocol.Version, Type: protocol.TurnInterruptResult, ReqID: frame.ReqID, AgentID: frame.AgentID, Generation: frame.Generation, TurnID: frame.TurnID, Result: c.handleTurnInterrupt(frame)}
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.AttachmentPut:
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.putAttachment(probeCtx, request)
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("an attachment put answer could not be sent", err)
				}
			}(frame)
		case protocol.AttachmentSave:
			if c.NoAttachmentSave {
				continue // a build from before the frame does not know its type
			}
			// The save downloads the file from the server, so it runs off the read loop.
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.saveAttachment(probeCtx, request)
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("an attachment save answer could not be sent", err)
				}
			}(frame)
		case protocol.AnswerSubmit:
			// The submit journals the answer, sends the answer frame and waits for the server's receipt, so it runs off
			// the read loop; only its result is answered on it.
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.handleAnswerSubmit(ctx, conn, request)
				if ctx.Err() != nil {
					return
				}
				if err := c.send(ctx, conn, result); err != nil && ctx.Err() == nil {
					c.report("an answer submit result could not be sent", err)
				}
			}(frame)
		case protocol.WorktreeOp:
			// Worktree operations may ask the server for a guard answer while holding the worktree lock, so they run off the
			// read loop and the answer is delivered there (see worktree.go).
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.worktreeOp(probeCtx, conn, request)
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("a worktree operation answer could not be sent", err)
				}
			}(frame)
		case protocol.WorktreeGuardResult:
			c.mu.Lock()
			waiter := c.guardPending[frame.ReqID]
			c.mu.Unlock()
			if waiter != nil {
				select {
				case waiter <- frame:
				default:
				}
			}
		case protocol.AgentLogRead:
			result := protocol.Frame{V: protocol.Version, Type: protocol.AgentLogResult, ReqID: frame.ReqID, AgentID: frame.AgentID}
			if c.AgentLogs == nil {
				result.Code, result.Message = "no_log", "this machine keeps no agent output"
			} else if frame.LogTurnID != "" && frame.LogStream != string(agentlog.StreamConversation) {
				result.Code, result.Message = "invalid_stream", "an exact turn read needs the conversation stream"
			} else if frame.LogTurnID != "" {
				page, err := c.AgentLogs.ReadTurn(frame.AgentID, frame.LogTurnID, frame.LogLines, frame.LogMaxBytes)
				switch {
				case errors.Is(err, agentlog.ErrNoLog):
					result.Code, result.Message = "no_log", "no output has been captured for this agent on this machine"
				case errors.Is(err, agentlog.ErrTurnNotFound):
					result.Code, result.Message = "turn_not_found", "the turn is no longer in the retained conversation log"
				case err != nil:
					result.Code, result.Message = "log_failed", "the output could not be read"
					c.report("an agent output log could not be opened", fmt.Errorf("agent %s output log: %w", frame.AgentID, err))
				default:
					result.Details, _ = json.Marshal(page)
				}
			} else if stream, err := agentlog.ParseStream(frame.LogStream); err != nil {
				result.Code, result.Message = "invalid_stream", "this supervisor keeps no such output stream"
			} else if page, err := c.AgentLogs.TailStream(frame.AgentID, stream, frame.LogLines, frame.LogMaxBytes); errors.Is(err, agentlog.ErrNoLog) {
				result.Code, result.Message = "no_log", "no output has been captured for this agent on this machine"
			} else if err != nil {
				result.Code, result.Message = "log_failed", "the output could not be read"
				c.report("an agent output log could not be opened", fmt.Errorf("agent %s output log: %w", frame.AgentID, err))
			} else {
				result.Details, _ = json.Marshal(page)
			}
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.AgentLogUsage:
			result := protocol.Frame{V: protocol.Version, Type: protocol.AgentLogUsageResult, ReqID: frame.ReqID}
			if c.AgentLogs == nil {
				result.Code, result.Message = "no_log", "this machine keeps no agent output"
			} else {
				bytes, agents := c.AgentLogs.Usage()
				result.Details, _ = json.Marshal(agentlog.Size{Bytes: bytes, Agents: agents})
			}
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.SessionScan:
			// A scan reads files, never the whole of them; it still runs off the read loop, like a path probe.
			go func(scan protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.sessionScanResult(scan)
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("a probe result could not be sent to the server", err)
				}
			}(frame)
		case protocol.RetireWarm:
			// Ending a process can take its grace; keep reading frames meanwhile.
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := protocol.Frame{V: protocol.Version, Type: protocol.RetireWarmResult, ReqID: request.ReqID, Result: "ok"}
				if !c.RetireWarmTool(request.RetireTool, "an account switch") {
					result.Result, result.Message = "error", "a warm process of the tool is not confirmed gone"
				}
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("a probe result could not be sent to the server", err)
				}
			}(frame)
		case protocol.PathProbe:
			// Launcher version checks can take up to a minute. Keep reading
			// machine frames while the probe runs; send serializes writes.
			go func(probe protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.pathProbeResult(probeCtx, probe)
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("a probe result could not be sent to the server", err)
				}
			}(frame)
		case protocol.Detect:
			// Looking around the machine can take a while; keep reading frames meanwhile.
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := c.detectResult(probeCtx, request)
				if probeCtx.Err() != nil {
					return
				}
				if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
					c.report("a probe result could not be sent to the server", err)
				}
			}(frame)
		case protocol.DirectoryList:
			go func(request protocol.Frame) {
				defer telemetry.Recover(ctx)
				result := protocol.Frame{V: protocol.Version, Type: protocol.DirectoryListResult, ReqID: request.ReqID,
					DirectoryNames: pathlist.Directories(request.CheckoutPath, request.DirectoryPrefix)}
				if probeCtx.Err() == nil {
					if err := c.send(probeCtx, conn, result); err != nil && probeCtx.Err() == nil {
						c.report("a probe result could not be sent to the server", err)
					}
				}
			}(frame)
		case protocol.HarnessSet:
			result := protocol.Frame{V: protocol.Version, Type: protocol.HarnessResult, ReqID: frame.ReqID}
			if frame.HarnessSetting == nil {
				result.Code = "invalid_request"
				result.Message = "missing harness setting"
			} else if err := c.setHarness(*frame.HarnessSetting); err != nil {
				result.Code = "invalid_path"
				result.Message = err.Error()
			} else {
				key := harnessKey(frame.HarnessSetting.Tool, frame.HarnessSetting.Variant)
				c.mu.Lock()
				row := c.harnessRow(key)
				c.mu.Unlock()
				result.Harness = &row
			}
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.LauncherValidate, protocol.LauncherSet:
			result := protocol.Frame{V: protocol.Version, Type: protocol.LauncherResult, ReqID: frame.ReqID}
			if frame.LauncherDefinition == nil {
				result.Code, result.Message = "invalid_request", "missing launcher definition"
			} else if frame.Type == protocol.LauncherValidate {
				dirs := c.probeDirs()
				var first string
				var more []string
				if len(dirs) > 0 {
					first, more = dirs[0], dirs[1:]
				}
				if row, err := inspectLauncher(*frame.LauncherDefinition, first, more...); err != nil {
					result.Code, result.Message = "invalid_launcher", err.Error()
				} else {
					row = c.launcherRowForReport(row)
					result.Launcher = &row
				}
			} else if err := c.setLauncher(*frame.LauncherDefinition); err != nil {
				result.Code, result.Message = "invalid_launcher", err.Error()
			} else {
				row := c.launcherRowForReport(c.launcherRow(frame.LauncherDefinition.ID))
				result.Launcher = &row
				c.refreshCapabilities()
			}
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
			if result.Launcher != nil && frame.Type == protocol.LauncherSet {
				if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.LauncherStatus,
					Launchers: c.launcherRows(), Capabilities: c.capabilityReportsSnapshot()}); err != nil {
					return err
				}
				c.startLauncherReprobe(probeCtx)
			}
		case protocol.Spawn:
			result := c.applySpawn(frame)
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
			if result.Result == "ok" && frame.Agent != nil && frame.Agent.LauncherID != "" {
				row := c.launcherRow(frame.Agent.LauncherID)
				c.mu.Lock()
				c.harnessProbeDir = frame.CheckoutPath
				c.mu.Unlock()
				if err := c.setLauncher(row.LauncherDefinition); err == nil {
					c.refreshCapabilities()
					if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.LauncherStatus,
						Launchers: c.launcherRows(), Capabilities: c.capabilityReportsSnapshot()}); err != nil {
						return err
					}
					c.startLauncherReprobe(probeCtx)
				}
			} else if result.Result == "ok" && frame.Agent != nil && frame.Agent.Variant == "docker" {
				c.mu.Lock()
				c.harnessProbeDir = frame.CheckoutPath
				row := c.harnessRow(harnessKey(frame.Agent.Tool, "docker"))
				c.mu.Unlock()
				if err := c.setHarness(row.HarnessSetting); err == nil {
					c.refreshCapabilities()
					if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.HarnessStatus,
						Harnesses: c.Harnesses, Capabilities: c.capabilityReportsSnapshot()}); err != nil {
						return err
					}
				}
			}
		case protocol.Control:
			if c.handleControl(frame) {
				continue
			}
			if err := c.send(ctx, conn, controlAck(frame)); err != nil {
				return err
			}
		case protocol.Ping:
			if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Pong, MachineID: c.MachineID}); err != nil {
				return err
			}
		case protocol.Pong:
		case protocol.KeepAlivePausedFrame:
			c.applyKeepAlivePaused(frame.PausedTools, frame.PausedAgents)
		case protocol.AgentSettingsFrame:
			// Ending idle processes can take their grace: not on the loop that reads frames. A panic in it is reported
			// (when telemetry is on) and raised again, so the process dies as it always did (telemetry.Go).
			telemetry.Go(ctx, func() { c.applyAgentSettings(frame.WarmIdleSeconds, frame.KeepAliveByTool) })
		case protocol.KeepAliveScopeAckFrame, protocol.WarmClaimAckFrame:
			c.keepAliveScopeAcked(frame.ReqID, frame) // both are answers to a request waiting by its id
		case protocol.TelemetryConfig:
			if frame.Telemetry != nil && c.OnTelemetry != nil {
				c.OnTelemetry(*frame.Telemetry)
			}
		case protocol.QuietHoursConfig:
			if frame.QuietHours != nil {
				c.applyQuietHours(*frame.QuietHours)
			}
		case protocol.DiskWatchConfig:
			if frame.DiskWatch != nil {
				c.applyDiskWatchConfig(*frame.DiskWatch)
			}
		case protocol.Deliver:
			delivery := frame.Delivery()
			if c.keepAliveBusy(delivery.AgentID) || c.warmStuck(delivery.AgentID) || c.warmCapable() {
				// A warm delivery can discover a wait only while it starts: ending an idle process may fail to confirm its end even though
				// the slot was clear when this frame arrived. Keep that wait off the loop so a stop and other agents' frames still arrive.
				go func() {
					defer telemetry.Recover(ctx)
					if err := c.handleDeliver(ctx, conn, delivery); err != nil {
						c.report("a delivery could not be handled", fmt.Errorf("%s: %w", turnLabel(delivery), err))
						_ = conn.CloseNow() // what returning the error would have done: the loop ends and the connection is made again
					}
				}()
				continue
			}
			if err := c.handleDeliver(ctx, conn, delivery); err != nil {
				return err
			}
		case protocol.Receipt:
			receipt := protocol.ReceiptBody{TurnID: frame.TurnID, AnswerRev: frame.AnswerRev, Digest: frame.Digest, Result: frame.Result, Details: frame.Details}
			if err := c.Journal.RecordReceipt(ctx, receipt); err != nil {
				return err
			}
			// An answer_submit that waits for this receipt is released with it.
			c.signalAnswerSubmitWaiters(receipt)
		case protocol.Ack:
			if frame.Level == "command_exit" {
				if frame.JobID == "" {
					return fmt.Errorf("unexpected command acknowledgement")
				}
				if err := c.Journal.AcknowledgeCommandExit(ctx, frame.JobID); err != nil {
					return err
				}
				continue
			}
			if frame.Level != "process" || frame.TurnID == "" {
				return fmt.Errorf("unexpected acknowledgement %q", frame.Level)
			}
			if err := c.Journal.AcknowledgeExit(ctx, frame.TurnID); err != nil {
				return err
			}
		case protocol.CommandRun:
			if frame.Command == nil {
				return errors.New("missing command")
			}
			spec, reqID := *frame.Command, frame.ReqID
			if c.commandInContainer(spec) {
				// A Docker launcher is asked for its features first, which may take seconds: answered aside, so the frame loop goes on.
				// The server takes the answer whenever it comes (applyCommandStarted).
				go func() {
					defer telemetry.Recover(ctx)
					result := c.commandStart(context.WithoutCancel(ctx), spec)
					result.ReqID = reqID
					if err := c.send(ctx, conn, result); err != nil {
						c.report("a command's start could not be answered", fmt.Errorf("job %s: %w", spec.JobID, err))
					}
				}()
				break
			}
			result := c.commandStart(ctx, spec)
			result.ReqID = reqID
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.CommandCancel:
			result := c.commandCancel(frame.JobID)
			result.ReqID = frame.ReqID
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.CommandLogRead:
			result := c.commandLogTail(frame.ReqID, frame.LogPath, frame.LogMaxBytes)
			if err := c.send(ctx, conn, result); err != nil {
				return err
			}
		case protocol.Error:
			c.handleServerError(frame)
			c.settleRefusedExit(ctx, frame)
		default:
			return fmt.Errorf("unexpected machine frame %q", frame.Type)
		}
	}
}

func canonicalDirectory(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("folder must be absolute on this machine")
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", errors.New("folder does not exist on this machine")
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Clean(canonical), nil
}

// canonicalCheckout is canonicalDirectory without the checks: a native-session
// start is recorded with the checkout's real path when it resolves, and with
// the cleaned spelling it was given when it does not, so the record is never
// held back by a path that vanished mid-turn.
func canonicalCheckout(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(path)
}

func (c *Client) pathProbeResult(ctx context.Context, probe protocol.Frame) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.PathResult, ReqID: probe.ReqID}
	canonical, err := canonicalDirectory(probe.CheckoutPath)
	if err != nil {
		result.Code, result.Message = "invalid_path", err.Error()
		return result
	}
	if probe.LauncherID != "" {
		row := c.launcherRow(probe.LauncherID)
		if row.ID == "" {
			result.Code, result.Message = "launcher_unavailable", "launcher is not configured on this machine"
			return result
		}
		if _, err := preflightLauncher(ctx, row.LauncherDefinition, row, canonical); err != nil {
			result.Code, result.Message = "folder_unverified", err.Error()
			return result
		}
	}
	result.CanonicalPath = canonical
	return result
}

func (c *Client) applySpawn(frame protocol.Frame) protocol.Frame {
	result := protocol.Frame{V: protocol.Version, Type: protocol.SpawnResult, ReqID: frame.ReqID,
		AgentID: frame.AgentID, Generation: frame.Generation, Result: "ok"}
	c.mu.Lock()
	old, exists := c.desired[frame.AgentID]
	stale := exists && (frame.Generation < old.Generation ||
		frame.Generation == old.Generation && (frame.DesiredRev < old.DesiredRev || old.Desired != "active"))
	if tombstone, gone := c.desiredTombstones[frame.AgentID]; !exists && gone && frame.Generation <= tombstone.Generation {
		stale = true
	}
	c.mu.Unlock()
	if stale {
		result.Result, result.Message = "error", "stale spawn generation or revision"
		return result
	}
	if !filepath.IsAbs(frame.CheckoutPath) {
		result.Result, result.Message = "error", "checkout path must be absolute on this machine"
		return result
	}
	info, err := os.Stat(frame.CheckoutPath)
	if err != nil || !info.IsDir() {
		result.Result, result.Message = "error", protocol.SpawnCheckoutGonePrefix+frame.CheckoutPath
		return result
	}
	// Resolved once, here: every check below compares the checkout's real folder, so a checkout spelled through a link
	// is admitted like the folder itself. A path that resolves nowhere keeps the gone prefix of the check above.
	canonical, err := filepath.EvalSymlinks(frame.CheckoutPath)
	if err != nil {
		result.Result, result.Message = "error", "checkout path does not resolve on this machine: "+frame.CheckoutPath
		return result
	}
	if frame.DockerOnly && frame.Agent != nil && frame.Agent.Tool != "fake" {
		containerized := frame.Agent.Variant == "docker"
		if frame.Agent.LauncherID != "" {
			containerized = c.launcherRow(frame.Agent.LauncherID).Containerized
		}
		if !containerized {
			result.Result, result.Message = "error", errDockerOnly.Error()
			return result
		}
	}
	if frame.Agent != nil && frame.Agent.LauncherID != "" {
		row := c.launcherRow(frame.Agent.LauncherID)
		if row.ID == "" {
			result.Result, result.Message = "error", "launcher not configured on this machine"
			return result
		}
		if !row.Available {
			result.Result, result.Message = "error", "launcher unavailable: "+row.UnavailableReason
			return result
		}
		if _, err := launcherCheckout(row.LauncherDefinition, canonical); err != nil {
			result.Result, result.Message = "error", err.Error()
			return result
		}
	} else if frame.Agent != nil && frame.Agent.Variant == "docker" {
		c.mu.Lock()
		row := c.harnessRow(harnessKey(frame.Agent.Tool, "docker"))
		c.mu.Unlock()
		if !row.Available {
			result.Result, result.Message = "error", "harness unavailable: "+row.UnavailableReason
			return result
		}
		if err := adapter.DockerPreflight(frame.Agent.Tool, canonical, row.LauncherPath); err != nil {
			result.Result, result.Message = "error", err.Error()
			return result
		}
	}
	if !c.keepAliveForget(frame.AgentID) || !c.retireWarm(frame.AgentID, "the agent was spawned again") {
		result.Result, result.Message = "error", protocol.SpawnRefusedUnconfirmed
		return result
	}
	if err := c.setAgentKey(frame.AgentID, frame.AgentKey); err != nil {
		c.report("the agent tools config could not be written", fmt.Errorf("agent tools config for %s: %w", frame.AgentID, err))
		result.Result, result.Message = "error", err.Error()
		return result
	}
	c.mu.Lock()
	c.desired[frame.AgentID] = protocol.DesiredAgent{AgentID: frame.AgentID, Generation: frame.Generation,
		Desired: "active", DesiredRev: frame.DesiredRev}
	delete(c.desiredTombstones, frame.AgentID)
	c.mu.Unlock()
	return result
}

func readFrame(ctx context.Context, conn *websocket.Conn) (protocol.Frame, error) {
	_, raw, err := conn.Read(ctx)
	if err != nil {
		return protocol.Frame{}, err
	}
	var frame protocol.Frame
	err = json.Unmarshal(raw, &frame)
	return frame, err
}

func (c *Client) send(ctx context.Context, conn *websocket.Conn, frame protocol.Frame) error {
	raw, err := encodeMachineFrame(frame)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return conn.Write(writeCtx, websocket.MessageText, raw)
}

func encodeMachineFrame(frame protocol.Frame) ([]byte, error) {
	if frame.Type == protocol.Answer && len(frame.Candidate) > answer.MaxAnswerBytes {
		frame.Candidate = ""
		frame.AnswerTooLarge = true
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		return nil, err
	}
	if frame.Type == protocol.Answer && len(raw) > protocol.MaxMachineFrameBytes {
		frame.Candidate = ""
		frame.AnswerTooLarge = true
		return json.Marshal(frame)
	}
	return raw, nil
}

// unsent is what a failed send of something the supervisor keeps and delivers again (a journaled turn frame or exit, the warm state) gets: the local log
// only. The server being down is not a fault of the supervisor's; a replay that fails after the reconnect is reported where it fails.
func (c *Client) unsent(err error) {
	c.reportLocal(err)
}

// unsentLive is for a frame nothing replays (an activity frame): only logged while there is no connection, reported when the connection is up and the send
// still failed (a write on a live socket, an encode failure).
func (c *Client) unsentLive(cause string, err error) {
	if c.serverUnreachable() {
		c.reportLocal(err)
		return
	}
	c.report(cause, err)
}

// replayReadFailed reports a journal that cannot be read to replay after reconnecting; a shutdown (a cancelled context) is not a failure.
func (c *Client) replayReadFailed(ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}
	c.report("the journal could not be read to replay it after reconnecting", err)
}

// errMachineDisconnected is a send that found no server connection. While the supervisor reconnects every caller that sends meets it, so
// the local log has it once per outage, with a count when the connection is back (reportLocal).
var errMachineDisconnected = errors.New("machine socket disconnected")

// serverUnreachable says whether the supervisor has no live server connection right now.
func (c *Client) serverUnreachable() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.currentConn == nil
}

func (c *Client) sendCurrent(ctx context.Context, frame protocol.Frame) error {
	c.mu.Lock()
	conn := c.currentConn
	c.mu.Unlock()
	if conn == nil {
		return errMachineDisconnected
	}
	return c.send(ctx, conn, frame)
}

func attachmentBaseURL(serverURL, turnID string, docker bool) (string, error) {
	u, err := url.Parse(serverURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", errors.New("invalid attachment server URL")
	}
	if docker && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost" || u.Hostname() == "::1") {
		port := u.Port()
		u.Host = "host.docker.internal"
		if port != "" {
			u.Host += ":" + port
		}
	}
	u.Path = "/api/agent/turns/" + url.PathEscape(turnID) + "/attachments/"
	u.RawQuery = ""
	u.Fragment = ""
	return u.String(), nil
}

func (c *Client) handleDeliver(ctx context.Context, conn *websocket.Conn, delivery protocol.Delivery) error {
	if delivery.TurnID == "" || delivery.AgentID == "" {
		return errors.New("invalid delivery")
	}
	// The delivery names the checkout as the server stored it, which may be spelled through a link; every consumer
	// below (the spec, the launcher, the active turn, the session copy, the work-tree state) compares and joins the
	// checkout's real folder, so the spelling is resolved once here. A checkout that is gone keeps its spelling, so
	// the launcher check still answers with the gone prefix the spawn check uses.
	delivery.CheckoutPath = resolveBestEffort(delivery.CheckoutPath)
	spec := adapter.TurnSpec{TurnID: delivery.TurnID, Agent: delivery.Agent, NativeSessionHandle: delivery.NativeSessionHandle,
		NativeSessionStarted: delivery.NativeSessionStarted, NativeSessionCWD: delivery.NativeSessionCWD, ForkSession: delivery.ForkSession, CheckoutPath: delivery.CheckoutPath, LaunchPath: launchSpelling(delivery.LaunchPath, delivery.CheckoutPath),
		Mode: delivery.Mode, ContextJSON: delivery.Context, AllowedTools: delivery.AllowedTools, Providers: delivery.Providers, Compaction: delivery.Compaction, AgentIsLead: delivery.AgentIsLead, AgentIsReviewer: delivery.AgentIsReviewer, AgentOwnWorktree: delivery.AgentOwnWorktree, ToolCatalogRev: delivery.ToolCatalogRev,
		JoinedRoomWorktrees: delivery.JoinedRoomWorktrees, MainCheckoutPath: delivery.MainCheckoutPath, CompactSession: delivery.CompactSession}
	containerized := c.deliveryContainerized(delivery)
	sharesHome := !containerized // a Docker launcher's login is the host's file only when it says it shares the host's Claude home
	launcherConfirmsEnd := false // a Docker launcher's process is kept warm only when its wrapper confirms the end of the session in the container
	if delivery.Agent.LauncherID != "" {
		row := c.launcherRow(delivery.Agent.LauncherID)
		if row.ID == "" || !row.Available {
			return c.refuseDelivery(ctx, conn, delivery, spec, errors.New("launcher unavailable on this machine"))
		}
		facts, err := ApplyLauncher(&spec, row, delivery.CheckoutPath)
		if err != nil {
			return c.refuseDelivery(ctx, conn, delivery, spec, err)
		}
		if row.Containerized && delivery.Agent.Tool == "codex" && delivery.Mode == adapter.ModeNormal && !delivery.ForkSession {
			c.maybeReprobeCodexHome(row)
		}
		containerized, sharesHome, launcherConfirmsEnd = facts.Containerized, facts.SharesHome, facts.ConfirmsEnd
	}
	// A custom provider is the machine's own OpenCode config, read now, at the start of every turn: the delivery names only the provider ids and
	// the models the harness lists, so an endpoint or a limit edited in that file reaches this turn with no aimebu change, and a provider or model
	// the file no longer declares fails the start with the file named instead of running against a stale copy.
	if delivery.Agent.Tool == "opencode" && len(delivery.Providers) > 0 {
		live, err := ResolveProviders(delivery.Providers, delivery.Agent.Model)
		if err != nil {
			return c.refuseDelivery(ctx, conn, delivery, spec, err)
		}
		spec.Providers = live
	}
	if delivery.DockerOnly && !containerized && delivery.Agent.Tool != "fake" {
		c.retireWarm(delivery.AgentID, "native launcher while docker-only is on")
		return c.refuseDelivery(ctx, conn, delivery, spec, errDockerOnly)
	}
	if delivery.Agent.Tool == "pi" && containerized && delivery.AttachmentBearer != "" {
		serverURL := c.ServerURL
		if spec.AgentServerURL != "" {
			serverURL = spec.AgentServerURL
		}
		base, err := attachmentBaseURL(serverURL, delivery.TurnID, spec.AgentServerURL == "")
		if err != nil {
			return c.refuseDelivery(ctx, conn, delivery, spec, err)
		}
		spec.AttachmentBaseURL = base
		spec.AttachmentBearer = delivery.AttachmentBearer
	}
	if delivery.Agent.LauncherID == "" {
		if _, known := knownHarness(delivery.Agent.Tool, delivery.Agent.Variant); known {
			c.mu.Lock()
			row := c.harnessRow(harnessKey(delivery.Agent.Tool, delivery.Agent.Variant))
			c.mu.Unlock()
			if !row.Available {
				return c.refuseDelivery(ctx, conn, delivery, spec, fmt.Errorf("harness unavailable: %s", row.UnavailableReason))
			}
			spec.LauncherPath = row.LauncherPath
			spec.HarnessVersion = row.Version
		}
	}
	// Whether this turn is offered the submit_answer tool: the same test the turn's OpenCode or Pi adapter applies before it marks
	// the turn's bus endpoint with answer_tool=1, named by the tool the adapter is. It rides the turn's answer frame — and the
	// journal, so a replay sends it too — and the server's held-reply repair note follows it, a launcher turn included.
	answerTool := adapter.OffersAnswerTool(delivery.Agent.Tool, spec)
	if delivery.Mode == adapter.ModeNormal {
		access, err := c.agentToolsAccess(delivery.AgentID)
		if err != nil {
			return c.refuseDelivery(ctx, conn, delivery, spec, err)
		}
		spec.AgentTools = access
	}
	notes, err := json.Marshal(delivery.Notes)
	if err != nil {
		return err
	}
	spec.NotesJSON = notes
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	noteIDs := make([]string, 0, len(delivery.Notes))
	for _, note := range delivery.Notes {
		noteIDs = append(noteIDs, note.NoteID)
	}
	start := StartRecord{TurnID: delivery.TurnID, AgentID: delivery.AgentID, Generation: delivery.Generation, DesiredRev: delivery.DesiredRev, NoteIDs: noteIDs, Mode: string(delivery.Mode), SpecJSON: specJSON}
	if exists, err := c.Journal.HasStart(ctx, delivery.TurnID); err != nil {
		return err
	} else if exists {
		stored, err := c.Journal.TurnSpecJSON(ctx, delivery.TurnID)
		if err != nil {
			return err
		}
		// A pruned spec (an empty one: the turn settled long ago) has nothing to compare; RecordStart still checks the fields that stay.
		if len(stored) > 0 {
			var prior adapter.TurnSpec
			if err := json.Unmarshal(stored, &prior); err != nil {
				return err
			}
			var priorNotes []protocol.DeliveryNote
			if err := json.Unmarshal(prior.NotesJSON, &priorNotes); err != nil {
				return err
			}
			if !reflect.DeepEqual(priorNotes, delivery.Notes) {
				return ErrJournalConflict
			}
			spec.NotesJSON = prior.NotesJSON
			start.SpecJSON, err = json.Marshal(spec)
			if err != nil {
				return err
			}
		}
		if _, err := c.Journal.RecordStart(ctx, start); err != nil {
			return err
		}
		c.noteReviewer(delivery, spec) // a replay of a turn this machine already admitted
		return c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ack, AgentID: delivery.AgentID, Generation: delivery.Generation, TurnID: delivery.TurnID, Ref: delivery.TurnID, Level: "accepted"})
	}
	c.mu.Lock()
	if c.stopping {
		c.mu.Unlock()
		return errors.New("supervisor is stopping")
	}
	desired, ok := c.desired[delivery.AgentID]
	var updates struct {
		ControlChanges struct {
			Desired    string `json:"desired"`
			DesiredRev int64  `json:"desired_rev"`
		} `json:"control_changes"`
	}
	if len(delivery.Context) > 0 {
		if err := json.Unmarshal(delivery.Context, &updates); err != nil {
			c.mu.Unlock()
			return err
		}
	}
	if ok && desired.Generation == delivery.Generation && updates.ControlChanges.Desired == "active" &&
		updates.ControlChanges.DesiredRev == delivery.DesiredRev && delivery.DesiredRev > desired.DesiredRev {
		desired.Desired = "active"
		desired.DesiredRev = delivery.DesiredRev
		c.desired[delivery.AgentID] = desired
	}
	busy := c.active[delivery.AgentID] != ""
	if !ok || desired.Generation != delivery.Generation || desired.Desired != "active" || desired.DesiredRev != delivery.DesiredRev || busy {
		// The refusal counter is keyed on the connection the refused frames arrived on: a duplicate frame or a replay on
		// this very socket consumes nothing (the count stays what earlier connections gathered), a refusal on a fresh
		// connection counts one more distinct connection in a row.
		settle := false
		if entry, seen := c.deliveryRefusals[delivery.TurnID]; seen {
			if entry.conn != conn {
				c.deliveryRefusals[delivery.TurnID] = deliveryRefusal{conn: conn, count: entry.count + 1}
				settle = entry.count+1 >= deliveryRefusalLimit
			}
		} else {
			if c.deliveryRefusals == nil {
				c.deliveryRefusals = make(map[string]deliveryRefusal)
			}
			c.deliveryRefusals[delivery.TurnID] = deliveryRefusal{conn: conn, count: 1}
		}
		if settle {
			delete(c.deliveryRefusals, delivery.TurnID)
		}
		c.mu.Unlock()
		if settle {
			// The same turn was refused on enough distinct connections in a row: answering it failed here keeps the socket
			// up and stops the reconnect loop the returning error feeds. The journaled start (refuseDelivery) settles the
			// turn with a failed Process exit that preserves the slot any other turn of the agent may hold, so the server's
			// recovery sees the failure instead of a vanished supervisor. The consumed entry is dropped, so a later
			// re-dispatch of the turn starts from zero.
			return c.refuseDelivery(ctx, conn, delivery, spec, fmt.Errorf("the turn was refused on %d connections in a row", deliveryRefusalLimit))
		}
		return fmt.Errorf("delivery admission rejected for agent %s", delivery.AgentID)
	}
	delete(c.deliveryRefusals, delivery.TurnID) // admitted: the counter's reason is gone
	c.active[delivery.AgentID] = delivery.TurnID
	c.noteReviewer(delivery, spec) // an admitted delivery only: a refused one must not change what an active turn's jobs are guarded as
	c.noteActiveTurn(delivery.AgentID, activeTurn{turnID: delivery.TurnID, generation: delivery.Generation, mode: delivery.Mode, containerized: containerized, confirmsEnd: launcherConfirmsEnd, checkout: delivery.CheckoutPath, launcherID: delivery.Agent.LauncherID, answerTool: answerTool, answerAccepted: make(chan struct{})})
	c.turns.Add(1)
	c.mu.Unlock()
	release := true
	tracked := true
	defer func() {
		if tracked {
			c.turns.Done()
		}
		if release {
			c.mu.Lock()
			// The delete is guarded by the turn this delivery admitted: reportStartFailure can have freed the slot already and the agent's
			// next turn can have been admitted meanwhile, and a delivery refused as busy returns here without having set the slot at all.
			// An unguarded delete would free a turn that is still running.
			if c.active[delivery.AgentID] == delivery.TurnID {
				delete(c.active, delivery.AgentID)
			}
			c.mu.Unlock()
			// A start that never reached the running turn still settles an omitted agent here; the cleanup is idempotent with the paths
			// that freed the slot before reporting their Process frame.
			c.forgetSettledAgent(delivery.AgentID)
		}
	}()
	notes, err = json.Marshal(delivery.Notes)
	if err != nil {
		return err
	}
	spec.NotesJSON = notes
	specJSON, err = json.Marshal(spec)
	if err != nil {
		return err
	}
	start.SpecJSON = specJSON
	if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ack, AgentID: delivery.AgentID, Generation: delivery.Generation, TurnID: delivery.TurnID, Ref: delivery.TurnID, Level: "persisted"}); err != nil {
		return err
	}
	if _, err := c.Journal.RecordStart(ctx, start); err != nil {
		return err
	}
	closeConversation, conversationStart := c.openConversation(delivery, &spec)
	conversationTransferred := false
	conversationEndErr := error(nil)
	defer func() {
		if !conversationTransferred {
			closeConversation(conversationEndErr)
		}
	}()
	if err := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Ack, AgentID: delivery.AgentID, Generation: delivery.Generation, TurnID: delivery.TurnID, Ref: delivery.TurnID, Level: "accepted", ConversationStart: conversationStart}); err != nil {
		conversationEndErr = err
		return err
	}
	cred := credentials{}
	codexAuth := c.warmCodexAuthPath(spec)
	cred.stamp, cred.ok = warmCredentials(spec, sharesHome, codexAuth)
	cred.containerOK = !containerized || launcherConfirmsEnd
	cred.account = warmAccount(spec, codexAuth)
	cred.now = func() (string, string, bool) {
		path := c.warmCodexAuthPath(spec)
		stamp, ok := warmCredentials(spec, sharesHome, path)
		return stamp, warmAccount(spec, path), ok
	}
	// The harness's stderr is kept in the agent's output log for as long as the turn runs. A log that cannot be opened is reported and the
	// turn runs without one: it is a debugging aid, never a reason not to work.
	var sink *agentlog.Turn
	if c.AgentLogs != nil {
		if opened, err := c.AgentLogs.OpenTurn(delivery.AgentID, delivery.TurnID, delivery.Generation, string(delivery.Mode)); err != nil {
			c.report("a turn output log could not be written", fmt.Errorf("%s: output log: %w", turnLabel(delivery), err))
		} else {
			sink = opened
			spec.StderrSink = sink
		}
	}
	c.applyWarmIdle(delivery.WarmIdleSeconds)
	c.keepAliveRemember(spec, delivery.KeepAliveSettings, cred, sharesHome)
	var sinkWriter io.Writer
	if sink != nil {
		sinkWriter = sink
	}
	if err := c.copyLegacySession(ctx, delivery, containerized); err != nil {
		if sink != nil {
			_ = sink.Close()
		}
		conversationEndErr = err
		return c.reportStartFailurePreflight(ctx, conn, delivery, err)
	}
	// A queued manual request and a provider-limit continuation share one explicit
	// compaction path. A failed compact is reported and the turn still starts.
	if delivery.CompactRequestID != "" || spec.CompactSession {
		if err := c.compactBeforeTurn(ctx, delivery, spec); err != nil {
			c.report("session compaction before a turn could not be recorded", fmt.Errorf("%s: %w", turnLabel(delivery), err))
		}
	}
	turn, err := c.startTurnRetried(ctx, delivery, spec, sinkWriter, cred)
	if err != nil {
		if sink != nil {
			_ = sink.Close()
		}
		conversationEndErr = err
		if errors.Is(err, errStoppedWhileWaiting) {
			return c.reportStoppedBeforeStart(ctx, conn, delivery)
		}
		return c.reportStartFailure(ctx, conn, delivery, err)
	}
	// The harness process's identity goes into the journal while the turn runs, so a later supervisor can tell that process from a later
	// one that reused its pid before it settles the turn. A write that cannot happen now (the connection died, the turn already ended)
	// costs the row its identity, never the turn its course.
	c.recordTurnProcess(context.WithoutCancel(ctx), delivery.TurnID, turn)
	c.mu.Lock()
	c.running[delivery.AgentID] = turn
	stopNow := c.stopping || c.desired[delivery.AgentID].Desired == "stopped"
	c.mu.Unlock()
	if stopNow {
		_ = turn.Cancel()
	} else {
		c.signalTurnInterrupt(delivery.AgentID, delivery.TurnID, turn) // an interrupt that came while the process was starting
	}
	release = false
	tracked = false
	conversationTransferred = true
	go func() {
		defer telemetry.Recover(ctx)
		defer closeConversation(nil)
		var restart func() (adapter.Turn, error)
		if containerized {
			// A Docker launcher that found its container being replaced started nothing: the same turn is started again (see containerRestart).
			restart = func() (adapter.Turn, error) { return c.startTurnRetried(ctx, delivery, spec, sinkWriter, cred) }
		}
		coldRestart := func() (adapter.Turn, error) { return c.startColdTurn(ctx, spec) }
		// The one auth re-delivery: the same turn on the same session, its notes marked so the model knows the previous attempt was cut off.
		authRestart := func() (adapter.Turn, error) {
			spec.NotesJSON = notesWithRetryNotice(spec.NotesJSON)
			return c.startColdTurn(ctx, spec)
		}
		c.runTurnRestartable(ctx, delivery, spec, turn, turnRestarts{restart: restart, cold: coldRestart, auth: authRestart, cred: cred}, answerTool)
		if sink != nil {
			// The adapter closes its event stream only after it has read the harness's stderr to the end, so nothing is written after this.
			_ = sink.Close()
		}
	}()
	return nil
}

func (c *Client) compactBeforeTurn(ctx context.Context, delivery protocol.Delivery, spec adapter.TurnSpec) error {
	manual := delivery.CompactRequestID != ""
	sourceID := delivery.TurnID + ":compact"
	if manual {
		sourceID = "manual-" + delivery.CompactRequestID
	}
	event := adapter.Event{Kind: adapter.EventCompaction, SourceEventID: sourceID}
	var compactErr error
	switch {
	case manual && (spec.NativeSessionHandle == "" || !spec.NativeSessionStarted):
		compactErr = errors.New("explicit compaction needs a started native session")
	case !c.retireWarm(delivery.AgentID, "explicit compaction before the next turn"):
		compactErr = errWarmUnconfirmed
	default:
		compactor, ok := c.Adapter.(adapter.Compactor)
		if !ok {
			compactErr = fmt.Errorf("%s does not support explicit compaction", spec.Agent.Tool)
		} else {
			result, err := compactor.Compact(ctx, spec)
			if err != nil {
				compactErr = err
			} else {
				event.Compaction = &result
				// A harness that reports no token counts (codex) keeps the plain
				// summary instead of a misleading "0 → 0 tokens".
				if result.PreTokens > 0 || result.PostTokens > 0 {
					event.Summary = fmt.Sprintf("session compacted before the turn (%d → %d tokens)", result.PreTokens, result.PostTokens)
				} else {
					event.Summary = "session compacted before the turn"
				}
			}
		}
	}
	if compactErr != nil {
		if errors.Is(compactErr, adapter.ErrSessionUncompactable) {
			// A stored session with nothing left to compact is a structural refusal, not a defect: the local
			// log keeps the agent- and turn-scoped error and telemetry gets nothing, for the automatic
			// compact_session recovery and an explicit request alike.
			c.expected(fmt.Errorf("session compaction before a turn failed: %s: %w", turnLabel(delivery), compactErr))
		} else {
			c.report("session compaction before a turn failed", fmt.Errorf("%s: %w", turnLabel(delivery), compactErr))
		}
		if !manual {
			return nil // automatic 429 recovery reports the error and starts the turn without a compaction frame
		}
		event.Summary = compactErr.Error()
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := c.Journal.RecordEvent(ctx, delivery.TurnID, event.SourceEventID, string(event.Kind), event.Summary, payload); err != nil {
		return err
	}
	if err := c.sendCurrent(ctx, turnEventFrame(delivery.AgentID, delivery.Generation, delivery.TurnID, event)); err != nil {
		c.unsent(err) // journaled before this send: the reconnect replays it
	}
	return nil
}

// reportStartFailure settles a journaled turn whose harness never launched
// (missing executable, unusable Docker checkout, bad MCP config, ...). The
// failure is agent-scoped: it is journaled as a failed exit carrying the
// error, reported like any other exit, and the machine connection stays up
// for the other agents. Returning the error instead would drop the socket and
// leave the turn running in the journal with no evidence of why.
func (c *Client) reportStartFailure(ctx context.Context, conn *websocket.Conn, delivery protocol.Delivery, startErr error) error {
	return c.reportStartFailureWithResource(ctx, conn, delivery, startErr, true)
}

func (c *Client) reportStartFailurePreflight(ctx context.Context, conn *websocket.Conn, delivery protocol.Delivery, startErr error) error {
	return c.reportStartFailureWithResource(ctx, conn, delivery, startErr, false)
}

func (c *Client) reportStartFailureWithResource(ctx context.Context, conn *websocket.Conn, delivery protocol.Delivery, startErr error, launchedByHarness bool) error {
	startErr = c.markDockerDownStart(delivery, startErr)
	// Compute the exit once, after the Docker-down mark, so reporting classifies the same ResourceNeverStarted and
	// sanitized evidence the journaled and sent exit carries, while the settlement order stays unchanged.
	exit := startFailureExit(startErr, launchedByHarness)
	reportErr := fmt.Errorf("%s: harness failed to start: %w", turnLabel(delivery), startErr)
	if errors.Is(startErr, adapter.ErrSessionUncompactable) {
		// A stored session with nothing left to compact is a structural refusal, not a failed start: the local log
		// keeps the agent- and turn-scoped error without the failed-start prefix the exit evidence also drops.
		reportErr = fmt.Errorf("%s: %w", turnLabel(delivery), startErr)
	}
	c.reportStartFailureCategory(startFailureCategory(startErr, exit), reportErr)
	c.forgetTurnInterrupt(delivery.AgentID, delivery.TurnID) // an interrupt that came while it was starting has nothing left to cut
	if err := c.Journal.RecordExitInfo(ctx, delivery.TurnID, exit); err != nil {
		return err
	}
	// The exit is journaled, so the slot is freed before the frame goes out, the way a settled turn frees it (client.go:1942-1944):
	// since e2e4258f the delivery runs in a goroutine (client.go:966-975), so the server's Ping and the Pong the frame loop answers can
	// overtake this function's deferred cleanup and observe the slot still held (the failure the gate caught on 096c5d2b). Freeing it
	// here also puts the release ahead of every frame that could prompt a follow-up delivery, so none is refused as busy
	// (docs/supervisor.md:849-851). The delete is guarded by the turn it belongs to: handleDeliver's deferred cleanup still runs
	// afterwards, and a follow-up delivery admitted in between must keep the slot it was given. An exit that could not be journaled
	// keeps the slot: the connection drops with the error and the replay re-reports the turn.
	c.mu.Lock()
	if c.active[delivery.AgentID] == delivery.TurnID {
		delete(c.active, delivery.AgentID)
	}
	c.mu.Unlock()
	c.forgetSettledAgent(delivery.AgentID)
	sendErr := c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: delivery.AgentID,
		Generation: delivery.Generation, TurnID: delivery.TurnID, Exit: &exit})
	if c.startFailureSent != nil {
		c.startFailureSent()
	}
	return sendErr
}

func startFailureExit(startErr error, harnessLaunch bool) adapter.ExitInfo {
	reason := adapter.SanitizeStderr(startErr.Error())
	// A stored session compaction refused because nothing is left to compact never reached the harness: the failure
	// is the session's, not a harness start's, so the exit carries the overflow evidence without the failed-start flags
	// and the store's overflow continuation decides the course as after any other failed compact.
	uncompactable := errors.Is(startErr, adapter.ErrSessionUncompactable)
	stderrTail := reason
	if !uncompactable {
		stderrTail = "harness failed to start: " + reason
	}
	exit := adapter.ExitInfo{ExitCode: 1, StderrTail: stderrTail,
		ErrorSummary: reason, DefiniteFailure: true, StartFailure: !uncompactable}
	exit.ResourceExhausted = harnessLaunch && resourceLaunchError(startErr) && resourceExhaustion(exit)
	exit.ResourceNeverStarted = exit.ResourceExhausted
	if errors.Is(startErr, exec.ErrNotFound) || errors.Is(startErr, fs.ErrNotExist) {
		exit.ExitCode = 127
	}
	return exit
}

// markDockerDownStart classifies a failed start of a containerized harness whose Docker daemon is not running: an
// environment condition of the machine, not a defect. It runs here, where every harness start's failure converges
// (the adapter's start, its launcher version and checkout preflights, a failed legacy-session copy), once, only for
// a Docker launcher, and only on a failed start, so a successful start pays nothing. The check wraps the error in
// adapter.ErrDockerUnavailable, which the reporting choke point (c.report) skips by the error kind; the full error
// still goes to the local log, and the exit is recorded and sent as before — with one visible difference: for a
// Docker-down start the exit's reason text now begins "Docker daemon unavailable: " (the wrapped error is what
// SanitizeStderr carries), where it used to be only the original failure. Anything the check cannot say (the
// daemon answered, it could not be asked) leaves the error as it is, and the failure is reported as before.
func (c *Client) markDockerDownStart(delivery protocol.Delivery, startErr error) error {
	// Already classified (the start's retry classified it while it was deciding whether to try again, start_retry.go):
	// wrapping again would only repeat the reason, and the probe below would ask the daemon a second time for nothing.
	if startErr == nil || errors.Is(startErr, adapter.ErrDockerUnavailable) || !c.deliveryContainerized(delivery) {
		return startErr
	}
	down, err := dockerDaemonDownWithin(dockerDaemonProbeLimit)
	if err != nil || !down {
		return startErr
	}
	return fmt.Errorf("%w: %w", adapter.ErrDockerUnavailable, startErr)
}

// deliveryContainerized says whether the delivery's harness runs through a Docker launcher, with the same
// precedence handleDeliver gives the two sources (client.go:1246-1261): a launcher the agent names decides, by its
// row's Containerized (the same value ApplyLauncher puts in the turn spec, launcher_spec.go), and the harness row's
// docker variant is only the default when there is no launcher ID — a launcher row can be native under any name.
func (c *Client) deliveryContainerized(delivery protocol.Delivery) bool {
	if delivery.Agent.LauncherID != "" {
		return c.launcherRow(delivery.Agent.LauncherID).Containerized
	}
	return delivery.Agent.Variant == "docker"
}

// dockerDaemonProbeLimit bounds the one Docker daemon check a failed start of a containerized harness makes: short,
// so the failed start is settled promptly even when the Docker CLI itself does not answer.
var dockerDaemonProbeLimit = 2 * time.Second

// dockerDaemonDownText matches what the Docker CLI prints when it cannot reach the daemon. Matching here, at the
// detection, is what makes the error kind; a report call must never match message text.
var dockerDaemonDownText = regexp.MustCompile(`(?i)(cannot connect to the docker daemon|is the docker daemon running|docker daemon is not running)`)

// dockerDaemonDownWithin asks the supervisor's own Docker CLI whether the daemon answers (docker info, the same
// question dockerDaemonID asks). down is true only when the CLI ran and answered that the daemon is unreachable;
// err says the check itself failed (no docker CLI on the path, another failure), which classifies nothing.
func dockerDaemonDownWithin(limit time.Duration) (down bool, err error) {
	_, err = dockerOutputWithin(limit, "info", "--format", "{{.ServerVersion}}")
	if err == nil {
		return false, nil // the daemon answered: it is up
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && dockerDaemonDownText.MatchString(string(exit.Stderr)) {
		return true, nil
	}
	return false, err
}

// refuseDelivery answers a delivery the supervisor refuses before its turn is admitted: a per-agent check decided this turn cannot start on this
// machine (the launcher or harness row is unavailable, the checkout folder is missing, does not resolve or lies outside the launcher's visible roots, the
// OpenCode providers do not resolve). The harness would fail the same way on every redelivery, so the turn is ended here as a failed turn result —
// journaled as started and ended failed, the same failed result a start failure after admission reports — and the machine connection stays up for
// the other agents. Returning the error instead closed the whole machine socket, and the server's never-started reconciliation then requeued the
// turn's notes and dispatched them again, so one bad turn closed the socket on every reconnect and stalled every agent on the machine with it
// (internal/store/reconcile.go, ReconcileMachineHello). A journal error still returns: the failed result must be durably journaled before it is
// answered, and a send failure of the exit frame is a connection error like any other, with the journaled exit replayed after the reconnect. A
// delivery replayed after its turn is already journaled is answered with nothing here: the journaled result was sent once, or waits for the
// reconnect's exit replay, and neither case may record a second exit or close the socket.
// deliveryRefusal is one turn's running count of the distinct connections that refused it in a row, remembering the
// connection the latest refusal arrived on. A refusal on that connection consumes nothing (a duplicate frame or a
// replay on one socket), a refusal on a different connection counts one more; the count is the number of consecutive
// connections the turn was refused on, and only that reaches the limit.
type deliveryRefusal struct {
	conn  *websocket.Conn
	count int
}

// deliveryRefusalLimit is how many distinct connections in a row may refuse one turn's deliver before the supervisor
// answers it failed itself instead of dropping the socket once more. Above it the same pending turn would keep closing
// every socket it reaches: each refusal returns an error, the server requeues the turn, the reconnect replays it.
const deliveryRefusalLimit = 3

func (c *Client) refuseDelivery(ctx context.Context, conn *websocket.Conn, delivery protocol.Delivery, spec adapter.TurnSpec, refusal error) error {
	noteIDs := make([]string, 0, len(delivery.Notes))
	for _, note := range delivery.Notes {
		noteIDs = append(noteIDs, note.NoteID)
	}
	notes, err := json.Marshal(delivery.Notes)
	if err != nil {
		return err
	}
	spec.NotesJSON = notes
	specJSON, err := json.Marshal(spec)
	if err != nil {
		return err
	}
	start := StartRecord{TurnID: delivery.TurnID, AgentID: delivery.AgentID, Generation: delivery.Generation, DesiredRev: delivery.DesiredRev, NoteIDs: noteIDs, Mode: string(delivery.Mode), SpecJSON: specJSON}
	already, err := c.Journal.RecordStart(ctx, start)
	if err != nil {
		return err
	}
	if already {
		return nil
	}
	return c.reportStartFailurePreflight(ctx, conn, delivery, refusal)
}

// reportStoppedBeforeStart settles a journaled turn whose harness was never started because the agent was stopped (or the supervisor began
// stopping) while the turn waited for the quarantine of its last warm process: the stop won, so the exit is the stop's cancel, not a failure.
func (c *Client) reportStoppedBeforeStart(ctx context.Context, conn *websocket.Conn, delivery protocol.Delivery) error {
	c.forgetTurnInterrupt(delivery.AgentID, delivery.TurnID)
	exit := adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
	if err := c.Journal.RecordExitInfo(ctx, delivery.TurnID, exit); err != nil {
		return err
	}
	c.mu.Lock()
	if c.active[delivery.AgentID] == delivery.TurnID {
		delete(c.active, delivery.AgentID)
	}
	c.mu.Unlock()
	c.forgetSettledAgent(delivery.AgentID)
	// The stop's own path (stopWarmUntilGone) acknowledges it once the process is confirmed gone; nothing is acknowledged here.
	return c.send(ctx, conn, protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: delivery.AgentID,
		Generation: delivery.Generation, TurnID: delivery.TurnID, Exit: &exit})
}

// forgetSettledAgent drops an omitted or stopped agent's key and generated config once its admission slot and process are free. A start that
// fails, or a stop that lands while the start is waiting, settles the turn without the ordinary turn-end path, so cleanup has to happen here
// too; otherwise the key and config outlive the server's snapshot and heldKeys keeps reporting an agent the server has forgotten. A pending
// stop acknowledgement is left to its own stopWarmUntilGone path, and no acknowledgement is sent from here.
func (c *Client) forgetSettledAgent(agentID string) {
	c.mu.Lock()
	item, ok := c.desired[agentID]
	_, pendingStopAck := c.pendingStopAck[agentID]
	settled := c.active[agentID] == "" && c.running[agentID] == nil
	_, held := c.agentKeys[agentID]
	c.mu.Unlock()
	if !settled || !held || (ok && (item.Desired != "stopped" || pendingStopAck)) {
		return
	}
	reason := omittedWarmEndReason
	if ok {
		reason = "the agent was stopped"
	}
	if c.stopWarm(agentID, reason) {
		c.forgetAgentKey(agentID)
		return
	}
	c.stopWarmUntilGone(agentID, func() { c.forgetAgentKey(agentID) })
}

// turnEventFrame builds the wire frame for a turn event. Live sends and
// reconnect replay share it: the server dedupes a replay only when its bytes
// match the frame it already stored.
func turnEventFrame(agentID string, generation int, turnID string, event adapter.Event) protocol.Frame {
	frame := protocol.Frame{V: protocol.Version, AgentID: agentID, Generation: generation, TurnID: turnID, SourceEventID: event.SourceEventID, Kind: string(event.Kind), Summary: event.Summary}
	switch event.Kind {
	case adapter.EventActivity:
		frame.Type = protocol.Activity
		frame.Tools = event.Tools
	case adapter.EventUsage:
		frame.Type = protocol.Usage
		frame.Usage = event.Usage
	case adapter.EventCompaction:
		frame.Type = protocol.Compaction
		frame.Compaction = event.Compaction
		if event.Compaction == nil {
			frame.Result = "failed"
			frame.Message = event.Summary
		}
	}
	return frame
}

func (c *Client) runTurn(ctx context.Context, delivery protocol.Delivery, turn adapter.Turn) {
	// No turn spec rides this entry (tests use it), so no harness version is known and the answer frame reports no tool.
	c.runTurnRestartable(ctx, delivery, adapter.TurnSpec{}, turn, turnRestarts{}, false)
}

// turnRestarts carries the ways one running turn may be started again, and the credentials stamp the turn started under. Each restart is nil
// (and cred unreadable) when it does not apply to the turn's delivery; runTurn's direct callers pass the zero value and get a turn that is
// never restarted.
type turnRestarts struct {
	// restart starts the same turn again after the launcher found its container being replaced (containerRestart).
	restart func() (adapter.Turn, error)
	// cold starts the same turn in a process of its own after a warm harness never acknowledged its prompt.
	cold func() (adapter.Turn, error)
	// auth re-delivers the same turn once on the same session after its Claude login was rotated under it, the notes marked with the
	// interrupted-attempt notice (authRetryTurn).
	auth func() (adapter.Turn, error)
	// cred is the credentials stamp the turn started under, and how to read it again.
	cred credentials
}

// runTurnRestartable runs a turn to its end like runTurn. restarts.restart, when it is not nil, starts the turn's process again: it is used
// for a turn whose launcher found its container being replaced and started nothing (see containerRestart). restarts.cold, when it is not
// nil, starts the same turn in a process of its own after a warm harness never acknowledged its prompt. restarts.auth, when it is not nil,
// re-delivers the same turn once on the same session when its Claude login was rotated under it (authRetryTurn). answerTool is what the
// turn's adapter decided about the submit_answer tool (adapter.OffersAnswerTool on the delivered spec); it rides the turn's answer frame.
func (c *Client) runTurnRestartable(ctx context.Context, delivery protocol.Delivery, spec adapter.TurnSpec, turn adapter.Turn, restarts turnRestarts, answerTool bool) {
	defer c.turns.Done()
	// Counted from before release() to after the process frame (deferred, so every return is covered): until then the turn is retire-
	// blocking work although its agent's admission is already free.
	c.unreported.Add(1)
	defer c.unreported.Add(-1)
	// The connection or process context may be cancelled while the harness is
	// exiting. Keep its final journal writes possible so a replacement can
	// replay the answer and exit after the socket is gone.
	journalCtx := context.WithoutCancel(ctx)
	release := func() {
		c.mu.Lock()
		if c.active[delivery.AgentID] == delivery.TurnID {
			delete(c.active, delivery.AgentID)
			delete(c.running, delivery.AgentID)
		}
		c.mu.Unlock()
	}
	defer release()
	limits := c.TurnLimits.For(delivery.Agent.Tool)
	// The watchdog waits by this clock: real time in production, a clock the tests drive (the same pattern as warmNow and warmAfter).
	now := c.turnClockNow
	if now == nil {
		now = time.Now
	}
	after := c.turnClockAfter
	if after == nil {
		after = time.After
	}
	watch := newTurnWatch(limits, now())
	watch.expectPromptAck(turn, now())
	coldRetryable := func(t adapter.Turn) bool {
		if spec.KeepAlive {
			return false
		}
		ct := coldAttemptOf(t)
		return ct != nil && ct.attempt != nil && ct.attempt.RetryFirstEvent
	}
	armColdFirstEvent := func(w *turnWatch, t adapter.Turn) {
		if spec.KeepAlive || limits.FirstEvent <= 0 {
			return
		}
		if ct := coldAttemptOf(t); ct != nil && ct.attempt != nil {
			// Count the adapter's start time part of the attempt: the deadline is measured from the attempt's
			// beginning, not only from the moment the run loop got the Turn back.
			started := now()
			if ct.attempt.StartDuration > 0 {
				started = started.Add(-ct.attempt.StartDuration)
			}
			w.expectColdFirstEvent(started)
		}
	}
	containerizedTurn := c.deliveryContainerized(delivery) || spec.LauncherContainerized
	confirmsEnd := containerizedTurn && restarts.cred.containerOK
	firstEventRetryable := coldRetryable(turn)
	firstEventRetryUntil := time.Time{}
	firstEventPause := startRetryEvery
	armColdFirstEvent(watch, turn)
	var stall turnStall
	// The answer-stop grace: once the turn's final answer has been journaled,
	// the grace is the only deadline left. A harness that will not end after
	// its answer is not doing the work any more, and the turn must end as
	// answered, with or without the harness's cooperation.
	var graceArmed, graceFired bool
	var graceDeadline time.Time
	// The channel an answer_submit closes once the endpoint answer is journaled: the same transition a stdout answer
	// applies applies here, and the answer-stop grace becomes the only deadline left.
	answerAccepted := c.turnAnswerAccepted(delivery.AgentID, delivery.TurnID)
	// The wake channel of the pending deadline. rearm replaces it, so a deadline that fell due while the loop was busy elsewhere is
	// dropped with its channel and the next one is armed from the watch's own state; with no deadline the nil channel never wakes.
	var deadlineC <-chan time.Time
	// toolStallC is the hung-tool watchdog's own wake channel: it reports an open tool call that stays silent for TurnLimits.ToolStall
	// and never kills the turn, so it is separate from the limit deadline above.
	var toolStallC <-chan time.Time
	rearm := func() {
		deadlineC = nil
		toolStallC = nil
		if stall != "" {
			return
		}
		if graceArmed {
			if graceFired {
				return
			}
			deadlineC = after(graceDeadline.Sub(now()))
			return
		}
		// The hung-tool report arms beside the limit deadline: a watch swap (an answer, a retry, a restart) rebuilds it from the new
		// watch's own state, so no swap can leave a stale timer behind. A zero ToolStall (the answer-stop grace's empty watch, an
		// owner's 0) arms nothing.
		if deadline, ok := watch.toolStallNext(); ok {
			toolStallC = after(deadline.Sub(now()))
		}
		watch.clearAcknowledgedPrompt(turn)
		deadline, _, ok := watch.next()
		if _, probe := turn.(toolProber); probe {
			// Prober harnesses need a timer even while no idle deadline applies: the probe suspends the idle kill when a tool process is
			// running, and stops checking often once the harness is idle.
			poll := watch.probeAt
			if poll.IsZero() {
				poll = now().Add(watch.probeDelay(toolProbeSilentPoll))
			}
			if !ok || poll.Before(deadline) {
				deadline, ok = poll, true
			}
		}
		if ok {
			deadlineC = after(deadline.Sub(now()))
		}
	}
	rearm()
	// A journal write failure means this turn's events can no longer be made
	// durable. The harness must not keep running untracked: kill it, drain its
	// events without forwarding them, and still wait for the process so the
	// hello never reports a live harness as gone.
	var journalErr error
	abandon := func(err error) {
		journalErr = err
		c.report("journal write failed; killing harness", fmt.Errorf("%s: journal write failed; killing harness: %w", turnLabel(delivery), err))
		if killer, ok := turn.(interface{ Kill() error }); ok {
			_ = killer.Kill()
		} else {
			_ = turn.Cancel()
		}
	}
	var held *adapter.Event
	eventPrefix := ""
	attempt := 0
	authRetried := false // the one re-delivery a rejected Claude login earns per turn
	warmSettled := false
	forward := func(event adapter.Event) {
		if eventPrefix != "" && event.SourceEventID != "" {
			event.SourceEventID = eventPrefix + event.SourceEventID
		}
		if event.Kind == adapter.EventActivity {
			// Activity rows are journaled and stored for every tool start, so they carry the name and the command overview at the
			// overview cap only: the full command line stays in the watch and goes out only in a tool_stalled report.
			event.Tools = trimToolOverview(event.Tools)
		}
		if event.Kind == adapter.EventUsage && event.Usage != nil && event.Usage.CostCumulative && event.Usage.CostEstimate != nil {
			c.keepAliveNoteCost(delivery.AgentID, *event.Usage.CostEstimate)
		}
		frame := turnEventFrame(delivery.AgentID, delivery.Generation, delivery.TurnID, event)
		switch event.Kind {
		case adapter.EventActivity, adapter.EventUsage, adapter.EventCompaction:
		case adapter.EventNativeSessionStarted:
			// The event carries the directory the harness ran in, canonicalized
			// on the host where it runs; filled here once from the delivery's
			// checkout instead of at every adapter's emit site, so every adapter
			// records it and only OpenCode acts on it.
			if event.NativeSessionCWD == "" {
				event.NativeSessionCWD = canonicalCheckout(delivery.CheckoutPath)
			}
			frame.Type = protocol.NativeSessionStarted
			frame.NativeSessionHandle = event.NativeSessionHandle
			frame.NativeSessionCWD = event.NativeSessionCWD
			frame.NativeSessionRecreated = event.NativeSessionRecreated
			c.keepAliveNativeSessionStarted(delivery.AgentID, event.NativeSessionHandle)
		case adapter.EventFinalAnswer:
			frame.Type = protocol.Answer
			if delivery.Mode == adapter.ModeCorrection {
				frame.AnswerRev = 1
			}
			sum := sha256.Sum256(event.Answer)
			frame.Digest = hex.EncodeToString(sum[:])
			frame.Candidate = string(event.Answer)
			frame.AnswerTool = &answerTool
			// Once the endpoint has accepted this turn's answer, a stdout final answer can only replay it: the harness
			// was told its answer stood and kept emitting on the way out, and the bytes it emits there can differ from
			// the submitted ones (an adapter's argument coercion — pi and opencode both — rewrites the tool call before
			// the endpoint sees it, while the stdout event carries the raw arguments). The recorded candidate stands
			// either way: such a replay never journals and never sends a second answer frame, and only a differing
			// digest is logged, with both digests. Without an endpoint-accepted answer the stdout answer is the only
			// one, and a journal conflict on it stays a fault to kill the harness over.
			c.mu.Lock()
			endpointAnswered, endpointDigest := false, ""
			if info, ok := c.activeTurns[delivery.AgentID]; ok && info.turnID == delivery.TurnID {
				endpointAnswered, endpointDigest = info.endpointAnswered, info.endpointDigest
			}
			c.mu.Unlock()
			if endpointAnswered {
				if frame.Digest != endpointDigest {
					c.expected(fmt.Errorf("%s: the answer the endpoint submitted stands; dropping its stdout replay with different bytes (recorded %s, stdout %s)",
						turnLabel(delivery), endpointDigest, frame.Digest))
				}
				return
			}
			if _, err := c.Journal.RecordAnswer(journalCtx, delivery.TurnID, frame.AnswerRev, frame.Digest, event.Answer, answerTool); err != nil {
				abandon(err)
				return
			}
			// The answer is durable: the answer-stop grace starts here, and
			// whatever the harness does while exiting is no longer a stall of
			// the work itself.
			graceArmed = true
			graceDeadline = now().Add(answerStopGrace)
		default:
			return
		}
		if event.Kind != adapter.EventFinalAnswer {
			payload, err := json.Marshal(event)
			if err == nil {
				err = c.Journal.RecordEvent(journalCtx, delivery.TurnID, event.SourceEventID, string(event.Kind), event.Summary, payload)
			}
			if err != nil {
				abandon(err)
				return
			}
		}
		if err := c.sendCurrent(ctx, frame); err != nil {
			if event.Kind == adapter.EventActivity {
				// Activity is journaled, and completed-tool activity replays after a reconnect; a failed send on a live connection is still a fault.
				c.unsentLive("a turn frame could not be sent to the server", err)
			} else {
				c.unsent(err) // journaled before this send (a native session, usage, compaction, the answer): the reconnect replays it
			}
		}
	}
	probeSeq := 0
	probeOpen := false
	probeID := "probe:" + delivery.TurnID
	probeNonce := fmt.Sprintf("%x", time.Now().UnixNano())
	emitProbe := func(done bool) {
		if journalErr != nil {
			return
		}
		probeSeq++
		forward(adapter.Event{
			Kind:          adapter.EventActivity,
			SourceEventID: fmt.Sprintf("%s:%s:%d", probeID, probeNonce, probeSeq),
			Summary:       "tool probe",
			Tools:         []adapter.ToolEvent{{ID: probeID, Done: done}},
		})
	}
	finishProbe := func() {
		if probeOpen {
			emitProbe(true)
			probeOpen = false
		}
	}
	var exit adapter.ExitInfo
	var retryUntil time.Time // when the wait for a container that is being replaced is over; zero until the first such failure
	coldProcessAlive := false
	for {
		worked := false // the process of this attempt said something: it is not a launcher that started nothing
		coldTerminated := false
		coldContainerID := ""
		coldContainerSeen := false
		coldContainerNeverStarted := false
		events := turn.Events()
	events:
		for {
			var event adapter.Event
			select {
			case e, open := <-events:
				if !open {
					break events
				}
				event = e
				c.logWarmFirstEvent(turn, event)
				c.logColdFirstEvent(turn, event)
				watch.clearFirstEvent()
				worked = worked || event.Kind != adapter.EventProcessExit
				wasBusy := watch.busy
				watch.observe(event.Tools, now())
				if wasBusy && !watch.busy {
					finishProbe()
				}
				if event.Kind == adapter.EventFinalAnswer {
					// The answer is in; whatever the harness does while exiting is
					// no longer a stall of the work itself.
					finishProbe()
					watch = newTurnWatch(TurnLimits{}, now())
				}
				rearm()
			case <-answerAccepted:
				// An answer accepted through the endpoint is journaled: end the
				// idle watchdog the way a stdout answer does, and let the
				// answer-stop grace be the only deadline left. An answer that a
				// stdout event delivered first keeps its own grace deadline.
				if !graceArmed {
					graceArmed = true
					graceDeadline = now().Add(answerStopGrace)
				}
				finishProbe()
				watch = newTurnWatch(TurnLimits{}, now())
				answerAccepted = nil
				rearm()
			case <-toolStallC:
				// A tool call has been open with no events for TurnLimits.ToolStall. It only reports: the turn keeps running, and the idle
				// deadline and the wall-clock cap still bound it. Partial raw output proves life and slides the deadline without starting a
				// new episode; watch.busy stays the probe's (the deadline path above keeps it current), so the report never desynchronises
				// probeOpen and Health's tools-running flag.
				if lo, ok := turn.(interface{ LastOutput() time.Time }); ok {
					wasBusy := watch.busy
					watch.touch(lo.LastOutput())
					if wasBusy && !watch.busy {
						finishProbe()
					}
				}
				if watch.toolStallDue(now()) {
					watch.markToolReported()
					c.reportToolStall(ctx, delivery, watch, now().Sub(watch.last))
				}
				rearm()
				continue
			case <-deadlineC:
				if graceArmed && !graceFired {
					if now().Before(graceDeadline) {
						rearm()
						continue
					}
					// The grace has run out and the harness still has not
					// ended: end the turn for it. No cancel intent and no
					// stall — the work is done; the exit is settled below as
					// answered.
					graceFired = true
					log.Printf("supervisor: agent %s turn %s answered but its harness did not end within %s; ending the turn as answered", delivery.AgentID, delivery.TurnID, answerStopGrace)
					if killer, ok := turn.(interface{ Kill() error }); ok {
						_ = killer.Kill()
					} else {
						_ = turn.Cancel()
					}
					rearm()
					continue
				}
				// Partial streaming output is not an adapter event, but it proves
				// the harness is alive.
				if lo, ok := turn.(interface{ LastOutput() time.Time }); ok {
					wasBusy := watch.busy
					watch.touch(lo.LastOutput())
					if wasBusy && !watch.busy {
						finishProbe()
					}
				}
				// A harness that announces no tool start (OpenCode, Vibe) shows a long command only as a process under it. Probe 30s
				// after its last output and every 30s while a tool runs, backing off to 60s while idle; a change of state becomes a
				// synthetic activity start/finish for probe:<turn_id> so Health knows a tool is running without storing its name.
				if prober, ok := turn.(toolProber); ok && (!now().Before(watch.probeAt) || watch.idleDue(now())) {
					active := prober.ToolProcessSince(watch.last)
					wasBusy := watch.busy
					watch.setBusy(active, now())
					if !wasBusy && active {
						probeOpen = true
						emitProbe(false)
					} else if wasBusy && !active {
						finishProbe()
					}
				}
				watch.clearAcknowledgedPrompt(turn)
				deadline, reason, ok := watch.next()
				if !ok || now().Before(deadline) {
					rearm()
					continue
				}
				stall = reason
				// A limit kill is the watchdog doing its job, not a failure to triage: the local log keeps the whole error. A kill by the
				// turn limit (the wall clock) is normal operation — the server continues the turn once on its own — so it is expected and
				// nothing goes to Sentry; an idle stall is still a degraded state and goes out as a warning.
				switch stall {
				case turnStallFirstEvent:
					// The cold harness emitted no first event within AIMEBU_TURN_FIRST_EVENT: end it, confirm its
					// end (in a container by the launcher's confirmed terminate or by Docker state), and only then
					// report the bounded start failure and possibly retry. A container whose end cannot be confirmed
					// is never replaced by a second harness on the same session.
					c.logColdFailure(turn, "launcher_deadline")
					if containerizedTurn {
						if cs, ok := turn.(interface{ Container() (string, bool) }); ok {
							coldContainerID, coldContainerNeverStarted = cs.Container()
						}
						if !coldContainerNeverStarted && adapter.ValidDockerContainerID(coldContainerID) {
							if state, err := c.containerState(coldContainerID); err == nil && state != "" {
								coldContainerSeen = true
							}
						}
					}
					if containerizedTurn && confirmsEnd {
						if terminator, ok := turn.(interface{ Terminate(time.Duration) bool }); ok {
							coldTerminated = terminator.Terminate(coldTerminateGrace(spec))
						} else if killer, ok := turn.(interface{ Kill() error }); ok {
							_ = killer.Kill()
						} else {
							_ = turn.Cancel()
						}
					} else if killer, ok := turn.(interface{ Kill() error }); ok {
						_ = killer.Kill()
					} else {
						_ = turn.Cancel()
					}
					rearm()
					continue
				case turnStallMax:
					reason := stall.describe(limits)
					c.expected(fmt.Errorf("%s %s; killing harness", turnLabel(delivery), reason))
				case turnStallAck:
					c.degraded("a warm turn never acknowledged its prompt; killing warm process", fmt.Errorf("%s never acknowledged its prompt: %s; killing warm process", turnLabel(delivery), stall.describe(limits)))
					// Close the warm session before killing it, the safe path for a container's launcher (see tryEndWarm): a
					// bare Kill proves nothing about the process inside the container.
					if warm, ok := turn.(*warmTurn); ok {
						_ = warm.Terminate(warmCloseGrace)
					} else if killer, ok := turn.(interface{ Kill() error }); ok {
						_ = killer.Kill()
					} else {
						_ = turn.Cancel()
					}
					continue
				default:
					c.degraded("a turn stalled; killing harness", fmt.Errorf("%s stalled: %s; killing harness", turnLabel(delivery), stall.describe(limits)))
				}
				if killer, ok := turn.(interface{ Kill() error }); ok {
					_ = killer.Kill()
				} else {
					_ = turn.Cancel()
				}
				continue
			}
			if event.Kind == adapter.EventProcessExit || journalErr != nil {
				continue
			}
			if event.Kind == adapter.EventFinalAnswer && emptyAnswer(event.Answer) {
				// An answer with no content cannot be told from a harness cut off mid-turn until its exit is known: hold it.
				held = &event
				continue
			}
			forward(event)
			// An answer that was just journaled armed the answer-stop grace:
			// re-arm the deadline watcher so the grace is what it waits by.
			rearm()
		}
		var err error
		exit, err = turn.Wait()
		if stall != turnStallAck {
			c.logWarmFailure(turn, "ended_before_event")
			c.logColdFailure(turn, "ended_before_event")
		}
		finishProbe()
		if stall == turnStallFirstEvent {
			stall = ""
			endConfirmed := true
			if containerizedTurn {
				endConfirmed = coldEndConfirmed(coldTerminated, exit, coldContainerID, coldContainerNeverStarted, coldContainerSeen, c.containerState)
			}
			if !endConfirmed {
				startErr := fmt.Errorf("%w: its process could not be confirmed ended, so no second process was started on its session", coldFirstEventError(limits.FirstEvent))
				reportErr := fmt.Errorf("%s: harness failed to start: %w", turnLabel(delivery), startErr)
				exit = startFailureExit(startErr, true)
				exit.ProcessAlive = true
				coldProcessAlive = true
				c.reportStartFailureCategory(startFailureCategory(startErr, exit), reportErr)
			} else if c.stoppedWhileWaiting(delivery.AgentID) {
				exit = adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
			} else if !exit.TerminalEvent && journalErr == nil {
				startErr := coldFirstEventError(limits.FirstEvent)
				var next adapter.Turn
				if firstEventRetryable && restarts.cold != nil && !worked {
					if firstEventRetryUntil.IsZero() {
						firstEventRetryUntil = time.Now().Add(startRetryLimit)
						log.Printf("agent %s turn %s: the harness start failed with a transient state (%s); the start is retried for up to %v",
							delivery.AgentID, delivery.TurnID, adapter.SanitizeStderr(startErr.Error()), startRetryLimit)
					}
					for time.Now().Before(firstEventRetryUntil) {
						if c.startRetryBackoff != nil {
							c.startRetryBackoff()
						}
						stopped, gone := c.startRetryWait(ctx, delivery.AgentID, firstEventPause)
						if stopped {
							exit = adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
							startErr = nil
							break
						}
						if gone || c.pendingTurnInterrupt(delivery.AgentID, delivery.TurnID) != nil {
							break
						}
						if firstEventPause *= 2; firstEventPause > startRetryMax {
							firstEventPause = startRetryMax
						}
						var startErrAgain error
						next, startErrAgain = restarts.cold()
						if startErrAgain == nil && next != nil {
							break
						}
						if errors.Is(startErrAgain, errStoppedWhileWaiting) {
							exit = adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
							startErr = nil
							break
						}
						if startErrAgain == nil {
							startErrAgain = startErr
						}
						startErr = startErrAgain
						if !startFailureTransient(startErrAgain) {
							break
						}
					}
				}
				if startErr != nil && next == nil {
					reportErr := fmt.Errorf("%s: harness failed to start: %w", turnLabel(delivery), startErr)
					exit = startFailureExit(startErr, true)
					c.reportStartFailureCategory(startFailureCategory(startErr, exit), reportErr)
				}
				if next != nil {
					attempt++
					eventPrefix = fmt.Sprintf("retry%d:", attempt)
					turn = next
					warmSettled = false
					firstEventRetryable = coldRetryable(turn)
					c.recordTurnProcess(journalCtx, delivery.TurnID, turn)
					c.mu.Lock()
					c.running[delivery.AgentID] = turn
					stopNow := c.stopping || c.desired[delivery.AgentID].Desired == "stopped"
					c.mu.Unlock()
					if stopNow {
						_ = turn.Cancel()
					} else {
						c.signalTurnInterrupt(delivery.AgentID, delivery.TurnID, turn)
					}
					watch = newTurnWatch(limits, now())
					armColdFirstEvent(watch, turn)
					rearm()
					continue
				}
			}
		}
		if err != nil {
			c.report("waiting for a turn failed", fmt.Errorf("%s: %w", turnLabel(delivery), err))
		}
		if stall == turnStallAck && graceArmed {
			// The answer arrived before the kill took effect (or while it did): the answer-stop grace is the only
			// deadline left, and the answered turn settles as it always does, never in a second cold process.
			stall = ""
		}
		if stall == turnStallAck && restarts.cold != nil && journalErr == nil && held == nil {
			// The warm CLI never repeated this turn's prompt: settle its process and run the same turn cold once it
			// is confirmed gone. A second process must never start on its session (see errWarmUnconfirmed).
			c.logWarmFailure(turn, "warm_ack_timeout")
			exit.ProcessAlive = c.warmTurnEnded(turn, exit)
			warmSettled = true
			if c.stoppedWhileWaiting(delivery.AgentID) {
				stall = ""
				exit = adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
				break
			}
			if c.pendingTurnInterrupt(delivery.AgentID, delivery.TurnID) != nil {
				stall = ""
				break
			}
			if !warmTurnConfirmedGone(turn) {
				reason := adapter.SanitizeStderr(fmt.Sprintf("%s: the warm harness did not acknowledge its prompt and its process could not be confirmed ended, so no second process was started on its session: %v", turnLabel(delivery), errWarmUnconfirmed))
				stall = ""
				exit = adapter.ExitInfo{ExitCode: 1, ErrorEvent: reason, StderrTail: reason}
				break
			}
			next, startErr := restarts.cold()
			if startErr != nil {
				stall = ""
				if errors.Is(startErr, errStoppedWhileWaiting) {
					exit = adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
					break
				}
				// The cold attempt failed inside its own start: report it as a classified start failure, never as
				// an idle stall (a cold turn with no first event is bounded by AIMEBU_TURN_FIRST_EVENT).
				reportErr := fmt.Errorf("%s: the warm harness did not acknowledge its prompt and the turn could not be started cold: %w", turnLabel(delivery), startErr)
				exit = startFailureExit(reportErr, true)
				c.reportStartFailureCategory(startFailureCategory(startErr, exit), reportErr)
				break
			}
			attempt++
			eventPrefix = fmt.Sprintf("retry%d:", attempt)
			turn = next
			warmSettled = false
			stall = ""
			firstEventRetryable = coldRetryable(turn)
			c.recordTurnProcess(journalCtx, delivery.TurnID, turn)
			c.mu.Lock()
			c.running[delivery.AgentID] = turn
			stopNow := c.stopping || c.desired[delivery.AgentID].Desired == "stopped"
			c.mu.Unlock()
			if stopNow {
				_ = turn.Cancel()
			} else {
				c.signalTurnInterrupt(delivery.AgentID, delivery.TurnID, turn)
			}
			watch = newTurnWatch(limits, now())
			watch.expectPromptAck(turn, now())
			armColdFirstEvent(watch, turn)
			rearm()
			continue
		}
		if restarts.auth != nil && restarts.cred.ok && restarts.cred.stamp != "" && claudeAuthRetryWanted(delivery, spec, exit, authRetried) &&
			stall == "" && journalErr == nil && held == nil {
			next, retryExit := c.authRetryTurn(ctx, delivery, spec, turn, exit, restarts, &warmSettled, now, after)
			if next == nil {
				exit = retryExit
				break
			}
			exit = retryExit
			authRetried = true
			attempt++
			eventPrefix = fmt.Sprintf("retry%d:", attempt)
			turn = next
			warmSettled = false
			firstEventRetryable = coldRetryable(turn)
			c.recordTurnProcess(journalCtx, delivery.TurnID, turn)
			c.mu.Lock()
			c.running[delivery.AgentID] = turn
			stopNow := c.stopping || c.desired[delivery.AgentID].Desired == "stopped"
			c.mu.Unlock()
			if stopNow {
				_ = turn.Cancel()
			} else {
				c.signalTurnInterrupt(delivery.AgentID, delivery.TurnID, turn)
			}
			c.degraded("a claude turn's login was rotated under it; the turn is re-delivered once", fmt.Errorf("%s ended on a rejected Claude login; a newer login reached the credentials file, so the same turn is re-delivered once on the same session", turnLabel(delivery)))
			watch = newTurnWatch(limits, now())
			watch.expectPromptAck(turn, now())
			armColdFirstEvent(watch, turn)
			rearm()
			continue
		}
		if restarts.restart == nil || worked || held != nil || stall != "" || journalErr != nil || !containerBeingReplaced(exit) {
			break
		}
		next, again := c.containerRestart(ctx, delivery, turn, exit, restarts.restart, &retryUntil)
		if next == nil {
			break
		}
		turn = next
		if !again {
			exit, _ = turn.Wait()
			break
		}
		// The attempt that runs now is a new process: its own identity is what the journal must carry.
		c.recordTurnProcess(journalCtx, delivery.TurnID, turn)
		firstEventRetryable = coldRetryable(turn)
		watch = newTurnWatch(limits, now())
		armColdFirstEvent(watch, turn)
		rearm()
	}
	// A turn the supervisor ended on purpose without the agent being stopped (the owner's restart of the local supervisor, or the server's
	// turn interrupt) is reported interrupted, not cancelled. An answer that arrived first wins, and so does a stop of the agent.
	interruptReason := ""
	// The answer-stop grace fired and the harness still would not end: the
	// turn is answered, not interrupted and not cancelled. Its own exit code
	// belongs to the kill, not to the work; the evidence names the grace.
	if graceFired && !exit.TerminalEvent {
		exit.TerminalEvent = true
		exit.CancelIntent = false
		exit.ExitCode = 0
		exit.ErrorEvent = fmt.Sprintf("the harness did not end within %s after its final answer; the supervisor ended the turn as answered", answerStopGrace)
	}
	if requested, ours := c.settleTurnInterrupt(delivery, turn, exit); requested && ours {
		interruptReason = turnInterruptedOnRequest
	}
	defer c.forgetTurnInterrupt(delivery.AgentID, delivery.TurnID)
	if c.restartInterrupted.Load() && exit.CancelIntent {
		interruptReason = "local supervisor restarted by owner"
	}
	if held != nil {
		// The harness ended its turn with an empty answer. If its process was also cut off (killed, container stopped), the turn
		// was interrupted, not answered badly: the empty answer is dropped (a clean exit 0 is the harness's own empty reply). Otherwise it goes to the server as it always did.
		probe := exit
		probe.TerminalEvent = false
		if interruptReason != "" && delivery.Mode == adapter.ModeNormal {
			exit.TerminalEvent = false
		} else if _, cut := interruptedReason(probe); cut && exit.ExitCode != 0 && stall == "" && journalErr == nil {
			exit.TerminalEvent = false
		} else if journalErr == nil {
			forward(*held)
		}
	}
	if interruptReason != "" && !exit.TerminalEvent && delivery.Mode == adapter.ModeNormal {
		exit.CancelIntent = false
		exit.Interrupted = true
		exit.ErrorEvent = interruptReason
		if exit.ExitCode == 0 {
			exit.ExitCode = 130
		}
	}
	if stall != "" && !exit.TerminalEvent {
		// Our own kill is not an owner cancel: leave CancelIntent false so the
		// server settles it as a failed exit (notes unknown, recovery item)
		// rather than a deliberate stop, and carry the reason as evidence.
		reason := stall.describe(limits)
		exit.CancelIntent = false
		if exit.ExitCode == 0 {
			exit.ExitCode = 124
		}
		exit.ErrorEvent = reason
		exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\n" + reason)
		// Marked, not sniffed out of the evidence text: the server continues a
		// limit kill once on its own, and must not confuse one with a crash.
		exit.LimitStall = true
		// What the killed turn left behind: whoever continues it sees at once whether its work was committed.
		if state := workTreeState(journalCtx, delivery.CheckoutPath); state != "" {
			exit.WorkTree = state
			exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\nwork tree at the kill: " + state)
		}
	}
	if exit.WorkTree == "" && !exit.TerminalEvent && adapter.ContextOverflow(exit.ErrorEvent, exit.ErrorSummary, exit.StderrTail) {
		// A session that outgrew its context restarts fresh: its handoff note names the last commit, so the checkout is described here.
		if state := workTreeState(journalCtx, delivery.CheckoutPath); state != "" {
			exit.WorkTree = state
		}
	}
	if reason, cut := interruptedReason(exit); cut && stall == "" && journalErr == nil && delivery.Mode == adapter.ModeNormal {
		// Marked, not sniffed out of the evidence text: the server continues an interrupted turn once on its own, and must not
		// confuse one with a failure the harness explained.
		exit.Interrupted = true
		exit.ErrorEvent = reason
		exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\n" + reason)
	}
	if stall == "" && journalErr == nil && delivery.Mode == adapter.ModeNormal && resourceExhaustion(exit) {
		exit.ResourceExhausted = true
	}
	if journalErr != nil {
		// Like a stall, this kill is ours rather than an owner cancel. Events
		// after the failure, including any final answer, never reached the
		// server, so the exit cannot count as terminal either.
		reason := adapter.SanitizeStderr("supervisor journal write failed: " + journalErr.Error())
		exit.TerminalEvent, exit.CancelIntent = false, false
		if exit.ExitCode == 0 {
			exit.ExitCode = 1
		}
		exit.ErrorEvent = reason
		exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\n" + reason)
	}
	if err := c.writeExitWithRetries(journalCtx, delivery.TurnID, exit); err != nil {
		// A row that is no longer running was settled by someone else (a drain timeout, a dead-turn settle, a refused-exit settle): the
		// journal already carries an exit and nothing is lost, so end quietly instead of reporting a failure or holding an exit no retry
		// can write.
		settled := errors.Is(err, sql.ErrNoRows)
		if !settled {
			c.report("the exit info of a turn could not be recorded", err)
			c.holdUnrecordedExit(delivery, exit)
		}
		unrecorded := exit
		if !warmSettled {
			unrecorded.ProcessAlive = c.warmTurnEnded(turn, adapter.ExitInfo{}) || coldProcessAlive
		}
		c.conversationTurnEnd(delivery.TurnID, unrecorded)
		c.keepAliveTurnEnded(delivery.AgentID, adapter.ExitInfo{})
		release()
		c.sendDeferredStopAck(ctx, delivery.AgentID)
		return
	}
	// The process is durably finished before the server sees this frame. A warm process is settled (kept idle or ended) first, so that the
	// delivery admitted next finds it in the pool or finds it gone; then local admission is freed so an immediate follow-up delivery is not
	// rejected.
	if !warmSettled {
		exit.ProcessAlive = c.warmTurnEnded(turn, exit) || coldProcessAlive // a kept warm process, or an unconfirmed cold one, outlives its turn: the server is told the turn finished, not that a process exited
	}
	// The conversation log says how the turn ended only now: whether its process was kept warm is known once the pool has settled it.
	c.conversationTurnEnd(delivery.TurnID, exit)
	// The turn-finished frame refreshes the agent card. Publish the settled
	// process state first so that refresh sees its idle warm process immediately.
	if _, warmTurn := turn.(*warmTurn); warmTurn {
		if err := c.sendWarmReport(ctx); err != nil {
			c.unsent(err) // the warm state is sent whole again when the connection returns
		}
	}
	if delivery.Mode == adapter.ModeNormal {
		c.keepAliveTurnEnded(delivery.AgentID, exit)
	}
	release()
	c.sendDeferredStopAck(ctx, delivery.AgentID)
	if c.processSink != nil {
		c.processSink(delivery.TurnID, exit)
	}
	if err := c.sendCurrent(ctx, protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: delivery.AgentID, Generation: delivery.Generation, TurnID: delivery.TurnID, Exit: &exit}); err != nil {
		c.unsent(err) // journaled (RecordExitInfo) before this send: the reconnect replays it
	}
}

func (c *Client) sendDeferredStopAck(ctx context.Context, agentID string) {
	c.mu.Lock()
	ack, pending := c.pendingStopAck[agentID]
	delete(c.pendingStopAck, agentID)
	item, ok := c.desired[agentID]
	stopped := (!ok || item.Desired == "stopped") && c.running[agentID] == nil
	c.mu.Unlock()
	if stopped {
		reason := "the agent was stopped"
		if !ok {
			reason = omittedWarmEndReason
		}
		if !c.stopWarm(agentID, reason) {
			// A process of the agent is not confirmed gone: the ack and the key's drop wait for it, and it is tried again.
			c.mu.Lock()
			if pending {
				c.pendingStopAck[agentID] = ack
			}
			c.mu.Unlock()
			c.stopWarmUntilGone(agentID, func() { c.sendDeferredStopAck(ctx, agentID) })
			return
		}
		c.forgetAgentKey(agentID)
	}
	if pending {
		if err := c.sendCurrent(ctx, ack); err != nil {
			c.report("a stop acknowledgement after a process exit failed", fmt.Errorf("agent %s stop ack after process exit: %w", agentID, err))
		}
	}
}

// writeExitWithRetries writes a turn's exit to the journal, retrying a failed write with a short bounded backoff: a momentary failure (a busy
// database, a full disk during a rotation) must not lose the exit. When every retry fails, the error goes back to the caller, which reports it
// and holds the exit for the background retry (holdUnrecordedExit) so the row is written as soon as the journal takes writes again.
func (c *Client) writeExitWithRetries(ctx context.Context, turnID string, exit adapter.ExitInfo) error {
	write := c.exitWrite()
	err := write(ctx, turnID, exit)
	// An ErrNoRows row is settled (a drain timeout, a dead-turn settle, a refused-exit settle wrote its exit); no retry changes that.
	for attempt := 1; err != nil && !errors.Is(err, sql.ErrNoRows) && attempt < exitWriteAttempts; attempt++ {
		time.Sleep(exitWriteBackoff * time.Duration(attempt))
		err = write(ctx, turnID, exit)
	}
	return err
}

// holdUnrecordedExit keeps an exit whose journal write kept failing in memory: a background retry writes the row (and then reports the frame
// to the server, like the ordinary path would) for as long as this process runs, and retireOwes counts the held exit, so an instance holding
// one does not retire as if the journal were settled.
func (c *Client) holdUnrecordedExit(delivery protocol.Delivery, exit adapter.ExitInfo) {
	record := unrecordedExit{agentID: delivery.AgentID, generation: delivery.Generation, turnID: delivery.TurnID, exit: exit}
	retryEvery := unrecordedRetryEvery // captured here: tests shorten the variable, and the goroutine must not race with the next one writing it
	c.mu.Lock()
	c.unrecordedExits[delivery.TurnID] = record
	stop := c.unrecordedStop
	c.mu.Unlock()
	telemetry.Go(context.Background(), func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(retryEvery):
			}
			if writeErr := c.exitWrite()(context.Background(), record.turnID, record.exit); writeErr != nil {
				if errors.Is(writeErr, sql.ErrNoRows) {
					// The row was settled while the exit was held (a drain timeout, a dead-turn settle): the journal already carries an
					// exit, so stop retrying and let the instance retire.
					c.mu.Lock()
					delete(c.unrecordedExits, record.turnID)
					c.mu.Unlock()
					return
				}
				continue
			}
			c.mu.Lock()
			_, held := c.unrecordedExits[record.turnID]
			delete(c.unrecordedExits, record.turnID)
			c.mu.Unlock()
			if !held {
				return
			}
			c.reportLocal(fmt.Errorf("the exit of turn %s was recorded after earlier journal write failures", record.turnID))
			if frameErr := c.sendCurrent(context.Background(), protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: record.agentID, Generation: record.generation, TurnID: record.turnID, Exit: &record.exit}); frameErr != nil {
				c.unsent(frameErr) // journaled before this send: the reconnect replays it
			}
			return
		}
	})
}

// exitWrite is the journal write a turn's exit goes through, read under mu so a test can replace it while the client runs.
func (c *Client) exitWrite() func(ctx context.Context, turnID string, exit adapter.ExitInfo) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.recordExit
}

// supervisorLostExit is the exit a supervisor records for a turn it cannot wait for any longer: the same ending a drain instance writes for a
// turn whose holder died (EndDeadTurns), so the server treats the turn as lost by the supervisor that ran it.
func supervisorLostExit() adapter.ExitInfo {
	return adapter.ExitInfo{ExitCode: -1, ErrorEvent: "supervisor_lost", ErrorSummary: "the supervisor that ran this turn died"}
}

// settleDrainTimeout ends turns a drain could not wait for. After the kill and a short grace for each turn goroutine's own exit,
// it settles only legacy rows and identified rows whose process is proved gone. An unverified identified row stays running so the
// successor can check its process identity and end the orphan. Whichever exit write lands first wins.
func (c *Client) settleDrainTimeout() {
	c.mu.Lock()
	turns := make([]adapter.Turn, 0, len(c.running))
	ids := make([]string, 0, len(c.active))
	for _, turn := range c.running {
		turns = append(turns, turn)
	}
	for _, turnID := range c.active {
		ids = append(ids, turnID)
	}
	c.mu.Unlock()
	if len(turns) == 0 && len(ids) == 0 {
		return
	}
	for _, turn := range turns {
		if killer, ok := turn.(interface{ Kill() error }); ok {
			_ = killer.Kill()
		} else {
			_ = turn.Cancel()
		}
	}
	time.Sleep(drainSettleGrace)
	settleCtx, cancel := context.WithTimeout(context.Background(), drainSettleWriteTimeout)
	defer cancel()
	processes, err := c.Journal.RunningTurnProcesses(settleCtx)
	if err != nil {
		// The identity read failed, so nothing says which rows are identified. Every row stays running and a later drain settles it
		// (EndDeadTurns checks the identity, and the successor signals a surviving process group); writing lost exits here would let
		// a live orphan run on while its agent is sent new work in the same checkout.
		c.report("running turns at the end of the drain could not be checked", err)
		return
	}
	byID := make(map[string]TurnProcess, len(processes))
	for _, process := range processes {
		byID[process.TurnID] = process
	}
	for _, turnID := range ids {
		process, exists := byID[turnID]
		if !exists {
			continue // the turn goroutine journaled its exit during the grace
		}
		if process.Pid > 0 && process.Pgid > 0 && process.Start != "" {
			state, start := c.processState(process.Pid)
			if state != StartGone && !(state == StartKnown && start != process.Start) {
				continue // its process may still be alive; leave it to the successor
			}
		}
		if err := c.exitWrite()(settleCtx, turnID, supervisorLostExit()); err != nil && !errors.Is(err, sql.ErrNoRows) {
			c.report("a turn running at the end of the drain could not be settled", err)
		}
	}
}

// StopAcceptingAndDrain rejects new deliveries, interrupts active turns, and
// waits for their journal writes to finish before the caller closes the journal.
func (c *Client) StopAcceptingAndDrain(ctx context.Context) error {
	c.shutdownRequested.Store(true)
	c.mu.Lock()
	c.stopping = true
	turns := make([]adapter.Turn, 0, len(c.running))
	for _, turn := range c.running {
		turns = append(turns, turn)
	}
	for agentID := range c.turnInterrupts {
		c.clearTurnInterrupt(agentID) // a shutdown does not wait for an interrupted turn's unconfirmed end
	}
	c.mu.Unlock()
	c.shutdownWarm()
	for _, turn := range turns {
		if err := turn.Cancel(); err != nil {
			c.report("a turn could not be cancelled on shutdown", err)
		}
	}
	// A long command that runs without this process (its own session, log writer and exit marker) is left to the replacement, which
	// adopts it from the journal; this process only lets go of it.
	c.detachCommands()
	if c.restartInterrupted.Load() {
		runner := c.runner()
		runner.mu.Lock()
		jobs := make([]string, 0, len(runner.jobs))
		for id := range runner.jobs {
			jobs = append(jobs, id)
		}
		runner.mu.Unlock()
		// A replacement does not wait for a command it cannot leave behind (one whose output passes through this process, as a Docker
		// launcher's does): it is ended, and its end (exit code -1, reason supervisor_replaced) wakes its agent, which can run it again.
		for _, id := range jobs {
			go c.commandReplace(id)
		}
	}
	done := make(chan struct{})
	telemetry.Go(ctx, func() {
		c.turns.Wait()
		if c.restartInterrupted.Load() {
			ticker := time.NewTicker(50 * time.Millisecond)
			defer ticker.Stop()
			for c.hasRetireBlockingWork() {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
				}
			}
		}
		close(done)
	})
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		c.settleDrainTimeout()
		c.mu.Lock()
		remaining := make([]string, 0, len(c.active))
		for agentID, turnID := range c.active {
			remaining = append(remaining, agentID+"/"+turnID)
		}
		c.mu.Unlock()
		sort.Strings(remaining)
		return fmt.Errorf("supervisor drain timed out with turns %s: %w", strings.Join(remaining, ", "), ctx.Err())
	}
}

func controlAck(frame protocol.Frame) protocol.Frame {
	return protocol.Frame{V: protocol.Version, Type: protocol.Ack, AgentID: frame.AgentID, Generation: frame.Generation, Level: "control", Ref: fmt.Sprint(frame.DesiredRev)}
}

// handleControl returns true when the stop ack must wait for process exit.
func (c *Client) handleControl(frame protocol.Frame) bool {
	c.mu.Lock()
	old, exists := c.desired[frame.AgentID]
	if !exists {
		if tombstone, gone := c.desiredTombstones[frame.AgentID]; gone && (frame.Generation < tombstone.Generation ||
			(frame.Generation == tombstone.Generation && frame.DesiredRev <= tombstone.DesiredRev)) {
			c.mu.Unlock()
			return false
		}
	}
	if exists && (frame.Generation < old.Generation || (frame.Generation == old.Generation &&
		(frame.DesiredRev < old.DesiredRev || (frame.DesiredRev == old.DesiredRev && frame.DesiredState != old.Desired)))) {
		c.mu.Unlock()
		return false
	}
	c.desired[frame.AgentID] = protocol.DesiredAgent{AgentID: frame.AgentID, Generation: frame.Generation, Desired: frame.DesiredState, DesiredRev: frame.DesiredRev}
	delete(c.desiredTombstones, frame.AgentID)
	turn := c.running[frame.AgentID]
	turnID := c.active[frame.AgentID]
	if frame.DesiredState == "stopped" {
		c.clearTurnInterrupt(frame.AgentID) // a stop wins over a turn interrupt: the exit is the stop's cancel
	}
	deferAck := frame.DesiredState == "stopped" && turn != nil
	if deferAck {
		if c.pendingStopAck == nil {
			c.pendingStopAck = make(map[string]protocol.Frame)
		}
		c.pendingStopAck[frame.AgentID] = controlAck(frame)
	} else {
		delete(c.pendingStopAck, frame.AgentID)
	}
	c.mu.Unlock()
	if frame.DesiredState == "stopped" {
		c.clearWarmRefusal(frame.AgentID)
		c.killAgentCommands(frame.AgentID)
	}
	if frame.DesiredState == "stopped" && turn == nil {
		// A warm process is ended and reaped before the ack and before the key goes: nothing is left holding either. If it is not confirmed
		// gone, the ack and the key wait for it and it is tried again.
		if c.stopWarm(frame.AgentID, "the agent was stopped") {
			c.forgetAgentKey(frame.AgentID)
		} else {
			c.mu.Lock()
			if c.pendingStopAck == nil {
				c.pendingStopAck = make(map[string]protocol.Frame)
			}
			c.pendingStopAck[frame.AgentID] = controlAck(frame)
			c.mu.Unlock()
			c.stopWarmUntilGone(frame.AgentID, func() { c.sendDeferredStopAck(context.Background(), frame.AgentID) })
			return true
		}
	}
	if frame.DesiredState == "stopped" && turn != nil {
		_ = turn.Cancel()
		time.AfterFunc(30*time.Second, func() {
			c.mu.Lock()
			stillRunning := c.active[frame.AgentID] == turnID
			c.mu.Unlock()
			if stillRunning {
				if killer, ok := turn.(interface{ Kill() error }); ok {
					_ = killer.Kill()
				} else {
					_ = turn.Cancel()
				}
			}
		})
	}
	if frame.DesiredState == "not_accepting" && turn == nil {
		// A pause ends the agent's already-idle warm process at once, the way a stop does and docs/supervisor.md
		// promises for a pause; its key, deferred acknowledgement and keep-alive pings stay untouched, so the agent
		// resumes without a handover. A process that is running a turn is left alone: warmKeepable no longer sees the
		// agent active, so the process ends when that turn ends. The state is rechecked under the slot lock, so a
		// delivery that admitted in between is not cut: an entry that is busy by then ends with its own turn.
		c.pauseWarmIdle(frame.AgentID, "the agent was paused")
	}
	return deferAck
}

// pauseWarmIdle ends one agent's idle warm process, and nothing else of its: only the entry that sits in the slot's
// idle seat now, under the slot's lock. A slot whose process is running a turn is left to that turn's end, and an
// empty or absent slot is nothing to do.
func (c *Client) pauseWarmIdle(agentID, reason string) {
	c.mu.Lock()
	pool := c.warmPool
	c.mu.Unlock()
	if pool == nil {
		return
	}
	pool.mu.Lock()
	slot := pool.slots[agentID]
	pool.mu.Unlock()
	if slot == nil {
		return
	}
	slot.mu.Lock()
	defer slot.mu.Unlock()
	if slot.busy != nil || slot.idle == nil {
		return
	}
	c.finish(slot, slot.takeIdle(), reason, warmCloseGrace)
}

// handleServerError is what an error frame from the server gets. The refusals the server classifies (a stale generation, a turn already terminal in
// another state, a conflict, a forbidden, a worktree gone or an invalid transition) are the protocol working: logged only. Any other code is a failure on the server's side of
// the frame, reported to Sentry by its code (the frame's message is the server's own text and stays in the local log).
func (c *Client) handleServerError(frame protocol.Frame) {
	c.reportLocal(fmt.Errorf("server %s: %s", frame.Code, frame.Message))
	switch frame.Code {
	case "stale_generation", "stale_rev", "conflict", "forbidden", "invalid_transition", "already_terminal", "worktree_gone":
		return
	}
	if frame.Code == "unauthorized" && c.agentStopped(frame.AgentID) {
		return // a late frame (an ack) for an agent this supervisor already stopped: the server refuses it, as expected
	}
	telemetry.ReportCause(context.Background(), "supervisor", serverFrameCause(frame))
}

// serverFrameCause is the fixed phrase an error frame from the server is reported under. The frame's code alone lumps unrelated server failures into one
// Sentry issue (the server's store failures answered every refused frame with the same invalid_request code during its 2026-12-11 database trouble), so a
// known shape of the message narrows the class. The classes are fixed words; the message itself, its ids and its paths are never sent
// (telemetry.ReportCause), and a message that matches no shape reports under the code alone.
var serverFrameCauseShapes = []struct {
	match string
	class string
}{
	{"database disk image is malformed", "database"},
	{"database is locked", "database"},
	{"database table is locked", "database"},
	{"disk I/O error", "database"},
}

func serverFrameCause(frame protocol.Frame) string {
	cause := "server error frame: " + frame.Code
	for _, shape := range serverFrameCauseShapes {
		if strings.Contains(frame.Message, shape.match) {
			return cause + ": " + shape.class
		}
	}
	return cause
}

// settleRefusedExit is what a refusal that says the turn is over gets: for stale_generation the server has already decided that turn on a newer
// generation of the agent (it lost the turn, or settled it from a newer instance's hello); for already_terminal the server's turn is already terminal in the
// other state (the journal says exited where the server holds killed, or the reverse). Either way the late exit report has nowhere to go and
// resending it would keep the journal open forever (the endless drain loop of A13-13). The exit is marked settled in the journal and never sent
// again. The Error frame does not say which frame it answers, so the settle is the journal's to bound: only an exited, unacknowledged row of that
// agent and turn matches, and a turn with none (a live turn whose activity frame was refused) is left alone, with no error for the read loop.
// Only the code is matched, never the message text: the server's refusal paths send different texts. Everything else keeps the exit journaled,
// as today; in particular a plain invalid_transition (an out-of-order frame the server refuses while the turn may still be running) settles
// nothing, so an older server that answers the terminal mismatch with invalid_transition alone leaves the exit journaled.
func (c *Client) settleRefusedExit(ctx context.Context, frame protocol.Frame) {
	if frame.AgentID == "" || frame.TurnID == "" {
		return
	}
	switch frame.Code {
	case "stale_generation", "already_terminal":
	default:
		return
	}
	generation, settled, err := c.Journal.SettleRefusedExit(ctx, frame.AgentID, frame.TurnID)
	if err != nil {
		c.report("a refused exit could not be settled", fmt.Errorf("agent %s turn %s: %w", frame.AgentID, frame.TurnID, err))
		return
	}
	if !settled {
		return
	}
	key := frame.AgentID + "/" + frame.TurnID
	c.mu.Lock()
	once := !c.refusedSettled[key]
	if once {
		if c.refusedSettled == nil {
			c.refusedSettled = make(map[string]bool)
		}
		c.refusedSettled[key] = true
	}
	c.mu.Unlock()
	if once {
		log.Printf("supervisor: agent %s turn %s generation %d: the server refused the late exit with %s; dropping it", frame.AgentID, frame.TurnID, generation, frame.Code)
	}
}

// agentStopped says whether the supervisor has an agent on record that is no longer desired active.
func (c *Client) agentStopped(agentID string) bool {
	if agentID == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	item, ok := c.desired[agentID]
	return !ok || item.Desired != "active"
}

// turnLabel formats the agent and turn a delivery's failure lines name, with the delivery's project in brackets when the
// server sent one (Delivery.ProjectSlug): "agent <id> turn <id> (project <slug>)". A delivery without a slug — an older
// server's — keeps the plain form, so a legacy line looks exactly as it did.
func turnLabel(delivery protocol.Delivery) string {
	if delivery.ProjectSlug == "" {
		return fmt.Sprintf("agent %s turn %s", delivery.AgentID, delivery.TurnID)
	}
	return fmt.Sprintf("agent %s turn %s (project %s)", delivery.AgentID, delivery.TurnID, delivery.ProjectSlug)
}

// report says what went wrong: to the local log (OnError), with the whole error, and, while telemetry is on, to Sentry, once per cause, with `cause` alone: a fixed
// phrase of the call site's. The error behind it can carry a harness's own output, a path or a name, and stays in the local log. It is the one place the supervisor's
// own failures go through, so a failed journal write, a stalled turn or a harness that would not start no longer end in a line on stderr that nobody reads.
// An error the detection classified as an environment condition (adapter.ErrDockerUnavailable, a Docker daemon that is not running) is not a
// defect, so it is only logged, the same way the classified server refusals above are skipped: by the error kind, never by matching message text.
func (c *Client) report(cause string, err error) {
	if err == nil {
		return
	}
	c.reportLocal(err)
	if errors.Is(err, adapter.ErrDockerUnavailable) {
		return
	}
	telemetry.ReportCause(context.Background(), "supervisor", cause)
}

// reportStartFailureCategory dispatches a classified start failure after computing its exit: the local log gets the
// whole error once, a confirmed Docker-down failure and a stored session whose compaction refused because nothing is
// left to compact stay local-only before any level dispatch, and telemetry gets only the category-qualified fixed
// cause and the validated cause_category tag. Warnings are the categories the system recovers from or an environment
// condition; every other category is an error.
func (c *Client) reportStartFailureCategory(category StartFailureCategory, err error) {
	if err == nil {
		return
	}
	c.reportLocal(err)
	// A confirmed Docker-down failure stays local-only before any dispatch, and so does a stored session whose
	// compaction refused because nothing is left to compact: the refusal is structural, not a defect, so telemetry
	// gets nothing and only the local log keeps the whole error.
	if errors.Is(err, adapter.ErrDockerUnavailable) || category == StartFailureDockerUnavailable ||
		errors.Is(err, adapter.ErrSessionUncompactable) {
		return
	}
	if !category.Valid() {
		category = StartFailureUnknown
	}
	cause := "harness failed to start: " + string(category)
	tags := map[string]string{"cause_category": string(category)}
	if category.warning() {
		telemetry.WarnCauseWithTags(context.Background(), "supervisor", cause, tags)
		return
	}
	telemetry.ReportCauseWithTags(context.Background(), "supervisor", cause, tags)
}

// degraded is report for what the supervisor recovers from by itself (a turn that falls back to cold, a warm process that ended on its own): a warning.
func (c *Client) degraded(cause string, err error) {
	if err == nil {
		return
	}
	c.reportLocal(err)
	if errors.Is(err, adapter.ErrDockerUnavailable) {
		return // confirmed Docker-down has local-only precedence over every dispatch path, warnings included
	}
	telemetry.WarnCause(context.Background(), "supervisor", cause)
}

// expected is report for an outcome of normal operation, not a defect (a turn the watchdog ends at the turn limit, a delivery that waits out a
// warm process's quarantine): the local log keeps it and nothing goes to Sentry. The outcome is one the system anticipates and recovers from
// by design, so a report would only be noise to triage; a defect keeps going through report or degraded. The call, not a filter on text, is
// what keeps it out of telemetry.
func (c *Client) expected(err error) {
	if err == nil {
		return
	}
	c.reportLocal(err)
}

// reportLocal is for a failure that has its own, classified Sentry report (a warm-process refusal, an error frame from the server): the local log only.
func (c *Client) reportLocal(err error) {
	if c.OnError == nil {
		return
	}
	if errors.Is(err, errMachineDisconnected) {
		if c.disconnectedDrops.Add(1) != 1 {
			return
		}
		err = fmt.Errorf("%w; further sends are counted until it is back (reconnecting every %s)", err, c.reconnectDelay())
	}
	c.OnError(err)
}

// logDisconnectedDrops sums up, once the connection is back, the sends that failed for want of one.
func (c *Client) logDisconnectedDrops() {
	if dropped := c.disconnectedDrops.Swap(0); dropped > 1 && c.OnError != nil {
		c.OnError(fmt.Errorf("machine socket reconnected: %d sends failed while it was disconnected (reconnecting every %s)", dropped, c.reconnectDelay()))
	}
}

// reconnectDelay is the wait between two connection attempts.
func (c *Client) reconnectDelay() time.Duration {
	if c.ReconnectDelay > 0 {
		return c.ReconnectDelay
	}
	return time.Second
}

// helloRefusalError is the server's refusal of the hello by policy (its Error
// frame), carrying the frame's code and message.
type helloRefusalError struct{ code, message string }

func (e helloRefusalError) Error() string { return "hello refused: " + e.code + ": " + e.message }

// refusalBackoffCap is the longest wait between hello retries after the server
// refused the connection by policy (remote machines disabled): 1 s doubling to
// 60 s, so a refused supervisor does not knock every second for hours.
const refusalBackoffCap = 60 * time.Second

// helloRefusalBackoff is the wait before the next hello attempt after the
// server refused it with code remote_machines_disabled: 1 s doubling to
// refusalBackoffCap. attempt counts the refusals in a row (0-based for the
// first). Any other error keeps the normal reconnect rules.
func helloRefusalBackoff(attempt int) time.Duration {
	delay := time.Second
	for i := 0; i < attempt; i++ {
		delay *= 2
		if delay >= refusalBackoffCap {
			return refusalBackoffCap
		}
	}
	return delay
}

// helloRefusalSleep waits out the refusal backoff; a variable so tests can
// inject a clock instead of real time.
var helloRefusalSleep = func(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// sweepAgentLogs removes agents' captured output that is older than its retention, or past the size cap, once at start and then daily.
func (c *Client) sweepAgentLogs(ctx context.Context) {
	if c.AgentLogs == nil {
		return
	}
	run := func() {
		if _, err := c.AgentLogs.Sweep(agentlog.DefaultMaxAge, agentlog.DefaultMaxTotal); err != nil {
			c.report("sweeping the agent output logs failed", fmt.Errorf("agent output logs: sweep: %w", err))
		}
	}
	run()
	ticker := time.NewTicker(24 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}

// launchSpelling is the folder spelling a turn may start the harness in instead of its checkout: the one the server names, when it is an
// absolute path that resolves to exactly the checkout. Anything else is ignored (the turn then starts in the checkout itself): the server
// is trusted to say which spelling a session was saved under, never to point a harness at another folder. Both sides are compared as
// resolved, so a spelling of a checkout that is itself spelled through a link is accepted too.
func launchSpelling(launch, checkout string) string {
	if launch == "" || launch == checkout || !filepath.IsAbs(launch) || filepath.Clean(launch) != launch {
		return ""
	}
	resolved, err := filepath.EvalSymlinks(launch)
	if err != nil {
		return ""
	}
	if filepath.Clean(resolved) != resolveBestEffort(checkout) {
		return ""
	}
	return launch
}
