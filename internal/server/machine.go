package server

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

var ErrMachineUnavailable = errors.New("machine unavailable")
var ErrSlowMachine = errors.New("slow machine")

type machineConn struct {
	id                           string
	journalID                    string // the supervisor instance behind this connection
	build                        string
	retiring                     bool
	warmCount                    int
	keyHash                      string
	keysMu                       sync.Mutex
	keys                         map[string]bool
	conn                         *websocket.Conn
	sendQueue                    chan protocol.Frame
	done                         chan struct{}
	stopOnce                     sync.Once
	stopCauseMu                  sync.Mutex
	stopCause                    string
	queueNearFullLogged          atomic.Bool
	connectedAt                  atomic.Int64 // unix nanoseconds when this connection replaced the last one: a request older than it went out on another one
	closedAt                     atomic.Int64 // unix nanoseconds when the connection stopped; 0 while it is open
	helloAcked                   atomic.Bool
	pendingRetire                *machineConn   // guarded by machineMu; remains dispatchable until this connection is ready
	workers                      sync.WaitGroup // helpers may read the store after the socket handler exits
	bound                        map[string]int
	boundMu                      sync.RWMutex
	controlMu                    sync.Mutex
	controlSent                  map[string]int64
	controlReplayed              map[string]int64
	replayDone                   chan struct{} // closed once the stops pending at connection have been queued
	capabilities                 []protocol.CapabilityReport
	supportsPathProbe            bool
	supportsDirectoryList        bool
	supportsSessionScan          bool
	supportsSessionFork          bool
	supportsModelResume          bool
	supportsSessionCopy          bool
	supportsLegacySessionCopy    bool
	supportsSessionAttribution   bool
	supportsLaunchPath           bool
	supportsWorktree             bool
	supportsWorktreeOrphans      bool
	supportsWorktreeCleanupGuard bool
	supportsWorktreeScratch      bool
	supportsWorktreeEnsureGuard  bool
	supportsLaunchers            bool
	supportsProviders            bool
	supportsProviderIDs          bool
	supportsDetect               bool
	supportsDetectDir            bool
	supportsAgentLogs            bool
	supportsAgentLogSize         bool
	supportsAgentConversation    bool
	supportsAgentLogTurn         bool
	supportsStopReplay           bool
	supportsTurnInterrupt        bool
	supportsEffort               bool
	supportsAttachmentSave       bool
	supportsAttachmentPut        bool
	supportsAnswerSubmit         bool
	supportsTelemetryConfig      bool
	supportsQuietHoursConfig     bool
	supportsDiskWatch            bool
	diskWatchMu                  sync.Mutex
	diskWatchSent                string
	quietWindowOverride          bool
	quietZoneOverride            bool
	quietWindowValue             string
	quietZoneValue               string
	supportsAgentKeys            bool
	supportsAgentKeysFrame       bool
	supportsScopeRefusal         bool
	supportsCommands             bool
	supportsCommandReport        bool
	commandReport                atomic.Pointer[commandReportSnapshot] // the latest CommandReport on this connection; nil before the first
	supportsCommandEnvNames      bool
	supportsContainerCommands    bool
	supportsHandoffOutcome       bool
	supportsToolCatalogRev       bool
	supportsCompactionSetting    bool
	supportsToolProgress         bool
	progressEpoch                int64
	supportsCompactRequest       bool
	supportsWarm                 bool
	warmMu                       sync.Mutex
	pauseMu                      sync.Mutex // serializes what keep_alive_paused says; pauseLast is what it said last
	pauseLast                    string
	pauseSent                    bool
	settingsMu                   sync.Mutex // serializes agent_settings; settingsLast is what it said last
	settingsLast                 string
	settingsSent                 bool
	warm                         *protocol.WarmReport                // the supervisor's last report of its warm processes
	pings                        map[string]protocol.KeepAliveReport // each agent's last cache keep-alive ping, as its supervisor reported it
	harnessMu                    sync.Mutex
	harnessSetMu                 sync.Mutex
	harnesses                    []protocol.HarnessRow
	launchers                    []protocol.LauncherRow
	harnessPending               map[string]chan protocol.Frame
	launcherPending              map[string]chan protocol.Frame
	pathPending                  map[string]chan protocol.Frame
	journaled                    map[string]turnBinding
	lastSeen                     atomic.Int64
	lastSeenPersisted            atomic.Int64
	lastSeenFlushFailures        atomic.Int64 // persist attempts of last_seen that failed on this connection
	lastSeenStaleMu              sync.Mutex
	lastSeenStaleFrom            time.Time // when the current run of failed last_seen saves began; zero while in sync
	lastSeenStaleWarned          bool      // the run's one threshold warning went out
	inboundQueuedBytes           atomic.Int64
	inboundPressureLogged        atomic.Bool
	inbound                      *machineInbound
	warmApplyMu                  sync.Mutex
	readerPaused                 atomic.Bool
	writerQueueWait              time.Duration
	writerQueueFullWarned        atomic.Bool
	launcherPendingKind          map[string]string // guarded by harnessMu
}

// noteSeenFlushFailed records a failed save of last_seen and answers whether the run has now lasted threshold: true
// once per episode, until a save succeeds and noteSeenFlushed ends it.
func (c *machineConn) noteSeenFlushFailed(now time.Time, threshold time.Duration) bool {
	c.lastSeenStaleMu.Lock()
	defer c.lastSeenStaleMu.Unlock()
	if c.lastSeenStaleFrom.IsZero() {
		c.lastSeenStaleFrom = now
	}
	if c.lastSeenStaleWarned || now.Sub(c.lastSeenStaleFrom) < threshold {
		return false
	}
	c.lastSeenStaleWarned = true
	return true
}

// noteSeenFlushed ends a failed-save episode after a save succeeded, so the threshold starts over on the next failure.
func (c *machineConn) noteSeenFlushed() {
	c.lastSeenStaleMu.Lock()
	c.lastSeenStaleFrom = time.Time{}
	c.lastSeenStaleWarned = false
	c.lastSeenStaleMu.Unlock()
}

type turnBinding struct {
	agentID    string
	generation int
}

// unknownTurn is one journal turn the store does not know, or one whose agent is no longer bound on this machine (revoked
// or moved away): it is dropped from the hello (RecordSupervisorJournalUnknownTurns or RecordSupervisorJournalStaleTurns
// records it) and named in the hello_ack's unknown_turns, so the supervisor settles it in its journal and its next hello
// carries nothing for it. An unbound agent's turn is validated strictly first and then treated the same way: the store
// knows the turn, but no delivery or exit path of this machine can settle it any more.
type unknownTurn struct {
	agentID    string
	generation int
	turnID     string
	reason     string
}

const unknownTurnReasonUnboundAgent = "unbound_agent"

type machineOutage struct {
	since time.Time
	cause string
}

type machineInboundLimits struct {
	warnFrames     int
	maxFrames      int
	maxBytes       int64
	controlFrames  int
	machineFrames  int
	perAgentFrames int
	maxAgentLanes  int
	controlBytes   int64
	machineBytes   int64
	agentBytes     int64
}

func (l machineInboundLimits) withDefaults() machineInboundLimits {
	if l.warnFrames <= 0 {
		l.warnFrames = 256
	}
	if l.controlFrames <= 0 {
		l.controlFrames = 64
	}
	if l.machineFrames <= 0 {
		l.machineFrames = 256
	}
	if l.perAgentFrames <= 0 {
		l.perAgentFrames = 256
	}
	if l.maxAgentLanes <= 0 {
		l.maxAgentLanes = 64
	}
	if l.maxFrames <= 0 {
		l.maxFrames = 4096
	}
	if minimum := l.controlFrames + l.machineFrames + l.perAgentFrames; l.maxFrames < minimum {
		l.maxFrames = minimum
	}
	if l.maxBytes <= 0 {
		l.maxBytes = 32 << 20
	}
	if minimum := int64(3 * protocol.MaxMachineFrameBytes); l.maxBytes < minimum {
		l.maxBytes = minimum
	}
	minimumClass := int64(protocol.MaxMachineFrameBytes)
	quarter := l.maxBytes / 4
	if quarter < minimumClass {
		quarter = minimumClass
	}
	if l.controlBytes <= 0 {
		l.controlBytes = quarter
	}
	if l.machineBytes <= 0 {
		l.machineBytes = quarter
	}
	if l.controlBytes < minimumClass {
		l.controlBytes = minimumClass
	}
	if l.machineBytes < minimumClass {
		l.machineBytes = minimumClass
	}
	if l.agentBytes <= 0 {
		l.agentBytes = l.maxBytes - l.controlBytes - l.machineBytes
	}
	if l.agentBytes < minimumClass {
		l.agentBytes = minimumClass
	}
	return l
}

// agentClassFrames is the connection-wide frame budget shared by all agent lanes.
func (l machineInboundLimits) agentClassFrames() int {
	return l.maxFrames - l.controlFrames - l.machineFrames
}

func (c *machineConn) stop() { c.stopWithCause("connection closed") }
func (c *machineConn) recordStopCause(cause string) {
	c.stopCauseMu.Lock()
	if c.stopCause == "" {
		c.stopCause = cause
	}
	c.stopCauseMu.Unlock()
}
func (c *machineConn) stopWithCause(cause string) bool {
	won := false
	c.stopOnce.Do(func() {
		won = true
		c.recordStopCause(cause)
		// One line per connection, at the stop itself: the machine, its journal and the first recorded cause (a read
		// error recorded before a queue-full stop keeps the read error), so a connection the server stopped shows its
		// reason in the log instead of ending silently behind the near-full and pressure lines.
		log.Printf("machine %s: connection stopped: journal=%s cause=%s", c.id, c.journalID, c.disconnectCause())
		close(c.done)
		c.closedAt.Store(time.Now().UnixNano())
		if c.conn != nil {
			_ = c.conn.CloseNow()
		}
	})
	return won
}
func (c *machineConn) disconnectCause() string {
	c.stopCauseMu.Lock()
	defer c.stopCauseMu.Unlock()
	return c.stopCause
}
func (c *machineConn) send(frame protocol.Frame) error {
	select {
	case <-c.done:
		return ErrMachineUnavailable
	default:
	}
	noteNearFull := func() {
		if depth := len(c.sendQueue); depth >= cap(c.sendQueue)*3/4 && c.queueNearFullLogged.CompareAndSwap(false, true) {
			log.Printf("machine %s: writer queue near full: depth=%d capacity=%d frame=%s", c.id, depth, cap(c.sendQueue), frame.Type)
		}
	}
	select {
	case c.sendQueue <- frame:
		noteNearFull()
		return nil
	case <-c.done:
		return ErrMachineUnavailable
	default:
	}
	if c.writerQueueWait <= 0 {
		if !c.stopWriterQueueFull(frame.Type) {
			return ErrMachineUnavailable
		}
		return ErrSlowMachine
	}
	timer := time.NewTimer(c.writerQueueWait)
	defer timer.Stop()
	select {
	case c.sendQueue <- frame:
		noteNearFull()
		return nil
	case <-c.done:
		return ErrMachineUnavailable
	case <-timer.C:
		select {
		case <-c.done:
			return ErrMachineUnavailable
		default:
		}
		if !c.stopWriterQueueFull(frame.Type) {
			return ErrMachineUnavailable
		}
		return ErrSlowMachine
	}
}

// stopWriterQueueFull stops a connection whose outbound writer queue stayed full past its bounded wait, reporting the
// fixed warning once for the winning stop. It answers whether the stop is (or was) a writer queue-full stop.
func (c *machineConn) stopWriterQueueFull(frameType string) bool {
	depth, capacity := len(c.sendQueue), cap(c.sendQueue)
	cause := fmt.Sprintf("writer queue full: depth=%d capacity=%d frame=%s", depth, capacity, frameType)
	if c.stopWithCause(cause) {
		if c.writerQueueFullWarned.CompareAndSwap(false, true) {
			// No connection context is in scope here; context.Background() is always live, so reportCause's cancelled-context
			// early return cannot swallow the warning.
			telemetry.WarnCause(context.Background(), "machine", "writer queue full: the machine connection was stopped")
		}
		return true
	}
	return strings.HasPrefix(c.disconnectCause(), "writer queue full:")
}

func (s *Server) machineWriterQueueWait() time.Duration {
	if s.WriteTimeout > 0 {
		return s.WriteTimeout
	}
	return 5 * time.Second
}

