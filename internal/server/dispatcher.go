package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// Dispatcher makes one serial pass. Machine delivery can fail after durable
// preparation; in that case the never-sent turn is removed and its notes stay
// queued. Once queued on the socket, journal reconciliation owns uncertainty.
// A pass runs when any committed change can have created dispatch work (the
// store wakes it) and at a slow fallback tick for everything else.
type Dispatcher struct {
	Server                   *Server
	mu                       sync.Mutex
	lastRoom                 map[string]string
	inFlight                 map[string]specialFlight
	failures                 map[string]dispatchFailure
	dockerHeld               map[string]bool         // agents held by Only run agents in docker (a native launcher), said once in their rooms
	dockerUnchecked          map[string]bool         // agents held because their launcher could not be read, said once (apart from dockerHeld, so the native-launcher note is never swallowed)
	forkHeld                 map[string]*machineConn // agents whose copy-of-a-session turn waits for a supervisor that can fork, and the connection told so
	lastProviderLimitSweep   time.Time
	lastIdleWorkerSweep      time.Time
	lastDispatcherStallSweep time.Time
	lastWorktreeSweep        time.Time
	lastWorktreeRecheck      time.Time
	worktreeSweepRunning     atomic.Bool
	cleanupMu                sync.Mutex
	cleanupRunning           bool
	lastCleanup              time.Time
	// wake carries one coalesced signal per pass: a write that can create
	// dispatch work sends into it without blocking, and the run loop consumes
	// one signal per pass, so a burst of writes costs one pass.
	wake chan struct{}
	// passes counts the passes run, for tests that show an idle server lets
	// the fallback tick, not a busy loop, drive it.
	passes atomic.Int64
}

type dispatchFailure struct {
	count   int
	retryAt time.Time
}
type specialFlight struct {
	connection *machineConn
	sentAt     time.Time
}

func dispatchBackoff(failures int) time.Duration {
	if failures < 1 {
		return 0
	}
	if failures > 8 {
		failures = 8
	}
	delay := 200 * time.Millisecond * time.Duration(1<<(failures-1))
	if delay > 30*time.Second {
		return 30 * time.Second
	}
	return delay
}

func NewDispatcher(server *Server) *Dispatcher {
	d := &Dispatcher{Server: server, lastRoom: make(map[string]string), inFlight: make(map[string]specialFlight), failures: make(map[string]dispatchFailure), forkHeld: make(map[string]*machineConn), dockerHeld: make(map[string]bool), dockerUnchecked: make(map[string]bool), wake: make(chan struct{}, 1), lastWorktreeSweep: time.Now()}
	// Every committed change that can create dispatch work wakes the next pass
	// at once; the store drops extra wakes and the fallback tick covers the
	// rest (a schedule falling due, a sweep's effect, a lost signal).
	server.Store.SetDispatchWake(d.Wake)
	server.setDispatchWake(d.Wake)
	return d
}

// Wake asks for one more pass without blocking. It coalesces: a signal already
// waiting covers any number of further changes, and a wake arriving during a
// pass is kept for the next one by the channel's one free slot.
func (d *Dispatcher) Wake() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

// setDispatchWake installs the server-side wake (a machine connecting), and
// wakeDispatch calls it without blocking; both mirror the store's hook, which
// covers writes. One dispatcher per server: a later install replaces an
// earlier one.
func (s *Server) setDispatchWake(wake func()) {
	s.wakeMu.Lock()
	s.wakeFn = wake
	s.wakeMu.Unlock()
}

func (s *Server) wakeDispatch() {
	s.wakeMu.Lock()
	wake := s.wakeFn
	s.wakeMu.Unlock()
	if wake != nil {
		wake()
	}
}

