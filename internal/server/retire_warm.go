package server

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// retireWarmTimeout bounds the wait for the host's supervisor to end its idle warm processes of a tool: each gets a few seconds to go on its own,
// and they go side by side.
const retireWarmTimeout = 30 * time.Second

// retireHostWarm asks the host machine's supervisor to end the idle warm processes of a tool and waits until it says they are confirmed gone. An
// account switch changes the login those processes hold, and they are on the machine the login is on (the host), so no other machine is asked.
// Nothing is asked of a host whose supervisor does not keep processes warm (it has none). A host that is not connected is NOT taken to have none: a
// dropped connection or a server restart leaves a supervisor's idle processes running, so unless the server knows the host has nothing warm (it never
// connected, or its last warm_state said 0) the switch is refused until it is back and can say. It returns an error when a process is not confirmed
// gone, or the supervisor does not answer or goes away: the switch is then refused.
//
// Cache keep-alive pings of the tool are held back from the moment this is called until the returned release is called, which the caller does once the
// switch is over (whatever it came to): a ping is a turn on the login being swapped, the check for a running turn does not see it, and the supervisor
// ends the ones that run as part of this request. On an error the hold is already released.
func (s *Server) retireHostWarm(ctx context.Context, tool string) (release func(), err error) {
	release = func() {}
	host, err := s.Store.HostMachine(ctx)
	if err != nil {
		return release, err
	}
	machines := s.machineConnections(host.ID)
	if len(machines) == 0 {
		if s.hostMayHaveWarm(ctx, host) {
			return release, errors.New("the host's supervisor is not connected, so whether it keeps agents warm cannot be checked: reconnect it, then try again")
		}
		return release, nil
	}
	s.kaSwitchMu.Lock()
	if s.kaSwitching == nil {
		s.kaSwitching = map[string]int{}
	}
	s.kaSwitching[tool]++
	s.kaSwitchMu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			s.kaSwitchMu.Lock()
			if s.kaSwitching[tool]--; s.kaSwitching[tool] <= 0 {
				delete(s.kaSwitching, tool)
			}
			s.kaSwitchMu.Unlock()
			pushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			for _, machine := range machines {
				if machine.supportsWarm {
					s.sendKeepAlivePause(pushCtx, machine)
				}
			}
		})
	}
	// The hold goes out before the request, on the same connection, so the supervisor applies it before it looks for a ping to end.
	for _, machine := range machines {
		if machine.supportsWarm {
			s.sendKeepAlivePause(ctx, machine)
		}
	}
	for _, machine := range machines {
		if !machine.supportsWarm {
			continue
		}
		if err := s.askRetireWarm(ctx, machine, tool); err != nil {
			release()
			return func() {}, err
		}
	}
	return release, nil
}

// warmSeenKeyPrefix names the legacy saved row of a machine's last warm report, kept before the state file; it is read only when no state file was ever written, and revoking the machine removes both.
const warmSeenKeyPrefix = "machine_warm_seen:"

// warmSeenRecord is what a machine's supervisor last said about what it has running: warm slots and cache pings together, and when.
type warmSeenRecord = store.WarmSeenRecord

// hostMayHaveWarm says the host's supervisor may have processes running the server cannot see now (it is not connected). It does not when the host
// never connected, or when the last thing it said about what it has running (what a supervisor that keeps nothing warm says at connect, its last
// warm_state of slots and pings, or the final one a cleanly stopping supervisor sends) was nothing, and no ping of the host is scoped now. The last
// report is kept in the advisory state file, so a server that restarted still has it; a host with no report at all is assumed to have some. A legacy
// saved row is read only when the state file was absent at server start: a file that exists but cannot be read or parsed stays conservative.
func (s *Server) hostMayHaveWarm(ctx context.Context, host store.Machine) bool {
	if !host.LastSeen.Valid || host.LastSeen.String == "" {
		return false
	}
	s.warmSeenMu.Lock()
	seen, known := s.warmSeen[host.ID]
	s.warmSeenMu.Unlock()
	count := seen.count
	if !known {
		record, ok := s.Store.WarmSeen(host.ID)
		if !ok {
			if !s.Store.WarmSeenFileAbsent() {
				return true
			}
			raw, legacy, err := s.Store.GlobalSettingValue(ctx, warmSeenKeyPrefix+host.ID)
			if err != nil || !legacy {
				return true
			}
			if json.Unmarshal([]byte(raw), &record) != nil {
				return true
			}
		}
		count = record.Count
	}
	// A ping that began before the drop is a process on the login too, and its report may not have arrived: the server's scope for it (set before the
	// ping's process exists, held through its quarantine, lifted only after its confirmed end) says it may still be running.
	return count > 0 || s.machineHasLiveScope(host.ID)
}