// sendControl queues a desired revision only once on this connection. A
// reconnect gets a fresh connection and may replay any unapplied stop.
func (c *machineConn) sendControl(frame protocol.Frame) error {
	return c.sendControlWith(frame, c.send)
}

func (c *machineConn) sendControlWith(frame protocol.Frame, enqueue func(protocol.Frame) error) error {
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	if c.controlSent[frame.AgentID] >= frame.DesiredRev && frame.DesiredRev > 0 {
		return nil
	}
	if err := enqueue(frame); err != nil {
		return err
	}
	if c.controlSent == nil {
		c.controlSent = make(map[string]int64)
	}
	c.controlSent[frame.AgentID] = frame.DesiredRev
	return nil
}

// A reconnect can have more pending controls than the ordinary bounded send
// queue. Wait for the writer to drain it while the read loop handles acks.
func (c *machineConn) sendReplayControl(ctx context.Context, frame protocol.Frame) error {
	select {
	case <-c.done:
		return ErrMachineUnavailable
	default:
	}
	// Reserve the revision before waiting for queue space so a concurrent live
	// control does not enqueue a duplicate. Release the lock while waiting:
	// the read loop needs it to accept acks and drain the peer's write side.
	c.controlMu.Lock()
	if c.controlSent[frame.AgentID] >= frame.DesiredRev && frame.DesiredRev > 0 {
		c.controlMu.Unlock()
		return nil
	}
	if c.controlSent == nil {
		c.controlSent = make(map[string]int64)
	}
	c.controlSent[frame.AgentID] = frame.DesiredRev
	if c.controlReplayed == nil {
		c.controlReplayed = make(map[string]int64)
	}
	c.controlReplayed[frame.AgentID] = frame.DesiredRev
	c.controlMu.Unlock()
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		if len(c.sendQueue) < cap(c.sendQueue)/2 {
			select {
			case c.sendQueue <- frame:
				return nil
			default:
			}
		}
		select {
		case <-c.done:
			return ErrMachineUnavailable
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			c.stop()
			return ErrSlowMachine
		case <-ticker.C:
		}
	}
}

func (c *machineConn) sentControlRevision(agentID string, rev int64) bool {
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	return rev > 0 && c.controlSent[agentID] >= rev
}

func (c *machineConn) replayedControlRevision(agentID string, rev int64) bool {
	c.controlMu.Lock()
	defer c.controlMu.Unlock()
	return c.controlReplayed[agentID] >= rev
}