func (d *Dispatcher) Pass(ctx context.Context) (int, error) {
	d.passes.Add(1)
	// Marks this pass's own writes so the store does not wake the pass again
	// for them; a pass that created work for another writer is woken by it.
	ctx = context.WithValue(ctx, store.DispatchPassContextKey{}, true)
	if d.Server.maintenance.Load() {
		return 0, nil
	}
	d.Server.maintenanceMu.RLock()
	defer d.Server.maintenanceMu.RUnlock()
	if d.Server.maintenance.Load() {
		return 0, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if time.Since(d.lastProviderLimitSweep) >= time.Minute {
		if err := d.Server.Store.AdvanceProviderLimits(ctx); err != nil {
			return 0, err
		}
		d.lastProviderLimitSweep = time.Now()
	}
	// The idle-worker watchdog runs at most once a minute: its trigger is minutes wide, so a faster sweep would only re-read
	// the same idle stretches.
	if time.Since(d.lastIdleWorkerSweep) >= time.Minute {
		if err := d.Server.Store.SweepIdleWorkers(ctx, time.Now()); err != nil {
			return 0, err
		}
		d.lastIdleWorkerSweep = time.Now()
	}
	// The dispatcher-stall sweep runs beside the idle-worker watchdog at most once a minute, before queued turns are
	// dispatched, so a completed assignment whose dispatcher settled idle is noticed within one pass after its wake.
	if time.Since(d.lastDispatcherStallSweep) >= time.Minute {
		if err := d.Server.Store.SweepDispatcherStalls(ctx, time.Now()); err != nil {
			return 0, err
		}
		d.lastDispatcherStallSweep = time.Now()
	}
	if err := d.Server.Store.AdvanceUsageDays(ctx); err != nil {
		return 0, err
	}
	if _, err := d.Server.Store.AdvanceSchedules(ctx, time.Now()); err != nil {
		return 0, err
	}
	controls, failures, err := d.Server.Store.AdvanceRoomClosures(ctx, store.RoomCloseGrace)
	if err != nil {
		return 0, err
	}
	for _, failure := range failures {
		log.Printf("room close %s: %v", failure.RoomID, failure.Err)
		telemetry.ReportError(ctx, "dispatcher", fmt.Errorf("room close: %w", failure.Err))
	}
	d.Server.sendRoomControls(ctx, controls)
	// The close sweep removes a closed room's clean worktree at most once a minute, a few rooms at a time, so a batch of closures
	// spreads its git work over passes. A restart waits out the first minute too: the worktrees have waited this long already.
	if time.Since(d.lastWorktreeSweep) >= time.Minute {
		d.lastWorktreeSweep = time.Now()
		d.startWorktreeSweep(ctx)
	}
	// The re-check of the preserved closed-room worktrees (the keeps for a person, refusals included) runs at server start
	// and then on its slow cadence: the field starts at zero, so the first pass finds it due, and each run re-arms it. A run the
	// close sweep's hold skipped re-arms nothing, so the next pass tries again rather than an hour later.
	if time.Since(d.lastWorktreeRecheck) >= worktreeRecheckInterval {
		if d.startWorktreeRecheck(ctx) {
			d.lastWorktreeRecheck = time.Now()
		}
	}
	d.scheduleCleanup(ctx)
	// A team-flow change or the agents it left interrupted is the only step
	// here with its own state machine; with none under way the store's cached
	// answer says so and the pass pays nothing for it.
	if d.Server.Store.TeamFlowMigrationBusy() {
		migrationControls, err := d.Server.Store.AdvanceTeamFlowMigrations(ctx)
		if err != nil {
			return 0, err
		}
		d.sendMigrationControls(ctx, migrationControls)
	}
	switchControls, err := d.Server.Store.AdvanceAgentSwitchesAllowed(ctx, d.Server.machineAllowedForDispatch)
	if err != nil {
		return 0, err
	}
	for _, card := range switchControls {
		if card.Desired == "not_accepting" {
			d.Server.sendRoomControls(ctx, []store.AgentCard{card})
			continue
		}
		if machine, err := d.Server.machineForDispatch(card.MachineID); err == nil {
			if pending, ok, err := d.Server.Store.PendingSpawnByID(ctx, card.ID); err == nil && ok {
				if err := d.Server.sendPendingSpawn(ctx, machine, pending); err != nil {
					log.Printf("agent switch spawn %s: %v", card.ID, err)
					telemetry.ReportError(ctx, "dispatcher", fmt.Errorf("agent switch spawn: %w", err))
				}
			}
		}
	}
	if err := d.Server.advancePoolRespawns(ctx); err != nil {
		return 0, err
	}
	clearControls, err := d.Server.Store.AdvanceAgentContextClears(ctx)
	if err != nil {
		return 0, err
	}
	for _, card := range clearControls {
		// The remote-machines guard applies to the fresh process a context clear starts, like the agent-control route.
		if machine, err := d.Server.machineForDispatchAllowed(card.MachineID); err == nil {
			if pending, ok, err := d.Server.Store.PendingSpawnByID(ctx, card.ID); err == nil && ok {
				if err := d.Server.sendPendingSpawn(ctx, machine, pending); err != nil {
					log.Printf("context clear spawn %s: %v", card.ID, err)
				}
			}
		}
	}
	if _, err := d.Server.Store.ExpireBlockedSpecialTurns(ctx); err != nil {
		return 0, err
	}
	for turnID, flight := range d.inFlight {
		if time.Since(flight.sentAt) > 5*time.Second {
			delete(d.inFlight, turnID)
			continue
		}
		state, err := d.Server.Store.DeliveryState(ctx, turnID)
		if err != nil || state.Exec != "pending" {
			delete(d.inFlight, turnID)
			continue
		}
		agentID, _, err := d.Server.Store.TurnBinding(ctx, turnID)
		if err != nil {
			delete(d.inFlight, turnID)
			continue
		}
		agent, err := d.Server.Store.AgentRuntimeByID(ctx, agentID)
		if err != nil {
			delete(d.inFlight, turnID)
			continue
		}
		current, err := d.Server.machineForID(agent.MachineID)
		if err != nil || current != flight.connection {
			delete(d.inFlight, turnID)
		}
	}
	ids, err := d.Server.Store.QueuedAgentIDs(ctx)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, id := range ids {
		if failure := d.failures[id]; time.Now().Before(failure.retryAt) {
			continue
		}
		agent, err := d.Server.Store.AgentRuntimeByID(ctx, id)
		if err != nil {
			return count, err
		}
		machine, err := d.Server.machineForDispatch(agent.MachineID)
		if err != nil {
			continue
		}
		blocked, err := d.Server.handoverBlocked(ctx, agent.MachineID, id)
		if err != nil {
			return count, err
		}
		if blocked {
			continue
		}
		// A turn that forks a Claude Code session waits for a supervisor that can: asked before the turn is prepared, so the wait does not
		// churn turns, and said once in the agent's room.
		// The same wait for a turn that must start Claude in the spelling its session was saved under.
		// And for a turn on a custom OpenCode provider, which an older supervisor would start without the endpoint.
		if !machine.supportsSessionFork || !machine.supportsLaunchPath || !machine.supportsProviders || !machine.supportsProviderIDs || !machine.supportsLegacySessionCopy {
			// A failure here is this agent's, not the pass's: it is logged, the agent waits (fails closed, nothing is sent), and the
			// other agents go on.
			why := ""
			if !machine.supportsSessionFork {
				pending, err := d.Server.Store.AgentForkPending(ctx, id)
				if err != nil {
					log.Printf("dispatch: is %s a copy of a session still unnamed: %v", id, err)
					telemetry.ReportWarning(ctx, "dispatcher", fmt.Errorf("dispatch hold check: is an agent a copy of a session still unnamed: %w", err))
					continue
				}
				if pending {
					why = store.HeldForFork
				}
			}
			if why == "" && !machine.supportsLaunchPath {
				pending, err := d.Server.Store.AgentLaunchPathPending(ctx, id)
				if err != nil {
					log.Printf("dispatch: does %s need a launch spelling: %v", id, err)
					telemetry.ReportWarning(ctx, "dispatcher", fmt.Errorf("dispatch hold check: does an agent need a launch spelling: %w", err))
					continue
				}
				if pending {
					why = store.HeldForLaunchPath
				}
			}
			if why == "" && (!machine.supportsProviders || !machine.supportsProviderIDs) {
				pending, err := d.Server.Store.AgentProviderPending(ctx, id)
				if err != nil {
					log.Printf("dispatch: does %s run on a custom provider: %v", id, err)
					telemetry.ReportWarning(ctx, "dispatcher", fmt.Errorf("dispatch hold check: does an agent run on a custom provider: %w", err))
					continue
				}
				if pending {
					why = store.HeldForProviders
				}
			}
			if why == "" && !machine.supportsLegacySessionCopy {
				pending, err := d.Server.Store.AgentLegacyCopyPending(ctx, id)
				if err != nil {
					log.Printf("dispatch: does %s need an imported session copy: %v", id, err)
					telemetry.ReportWarning(ctx, "dispatcher", fmt.Errorf("dispatch hold check: does an agent need an imported session copy: %w", err))
					continue
				}
				if pending {
					why = store.HeldForLegacyCopy
				}
			}
			if why != "" {
				if d.forkHeld[id] != machine {
					if err := d.Server.Store.NoteSessionHeld(ctx, id, why); err != nil {
						log.Printf("dispatch: saying why %s is held: %v", id, err)
						telemetry.ReportWarning(ctx, "dispatcher", fmt.Errorf("dispatch: saying why an agent is held: %w", err))
						continue
					}
					d.forkHeld[id] = machine
				}
				continue
			}
		}
		delete(d.forkHeld, id)
		// Only run agents in docker: an agent on a native launcher is held before a turn is made for it, so its queued messages wait without a turn row being
		// created and cancelled on every pass (Dispatch refuses it too, as a backstop). Said once in its rooms.
		refused, err := d.Server.refusedAgent(ctx, agent.MachineID, agent.Tool, agent.Variant, agent.LauncherID)
		if err != nil {
			// Held, not sent: with the setting on, an agent whose launcher cannot be read may be a native one. Said once in its rooms, logged on every pass.
			log.Printf("dispatch: is %s on a native launcher: %v", id, err)
			telemetry.ReportWarning(ctx, "dispatcher", fmt.Errorf("dispatch: is an agent on a native launcher: %w", err))
			if on, onErr := d.Server.dockerOnly(ctx); onErr == nil && on {
				if !d.dockerUnchecked[id] {
					if noteErr := d.Server.Store.NoteDockerOnlyUnchecked(ctx, id); noteErr != nil {
						log.Printf("dispatch: saying why %s is held: %v", id, noteErr)
					} else {
						d.dockerUnchecked[id] = true
					}
				}
				continue
			}
			continue
		}
		if refused {
			if !d.dockerHeld[id] {
				if err := d.Server.Store.NoteDockerOnlyHeld(ctx, id); err != nil {
					log.Printf("dispatch: saying why %s is held: %v", id, err)
					continue
				}
				d.dockerHeld[id] = true
			}
			continue
		}
		delete(d.dockerHeld, id)
		delete(d.dockerUnchecked, id)
		delivery, ready, err := d.Server.Store.PrepareDispatch(ctx, id, d.lastRoom[id])
		if err != nil {
			return count, err
		}
		if !ready {
			continue
		}
		if _, ok := d.inFlight[delivery.TurnID]; ok {
			continue
		}
		if err := d.sendPrepared(ctx, delivery); err != nil {
			admitted, checkErr := d.Server.Store.TurnDispatchRequested(ctx, delivery.TurnID)
			if checkErr != nil {
				return count, errors.Join(err, checkErr)
			}
			if admitted {
				// Enqueue may fail after durable admission. Journal/hello owns
				// that uncertainty; sending the same turn again can rerun it.
				delete(d.failures, id)
				continue
			}
			failure := d.failures[id]
			failure.count++
			failure.retryAt = time.Now().Add(dispatchBackoff(failure.count))
			d.failures[id] = failure
			// Said once per run of failures: the agent is retried with a backoff and nothing else shows why its messages wait
			// (a stale generation, for one, leaves both the server's and the supervisor's logs empty).
			if failure.count == 1 {
				log.Printf("dispatch to %s failed, retrying with a backoff: %v", id, err)
			}
			if delivery.Mode == "normal" && delivery.ParentTurnID == "" {
				if cancelErr := d.Server.Store.CancelPreparedDispatch(ctx, delivery.TurnID); cancelErr != nil {
					return count, errors.Join(err, cancelErr)
				}
			} else if delivery.Mode != "normal" && failure.count >= 3 {
				if abandonErr := d.Server.Store.AbandonSpecialTurn(ctx, delivery.TurnID, "dispatch_failed"); abandonErr != nil {
					return count, errors.Join(err, abandonErr)
				}
				delete(d.failures, id)
			}
			continue
		}
		delete(d.failures, id)
		if delivery.Mode != "normal" {
			connection, _ := d.Server.machineForID(agent.MachineID)
			d.inFlight[delivery.TurnID] = specialFlight{connection: connection, sentAt: time.Now()}
		}
		if len(delivery.Notes) > 0 {
			d.lastRoom[id] = delivery.Notes[0].RoomID
		}
		count++
	}
	return count, nil
}

// errTurnAdmittedBeforeBusy marks the sendPrepared outcome where the turn was
// admitted before the busy answer reached the dispatcher. The join carries the
// SQLite busy text for the log, but retryBusy must not treat the outcome as
// retryable: the machine owns an admitted turn, and a repeat send can rerun it.
var errTurnAdmittedBeforeBusy = errors.New("the turn was admitted before the busy answer")

// sendPrepared sends one prepared turn, retrying while a transient busy answer
// lasts. A busy read the delivery makes before it admits the turn (the machine's
// credentials, the keep-alive and docker-only settings) used to be judged a
// dispatch failure: the freshly prepared turn was cancelled, the agent waited
// out a backoff, and the pass reported a count without the agent, while the
// database took writes again within milliseconds. Once the turn is admitted the
// machine owns it and a repeat send can rerun it, so only an unadmitted busy
// answer is retried, the way the event stream retries its own busy reads.
func (d *Dispatcher) sendPrepared(ctx context.Context, delivery protocol.Delivery) error {
	_, err := retryBusy(ctx, func() (struct{}, error) {
		sendErr := d.Server.Dispatch(ctx, delivery)
		if sendErr == nil || !isBusy(sendErr) {
			return struct{}{}, sendErr
		}
		admitted, checkErr := d.Server.Store.TurnDispatchRequested(ctx, delivery.TurnID)
		if checkErr != nil {
			return struct{}{}, errors.Join(sendErr, checkErr)
		}
		if admitted {
			// Not retryable: the machine owns the turn now. The sentinel tells
			// retryBusy to stop instead of judging the joined busy text, and the
			// join keeps the SQLite answer visible in the returned and logged
			// error.
			return struct{}{}, errors.Join(errTurnAdmittedBeforeBusy, sendErr)
		}
		return struct{}{}, sendErr
	})
	return err
}

// sendMigrationControls stops or holds the agents a team-flow change says to,
// and sends the spawn of one it started again to its machine at once.
func (d *Dispatcher) sendMigrationControls(ctx context.Context, cards []store.AgentCard) {
	for _, card := range cards {
		if card.Desired == "stopped" || card.Desired == "not_accepting" {
			d.Server.sendRoomControls(ctx, []store.AgentCard{card})
			continue
		}
		if machine, err := d.Server.machineForDispatchAllowed(card.MachineID); err == nil {
			if pending, ok, err := d.Server.Store.PendingSpawnByID(ctx, card.ID); err == nil && ok {
				if err := d.Server.sendPendingSpawn(ctx, machine, pending); err != nil {
					log.Printf("team flow migration spawn %s: %v", card.ID, err)
					telemetry.ReportError(ctx, "dispatcher", fmt.Errorf("team flow migration spawn: %w", err))
				}
			}
		}
	}
}

// sweepClosedWorktrees is the close sweep a pass starts: the closed rooms' worktrees, then, beside them in the same pass, the
// own worktrees of fully stopped agents; tests swap it to hold the sweep open.
var sweepClosedWorktrees = func(s *Server, ctx context.Context) {
	s.removeMergedClosedRoomWorktrees(ctx)
	s.sweepStoppedAgentWorktrees(ctx)
}

// sweepPreservedWorktrees is the preserved-worktree re-check a pass starts: the preserved room rows, then the preserved agent
// rows on their own cursor; tests call the real ones through the dispatcher's cadence or the server's methods directly.
var sweepPreservedWorktrees = func(s *Server, ctx context.Context) {
	s.recheckPreservedClosedRoomWorktrees(ctx)
	s.recheckPreservedAgentWorktrees(ctx)
}

// worktreeRecheckInterval is how often the re-check of the preserved closed-room worktrees runs (the first run is at
// server start: the field's zero time makes time.Since report it due at once). A var so a test can shorten it.
var worktreeRecheckInterval = time.Hour

// slowRecoverySweepLogAfter is the duration a recovery-block sweep may take
// before Dispatcher.Run logs it by name. The recovery sweeps share the
// store's single writer connection, so a sweep over it delays every other
// frame; a var so a test can lower it. 250 ms is far above a healthy sweep
// and far below the seconds a bad one used to hold the connection.
var slowRecoverySweepLogAfter = 250 * time.Millisecond

// runRecoverySweep runs one sweep of the recovery block and logs the slow
// ones by name and duration: the sweeps share the store's single writer
// connection, so one slow sweep delays every other frame, and the log line is
// how a slow sweep is seen without a profiler attached.
func (d *Dispatcher) runRecoverySweep(ctx context.Context, name string, fn func() error, onError func(error)) {
	start := time.Now()
	err := fn()
	if elapsed := time.Since(start); elapsed >= slowRecoverySweepLogAfter {
		log.Printf("recovery sweep %s took %s", name, elapsed)
	}
	if err != nil && ctx.Err() == nil {
		onError(err)
	}
}

// startWorktreeRecheck runs the re-check in a goroutine of its own, one at a time, under the maintenance read lock like
// the close sweep: it asks machines about preserved worktrees, and a slow or silent machine must not hold the dispatch
// pass. A pass that finds the close sweep (or another re-check) still running starts none and reports false, so the caller
// arms the cadence only for a run that started.
func (d *Dispatcher) startWorktreeRecheck(ctx context.Context) bool {
	if !d.worktreeSweepRunning.CompareAndSwap(false, true) {
		return false
	}
	go func() {
		defer telemetry.Recover(ctx)
		defer d.worktreeSweepRunning.Store(false)
		if d.Server.maintenance.Load() {
			return
		}
		d.Server.maintenanceMu.RLock()
		defer d.Server.maintenanceMu.RUnlock()
		if d.Server.maintenance.Load() {
			return
		}
		recheckCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		sweepPreservedWorktrees(d.Server, recheckCtx)
	}()
	return true
}

// startWorktreeSweep runs the close sweep in a goroutine of its own, one at a time, under the maintenance read lock like the scheduled
// cleanup: its calls wait on machines (up to 30 seconds each, and git itself on the host machine), and a slow or silent machine must not
// hold the dispatch pass, which owns the dispatcher's lock, for minutes. A pass that finds the last sweep still running starts none.
func (d *Dispatcher) startWorktreeSweep(ctx context.Context) {
	if !d.worktreeSweepRunning.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer telemetry.Recover(ctx)
		defer d.worktreeSweepRunning.Store(false)
		if d.Server.maintenance.Load() {
			return
		}
		d.Server.maintenanceMu.RLock()
		defer d.Server.maintenanceMu.RUnlock()
		if d.Server.maintenance.Load() {
			return
		}
		sweepCtx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		sweepClosedWorktrees(d.Server, sweepCtx)
	}()
}