// machineHasLiveScope says a keep-alive ping of an agent of the machine is scoped now: it runs, or is held in quarantine, or its supervisor went away
// before it lifted the scope (the lease lapses on its own after protocol.KeepAliveScopeTTL).
func (s *Server) machineHasLiveScope(machineID string) bool {
	s.kaScopeMu.Lock()
	defer s.kaScopeMu.Unlock()
	now := time.Now()
	for _, lease := range s.kaScope {
		if lease.machineID == machineID && !now.After(lease.until) {
			return true
		}
	}
	return false
}

// warmSeenEntry is what the server holds of a machine's last count of running processes: the count, the connection and the supervisor's counter value it
// came with (so an older number can never overwrite a newer one).
type warmSeenEntry struct {
	count int
	conn  *machineConn
	seq   uint64
}

// noteWarmSeen records, in memory and (when it changed) in the state file, how many processes (warm slots and pings) a machine's supervisor last said it
// has running (0 for one that cannot keep any), for hostMayHaveWarm. It is unordered: a count that comes with a counter value goes through
// applyWarmCount instead.
func (s *Server) noteWarmSeen(machineID string, count int) {
	s.warmSeenMu.Lock()
	defer s.warmSeenMu.Unlock()
	if err := s.setWarmSeenLocked(machineID, warmSeenEntry{count: count}); err != nil {
		log.Printf("machine %s: its last warm report was not saved: %v", machineID, err)
		telemetry.ReportError(context.Background(), "machine", fmt.Errorf("its last warm report was not saved: %w", err))
	}
}

// warmApplyResult tells the caller what applyWarmCount did with an ordered count. Only warmApplied and warmStale are answers the
// supervisor may be told it holds; warmNotCurrent and warmSaveFailed mean it must not be told (the supervisor then ends the process).
type warmApplyResult int

const (
	warmSaveFailed warmApplyResult = iota
	warmNotCurrent
	warmApplied
	warmStale
)

// applyWarmCount applies a count the supervisor gave with its counter value, under the lock that also writes the state file, so the saved value is the
// newest one whatever the order the frames are handled in. A count from a connection that is no longer the machine's is ignored; so is one older than
// what this connection already gave (a supervisor that restarts starts its counter again, but it does so on a new connection). warmApplied says the
// count is held and saved; warmStale says a newer number is already held; warmNotCurrent and warmSaveFailed mean the caller must not tell the
// supervisor it has it, and the count in memory is not moved ahead of the saved one.
func (s *Server) applyWarmCount(c *machineConn, seq uint64, count int, raiseOnly bool) warmApplyResult {
	s.warmSeenMu.Lock()
	defer s.warmSeenMu.Unlock()
	if current, err := s.machineForOwner(c.id, c.journalID); err != nil || current != c {
		return warmNotCurrent
	}
	if s.warmByInstance == nil {
		s.warmByInstance = make(map[string]map[string]warmSeenEntry)
	}
	if s.warmByInstance[c.id] == nil {
		s.warmByInstance[c.id] = make(map[string]warmSeenEntry)
	}
	held := s.warmByInstance[c.id][c.journalID]
	if held.conn == c && seq != 0 && seq <= held.seq {
		return warmStale // a newer number is already held
	}
	if raiseOnly && held.count > count {
		count = held.count
	}
	sum := count
	for journalID, entry := range s.warmByInstance[c.id] {
		if journalID != c.journalID {
			sum += entry.count
		}
	}
	if err := s.setWarmSeenLocked(c.id, warmSeenEntry{count: sum, conn: c, seq: seq}); err != nil {
		log.Printf("machine %s: its last warm report was not saved: %v", c.id, err)
		telemetry.ReportError(context.Background(), "machine", fmt.Errorf("its last warm report was not saved: %w", err))
		return warmSaveFailed
	}
	s.warmByInstance[c.id][c.journalID] = warmSeenEntry{count: count, conn: c, seq: seq}
	return warmApplied
}