func (s *Server) machineSocket(w http.ResponseWriter, r *http.Request) {
	if s.maintenance.Load() {
		w.Header().Set("Retry-After", "5")
		apiError(w, 503, "maintenance", "import in progress; reconnect shortly")
		return
	}
	machineID := r.Header.Get("X-Machine-ID")
	authHeader := r.Header.Get("Authorization")
	if machineID == "" || !strings.HasPrefix(authHeader, "Bearer ") {
		apiError(w, 401, "unauthorized", "invalid machine credential")
		return
	}
	keyHash, authErr := s.Auth.VerifiedMachineKeyHash(r.Context(), machineID, strings.TrimPrefix(authHeader, "Bearer "))
	if authErr != nil {
		apiError(w, 401, "unauthorized", "invalid machine credential")
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(protocol.MaxMachineFrameBytes)
	ctx, release, ok := s.trackSocket(r.Context(), conn, nil)
	if !ok {
		return
	}
	defer release()
	hello, err := readMachineFrame(ctx, conn)
	if err != nil || hello.V != protocol.Version || hello.Type != protocol.Hello || hello.MachineID != machineID || hello.JournalID == "" {
		conn.Close(websocket.StatusPolicyViolation, "invalid hello")
		return
	}
	// The one admission point for remote machines: while remote machines are disabled in v2.0 the server does not
	// admit a remote supervisor's connection at all, so no frame (spawn, turn, pending spawn, resume) can reach it
	// from any path. The host machine is unaffected. The error frame names the switch, so the supervisor's log says why.
	localSupervisorID := s.localSupervisorID()
	localSupervisor := machineID == localSupervisorID && localSupervisorID != ""
	if !localSupervisor && !remoteMachinesEnabled() {
		// The host is defined by the machine record (the bootstrap host), not only by the managed local supervisor id:
		// a fixture or a legacy deployment can have a host machine the server does not manage as its local supervisor.
		if host, hostErr := s.Store.MachineByID(ctx, machineID); hostErr != nil || !host.IsHost {
			// One Error frame before the close: the supervisor's log prints the code and message, which name the switch.
			if data, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Error, Code: "remote_machines_disabled",
				Message: "remote machines are disabled in v2.0 (they are experimental and come back in v2.1); they stay off unless this server's environment sets " + remoteMachinesEnvVar + "=1"}); err == nil {
				writeCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
				_ = conn.Write(writeCtx, websocket.MessageBinary, data)
				cancel()
			}
			telemetry.ReportWarning(ctx, "machine", fmt.Errorf("refused a remote supervisor connection for %s: remote machines are disabled", machineID))
			conn.Close(websocket.StatusPolicyViolation, "remote machines disabled")
			return
		}
	}
	if localSupervisor && hello.SupportsRetireAtIdle && s.LocalSupervisorLegacyDrainCancel != nil {
		s.LocalSupervisorLegacyDrainCancel()
	}
	matchingBuild := hello.SupervisorVersion == s.Version
	restartPending := hello.DrainOnly || localSupervisor && (!matchingBuild || hello.SupervisorEnvironment != s.LocalSupervisorEnvironment)
	if !localSupervisor && !matchingBuild && !hello.DrainOnly {
		s.machineMu.Lock()
		current := s.machines[machineID]
		restartPending = current != nil && current.build == s.Version
		s.machineMu.Unlock()
	}
	upgradeRequired := false
	if localSupervisor && restartPending && hello.SupervisorVersion != s.Version && s.LocalSupervisorDiskVersion != nil {
		if diskVersion, probeErr := s.LocalSupervisorDiskVersion(); probeErr != nil {
			log.Printf("local supervisor disk version check: %v", probeErr)
		} else if diskVersion != s.Version && diskVersion == hello.SupervisorVersion {
			upgradeRequired = true
		}
	}
	if localSupervisor {
		s.localSupervisorCanInterrupt.Store(hello.SupportsRetireAtIdle)
		s.localSupervisorUpgradeRequired.Store(upgradeRequired)
		if upgradeRequired {
			s.localSupervisorPending.Store(false)
			log.Printf("local supervisor uses the upgraded binary; restart the server to finish the upgrade")
		}
		if restartPending {
			s.localSupervisorPending.Store(true)
			log.Printf("local supervisor restart pending: build or turn environment differs from server")
		}
	}
	s.maintenanceMu.RLock()
	handshakeLocked := true
	defer func() {
		if handshakeLocked {
			s.maintenanceMu.RUnlock()
		}
	}()
	if s.maintenance.Load() {
		conn.Close(websocket.StatusTryAgainLater, "import in progress")
		return
	}
	agents, err := s.Store.AgentsForMachine(ctx, machineID)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: machine state error: %w", err))
		conn.Close(websocket.StatusInternalError, "machine state error")
		return
	}
	bound := make(map[string]int, len(agents))
	for _, agent := range agents {
		if !agent.Revoked {
			bound[agent.ID] = agent.Generation
		}
	}
	seenHello := map[string]bool{}
	seenTurns := map[string]bool{}
	journaled := map[string]turnBinding{}
	unknownTurns := map[string]unknownTurn{}
	for _, item := range hello.Agents {
		generation, ok := bound[item.AgentID]
		if (!ok || generation != item.Generation) && len(item.OpenTurns) == 0 {
			// A bound agent normally matches the connection's generation; an unbound one (revoked, or moved to another machine)
			// may only appear when it still carries open journal turns, which are validated below and dropped as stale.
			conn.Close(websocket.StatusPolicyViolation, "invalid agent binding")
			return
		}
		unbound := !ok
		key := item.AgentID + "/" + strconv.Itoa(item.Generation)
		if seenHello[key] {
			conn.Close(websocket.StatusPolicyViolation, "duplicate agent binding")
			return
		}
		seenHello[key] = true
		for _, turn := range item.OpenTurns {
			if turn.TurnID == "" {
				conn.Close(websocket.StatusPolicyViolation, "empty journal turn id")
				return
			}
			if seenTurns[turn.TurnID] {
				conn.Close(websocket.StatusPolicyViolation, "duplicate journal turn")
				return
			}
			seenTurns[turn.TurnID] = true
			turnAgent, turnGeneration, err := s.Store.TurnBinding(ctx, turn.TurnID)
			if errors.Is(err, sql.ErrNoRows) {
				// A journal can outlive the turns it holds: a database restored beside a journal that survived, an import, or a turn
				// dropped by hand. The binding cannot be checked for a turn the store does not know, but one such turn must not
				// reject the whole hello, or every turn the journal still carries behind it never drains. The turn is dropped and
				// recorded for the system-events feed, the way ReconcileMachineHelloWithRole settles what the store does know.
				unknownTurns[turn.TurnID] = unknownTurn{agentID: item.AgentID, generation: item.Generation, turnID: turn.TurnID}
				continue
			}
			if err != nil || turnAgent != item.AgentID || turnGeneration != item.Generation {
				conn.Close(websocket.StatusPolicyViolation, "invalid journal turn binding")
				return
			}
			owner, err := s.Store.TurnOwner(ctx, turn.TurnID)
			if err != nil || owner != "" && owner != hello.JournalID {
				conn.Close(websocket.StatusPolicyViolation, "invalid journal turn owner")
				return
			}
			if unbound {
				// The agent was revoked or moved away after this turn was dispatched: this machine can never settle the turn
				// through an answer or an exit any more, so it is dropped and named in unknown_turns for the supervisor to
				// settle in its journal, including a running row (the supervisor ends the live process first).
				unknownTurns[turn.TurnID] = unknownTurn{agentID: item.AgentID, generation: item.Generation, turnID: turn.TurnID, reason: unknownTurnReasonUnboundAgent}
				continue
			}
			journaled[turn.TurnID] = turnBinding{item.AgentID, item.Generation}
		}
	}
	if len(unknownTurns) > 0 {
		var unknownIDs, staleIDs []string
		for _, item := range unknownTurns {
			if item.reason == unknownTurnReasonUnboundAgent {
				staleIDs = append(staleIDs, item.turnID)
			} else {
				unknownIDs = append(unknownIDs, item.turnID)
			}
		}
		if err := s.Store.RecordSupervisorJournalUnknownTurns(ctx, machineID, hello.JournalID, unknownIDs); err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: recording the unknown journal turns: %w", err))
			conn.Close(websocket.StatusInternalError, "machine state error")
			return
		}
		if err := s.Store.RecordSupervisorJournalStaleTurns(ctx, machineID, hello.JournalID, staleIDs); err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: recording the stale journal turns: %w", err))
			conn.Close(websocket.StatusInternalError, "machine state error")
			return
		}
	}
	if !restartPending {
		if err := s.Store.RecordMachineHello(ctx, machineID, hello.SupervisorVersion); err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: recording the hello: %w", err))
			conn.Close(websocket.StatusInternalError, "machine state error")
			return
		}
	}
	open := map[string]store.JournalTurn{}
	for _, agent := range hello.Agents {
		for _, turn := range agent.OpenTurns {
			// Only turns this connection bound reconcile: a dropped turn (unknown or unbound stale) is left out, so the
			// store treats it the way it treats any turn this journal does not carry.
			if _, boundTurn := journaled[turn.TurnID]; !boundTurn {
				continue
			}
			open[turn.TurnID] = store.JournalTurn{TurnID: turn.TurnID, Exec: turn.Exec, ProcessAlive: turn.ProcessAlive, HasAnswer: turn.HasAnswer, AnswerRev: turn.AnswerRev, Digest: turn.Digest}
		}
	}
	capabilities, err := json.Marshal(hello.Capabilities)
	if err != nil {
		conn.Close(websocket.StatusPolicyViolation, "invalid capabilities")
		return
	}
	if err := s.Store.RecordSupervisorInstance(ctx, machineID, hello.JournalID, hello.SupervisorVersion, hello.SupervisorEnvironment); err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: recording the supervisor instance: %w", err))
		conn.Close(websocket.StatusInternalError, "machine state error")
		return
	}
	if restartPending {
		if err := s.Store.SetSupervisorInstanceState(ctx, machineID, hello.JournalID, "retiring"); err != nil {
			conn.Close(websocket.StatusInternalError, "instance state error")
			return
		}
	}
	records, err := s.Store.ReconcileMachineHelloWithRole(ctx, machineID, hello.JournalID, capabilities, open, !restartPending)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: reconciliation error: %w", err))
		conn.Close(websocket.StatusInternalError, "reconciliation error")
		return
	}
	progressEpoch, err := s.Store.OpenProgressCapabilityEpoch(ctx, machineID, hello.JournalID, hello.SupportsToolProgress)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: progress capability epoch error: %w", err))
		conn.Close(websocket.StatusInternalError, "progress capability error")
		return
	}
	// A supervisor that runs commands says which it still runs and which ends it still owes: a job it knows nothing of can never be reported
	// now, so it is settled here instead of counting against its agent forever.
	var killCommands []store.CommandJob
	if hello.SupportsCommands {
		killCommands, err = s.Store.ReconcileMachineCommands(ctx, machineID, hello.JournalID, hello.CommandOpen, hello.CommandExits)
		if err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: command reconciliation error: %w", err))
			conn.Close(websocket.StatusInternalError, "reconciliation error")
			return
		}
	}
	resend := make([]protocol.ReceiptBody, 0, len(records))
	for _, record := range records {
		details, _ := json.Marshal(map[string]string{"held_reason": record.Reason})
		resend = append(resend, protocol.ReceiptBody{TurnID: record.TurnID, AnswerRev: record.AnswerRev, Digest: record.Digest, Result: record.Result, Details: details})
	}
	settings, err := s.Store.HarnessSettings(ctx, machineID)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: harness state error: %w", err))
		conn.Close(websocket.StatusInternalError, "harness state error")
		return
	}
	launchers, err := s.Store.MachineLaunchers(ctx, machineID)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: launcher state error: %w", err))
		conn.Close(websocket.StatusInternalError, "launcher state error")
		return
	}
	definitions := make([]protocol.LauncherDefinition, 0, len(launchers))
	for _, item := range launchers {
		definitions = append(definitions, launcherDefinition(item))
	}
	probeDirs, err := s.Store.MachineProbeFolders(ctx, machineID, maxProbeFolders)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: machine folder error: %w", err))
		conn.Close(websocket.StatusInternalError, "machine folder error")
		return
	}
	probeDir := ""
	if len(probeDirs) > 0 {
		probeDir = probeDirs[0]
	}
	if !restartPending && len(hello.Harnesses) > 0 {
		if err := s.Store.RecordMachineHarnesses(ctx, machineID, hello.Harnesses); err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: recording the harnesses: %w", err))
			conn.Close(websocket.StatusInternalError, "harness state error")
			return
		}
	}
	c := &machineConn{id: machineID, journalID: hello.JournalID, build: hello.SupervisorVersion, retiring: restartPending, keyHash: keyHash, conn: conn, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), writerQueueWait: s.machineWriterQueueWait(), replayDone: make(chan struct{}), bound: bound, journaled: journaled, capabilities: hello.Capabilities, supportsPathProbe: hello.SupportsPathProbe, supportsDirectoryList: hello.SupportsDirectoryList, supportsSessionScan: hello.SupportsSessionScan, supportsSessionFork: hello.SupportsSessionFork, supportsModelResume: hello.SupportsModelResume, supportsSessionCopy: hello.SupportsSessionCopy, supportsLegacySessionCopy: hello.SupportsLegacySessionCopy, supportsSessionAttribution: hello.SupportsSessionAttribution, supportsLaunchPath: hello.SupportsLaunchPath, supportsWorktree: hello.SupportsWorktree, supportsWorktreeOrphans: hello.SupportsWorktreeOrphans, supportsWorktreeCleanupGuard: hello.SupportsWorktreeCleanupGuard, supportsWorktreeScratch: hello.SupportsWorktreeScratch, supportsWorktreeEnsureGuard: hello.SupportsWorktreeEnsureGuard, supportsLaunchers: hello.SupportsLaunchers, supportsProviders: hello.SupportsProviders, supportsProviderIDs: hello.SupportsProviderIDs, supportsDetect: hello.SupportsDetect, supportsDetectDir: hello.SupportsDetectDir, supportsAgentLogs: hello.SupportsAgentLogs, supportsAgentLogSize: hello.SupportsAgentLogSize, supportsAgentConversation: hello.SupportsAgentConversationLog, supportsAgentLogTurn: hello.SupportsAgentLogTurn, supportsStopReplay: hello.SupportsStopReplay, supportsTurnInterrupt: hello.SupportsTurnInterrupt, supportsToolProgress: hello.SupportsToolProgress, progressEpoch: progressEpoch, supportsEffort: hello.SupportsEffort, supportsAttachmentSave: hello.SupportsAttachmentSave, supportsAttachmentPut: hello.SupportsAttachmentPut, supportsAnswerSubmit: hello.SupportsAnswerSubmit, supportsTelemetryConfig: hello.SupportsTelemetryConfig, supportsQuietHoursConfig: hello.SupportsQuietHoursConfig, supportsDiskWatch: hello.SupportsDiskWatch, quietWindowOverride: hello.QuietWindowOverride, quietZoneOverride: hello.QuietZoneOverride, supportsAgentKeys: hello.SupportsAgentKeys, supportsAgentKeysFrame: hello.SupportsAgentKeysFrame, supportsScopeRefusal: hello.SupportsScopeRefusal, supportsCommands: hello.SupportsCommands, supportsCommandReport: hello.SupportsCommandReport, supportsCommandEnvNames: hello.SupportsCommandEnvNames, supportsContainerCommands: hello.SupportsContainerCommands, supportsHandoffOutcome: hello.SupportsHandoffOutcome, supportsToolCatalogRev: hello.SupportsToolCatalogRev, supportsCompactionSetting: hello.SupportsCompactionSetting, supportsCompactRequest: hello.SupportsCompactRequest, supportsWarm: hello.SupportsWarm, harnesses: hello.Harnesses, launchers: hello.Launchers, harnessPending: make(map[string]chan protocol.Frame), launcherPending: make(map[string]chan protocol.Frame), launcherPendingKind: make(map[string]string), pathPending: make(map[string]chan protocol.Frame)}
	c.keys = make(map[string]bool, len(hello.HeldKeys))
	c.quietWindowValue = hello.QuietWindowValue
	c.quietZoneValue = hello.QuietZoneValue
	// Built before the connection becomes visible to dispatch, so the reader is
	// never assigned after another goroutine can hold the connection.
	c.inbound = newMachineInbound(s, c, s.machineInboundLimits.withDefaults())
	for _, id := range hello.HeldKeys {
		c.keys[id] = true
	}
	seen := time.Now().UnixNano()
	c.lastSeen.Store(seen)
	c.lastSeenPersisted.Store(seen)
	s.machineMu.Lock()
	var replaced, retiring *machineConn
	if existing := s.machines[machineID]; existing != nil && existing.journalID == c.journalID {
		replaced = existing
	}
	if others := s.retiringMachines[machineID]; others != nil {
		if existing := others[c.journalID]; existing != nil {
			replaced = existing
			delete(others, c.journalID)
		}
	}
	if replaced != nil {
		replaced.warmMu.Lock()
		c.warm = replaced.warm
		replaced.warmMu.Unlock()
	}
	c.connectedAt.Store(time.Now().UnixNano())
	if c.retiring {
		if replaced != nil && s.machines[machineID] == replaced {
			delete(s.machines, machineID)
		}
		if s.retiringMachines[machineID] == nil {
			s.retiringMachines[machineID] = make(map[string]*machineConn)
		}
		s.retiringMachines[machineID][c.journalID] = c
	} else {
		if previous := s.machines[machineID]; previous != nil && previous != c && previous != replaced {
			if s.retiringMachines[machineID] == nil {
				s.retiringMachines[machineID] = make(map[string]*machineConn)
			}
			previous.retiring = true
			s.retiringMachines[machineID][previous.journalID] = previous
			retiring = previous
			c.pendingRetire = previous
		}
		s.machines[machineID] = c
	}
	active := s.machines[machineID] != nil
	s.machineMu.Unlock()
	if replaced != nil {
		replaced.stop()
	}
	if localSupervisor {
		s.localSupervisorPending.Store(!active)
		s.markLocalSupervisorSeen()
	}
	if !c.supportsWarm {
		s.applyWarmCount(c, 0, 0, false)
	}
	// A newly connected machine can take its agents queued notes.
	s.wakeDispatch()
	defer func() {
		// The connection was present until now: a long-lived connection's disconnect is the start of its own missing-connection window, so
		// the 503s of the gap before a replacement connects are the restart notice, not an outage (F005's same reasoning).
		if localSupervisor {
			s.markLocalSupervisorSeen()
		}
		c.stop()
		c.workers.Wait()
		// The instance was seen until its connection ended: record that, so a write-off's quiet check counts a recent disconnect (F005).
		if err := s.Store.TouchSupervisorInstanceSeen(context.WithoutCancel(ctx), machineID, c.journalID); err != nil {
			telemetry.ReportWarning(ctx, "machine", fmt.Errorf("recording that the supervisor instance disconnected: %w", err))
		}
		s.machineMu.Lock()
		c.warmMu.Lock()
		hasWarm := c.warm != nil && len(c.warm.Agents) > 0
		c.warmMu.Unlock()
		if s.machines[machineID] == c {
			delete(s.machines, machineID)
			if !c.helloAcked.Load() && c.pendingRetire != nil && !connectionClosed(c.pendingRetire) {
				previous := c.pendingRetire
				previous.retiring = false
				delete(s.retiringMachines[machineID], previous.journalID)
				s.machines[machineID] = previous
			}
			if hasWarm {
				if s.retiringMachines[machineID] == nil {
					s.retiringMachines[machineID] = make(map[string]*machineConn)
				}
				if s.retiringMachines[machineID][c.journalID] == nil {
					s.retiringMachines[machineID][c.journalID] = c
				}
			}
		}
		if others := s.retiringMachines[machineID]; others != nil && others[c.journalID] == c {
			if !hasWarm {
				delete(others, c.journalID)
			}
			if len(others) == 0 {
				delete(s.retiringMachines, machineID)
			}
		}
		s.machineMu.Unlock()
	}()
	c.workers.Add(1)
	telemetry.Go(ctx, func() { defer c.workers.Done(); s.machineWriter(ctx, c) })
	desired := make([]protocol.DesiredAgent, 0, len(agents))
	for _, agent := range agents {
		if agent.Revoked {
			continue
		}
		desired = append(desired, protocol.DesiredAgent{AgentID: agent.ID, Generation: agent.Generation, Desired: agent.Desired, DesiredRev: agent.DesiredRev})
	}
	if !c.supportsStopReplay {
		for i := range desired {
			if desired[i].Desired == "stopped" && desired[i].DesiredRev > 0 {
				// An older supervisor ignores controls at the snapshot revision.
				// It still sees the stopped state, then applies the current
				// revision from the replay and starts its kill fallback.
				desired[i].DesiredRev--
			}
		}
	}
	grants, err := s.grantAgentKeys(ctx, c, hello.HeldKeys)
	if err != nil {
		telemetry.ReportError(ctx, "machine", fmt.Errorf("connection setup: agent key error: %w", err))
		conn.Close(websocket.StatusInternalError, "agent key error")
		return
	}
	if localSupervisor && !restartPending {
		// Before the ack, as a pending restart is set before it: a supervisor that sees its hello_ack is told it can work, so local dispatch
		// must not still be held then (a dispatch pass in between would skip it, and a replacement's first turn would wait for the next).
		s.localSupervisorPending.Store(false)
	}
	unknown := make([]protocol.UnknownTurn, 0, len(unknownTurns))
	for _, item := range unknownTurns {
		unknown = append(unknown, protocol.UnknownTurn{AgentID: item.agentID, Generation: item.generation, TurnID: item.turnID, Reason: item.reason})
	}
	diskWatch := s.diskWatchForMachine(ctx, c)
	// Queue the acknowledgement and mark the connection ready under the same lock that dispatch takes: once HelloAck is on its way the
	// supervisor may call run_command, so dispatch must already choose this connection instead of refusing it as unacknowledged or routing
	// around it to the previous instance.
	s.machineMu.Lock()
	if err := c.send(protocol.Frame{V: protocol.Version, Type: protocol.HelloAck, SupportsWorktreeGuard: true, Telemetry: s.telemetryForMachine(ctx, c), QuietHours: s.quietHoursForMachine(ctx, c), DiskWatch: diskWatch, AgentKeys: grants, Desired: desired, Redeliver: []protocol.Delivery{}, ResendReceipts: resend, UnknownTurns: unknown, HarnessSettings: settings, HarnessProbeDir: probeDir, HarnessProbeDirs: probeDirs, LauncherDefinitions: definitions}); err != nil {
		s.machineMu.Unlock()
		return
	}
	c.helloAcked.Store(true)
	if s.machines[machineID] == c {
		c.pendingRetire = nil
	}
	helloAckQueued := s.machineHelloAckQueued
	s.machineMu.Unlock()
	s.rememberDiskWatchSent(c, diskWatch)
	readDone := s.startMachineReader(ctx, c, machineID, conn)
	if helloAckQueued != nil {
		helloAckQueued()
	}
	if retiring != nil {
		_ = s.Store.SetSupervisorInstanceState(ctx, machineID, retiring.journalID, "retiring")
		_ = retiring.send(protocol.Frame{V: protocol.Version, Type: protocol.RetireAtIdle})
	}
	if localSupervisor {
		// Once per build, so the swap shows in the log and the supervisor's regular reconnects do not.
		if previous, _ := s.localSupervisorLoggedBuild.Load().(string); previous != hello.SupervisorVersion {
			s.localSupervisorLoggedBuild.Store(hello.SupervisorVersion)
			log.Printf("supervisor swap: local supervisor connected: build %s", hello.SupervisorVersion)
		}
	}
	if restartPending {
		if hello.SupportsRetireAtIdle {
			if err := c.send(protocol.Frame{V: protocol.Version, Type: protocol.RetireAtIdle}); err != nil {
				return
			}
		}
	}
	for _, job := range killCommands {
		// Cancelled before its start was confirmed, yet the machine runs it: it must not outlive the cancel.
		if err := c.send(protocol.Frame{V: protocol.Version, Type: protocol.CommandCancel, ReqID: newRequestNonce(), JobID: job.ID, AgentID: job.AgentID}); err != nil {
			return
		}
	}
	if !restartPending {
		if err := s.enqueuePendingSpawns(ctx, c); err != nil {
			return
		}
	}
	s.maintenanceMu.RUnlock()
	handshakeLocked = false
	c.workers.Add(4)
	telemetry.Go(ctx, func() { defer c.workers.Done(); s.machinePinger(ctx, c) })
	telemetry.Go(ctx, func() { defer c.workers.Done(); s.machineSeenFlusher(ctx, c) })
	telemetry.Go(ctx, func() { defer c.workers.Done(); s.watchKeepAlivePause(ctx, c) })
	telemetry.Go(ctx, func() { defer c.workers.Done(); s.replayPendingStops(ctx, c) })
	<-readDone
}