// scheduleCleanup runs the daily cleanup when it is due. It never removes worktrees: the close sweep does that, and the cleanup only
// lists them in Health.
func (d *Dispatcher) scheduleCleanup(ctx context.Context) {
	d.cleanupMu.Lock()
	if d.cleanupRunning || time.Since(d.lastCleanup) < 30*time.Second {
		d.cleanupMu.Unlock()
		return
	}
	d.cleanupRunning = true
	d.lastCleanup = time.Now()
	d.cleanupMu.Unlock()
	go func() {
		defer telemetry.Recover(ctx)
		defer func() {
			d.cleanupMu.Lock()
			d.cleanupRunning = false
			d.cleanupMu.Unlock()
		}()
		if d.Server.maintenance.Load() {
			return
		}
		d.Server.maintenanceMu.RLock()
		defer d.Server.maintenanceMu.RUnlock()
		if d.Server.maintenance.Load() {
			return
		}
		scheduledCtx, cancelScheduled := context.WithTimeout(ctx, 15*time.Minute)
		defer cancelScheduled()
		if err := d.Server.scheduledCleanup(scheduledCtx); err != nil {
			log.Printf("scheduled cleanup: %v", err)
			telemetry.ReportError(ctx, "dispatcher", fmt.Errorf("scheduled cleanup: %w", err))
		}
	}()
}