// handleWarmState applies an ordered warm_state report: the count is saved first, and only then does the connection's snapshot move,
// so a count that could not be saved leaves the snapshot alone.
func (s *Server) handleWarmState(ctx context.Context, c *machineConn, frame protocol.Frame) {
	if frame.Warm == nil {
		return
	}
	c.warmApplyMu.Lock()
	result := s.applyWarmCount(c, frame.Warm.Seq, max(len(frame.Warm.Agents), frame.Warm.Processes)+frame.Warm.PingsActive, false)
	var previous *protocol.WarmReport
	if result == warmApplied {
		c.warmMu.Lock()
		previous = c.warm
		c.warm = frame.Warm
		c.warmMu.Unlock()
	}
	c.warmApplyMu.Unlock()
	if result == warmApplied {
		s.notifyWarmWorking(ctx, c, previous, frame.Warm)
		s.dropClosedRetiringAfterWarm(c)
	}
}

// setWarmSeenLocked saves a machine's count (when it changed, or none is held yet) and only then holds it in memory, so memory is never ahead of what a
// restarted server would read. The caller holds warmSeenMu.
func (s *Server) setWarmSeenLocked(machineID string, entry warmSeenEntry) error {
	if s.warmSeen == nil {
		s.warmSeen = map[string]warmSeenEntry{}
	}
	previous, had := s.warmSeen[machineID]
	if !had || previous.count != entry.count {
		record := warmSeenRecord{Count: entry.count, At: time.Now().UTC().Format(time.RFC3339)}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if s.saveWarmSeen != nil {
			raw, err := json.Marshal(record)
			if err != nil {
				return err
			}
			if err := s.saveWarmSeen(ctx, warmSeenKeyPrefix+machineID, string(raw)); err != nil {
				return err
			}
		} else if err := s.Store.SetWarmSeen(ctx, machineID, record); err != nil {
			return err
		}
	}
	s.warmSeen[machineID] = entry
	return nil
}

// handleWarmEnded records that a warm process the supervisor had kept idle for an agent has ended, and why: the turns that ended in it were recorded as
// finished with the process alive, so this is where its end is on the record. Only the machine that runs the agent may say it; the reason is bounded and
// plain text.
func (s *Server) handleWarmEnded(ctx context.Context, c *machineConn, frame protocol.Frame) {
	if frame.AgentID == "" {
		return
	}
	agent, err := s.Store.AgentRuntimeByID(ctx, frame.AgentID)
	if err != nil || agent.MachineID != c.id {
		return
	}
	reason := frame.Message
	if len(reason) > 200 {
		reason = reason[:200]
	}
	payload, _ := json.Marshal(map[string]string{"reason": reason})
	err = s.Store.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.AppendEvent(store.Event{Kind: "warm_process_ended", ProjectID: agent.ProjectID, AgentID: agent.ID, PayloadJSON: string(payload)})
		return err
	})
	if err != nil {
		log.Printf("machine %s: a warm process's end was not recorded: %v", c.id, err)
		telemetry.ReportError(context.Background(), "machine", fmt.Errorf("a warm process's end was not recorded: %w", err))
	}
}