type inboundClass int

const (
	inboundClassInline inboundClass = iota
	inboundClassControl
	inboundClassMachine
	inboundClassAgent
	inboundClassFallback
)

type inboundItem struct {
	frame    protocol.Frame
	bytes    int
	class    inboundClass // resolved target: control, machine or agent
	agentKey string
	lane     *agentLane
}

type agentLane struct {
	key      string
	queue    []*inboundItem
	notify   chan struct{}
	reserved int
}

type machineInbound struct {
	s             *Server
	c             *machineConn
	limits        machineInboundLimits
	mu            sync.Mutex
	closed        bool
	closedCh      chan struct{}
	closeOnce     sync.Once
	controlQueue  []*inboundItem
	machineQueue  []*inboundItem
	controlNotify chan struct{}
	machineNotify chan struct{}
	agents        map[string]*agentLane
	totalFrames   int
	totalBytes    int64
	controlFrames int
	controlBytes  int64
	machineFrames int
	machineBytes  int64
	agentFrames   int
	agentBytes    int64
	wake          chan struct{}
	wg            sync.WaitGroup
}

func newMachineInbound(s *Server, c *machineConn, limits machineInboundLimits) *machineInbound {
	return &machineInbound{
		s:             s,
		c:             c,
		limits:        limits,
		closedCh:      make(chan struct{}),
		controlNotify: make(chan struct{}, 1),
		machineNotify: make(chan struct{}, 1),
		agents:        make(map[string]*agentLane),
		wake:          make(chan struct{}, 1),
	}
}

func (in *machineInbound) start(ctx context.Context) {
	in.wg.Add(2)
	telemetry.Go(ctx, func() { defer in.wg.Done(); in.controlWorker(ctx) })
	telemetry.Go(ctx, func() { defer in.wg.Done(); in.machineWorker(ctx) })
}

func signalInbound(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (in *machineInbound) wakeLocked() { signalInbound(in.wake) }

func (in *machineInbound) close() {
	in.mu.Lock()
	if in.closed {
		in.mu.Unlock()
		return
	}
	in.closed = true
	signalInbound(in.controlNotify)
	signalInbound(in.machineNotify)
	for _, lane := range in.agents {
		signalInbound(lane.notify)
	}
	in.wakeLocked()
	in.mu.Unlock()
	in.closeOnce.Do(func() { close(in.closedCh) })
}

func classifyInboundFrame(frame protocol.Frame) inboundClass {
	switch frame.Type {
	case protocol.Ping, protocol.Pong, protocol.DetectResult, protocol.PathResult,
		protocol.DirectoryListResult, protocol.SessionScanResult, protocol.WorktreeResult,
		protocol.AgentLogResult, protocol.AgentLogUsageResult, protocol.RetireWarmResult,
		protocol.CommandLogResult, protocol.TurnInterruptResult,
		protocol.AttachmentSaveResult, protocol.AttachmentPutResult, protocol.AnswerSubmitResult:
		return inboundClassInline
	case protocol.WarmClaimFrame, protocol.KeepAliveScopeFrame:
		return inboundClassControl
	case protocol.CommandReport, protocol.CommandStarted, protocol.CommandEnded, protocol.CommandStalled,
		protocol.CommandCancelResult, protocol.HarnessStatus, protocol.HarnessResult, protocol.LauncherStatus, protocol.LauncherResult,
		protocol.DiskWatch, protocol.WorktreeGuard, protocol.WarmStateFrame:
		return inboundClassMachine
	case protocol.SpawnResult, protocol.Ack, protocol.Activity, protocol.Usage, protocol.Compaction,
		protocol.NativeSessionStarted, protocol.Answer, protocol.Process, protocol.WarmEndedFrame,
		protocol.BackgroundJobEndedFrame, protocol.ToolStalled, protocol.KeepAliveFrame:
		return inboundClassAgent
	default:
		return inboundClassFallback
	}
}

func inboundAgentKey(frame protocol.Frame) string {
	if frame.Type == protocol.KeepAliveFrame {
		if frame.KeepAlive == nil {
			return ""
		}
		return frame.KeepAlive.AgentID
	}
	return frame.AgentID
}

func (in *machineInbound) canAdmitLocked(item *inboundItem) bool {
	l := in.limits
	bytes := int64(item.bytes)
	if in.totalFrames+1 > l.maxFrames || in.totalBytes+bytes > l.maxBytes {
		return false
	}
	switch item.class {
	case inboundClassControl:
		return in.controlFrames+1 <= l.controlFrames && in.controlBytes+bytes <= l.controlBytes
	case inboundClassMachine:
		return in.machineFrames+1 <= l.machineFrames && in.machineBytes+bytes <= l.machineBytes
	case inboundClassAgent:
		if in.agentFrames+1 > l.agentClassFrames() || in.agentBytes+bytes > l.agentBytes {
			return false
		}
		if lane := in.agents[item.agentKey]; lane != nil {
			return lane.reserved+1 <= l.perAgentFrames
		}
		return len(in.agents) < l.maxAgentLanes && l.perAgentFrames >= 1
	}
	return false
}

func (in *machineInbound) reserveAndEnqueueLocked(ctx context.Context, item *inboundItem) {
	bytes := int64(item.bytes)
	in.totalFrames++
	in.totalBytes += bytes
	laneName := ""
	switch item.class {
	case inboundClassControl:
		in.controlFrames++
		in.controlBytes += bytes
		in.controlQueue = append(in.controlQueue, item)
		signalInbound(in.controlNotify)
		laneName = "control"
	case inboundClassMachine:
		in.machineFrames++
		in.machineBytes += bytes
		in.machineQueue = append(in.machineQueue, item)
		signalInbound(in.machineNotify)
		laneName = "machine"
	case inboundClassAgent:
		in.agentFrames++
		in.agentBytes += bytes
		lane := in.agents[item.agentKey]
		if lane == nil {
			lane = &agentLane{key: item.agentKey, notify: make(chan struct{}, 1)}
			in.agents[item.agentKey] = lane
			in.wg.Add(1)
			telemetry.Go(ctx, func() { defer in.wg.Done(); in.agentWorker(ctx, lane) })
		}
		lane.reserved++
		item.lane = lane
		lane.queue = append(lane.queue, item)
		signalInbound(lane.notify)
		laneName = "agent:" + item.agentKey
	}
	in.c.inboundQueuedBytes.Store(in.totalBytes)
	if in.totalFrames >= in.limits.warnFrames && in.c.inboundPressureLogged.CompareAndSwap(false, true) {
		log.Printf("machine %s: handler queue pressure: lane=%s depth=%d capacity=%d queued_bytes=%d capacity_bytes=%d", in.c.id, laneName, in.totalFrames, in.limits.maxFrames, in.totalBytes, in.limits.maxBytes)
	}
}

func (in *machineInbound) admit(ctx context.Context, item *inboundItem) bool {
	paused := false
	for {
		in.mu.Lock()
		if in.closed {
			in.mu.Unlock()
			return false
		}
		if in.canAdmitLocked(item) {
			in.reserveAndEnqueueLocked(ctx, item)
			in.mu.Unlock()
			if paused {
				in.c.lastSeen.Store(time.Now().UnixNano())
				in.c.readerPaused.Store(false)
			}
			return true
		}
		if !paused {
			in.c.readerPaused.Store(true)
			paused = true
		}
		in.mu.Unlock()
		select {
		case <-in.wake:
		case <-in.c.done:
			in.c.lastSeen.Store(time.Now().UnixNano())
			in.c.readerPaused.Store(false)
			return false
		case <-ctx.Done():
			in.c.lastSeen.Store(time.Now().UnixNano())
			in.c.readerPaused.Store(false)
			return false
		}
	}
}

func (in *machineInbound) release(item *inboundItem) {
	bytes := int64(item.bytes)
	in.mu.Lock()
	in.totalFrames--
	in.totalBytes -= bytes
	switch item.class {
	case inboundClassControl:
		in.controlFrames--
		in.controlBytes -= bytes
	case inboundClassMachine:
		in.machineFrames--
		in.machineBytes -= bytes
	case inboundClassAgent:
		in.agentFrames--
		in.agentBytes -= bytes
		if item.lane != nil {
			item.lane.reserved--
		}
	}
	in.c.inboundQueuedBytes.Store(in.totalBytes)
	in.wakeLocked()
	in.mu.Unlock()
}

func (in *machineInbound) runItem(ctx context.Context, item *inboundItem) {
	defer in.release(item)
	in.s.runMachineFrame(ctx, in.c, item.frame, item.bytes)
}

func (in *machineInbound) controlWorker(ctx context.Context) {
	for {
		in.mu.Lock()
		if len(in.controlQueue) > 0 {
			item := in.controlQueue[0]
			in.controlQueue = in.controlQueue[1:]
			in.mu.Unlock()
			in.runItem(ctx, item)
			continue
		}
		if in.closed {
			in.mu.Unlock()
			return
		}
		in.mu.Unlock()
		<-in.controlNotify
	}
}

func (in *machineInbound) machineWorker(ctx context.Context) {
	for {
		in.mu.Lock()
		if len(in.machineQueue) > 0 {
			item := in.machineQueue[0]
			in.machineQueue = in.machineQueue[1:]
			in.mu.Unlock()
			in.runItem(ctx, item)
			continue
		}
		if in.closed {
			in.mu.Unlock()
			return
		}
		in.mu.Unlock()
		<-in.machineNotify
	}
}

func (in *machineInbound) agentWorker(ctx context.Context, lane *agentLane) {
	for {
		in.mu.Lock()
		if len(lane.queue) == 0 {
			if in.agents[lane.key] == lane {
				delete(in.agents, lane.key)
			}
			in.wakeLocked()
			in.mu.Unlock()
			return
		}
		item := lane.queue[0]
		lane.queue = lane.queue[1:]
		in.mu.Unlock()
		in.runItem(ctx, item)
	}
}

// startMachineReader starts the classified inbound dispatcher and reads frames from the connection. It runs before the rest of the
// handshake settles, so heartbeats are answered even while a held store write delays pending spawns.
func (s *Server) startMachineReader(ctx context.Context, c *machineConn, machineID string, conn *websocket.Conn) <-chan struct{} {
	in := c.inbound
	if in == nil {
		in = newMachineInbound(s, c, s.machineInboundLimits.withDefaults())
		c.inbound = in
	}
	c.workers.Add(1)
	c.workers.Add(1)
	in.start(ctx)
	telemetry.Go(ctx, func() {
		defer c.workers.Done()
		<-in.closedCh
		in.wg.Wait()
	})
	readDone := make(chan struct{})
	telemetry.Go(ctx, func() {
		defer c.workers.Done()
		defer close(readDone)
		defer in.close()
		for {
			frame, frameBytes, err := readMachineFrameSized(ctx, conn)
			if err != nil {
				c.recordStopCause("read error: " + err.Error())
				return
			}
			c.lastSeen.Store(time.Now().UnixNano())
			if s.maintenance.Load() {
				_ = conn.Close(websocket.StatusTryAgainLater, "import in progress")
				c.stopWithCause("server maintenance")
				return
			}
			if frame.V != protocol.Version {
				_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Error, Code: "invalid_request", Message: "unsupported protocol version"})
				continue
			}
			class := classifyInboundFrame(frame)
			if class == inboundClassInline {
				s.runMachineFrame(ctx, c, frame, frameBytes)
				continue
			}
			item := &inboundItem{frame: frame, bytes: frameBytes}
			switch class {
			case inboundClassControl:
				item.class = inboundClassControl
			case inboundClassMachine:
				item.class = inboundClassMachine
			case inboundClassAgent:
				item.class = inboundClassAgent
				item.agentKey = inboundAgentKey(frame)
			default: // fallback: unknown types take the standing authorisation/error path on the agent lane, or the machine lane when unnamed
				if frame.AgentID == "" {
					item.class = inboundClassMachine
				} else {
					item.class = inboundClassAgent
					item.agentKey = frame.AgentID
				}
			}
			if !in.admit(ctx, item) {
				return
			}
		}
	})
	return readDone
}