func (d *Dispatcher) Run(ctx context.Context, fallback time.Duration, caller func(error)) {
	// Every failure of a pass is said to the caller (a line on stderr) and to Sentry, once per cause: the pass runs only when work appears or the fallback tick fires, so a failing one repeats quickly only while its cause persists.
	onError := func(err error) {
		telemetry.ReportError(ctx, "dispatcher", err)
		if caller != nil {
			caller(err)
		}
	}
	if err := d.Server.Store.SweepStagedAttachments(ctx); err != nil {
		onError(err)
	}
	for {
		if _, err := d.Server.Store.SweepUndispatchedNormalTurns(ctx); err == nil {
			break
		} else if ctx.Err() == nil {
			onError(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	if fallback <= 0 {
		fallback = 2 * time.Second
	}
	ticker := time.NewTicker(fallback)
	defer ticker.Stop()
	lastAttachmentSweep := time.Now()
	lastRecoverySweep := time.Time{}
	for {
		if !d.Server.maintenance.Load() && time.Since(lastRecoverySweep) >= 10*time.Second {
			d.Server.maintenanceMu.RLock()
			if !d.Server.maintenance.Load() {
				d.runRecoverySweep(ctx, "SweepWorkerRecoveries", func() error { return d.Server.Store.SweepWorkerRecoveries(ctx) }, onError)
				d.runRecoverySweep(ctx, "SweepWorkerAsks", func() error { return d.Server.Store.SweepWorkerAsks(ctx) }, onError)
				d.runRecoverySweep(ctx, "SweepDispatcherFailovers", func() error { return d.Server.Store.SweepDispatcherFailovers(ctx) }, onError)
				d.runRecoverySweep(ctx, "SettleOrphanedInbox", func() error { return d.Server.Store.SettleOrphanedInbox(ctx) }, onError)
				d.runRecoverySweep(ctx, "RepairOrphanedRecoveryBlocks", func() error {
					_, err := d.Server.Store.RepairOrphanedRecoveryBlocks(ctx)
					return err
				}, onError)
				d.runRecoverySweep(ctx, "sweepUnconfirmedCommands", func() error { return d.Server.sweepUnconfirmedCommands(ctx) }, onError)
				d.runRecoverySweep(ctx, "sweepLostCommands", func() error { return d.Server.sweepLostCommands(ctx) }, onError)
				d.runRecoverySweep(ctx, "sweepMultipleActiveInstances", func() error { return d.Server.sweepMultipleActiveInstances(ctx) }, onError)
			}
			d.Server.maintenanceMu.RUnlock()
			lastRecoverySweep = time.Now()
		}
		if !d.Server.maintenance.Load() && time.Since(lastAttachmentSweep) >= time.Hour {
			d.Server.maintenanceMu.RLock()
			if d.Server.maintenance.Load() {
				d.Server.maintenanceMu.RUnlock()
				continue
			}
			if err := d.Server.Store.SweepStagedAttachments(ctx); err != nil && ctx.Err() == nil {
				onError(err)
			}
			d.Server.maintenanceMu.RUnlock()
			lastAttachmentSweep = time.Now()
		}
		if _, err := d.Pass(ctx); err != nil && ctx.Err() == nil {
			onError(err)
		}
		// One pass per wake or fallback tick: a wake is sent by any committed
		// change that can create dispatch work, and several waiting changes
		// share the one signal the channel holds, so a burst costs one pass.
		select {
		case <-ctx.Done():
			return
		case <-d.wake:
		case <-ticker.C:
		}
	}
}