// handleBackgroundJobEnded queues the agent's wake for a background job that ended between its turns (see store.RecordBackgroundJobEnded). It is
// accepted only from the machine that runs the agent, and a queued note is dispatched like any other (a command's end wakes its agent the same
// way).
func (s *Server) handleBackgroundJobEnded(ctx context.Context, c *machineConn, frame protocol.Frame) {
	if frame.AgentID == "" {
		return
	}
	agent, err := s.Store.AgentRuntimeByID(ctx, frame.AgentID)
	if err != nil || agent.MachineID != c.id {
		return
	}
	s.maintenanceMu.RLock()
	_, err = s.Store.RecordBackgroundJobEnded(ctx, agent.ID, frame.Generation)
	s.maintenanceMu.RUnlock()
	if errors.Is(err, store.ErrStaleGeneration) {
		return // a report about an agent that was cleared or switched since: nothing of that harness is waited for
	}
	if err != nil {
		log.Printf("machine %s: a background job's end was not recorded: %v", c.id, err)
		telemetry.ReportError(context.Background(), "machine", fmt.Errorf("a background job's end was not recorded: %w", err))
	}
}

// handleWarmClaim applies a warm claim and answers it: the supervisor keeps the process only once it has the answer.
func (s *Server) handleWarmClaim(c *machineConn, frame protocol.Frame) {
	c.warmApplyMu.Lock()
	result := s.applyWarmCount(c, frame.WarmSeq, frame.WarmCount, false)
	c.warmApplyMu.Unlock()
	if result == warmApplied || result == warmStale {
		if err := c.send(protocol.Frame{V: protocol.Version, Type: protocol.WarmClaimAckFrame, ReqID: frame.ReqID}); err != nil {
			log.Printf("warm_claim ack not sent: machine=%s seq=%d count=%d reason=%v", c.id, frame.WarmSeq, frame.WarmCount, err)
		}
	}
}

// forgetWarmSeen drops what is known of a machine's warm processes (it was revoked: a machine that is gone has none the server needs to wait for).
func (s *Server) forgetWarmSeen(ctx context.Context, machineID string) {
	s.warmSeenMu.Lock()
	delete(s.warmSeen, machineID)
	delete(s.warmByInstance, machineID)
	s.warmSeenMu.Unlock()
	if err := s.Store.DeleteWarmSeen(ctx, machineID); err != nil {
		log.Printf("machine %s: its last warm report was not removed: %v", machineID, err)
		telemetry.ReportWarning(ctx, "machine", fmt.Errorf("its last warm report was not removed: %w", err))
	}
	if err := s.Store.DeleteGlobalSettingValue(ctx, warmSeenKeyPrefix+machineID); err != nil {
		log.Printf("machine %s: its legacy warm report was not removed: %v", machineID, err)
		telemetry.ReportWarning(ctx, "machine", fmt.Errorf("its legacy warm report was not removed: %w", err))
	}
}

// askRetireWarm sends the retire_warm request to a machine and waits for its answer.
func (s *Server) askRetireWarm(ctx context.Context, machine *machineConn, tool string) error {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	id := hex.EncodeToString(nonce[:])
	channel := make(chan protocol.Frame, 1)
	machine.harnessMu.Lock()
	if machine.pathPending == nil {
		machine.pathPending = make(map[string]chan protocol.Frame)
	}
	machine.pathPending[id] = channel
	machine.harnessMu.Unlock()
	defer func() {
		machine.harnessMu.Lock()
		delete(machine.pathPending, id)
		machine.harnessMu.Unlock()
	}()
	if err := machine.send(protocol.Frame{V: protocol.Version, Type: protocol.RetireWarm, ReqID: id, RetireTool: tool}); err != nil {
		return err
	}
	timer := time.NewTimer(retireWarmTimeout)
	defer timer.Stop()
	select {
	case reply := <-channel:
		if reply.Result != "ok" {
			return fmt.Errorf("agents kept warm on the host could not be ended: %s", reply.Message)
		}
		return nil
	case <-machine.done:
		// It went away before it answered: its processes were not seen ended (a supervisor that loses its connection leaves them running).
		return errors.New("the host's supervisor went away before it confirmed that its warm agents ended")
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return errors.New("the host's supervisor did not confirm that its warm agents ended")
	}
}