func deliverPathPending(c *machineConn, frame protocol.Frame) {
	c.harnessMu.Lock()
	waiter := c.pathPending[frame.ReqID]
	c.harnessMu.Unlock()
	if waiter != nil {
		select {
		case waiter <- frame:
		default:
		}
	}
}

func deliverLauncherPending(c *machineConn, frame protocol.Frame) {
	c.harnessMu.Lock()
	waiter := c.launcherPending[frame.ReqID]
	c.harnessMu.Unlock()
	if waiter != nil {
		select {
		case waiter <- frame:
		default:
		}
	}
}

func (s *Server) runMachineFrame(ctx context.Context, c *machineConn, frame protocol.Frame, frameBytes int) {
	started := s.frameNow()
	// An answer's slow-frame line carries the sub-phases of its handling; the recorder is the seam the deterministic test drives.
	var timing *answerFrameTiming
	if frame.Type == protocol.Answer {
		timing = newAnswerFrameTiming(s.frameNow)
	}
	defer func() {
		now := s.frameNow()
		if elapsed := now.Sub(started); elapsed > time.Second {
			if timing != nil {
				log.Printf("machine %s: slow frame type=%s size=%d handling=%s%s parsed=%d committed=%d", c.id, frame.Type, frameBytes,
					elapsed.Round(time.Millisecond), timing.phaseLine(elapsed), timing.parsed, timing.committed)
			} else {
				log.Printf("machine %s: slow frame type=%s size=%d handling=%s", c.id, frame.Type, frameBytes, elapsed.Round(time.Millisecond))
			}
		}
	}()
	if s.machineFrameHook != nil {
		s.machineFrameHook(frame)
	}
	if frame.V != protocol.Version {
		_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Error, Code: "invalid_request", Message: "unsupported protocol version"})
		return
	}
	switch frame.Type {
	case protocol.CommandReport:
		// Only a supervisor that said so in hello is swept by its reports; an unannounced one is ignored, so no build is ever swept by surprise.
		if c.supportsCommandReport {
			c.commandReport.Store(newCommandReportSnapshot(frame, time.Now()))
		}
		return
	case protocol.HarnessStatus:
		if len(frame.Harnesses) > 0 {
			c.harnessMu.Lock()
			c.harnesses = frame.Harnesses
			c.harnessMu.Unlock()
			if s.activeConnection(c) {
				if err := s.Store.RecordMachineHarnesses(ctx, c.id, frame.Harnesses); err != nil {
					telemetry.ReportError(ctx, "machine", fmt.Errorf("recording the machine's harnesses: %w", err))
				}
			}
		}
		if len(frame.Capabilities) > 0 {
			c.harnessMu.Lock()
			c.capabilities = frame.Capabilities
			c.harnessMu.Unlock()
			if s.activeConnection(c) {
				if err := s.Store.RecordMachineCapabilities(ctx, c.id, frame.Capabilities); err != nil {
					telemetry.ReportError(ctx, "machine", fmt.Errorf("recording the machine's capabilities: %w", err))
				}
			}
		}
		return
	case protocol.HarnessResult:
		s.handleHarnessResult(ctx, c, frame)
		return
	case protocol.LauncherStatus:
		c.harnessMu.Lock()
		c.launchers = frame.Launchers
		if len(frame.Capabilities) > 0 {
			c.capabilities = frame.Capabilities
		}
		c.harnessMu.Unlock()
		if s.activeConnection(c) && len(frame.Capabilities) > 0 {
			_ = s.Store.RecordMachineCapabilities(ctx, c.id, frame.Capabilities)
		}
		return
	case protocol.LauncherResult:
		s.handleLauncherResult(c, frame)
		return
	case protocol.DetectResult:
		deliverLauncherPending(c, frame)
		return
	case protocol.KeepAliveScopeFrame:
		s.handleKeepAliveScope(c, frame, func(agentID string) bool {
			on, err := s.Store.AgentOnMachine(ctx, agentID, c.id)
			return err == nil && on
		})
		return
	case protocol.KeepAliveFrame:
		if frame.KeepAlive != nil && frame.KeepAlive.AgentID != "" {
			c.warmMu.Lock()
			if c.pings == nil {
				c.pings = map[string]protocol.KeepAliveReport{}
			}
			c.pings[frame.KeepAlive.AgentID] = *frame.KeepAlive
			c.warmMu.Unlock()
			s.recordKeepAliveUsage(ctx, c, *frame.KeepAlive)
		}
		return
	case protocol.WarmClaimFrame:
		s.handleWarmClaim(c, frame)
		return
	case protocol.WarmStateFrame:
		s.handleWarmState(ctx, c, frame)
		return
	case protocol.WarmEndedFrame:
		s.handleWarmEnded(ctx, c, frame)
		return
	case protocol.BackgroundJobEndedFrame:
		s.handleBackgroundJobEnded(ctx, c, frame)
		return
	case protocol.DiskWatch:
		if c.supportsDiskWatch {
			s.applyDiskWatchFrame(ctx, c, frame)
		}
		return
	case protocol.WorktreeGuard:
		allowed := frame.WorktreeAllowedRoom
		if allowed == "" {
			// A supervisor that predates worktree_allowed_room asks with room_id alone, so it reads room_id as the
			// allowed room — the same room for every operation today — and the guard answers as it always has.
			allowed = frame.RoomID
		}
		inUse, owned, guardErr := s.Store.WorktreeGuard(ctx, c.id, frame.WorktreeTarget, allowed)
		result := protocol.Frame{V: protocol.Version, Type: protocol.WorktreeGuardResult, ReqID: frame.ReqID,
			WorktreeInUse: inUse, WorktreeOwned: owned}
		if guardErr != nil {
			result.Code, result.Message = "worktree_failed", guardErr.Error()
		}
		_ = c.send(result)
		return
	case protocol.CommandStarted:
		// Recorded before the waiting call (if any) sees it, so a late start or a refusal is never lost.
		s.applyCommandStarted(ctx, c, frame)
		deliverPathPending(c, frame)
		return
	case protocol.CommandEnded:
		// Authorized by the job it reports on, not the agent's generation: a command outlives a context clear or a harness switch.
		if err := s.handleCommandEnd(ctx, c, frame); err != nil {
			// Suppresses a send failure on an already-stopped connection (ErrMachineUnavailable from machineConn.send),
			// not a store error: the end was recorded, only its ack could not be queued.
			if connectionClosed(c) && errors.Is(err, ErrMachineUnavailable) {
				log.Printf("machine %s: reply to %s frame not sent, connection stopped: agent=%s job=%s", c.id, frame.Type, frame.AgentID, frame.JobID)
				return
			}
			code := "invalid_request"
			if errors.Is(err, store.ErrForbidden) {
				code = "forbidden"
			} else {
				telemetry.ReportError(ctx, "machine", fmt.Errorf("command end failed: %w", err))
			}
			_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Error, AgentID: frame.AgentID, JobID: frame.JobID, Code: code, Message: err.Error()})
		}
		return
	case protocol.CommandStalled:
		// A stall report changes no state and is never acknowledged: an ack level an older supervisor does not know would end its
		// connection, and the report's own once-per-episode rule bounds it.
		if err := s.handleCommandStalled(ctx, c, frame); err != nil {
			code := "invalid_request"
			if errors.Is(err, store.ErrForbidden) {
				code = "forbidden"
			} else {
				telemetry.ReportError(ctx, "machine", fmt.Errorf("command stall failed: %w", err))
			}
			_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Error, AgentID: frame.AgentID, JobID: frame.JobID, Code: code, Message: err.Error()})
		}
		return
	case protocol.ToolStalled:
		// A hung-tool report changes no turn state and is never acknowledged: the supervisor's own once-per-episode rule bounds it, and
		// an ack level an older server does not know would end the supervisor's connection. A rejected or failed report is only logged
		// or reported, never answered with an error frame.
		if code, expected := s.authorizeAgentFrame(ctx, c, frame); code != "" {
			log.Printf("machine %s: agent frame rejected: type=%s agent_id=%s code=%s", c.id, frame.Type, frame.AgentID, code)
			if !expected {
				telemetry.ReportWarning(ctx, "machine", fmt.Errorf("tool stall rejected: code=%s", code))
			}
			return
		}
		if err := s.handleToolStalled(ctx, c, frame); err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("tool stall failed: %w", err))
		}
		return
	case protocol.Ping:
		_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Pong, MachineID: c.id})
		return
	case protocol.Pong:
		return
	case protocol.PathResult, protocol.DirectoryListResult, protocol.SessionScanResult, protocol.WorktreeResult,
		protocol.AgentLogResult, protocol.AgentLogUsageResult, protocol.RetireWarmResult, protocol.CommandCancelResult,
		protocol.CommandLogResult, protocol.TurnInterruptResult, protocol.AttachmentSaveResult, protocol.AttachmentPutResult,
		protocol.AnswerSubmitResult:
		deliverPathPending(c, frame)
		return
	}
	if code, expected := s.authorizeAgentFrame(ctx, c, frame); code != "" {
		log.Printf("machine %s: agent frame rejected: type=%s agent_id=%s code=%s", c.id, frame.Type, frame.AgentID, code)
		if !expected {
			telemetry.ReportWarning(ctx, "machine", fmt.Errorf("agent frame rejected: type=%s code=%s", frame.Type, code))
		}
		_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Error, AgentID: frame.AgentID, TurnID: frame.TurnID, Code: code, Message: "agent frame rejected"})
		return
	}
	if err := s.handleAgentFrame(ctx, c, frame, timing); err != nil {
		// Suppresses a send failure on an already-stopped connection (ErrMachineUnavailable from machineConn.send),
		// not a store error: the frame was handled, only its reply (receipt or ack) could not be queued.
		if connectionClosed(c) && errors.Is(err, ErrMachineUnavailable) {
			log.Printf("machine %s: reply to %s frame not sent, connection stopped: agent=%s turn=%s", c.id, frame.Type, frame.AgentID, frame.TurnID)
			return
		}
		code, report := agentFrameError(err)
		if report {
			// Not one of the classified refusals: a store or logic failure that the supervisor is told about as "invalid_request" and nobody else sees.
			telemetry.ReportError(ctx, "machine", fmt.Errorf("agent frame %s failed: %w", frame.Type, err))
		}
		_ = c.send(protocol.Frame{V: protocol.Version, Type: protocol.Error, AgentID: frame.AgentID, TurnID: frame.TurnID, Code: code, Message: err.Error()})
	}
}

func (s *Server) handleHarnessResult(ctx context.Context, c *machineConn, frame protocol.Frame) {
	c.harnessMu.Lock()
	waiter := c.harnessPending[frame.ReqID]
	apply := frame.Code == "" && frame.Harness != nil
	var rows []protocol.HarnessRow
	if apply {
		for i := range c.harnesses {
			if c.harnesses[i].Tool == frame.Harness.Tool && c.harnesses[i].Variant == frame.Harness.Variant {
				c.harnesses[i] = *frame.Harness
				break
			}
		}
		rows = append([]protocol.HarnessRow(nil), c.harnesses...)
	}
	c.harnessMu.Unlock()
	if apply && s.activeConnection(c) {
		if err := s.Store.RecordMachineHarnesses(ctx, c.id, rows); err != nil {
			telemetry.ReportError(ctx, "machine", fmt.Errorf("recording the machine's harnesses: %w", err))
		}
	}
	if waiter != nil {
		select {
		case waiter <- frame:
		default:
		}
	}
}

func (s *Server) handleLauncherResult(c *machineConn, frame protocol.Frame) {
	c.harnessMu.Lock()
	waiter := c.launcherPending[frame.ReqID]
	kind := c.launcherPendingKind[frame.ReqID]
	if kind == protocol.LauncherSet && frame.Code == "" && frame.Launcher != nil {
		updated := false
		for i := range c.launchers {
			if c.launchers[i].ID == frame.Launcher.ID {
				c.launchers[i] = *frame.Launcher
				updated = true
				break
			}
		}
		if !updated {
			c.launchers = append(c.launchers, *frame.Launcher)
		}
	}
	c.harnessMu.Unlock()
	if waiter != nil {
		select {
		case waiter <- frame:
		default:
		}
	}
}

func readMachineFrame(ctx context.Context, conn *websocket.Conn) (protocol.Frame, error) {
	frame, _, err := readMachineFrameSized(ctx, conn)
	return frame, err
}

func readMachineFrameSized(ctx context.Context, conn *websocket.Conn) (protocol.Frame, int, error) {
	_, raw, err := conn.Read(ctx)
	if err != nil {
		return protocol.Frame{}, 0, err
	}
	var frame protocol.Frame
	err = json.Unmarshal(raw, &frame)
	return frame, len(raw), err
}

func (s *Server) machineWriter(ctx context.Context, c *machineConn) {
	for {
		select {
		case <-c.done:
			return
		case <-ctx.Done():
			c.stop()
			return
		case frame := <-c.sendQueue:
			if err := s.writeFrame(ctx, c.conn, frame); err != nil {
				c.stop()
				return
			}
		}
	}
}

func (s *Server) replayPendingStops(ctx context.Context, c *machineConn) {
	if c.replayDone != nil {
		defer close(c.replayDone)
	}
	stops, err := s.Store.PendingStopControlsForMachine(ctx, c.id)
	if err != nil {
		c.stop()
		return
	}
	for _, agent := range stops {
		if err := c.sendReplayControl(ctx, protocol.Frame{V: protocol.Version, Type: protocol.Control, AgentID: agent.ID,
			Generation: agent.Generation, DesiredRev: agent.DesiredRev, DesiredState: "stopped"}); err != nil {
			return
		}
	}
}

// defaultMachineSeenFlushTimeout bounds one save of last_seen, so a held writer never keeps the flusher waiting forever.
const defaultMachineSeenFlushTimeout = 5 * time.Second

// defaultMachineSeenStaleThreshold is how long last_seen may stay unsaved before one warning is sent for the episode;
// it is three times the store's one-minute touch interval (machineTouchInterval in internal/store/delivery.go).
const defaultMachineSeenStaleThreshold = 3 * time.Minute

// errMachineSeenNotSaved is the fixed phrase for a last_seen that has stayed unpersisted past the threshold.
var errMachineSeenNotSaved = errors.New("the machine's last-seen time has not been saved for minutes")

// machineSeenFlusher persists activity the read loop recorded in memory on the ping cadence, so a slow writer never stalls frames.
func (s *Server) machineSeenFlusher(ctx context.Context, c *machineConn) {
	interval := s.MachinePingInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	flushTimeout := s.machineSeenFlushTimeout
	if flushTimeout <= 0 {
		flushTimeout = defaultMachineSeenFlushTimeout
	}
	staleThreshold := s.machineSeenStaleThreshold
	if staleThreshold <= 0 {
		staleThreshold = defaultMachineSeenStaleThreshold
	}
	touch := s.machineSeenTouch
	if touch == nil {
		touch = s.Store.TouchMachine
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	// Teardown must not wait out a flush bound: a stopped connection cancels the flush in flight.
	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()
	telemetry.Go(ctx, func() {
		defer cancelConn()
		select {
		case <-c.done:
		case <-connCtx.Done():
		}
	})
	for {
		select {
		case <-c.done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			seen := c.lastSeen.Load()
			if seen <= c.lastSeenPersisted.Load() {
				continue
			}
			flushCtx, cancel := context.WithTimeout(connCtx, flushTimeout)
			err := touch(flushCtx, c.id)
			cancel()
			if err != nil {
				c.lastSeenFlushFailures.Add(1)
				if errors.Is(err, context.DeadlineExceeded) {
					// A writer held past the bound is expected under load; the next tick retries.
					log.Printf("machine %s: recording that the machine is alive: %v", c.id, err)
				} else {
					telemetry.ReportWarning(ctx, "machine", fmt.Errorf("recording that the machine is alive: %w", err))
				}
				if c.noteSeenFlushFailed(time.Now(), staleThreshold) {
					telemetry.ReportWarning(ctx, "machine", errMachineSeenNotSaved)
				}
				continue
			}
			c.lastSeenPersisted.Store(seen)
			c.noteSeenFlushed()
		}
	}
}

func (s *Server) machinePinger(ctx context.Context, c *machineConn) {
	interval := s.MachinePingInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.done:
			return
		case <-ctx.Done():
			return
		case <-ticker.C:
			if s.Auth.VerifyMachineKeyHash(ctx, c.id, c.keyHash) != nil {
				_ = c.conn.Close(websocket.StatusPolicyViolation, "machine credential revoked")
				c.stop()
				return
			}
			if s.activeConnection(c) {
				if err := s.enqueuePendingSpawns(ctx, c); err != nil {
					c.stop()
					return
				}
			}
			deadAfter := s.machineDeadAfter
			if deadAfter <= 0 {
				deadAfter = 60 * time.Second
			}
			if !c.readerPaused.Load() && time.Since(time.Unix(0, c.lastSeen.Load())) > deadAfter {
				c.stop()
				return
			}
			if c.send(protocol.Frame{V: protocol.Version, Type: protocol.Ping, MachineID: c.id}) != nil {
				return
			}
		}
	}
}

func (s *Server) authorizeAgentFrame(ctx context.Context, c *machineConn, frame protocol.Frame) (string, bool) {
	if frame.AgentID == "" {
		return "forbidden", false
	}
	c.boundMu.RLock()
	generation, ok := c.bound[frame.AgentID]
	c.boundMu.RUnlock()
	if !ok {
		return "forbidden", false
	}
	agent, err := s.Store.AgentRuntimeByID(ctx, frame.AgentID)
	if err != nil {
		return "unauthorized", false
	}
	if agent.Revoked || agent.MachineID != c.id {
		// A late frame (the supervisor's ack of a stop it applied) for an agent that is already stopped or removed is the protocol
		// racing itself, not a fault: expected, so it is refused without a report. Any other unauthorized frame still reports.
		return "unauthorized", agent.Revoked && agent.MachineID == c.id
	}
	if frame.TurnID != "" && (frame.Type == protocol.Ack || frame.Type == protocol.Activity || frame.Type == protocol.Usage || frame.Type == protocol.Compaction || frame.Type == protocol.NativeSessionStarted || frame.Type == protocol.Answer || frame.Type == protocol.Process) {
		owner, err := s.Store.TurnOwner(ctx, frame.TurnID)
		if err != nil || owner != "" && owner != c.journalID {
			return "forbidden", false
		}
	}
	if frame.Generation != generation || agent.Generation != generation {
		if frame.Type == protocol.Answer || frame.Type == protocol.NativeSessionStarted {
			if old, ok := c.journaled[frame.TurnID]; ok && old.agentID == frame.AgentID && old.generation == frame.Generation {
				return "", false
			}
		}
		// A retiring instance (the one the server holds as retiring, or an older build whose hello said restart-pending) speaks for an
		// agent the newer instance has already taken: its frames of an older generation are the swap racing itself, the same protocol
		// working a stale_rev ack is, and are refused without a report (AIMEBU_V2-Z). A stale generation from the active connection,
		// or one newer than the server knows, still reports: neither is explained by a retire.
		if frame.Generation <= generation && frame.Generation <= agent.Generation && s.connRetiring(c) {
			return "stale_generation", true
		}
		return "stale_generation", false
	}
	return "", false
}

// agentFrameError classifies an agent frame handler error for the supervisor's error frame. Only unclassified
// failures are reported; a refusal the protocol knows is logged only.
func agentFrameError(err error) (code string, report bool) {
	switch {
	case errors.Is(err, store.ErrConflict):
		return "conflict", false
	case errors.Is(err, store.ErrForbidden):
		return "forbidden", false
	case errors.Is(err, store.ErrStaleGeneration):
		return "stale_generation", false
	case errors.Is(err, store.ErrStaleRev):
		// A control (or a spawn) that an older desired_rev left behind: the expected race of a stop or a
		// change arriving while the supervisor acks what it had. The newer control is already on its way, so
		// the machine converges; nothing is reported.
		return "stale_rev", false
	case errors.Is(err, store.ErrAlreadyTerminal):
		// A process exit for a turn that is already terminal in the other state (exited vs killed): the turn cannot change any
		// more, so the supervisor's journal settles the refused exit instead of resending it forever.
		return "already_terminal", false
	case errors.Is(err, store.ErrInvalidTransition):
		return "invalid_transition", false
	case errors.Is(err, store.ErrResumeWorktreeGone):
		// The room worktree was removed: the supervisor treats worktree_gone as a quiet refusal, like the other
		// classified codes, and never reports it.
		return "worktree_gone", false
	default:
		return "invalid_request", true
	}
}

// connRetiring says the connection is the machine's retiring instance. The flag is written by a newer instance's hello under machineMu
// while this connection's frames are being read on another goroutine, so the read takes the lock too. The caller holds no lock.
func (s *Server) connRetiring(c *machineConn) bool {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	return c.retiring
}