// keepAlivePauseInterval is how often the server looks at what should hold pings back.
const keepAlivePauseInterval = 15 * time.Second

// keepAlivePaused works out what a machine's supervisor should hold pings back for: the tools whose limit guard is holding turns (the guard judges the
// host machine's account, so only the host is told), and the agents on the machine whose provider limit is in force.
func (s *Server) keepAlivePaused(ctx context.Context, c *machineConn) (tools, agents []string, err error) {
	tools, agents = []string{}, []string{}
	if host, hostErr := s.Store.HostMachine(ctx); hostErr == nil && host.ID == c.id {
		for _, tool := range []string{"claude", "codex"} {
			// A tool whose account is being switched has no pings either, for as long as the switch takes.
			if s.Store.ToolHold(tool) != "" || s.kaSwitchingTool(tool) {
				tools = append(tools, tool)
			}
		}
	}
	agents, err = s.Store.ProviderLimitedAgents(ctx, c.id)
	return tools, agents, err
}

// kaSwitchingTool says an account switch of the tool is in progress (retireHostWarm without its release yet).
func (s *Server) kaSwitchingTool(tool string) bool {
	s.kaSwitchMu.Lock()
	defer s.kaSwitchMu.Unlock()
	return s.kaSwitching[tool] > 0
}

// sendKeepAlivePause tells the machine's supervisor what to hold pings back for now, unless it was told exactly that already. The frames of one
// machine are sent one at a time, so a hold sent before a request is applied before it.
func (s *Server) sendKeepAlivePause(ctx context.Context, c *machineConn) {
	c.pauseMu.Lock()
	defer c.pauseMu.Unlock()
	tools, agents, err := s.keepAlivePaused(ctx, c)
	if err != nil {
		return
	}
	key := strings.Join(tools, ",") + "|" + strings.Join(agents, ",")
	if key == c.pauseLast && c.pauseSent {
		return
	}
	if err := c.send(protocol.Frame{V: protocol.Version, Type: protocol.KeepAlivePausedFrame, PausedTools: tools, PausedAgents: agents}); err == nil {
		c.pauseLast, c.pauseSent = key, true
	}
}

// sendAgentSettings tells the machine's supervisor the instance's warm window and keep-alive settings, unless it was told exactly that already. A
// delivery carries them too, but an idle agent gets none: without this a setting that was turned off would only reach it at its next message.
func (s *Server) sendAgentSettings(ctx context.Context, c *machineConn) {
	if !c.supportsWarm {
		return
	}
	warm, err := s.warmIdleToSend(ctx)
	if err != nil {
		return
	}
	keep, err := s.keepAliveConfig(ctx)
	if err != nil {
		return
	}
	// CodexWarmEnabled is always true now: it is sent for a supervisor of the previous build, which still gates on it.
	frame := protocol.Frame{V: protocol.Version, Type: protocol.AgentSettingsFrame, WarmIdleSeconds: warm, CodexWarmEnabled: true, KeepAliveByTool: map[string]protocol.KeepAliveSettings{}}
	for _, tool := range []string{"claude", "codex"} {
		frame.KeepAliveByTool[tool] = *keep.settingsFor(tool)
	}
	saved := -1
	if warm != nil {
		saved = *warm
	}
	key := fmt.Sprintf("%d|%t|%v", saved, frame.CodexWarmEnabled, frame.KeepAliveByTool)
	c.settingsMu.Lock()
	defer c.settingsMu.Unlock()
	if c.settingsSent && key == c.settingsLast {
		return
	}
	if err := c.send(frame); err == nil {
		c.settingsLast, c.settingsSent = key, true
	}
}

// pushAgentSettings sends every connected machine the settings now, after one was changed.
func (s *Server) pushAgentSettings(ctx context.Context) {
	s.machineMu.Lock()
	machines := make([]*machineConn, 0, len(s.machines))
	for _, c := range s.machines {
		machines = append(machines, c)
	}
	for _, retiring := range s.retiringMachines {
		for _, c := range retiring {
			machines = append(machines, c)
		}
	}
	s.machineMu.Unlock()
	for _, c := range machines {
		s.sendAgentSettings(ctx, c)
	}
}