func (s *Server) handleAgentFrame(ctx context.Context, c *machineConn, frame protocol.Frame, timing *answerFrameTiming) error {
	s.maintenanceMu.RLock()
	defer s.maintenanceMu.RUnlock()
	switch frame.Type {
	case protocol.SpawnResult:
		if frame.ReqID != fmt.Sprintf("%s/%d", frame.AgentID, frame.Generation) {
			return store.ErrConflict
		}
		if frame.Result != "ok" {
			reason := frame.Message
			checkoutGone := protocol.IsSpawnCheckoutGone(frame.Message)
			if checkoutGone {
				reason = protocol.SpawnRefusedWorktreeGone
			}
			if err := s.Store.FailSpawn(ctx, frame.AgentID, frame.Generation, reason); err != nil {
				return err
			}
			s.spawnMu.Lock()
			delete(s.spawnKeys, fmt.Sprintf("%s/%d", frame.AgentID, frame.Generation))
			s.spawnMu.Unlock()
			// A supervisor's refusal of an unconfirmed previous process or of a checkout folder that is gone is the
			// protocol working: it reports the outcome itself. The failure is recorded above and logged here; a report
			// to telemetry or an error frame back would report the supervisor's own decision to it a second time. Every
			// other error spawn_result is an unclassified failure and keeps its report.
			if checkoutGone {
				log.Printf("spawn refused by the supervisor: agent=%s generation=%d reason=%s detail=%s", frame.AgentID, frame.Generation, reason, frame.Message)
				return nil
			}
			if frame.Message == protocol.SpawnRefusedUnconfirmed {
				log.Printf("spawn refused by the supervisor: agent=%s generation=%d reason=%s", frame.AgentID, frame.Generation, frame.Message)
				return nil
			}
			return errors.New("spawn failed: " + frame.Message)
		}
		if err := s.Store.ConfirmSpawn(ctx, frame.AgentID, frame.Generation); err != nil {
			return err
		}
		s.spawnMu.Lock()
		delete(s.spawnKeys, fmt.Sprintf("%s/%d", frame.AgentID, frame.Generation))
		s.spawnMu.Unlock()
		return nil
	case protocol.Ack:
		if frame.Level == "control" {
			if !s.controlAckOwner(ctx, c, frame.AgentID) {
				return nil
			}
			rev, err := strconv.ParseInt(frame.Ref, 10, 64)
			if err != nil || !c.sentControlRevision(frame.AgentID, rev) {
				return nil
			}
			if !c.supportsStopReplay {
				// A legacy supervisor acks as soon as it sees a control. A
				// replay can be acknowledged while the process is still live,
				// and observed=stopped may predate an offline delivery.
				if c.replayedControlRevision(frame.AgentID, rev) {
					return nil
				}
				card, err := s.Store.AgentCardByID(ctx, frame.AgentID)
				if errors.Is(err, sql.ErrNoRows) {
					return nil // an agent that is gone has nothing left to confirm
				}
				if err != nil {
					return err
				}
				if card.Observed != "stopped" {
					return nil
				}
			}
			return s.Store.AckAgentControl(ctx, frame.AgentID, frame.Generation, frame.Ref)
		}
		return s.Store.AckTurnWithStart(ctx, frame.TurnID, frame.AgentID, frame.Generation, frame.Level, frame.ConversationStart)
	case protocol.Activity, protocol.Usage, protocol.Compaction:
		data, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		epoch := c.progressEpoch
		if !c.supportsToolProgress {
			epoch = 0
		}
		outcome, err := s.Store.RecordTurnEventWithProgress(ctx, frame.TurnID, frame.AgentID, frame.SourceEventID, frame.Type, frame.Summary, data, epoch)
		if err != nil {
			return err
		}
		if outcome.Tripped {
			c.workers.Add(1)
			telemetry.Go(ctx, func() {
				defer c.workers.Done()
				s.finishCompactionLoopGuard(ctx, c, outcome)
			})
		}
		return nil
	case protocol.NativeSessionStarted:
		return s.Store.RecordNativeSessionStarted(ctx, frame.TurnID, frame.AgentID, frame.Generation,
			frame.SourceEventID, frame.NativeSessionHandle, frame.NativeSessionCWD, frame.NativeSessionRecreated)
	case protocol.Answer:
		var phases *store.AnswerPhases
		if timing != nil {
			phases = timing.phases
		}
		owner, generation, err := s.Store.TurnBinding(ctx, frame.TurnID)
		phases.Mark(store.PhaseTurnBinding)
		if err != nil {
			return err
		}
		if owner != frame.AgentID {
			return store.ErrForbidden
		}
		if generation != frame.Generation {
			return store.ErrStaleGeneration
		}
		if frame.AnswerTooLarge {
			if frame.Candidate != "" {
				return store.ErrConflict
			}
		} else {
			sum := sha256.Sum256([]byte(frame.Candidate))
			if frame.Digest != hex.EncodeToString(sum[:]) {
				return store.ErrConflict
			}
		}
		mode, err := s.Store.TurnMode(ctx, frame.TurnID)
		phases.Mark(store.PhaseTurnMode)
		if err != nil {
			return err
		}
		var parsed answer.Candidate
		var parseErr error
		if frame.AnswerTooLarge {
			parseErr = fmt.Errorf("%w: answer too large (max 2 MiB)", answer.ErrInvalid)
		} else {
			parsed, parseErr = answer.Parse([]byte(frame.Candidate), mode == "diagnostic")
		}
		input := store.AnswerInput{TurnID: frame.TurnID, AgentID: frame.AgentID, Generation: frame.Generation,
			AnswerRev: frame.AnswerRev, Digest: frame.Digest, Candidate: []byte(frame.Candidate), AnswerTool: frame.AnswerTool, Phases: phases}
		if parseErr != nil {
			input.ParseError = parseErr.Error()
			input.ParseErrorClass = answer.ErrorClass(parseErr)
		} else {
			input.Parsed = &parsed
			if timing != nil {
				timing.parsed = len(parsed.Messages)
			}
		}
		if strings.TrimSpace(frame.Candidate) == "" {
			// An empty answer says nothing about why: keep what the harness reported, so the next one can be diagnosed.
			exitCode, stderrTail, _ := s.Store.TurnExitEvidence(ctx, frame.TurnID)
			log.Printf("machine %s: empty answer: agent=%s turn=%s mode=%s exit_code=%s stderr_tail=%q", c.id, frame.AgentID, frame.TurnID, mode, exitCode, stderrTail)
		}
		phases.Mark(store.PhasePre)
		applyAnswer := s.applyAnswer
		if applyAnswer == nil {
			applyAnswer = s.Store.ApplyAnswer
		}
		receipt, err := applyAnswer(ctx, input)
		if timing != nil {
			timing.committed = len(receipt.MessageIDs)
		}
		if err == nil {
			// A silent turn's notice may have been written: start reading the end of the turn for the agents it wakes.
			s.prefetchNoticeOutputs(ctx)
		}
		if errors.Is(err, store.ErrConflict) {
			sendErr := c.send(protocol.Frame{V: protocol.Version, Type: protocol.Receipt, TurnID: frame.TurnID, AnswerRev: frame.AnswerRev, Digest: frame.Digest, Result: "conflict"})
			phases.Mark(store.PhasePost)
			return sendErr
		}
		if err != nil {
			return err
		}
		// One line per answered turn, so a turn that ended without a message (or was held) can be found in the server log without the database.
		heldReason := receipt.HeldReason
		if heldReason == "" {
			heldReason = "none"
		}
		log.Printf("machine %s: turn answered: agent=%s turn=%s mode=%s result=%s messages=%d held_reason=%s", c.id, frame.AgentID, frame.TurnID, mode, receipt.Result, len(receipt.MessageIDs), heldReason)
		for _, extra := range receipt.Additional {
			if err := c.send(answerReceiptFrame(extra)); err != nil {
				phases.Mark(store.PhasePost)
				return err
			}
		}
		sendErr := c.send(answerReceiptFrame(receipt))
		phases.Mark(store.PhasePost)
		return sendErr
	case protocol.Process:
		if frame.Exit == nil {
			return errors.New("missing process exit")
		}
		exit := *frame.Exit
		if c.id == s.localSupervisorID() {
			exit = s.localSupervisorRestartExit(frame.TurnID, exit)
		}
		if err := s.Store.RecordProcessInfo(ctx, frame.TurnID, frame.AgentID, frame.Generation, exit); err != nil {
			return err
		}
		// A recovery may have been handed to the lead: start reading the end of the failed turn for it.
		s.prefetchNoticeOutputs(ctx)
		s.noteProviderLimit(ctx, frame.AgentID)
		if err := s.Store.ConfirmAgentProcessExit(ctx, frame.AgentID); err != nil {
			return err
		}
		return c.send(protocol.Frame{V: protocol.Version, Type: protocol.Ack, TurnID: frame.TurnID, Level: "process"})
	default:
		return errors.New("unknown agent frame")
	}
}

func (s *Server) controlAckOwner(ctx context.Context, c *machineConn, agentID string) bool {
	owner, err := s.Store.AgentOpenTurnOwner(ctx, agentID)
	if err != nil {
		return false
	}
	if owner != "" {
		return owner == c.journalID
	}
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	for _, retiring := range s.retiringMachines[c.id] {
		retiring.warmMu.Lock()
		warm := retiring.warm
		holds := false
		if warm != nil {
			for _, agent := range warm.Agents {
				if agent.AgentID == agentID {
					holds = true
					break
				}
			}
		}
		retiring.warmMu.Unlock()
		if holds {
			return retiring == c
		}
	}
	return s.machines[c.id] == c
}

func answerReceiptFrame(receipt store.AnswerReceipt) protocol.Frame {
	details, _ := json.Marshal(map[string]any{"held_reason": receipt.HeldReason, "error": receipt.Error, "message_ids": receipt.MessageIDs, "warnings": receipt.Warnings})
	return protocol.Frame{V: protocol.Version, Type: protocol.Receipt, TurnID: receipt.TurnID, AnswerRev: receipt.AnswerRev,
		Digest: receipt.Digest, Result: receipt.Result, Details: details}
}

// ErrSupervisorUpdateNeeded is a delivery the machine's supervisor cannot be trusted with: it works on a copy of a Claude Code session, and
// the supervisor does not advertise supports_session_fork.
var ErrSupervisorUpdateNeeded = errors.New("supervisor_update_needed")

// Dispatch is the T6a test hook. T8 will select queued notes and build these
// deliveries; this boundary applies admission checks before enqueueing.
func (s *Server) Dispatch(ctx context.Context, delivery protocol.Delivery) error {
	agent, err := s.Store.AgentRuntimeByID(ctx, delivery.AgentID)
	if err != nil {
		return err
	}
	c, err := s.machineForID(agent.MachineID)
	if err != nil {
		return err
	}
	blocked, err := s.handoverBlocked(ctx, agent.MachineID, delivery.AgentID)
	if err != nil {
		return err
	}
	if blocked {
		return ErrMachineUnavailable
	}
	if agent.Tool == "codex" && s.codexWatch.Load() != nil {
		// Before a Codex turn starts on the host, the live login is looked at again: one a running session wrote back after a switch is put right
		// first, so the turn starts on the installed login.
		if host, err := s.Store.HostMachine(ctx); err == nil && host.ID == agent.MachineID {
			s.checkCodexOverwrite()
		}
	}
	if err := s.Auth.VerifyMachineKeyHash(ctx, c.id, c.keyHash); err != nil {
		_ = c.conn.Close(websocket.StatusPolicyViolation, "machine credential revoked")
		c.stop()
		return err
	}
	// Checked on every delivery, not once at spawn: the machine may have reconnected with an older supervisor since. One that does not know
	// the flag would run `claude --resume <original>` without --fork-session, writing into the original transcript for good.
	if delivery.ForkSession && !c.supportsSessionFork {
		return ErrSupervisorUpdateNeeded
	}
	if delivery.ImportLegacySession && !c.supportsLegacySessionCopy {
		return ErrSupervisorUpdateNeeded
	}
	// A supervisor that does not know launch_path would start Claude in the canonical folder, where a session made under a link is not found.
	if delivery.LaunchPath != "" && !c.supportsLaunchPath {
		return ErrSupervisorUpdateNeeded
	}
	// A supervisor that does not know providers would start OpenCode without the endpoint its model names, and one that only knows stored
	// providers cannot resolve the id-only provider document a turn carries now.
	if len(delivery.Providers) > 0 && (!c.supportsProviders || !c.supportsProviderIDs) {
		return ErrSupervisorUpdateNeeded
	}
	refused, err := s.refusedAgent(ctx, agent.MachineID, delivery.Agent.Tool, delivery.Agent.Variant, delivery.Agent.LauncherID)
	if err != nil {
		return err
	}
	if refused {
		return errDockerOnly
	}
	delivery.Agent.RoleKey = agent.RoleKey
	delivery.ProjectSlug = agent.ProjectSlug
	delivery.DockerOnly, err = s.dockerOnly(ctx)
	if err != nil {
		return err
	}
	delivery.WarmIdleSeconds, err = s.warmIdleToSend(ctx)
	if err != nil {
		return err
	}
	// Codex warms within the shared window now; the flag stays on the
	// frames only so a supervisor of the previous build, which still gates on it, keeps warm too.
	delivery.CodexWarmEnabled = true
	keep, err := s.keepAliveConfig(ctx)
	if err != nil {
		return err
	}
	delivery.KeepAliveSettings = keep.settingsFor(delivery.Agent.Tool)
	if c.supportsCompactionSetting {
		delivery.Compaction, err = s.Store.ResolvedCompactionSetting(ctx, delivery.AgentID)
		if err != nil {
			return err
		}
	} else {
		delivery.Compaction = nil
	}
	if c.supportsToolCatalogRev {
		// The full catalogue for the agent's role (submit_answer included): the server does not know which harness offers it, and a restart on a change to it is cheap.
		delivery.ToolCatalogRev = agenttools.CatalogRevision(true, agent.IsDispatcher())
	}
	c.boundMu.RLock()
	generation, ok := c.bound[delivery.AgentID]
	c.boundMu.RUnlock()
	if !ok || generation != delivery.Generation {
		return store.ErrStaleGeneration
	}
	if err := s.grantHandoverKey(ctx, c, delivery.AgentID, delivery.Generation); err != nil {
		return err
	}
	for _, note := range delivery.Notes {
		if len(note.Attachments) == 0 {
			continue
		}
		keyHash, revoked, err := s.Store.AgentKeyByID(ctx, delivery.AgentID)
		if err != nil {
			return err
		}
		if revoked || keyHash == "" {
			return store.ErrForbidden
		}
		delivery.AttachmentBearer = attachmentBearer(keyHash, delivery.TurnID)
		break
	}
	// A notice about a worker's turn carries the end of that turn's output; read before the turn is admitted, so a slow machine delays
	// only this delivery and never leaves an admitted turn unsent.
	s.addWorkerOutput(ctx, &delivery)
	noteIDs := make([]string, 0, len(delivery.Notes))
	for _, note := range delivery.Notes {
		noteIDs = append(noteIDs, note.NoteID)
	}
	if err := s.Store.AdmitTurn(ctx, store.Admission{TurnID: delivery.TurnID, AgentID: delivery.AgentID, MachineID: agent.MachineID, Generation: delivery.Generation, DesiredRev: delivery.DesiredRev, NoteIDs: noteIDs,
		HandoffOutcomeRequired: c.supportsHandoffOutcome, SupportsEffort: c.supportsEffort, JournalID: c.journalID, NativeSessionHandle: delivery.NativeSessionHandle}); err != nil {
		return err
	}
	if delivery.CompactRequestID != "" && !c.supportsCompactRequest {
		if err := s.Store.SettleAgentCompact(ctx, delivery.CompactRequestID, delivery.AgentID, "failed", "needs a newer supervisor"); err != nil {
			return err
		}
		delivery.CompactRequestID = ""
	}
	return c.send(protocol.DeliverFrame(delivery))
}