// watchKeepAlivePause tells a warm-capable supervisor what to hold pings back for, at connect and again whenever it changes, until it goes away.
func (s *Server) watchKeepAlivePause(ctx context.Context, c *machineConn) {
	if !c.supportsWarm {
		return
	}
	send := func() { s.sendKeepAlivePause(ctx, c); s.sendAgentSettings(ctx, c) }
	send()
	ticker := time.NewTicker(keepAlivePauseInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.done:
			return
		case <-ticker.C:
			send()
		}
	}
}

// recordKeepAliveUsage writes a ping's spend where all spend shows (usage_record), for an agent that runs on the machine that reported it.
func (s *Server) recordKeepAliveUsage(ctx context.Context, c *machineConn, report protocol.KeepAliveReport) {
	agent, err := s.Store.AgentRuntimeByID(ctx, report.AgentID)
	if err != nil || agent.MachineID != c.id {
		return
	}
	cost, isTotal := report.Cost, false
	if report.CostIsTotal {
		cost, isTotal = report.CostCumulative, true
	}
	own, _ := s.Store.RecordKeepAlive(ctx, store.KeepAliveUsage{AgentID: report.AgentID, At: report.At, TokensIn: report.TokensIn, TokensOut: report.TokensOut,
		CacheRead: report.CacheRead, CacheWrite: report.CacheWrite, Cost: cost, CostIsTotal: isTotal, TokensAreTotal: report.TokensAreTotal})
	if report.Compacted {
		// A compaction inside the ping is not recorded as an event (a ping has no turn row), but the session's context-delivery
		// state is invalidated: the ping resumed the same native session, so what earlier turns delivered in full may have been
		// summarised away, and the next wake must carry the full text again.
		if err := s.Store.InvalidateContextDelivery(ctx, report.AgentID); err != nil {
			log.Printf("machine %s: a keep-alive ping's compaction could not invalidate the context delivery: %v", c.id, err)
		}
	}
	if own != nil && isTotal {
		// The card shows what the ping cost: for a running total that is the server's difference from the session's last report, which it knows
		// across a supervisor's restart, where the supervisor's own (kept in memory) is 0 for the first ping.
		c.warmMu.Lock()
		if ping, ok := c.pings[report.AgentID]; ok && ping.At == report.At {
			ping.Cost = *own
			c.pings[report.AgentID] = ping
		}
		c.warmMu.Unlock()
	}
}

// retireWarmAfterSwitch ends the host's warm processes and cache pings of tool in the background, after a switch changed the login: best effort, and
// nothing waits for it. A switch never waits for agents (running turns finish on the token they hold); the next turn that starts a process starts it on
// the login now installed, and a warm process that is ended here is simply started again when its agent's next turn needs it. A supervisor that is
// not connected or does not answer is only logged: whatever it keeps warm is ended by its own retire when the next switch asks again.
func (s *Server) retireWarmAfterSwitch(tool string) {
	ctx := s.switchBackgroundContext()
	s.switchBg.Add(1)
	telemetry.Go(context.Background(), func() {
		defer s.switchBg.Done()
		retireCtx, cancel := context.WithTimeout(ctx, retireWarmTimeout+10*time.Second)
		defer cancel()
		release, err := s.retireHostWarm(retireCtx, tool)
		if err != nil {
			log.Printf("switcher: %s: warm agents were not ended after the switch: %v", tool, err)
			return
		}
		release()
	})
}

// switchBackgroundContext is the context of the work a switch leaves running in the background: it ends when WaitUsageRefreshes is called (a test's
// cleanup), and with the process otherwise.
func (s *Server) switchBackgroundContext() context.Context {
	s.switchBgMu.Lock()
	defer s.switchBgMu.Unlock()
	if s.switchBgCtx == nil || s.switchBgCtx.Err() != nil {
		s.switchBgCtx, s.switchBgCancel = context.WithCancel(context.Background())
	}
	return s.switchBgCtx
}