// maxProbeFolders bounds how many of a machine's project folders are handed to its supervisor to ask a container launcher from.
const maxProbeFolders = 8

// notifyWarmWorking refreshes agent cards when a live warm process starts a
// turn. The settled idle report precedes the process event, which refreshes
// the card at the other edge of the turn.
func (s *Server) notifyWarmWorking(ctx context.Context, c *machineConn, previous, current *protocol.WarmReport) {
	wasBusy := make(map[string]bool)
	if previous != nil {
		for _, agent := range previous.Agents {
			if agent.State == "busy" {
				wasBusy[agent.AgentID] = true
			}
		}
	}
	for _, agent := range current.Agents {
		if agent.State != "busy" || wasBusy[agent.AgentID] {
			continue
		}
		runtime, err := s.Store.AgentRuntimeByID(ctx, agent.AgentID)
		if err != nil || runtime.MachineID != c.id {
			continue
		}
		if err := s.Store.Tx(ctx, func(tx *store.Tx) error {
			_, err := tx.AppendEvent(store.Event{Kind: "agent_warm_working", ProjectID: runtime.ProjectID, AgentID: runtime.ID})
			return err
		}); err != nil {
			telemetry.ReportWarning(ctx, "machine", fmt.Errorf("recording a warm process starting a turn: %w", err))
		}
	}
}

func (s *Server) machineForID(id string) (*machineConn, error) {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	c := s.machines[id]
	if c == nil {
		return nil, ErrMachineUnavailable
	}
	return c, nil
}

func (s *Server) machineConnections(id string) []*machineConn {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	var out []*machineConn
	if c := s.machines[id]; c != nil && !connectionClosed(c) {
		out = append(out, c)
	}
	for _, c := range s.retiringMachines[id] {
		if !connectionClosed(c) {
			out = append(out, c)
		}
	}
	return out
}

func (s *Server) sendMachineControl(id string, frame protocol.Frame) error {
	connections := s.machineConnections(id)
	if len(connections) == 0 {
		return ErrMachineUnavailable
	}
	var first error
	for _, c := range connections {
		c.boundMu.Lock()
		if c.bound == nil {
			c.bound = make(map[string]int)
		}
		c.bound[frame.AgentID] = frame.Generation
		c.boundMu.Unlock()
		if err := c.sendControl(frame); err != nil && first == nil {
			first = err
		}
	}
	return first
}

func (s *Server) machineForOwner(id, journalID string) (*machineConn, error) {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	if c := s.machines[id]; c != nil && !connectionClosed(c) && (journalID == "" || c.journalID == journalID) {
		return c, nil
	}
	if c := s.retiringMachines[id][journalID]; c != nil && !connectionClosed(c) {
		return c, nil
	}
	return nil, ErrMachineUnavailable
}

func connectionClosed(c *machineConn) bool {
	if c.done == nil {
		return false
	}
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (s *Server) activeConnection(c *machineConn) bool {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	return s.machines[c.id] == c
}

// handoverBlocked prevents a second process for an agent while an old instance still owns its turn or warm process.
func (s *Server) handoverBlocked(ctx context.Context, machineID, agentID string) (bool, error) {
	owner, err := s.Store.AgentOpenTurnOwner(ctx, agentID)
	if err != nil {
		return false, err
	}
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	if owner != "" && (s.machines[machineID] == nil || owner != s.machines[machineID].journalID) {
		return true, nil
	}
	for journalID, c := range s.retiringMachines[machineID] {
		if owner == journalID {
			return true, nil
		}
		// A closed connection's last warm report may still belong to a live process: a healthy instance reconnects every five seconds, so
		// only a report older than the grace is stale. Past it the instance is dead or wedged and the connected replacement is the
		// authority on the host's warm processes.
		if connectionClosed(c) && !s.warmReportFresh(c) {
			continue
		}
		c.warmMu.Lock()
		warm := c.warm
		if warm != nil {
			for _, agent := range warm.Agents {
				if agent.AgentID == agentID {
					c.warmMu.Unlock()
					return true, nil
				}
			}
		}
		c.warmMu.Unlock()
	}
	return false, nil
}

// retiringWarmGraceDefault is how long a closed retiring connection's frozen warm report still gates a delivery. A healthy supervisor
// reconnects within five seconds and its hello replaces the frozen entry before this passes; the local manager starts a sibling beside a
// held journal only after thirty seconds without a connection. A shorter grace would let a live process's report be forgotten while a
// second process starts; a longer one would hold a remote host's agents (no manager and no write-off runs there) far past the liveness
// bound. Tests shrink it through Server.retiringWarmGrace.
const retiringWarmGraceDefault = 30 * time.Second

// warmReportFresh says the connection's last warm report might still describe live processes.
func (s *Server) warmReportFresh(c *machineConn) bool {
	grace := s.retiringWarmGrace
	if grace == 0 {
		grace = retiringWarmGraceDefault
	}
	closed := c.closedAt.Load()
	return closed == 0 || time.Since(time.Unix(0, closed)) < grace
}

// dropClosedRetiringAfterWarm forgets a retiring instance whose connection has been gone past the warmth grace once the active instance has
// reported its own warm state. The disconnect path removes a retiring instance only for itself, and it has already run by the time the entry
// is looked at (machine.go:589), so one that dropped while it still had warm agents stays in retiringMachines with its last warm report
// frozen (machine.go:585). The connected replacement is the authority on the host's warm processes, so with its report in hand a dead
// entry may no longer refuse deliveries through handoverBlocked (machine.go:1499). A still-connected retiring instance keeps its entry:
// its harness may still run a turn with the key it holds. A freshly closed one keeps it until the grace passes.
func (s *Server) dropClosedRetiringAfterWarm(active *machineConn) {
	s.machineMu.Lock()
	defer s.machineMu.Unlock()
	if s.machines[active.id] != active || !active.helloAcked.Load() {
		return
	}
	for journalID, c := range s.retiringMachines[active.id] {
		if connectionClosed(c) && !s.warmReportFresh(c) {
			delete(s.retiringMachines[active.id], journalID)
		}
	}
	if len(s.retiringMachines[active.id]) == 0 {
		delete(s.retiringMachines, active.id)
	}
}

func (s *Server) machineForDispatch(id string) (*machineConn, error) {
	s.machineMu.Lock()
	c := s.machines[id]
	if c != nil && c.conn != nil && !c.helloAcked.Load() && c.pendingRetire != nil && !connectionClosed(c.pendingRetire) {
		c = c.pendingRetire
	}
	s.machineMu.Unlock()
	if c == nil {
		return nil, ErrMachineUnavailable
	}
	if connectionClosed(c) {
		return nil, ErrMachineUnavailable
	}
	if c.conn != nil && !c.helloAcked.Load() {
		return nil, ErrMachineUnavailable
	}
	return c, nil
}

// markRestartNotice marks the answer as the restart-or-maintenance 503 the agent's toolbox turns into its restart notice (internal/agenttools), so the
// telemetry middleware keeps the generic report to itself.
func markRestartNotice(w http.ResponseWriter) {
	if marked, ok := w.(interface{ MarkRestartNotice() }); ok {
		marked.MarkRestartNotice()
	}
}

// localSupervisorRestartWindow is how long a missing local supervisor connection is read as the restart or start-up window rather than an outage:
// the supervisor starts after the listener and reconnects across a server restart in seconds, so a window many times that covers the restarts,
// while a supervisor that has been gone longer is genuinely unavailable and its 503s are reported again.
const localSupervisorRestartWindow = 10 * time.Minute

// localSupervisorRestartWindowOpen says the local supervisor's connection is missing inside a bounded window, judged only by timestamps: the
// latest of when a connection was registered or ended (the supervisor reconnects across a server restart, and a long-lived connection's
// disconnect is itself the start of the gap), when a deliberate restart was asked for (forceLocalSupervisorRestart, which can replace a
// long-lived connection whose registration is long past), and — before the first connection — when the server was configured for the
// supervisor (it starts after the listener). The latest wins: an old restart must not close a new gap's window (the gap's own timestamps
// are newer), and a newer registration must not widen an expired restart. A pending flag is never enough on its own: a replacement that
// never connects leaves it set, and past the window the supervisor is genuinely gone and its 503s are reported again.
func (s *Server) localSupervisorRestartWindowOpen() bool {
	latest := int64(0)
	if seen := s.localSupervisorLastSeen.Load(); seen > latest {
		latest = seen
	}
	if restarted := s.localSupervisorRestartAt.Load(); restarted > latest {
		latest = restarted
	}
	if latest != 0 {
		return time.Since(time.Unix(latest, 0)) < localSupervisorRestartWindow
	}
	if configured := s.localSupervisorConfiguredAt.Load(); configured != 0 {
		return time.Since(time.Unix(configured, 0)) < localSupervisorRestartWindow
	}
	return false
}

// markLocalSupervisorSeen records when a local supervisor connection was last present (registered at machineSocket, or the moment its
// connection ended), opening (or widening) the restart window.
func (s *Server) markLocalSupervisorSeen() {
	s.localSupervisorLastSeen.Store(time.Now().Unix())
}

// machineUnavailable answers the 503 a call gets because the machine that would serve it is not connected. When that machine is the local
// supervisor and its missing connection is still inside the bounded restart or start-up window (localSupervisorRestartWindowOpen), the agent's
// toolbox already turns the answer into its restart notice and retries it (internal/agenttools), so the answer is marked for the telemetry
// middleware, which keeps the generic report to itself. A supervisor that has been gone longer, or any other machine, keeps its report.
func (s *Server) machineUnavailable(w http.ResponseWriter, machineID string, err error, message string) {
	if errors.Is(err, ErrMachineUnavailable) && machineID != "" && machineID == s.localSupervisorID() && s.localSupervisorRestartWindowOpen() {
		markRestartNotice(w)
	}
	apiError(w, http.StatusServiceUnavailable, "machine_unavailable", message)
}
