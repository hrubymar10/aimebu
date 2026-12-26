package supervisor

import (
	"fmt"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

const (
	// TurnIdleEnv bounds silence from a running harness turn: no adapter
	// event, and no tool call in flight, for this long.
	TurnIdleEnv = protocol.TurnIdleEnv
	// TurnMaxEnv is the wall-clock cap for one turn, tools included.
	TurnMaxEnv = "AIMEBU_TURN_MAX"
	// TurnAckEnv bounds how long a warm process may take to acknowledge that
	// it read the turn's prompt (Claude echoes it with --replay-user-messages).
	TurnAckEnv = protocol.TurnAckEnv
	// TurnFirstEventEnv bounds how long a cold harness may take to emit its
	// first event after its start attempt begins (before the adapter's Start).
	TurnFirstEventEnv = protocol.TurnFirstEventEnv

	defaultTurnIdle       = 30 * time.Minute
	defaultTurnMax        = 90 * time.Minute
	defaultTurnAck        = 90 * time.Second
	defaultTurnFirstEvent = 3 * time.Minute
	// defaultTurnToolStall is how long an open tool call may go with no events before the hung-tool watchdog reports it. It shares
	// CommandStallDefault's 15 minutes: long enough that no ordinary build or test is mistaken for a hung tool.
	defaultTurnToolStall = time.Duration(protocol.ToolStallDefault) * time.Second

	// defaultAnswerStopGrace bounds how long a turn keeps its harness process
	// after the turn's final answer is in. The answer is the turn's work; a
	// harness that will not end after it is not doing the work any more, and
	// the idle watchdog must not be the thing that notices (an answer resets
	// the idle deadline). The supervisor ends the turn as answered at the
	// deadline, with or without the harness's cooperation.
	defaultAnswerStopGrace = 60 * time.Second
)

// answerStopGrace is the answer-stop grace, as a variable so the tests can
// shorten it. See defaultAnswerStopGrace.
var answerStopGrace = defaultAnswerStopGrace

// TurnLimits are the stall deadlines enforced by Client.runTurn for one turn.
// A zero field disables that deadline.
type TurnLimits struct {
	Idle time.Duration
	Max  time.Duration
	// Ack bounds the wait for a warm harness's prompt acknowledgement. A
	// non-prompt-acknowledging turn does not use it.
	Ack time.Duration
	// FirstEvent bounds the wait for a cold harness's first event from the
	// start attempt's beginning (before the adapter's Start, including its
	// launcher probe). A cold turn that misses it is a failed start, never an
	// idle stall.
	FirstEvent time.Duration
	// ToolStall bounds a tool call that stays open with no adapter events for
	// this long. Unlike Idle and Max it never kills the turn: it only reports
	// the hung tool to the server once per episode. A zero value disables the
	// report.
	ToolStall time.Duration
}

// DefaultTurnLimits returns the defaults every harness shares: 30 minutes of
// silence with no tool running, 90 minutes wall-clock, and a hung-tool report
// at 15 minutes. A limit kill is no longer a dead end (the server continues the
// turn once on its own), so a bound that catches a hung harness costs less than
// the unbounded turns it prevents; the idle deadline stays suspended while a
// tool call is in flight, and only the wall-clock cap ends a tool that never
// reports its end.
func DefaultTurnLimits(_ string) TurnLimits {
	return TurnLimits{Idle: defaultTurnIdle, Max: defaultTurnMax, Ack: defaultTurnAck, FirstEvent: defaultTurnFirstEvent, ToolStall: defaultTurnToolStall}
}

// TurnLimitOverrides are the owner's AIMEBU_TURN_* settings. A nil field
// leaves that deadline at its per-harness default.
type TurnLimitOverrides struct {
	Idle       *time.Duration
	Max        *time.Duration
	Ack        *time.Duration
	FirstEvent *time.Duration
}

// For resolves the limits for one harness tool.
func (o TurnLimitOverrides) For(tool string) TurnLimits {
	limits := DefaultTurnLimits(tool)
	if o.Idle != nil {
		limits.Idle = *o.Idle
	}
	if o.Max != nil {
		limits.Max = *o.Max
	}
	if o.Ack != nil {
		limits.Ack = *o.Ack
	}
	if o.FirstEvent != nil {
		limits.FirstEvent = *o.FirstEvent
	}
	return limits
}

// TurnLimitsFromEnv reads AIMEBU_TURN_IDLE / AIMEBU_TURN_MAX / AIMEBU_TURN_ACK /
// AIMEBU_TURN_FIRST_EVENT. Values are non-negative Go durations; "0" disables
// that deadline for every harness.
func TurnLimitsFromEnv(lookup func(string) string) (TurnLimitOverrides, error) {
	var overrides TurnLimitOverrides
	for _, item := range []struct {
		name   string
		target **time.Duration
	}{{TurnIdleEnv, &overrides.Idle}, {TurnMaxEnv, &overrides.Max}, {TurnAckEnv, &overrides.Ack}, {TurnFirstEventEnv, &overrides.FirstEvent}} {
		raw := strings.TrimSpace(lookup(item.name))
		if raw == "" {
			continue
		}
		parsed, err := time.ParseDuration(raw)
		if err != nil || parsed < 0 {
			return TurnLimitOverrides{}, fmt.Errorf("%s must be a non-negative Go duration (for example 600s or 30m; 0 disables)", item.name)
		}
		*item.target = &parsed
	}
	return overrides, nil
}

type turnStall string

const (
	turnStallIdle       turnStall = "idle"
	turnStallMax        turnStall = "max"
	turnStallAck        turnStall = "ack"
	turnStallFirstEvent turnStall = "first_event"
)

func (s turnStall) describe(limits TurnLimits) string {
	switch s {
	case turnStallMax:
		return protocol.MaxTurnLimitReason(limits.Max)
	case turnStallAck:
		return protocol.PromptAckLimitReason(limits.Ack)
	case turnStallFirstEvent:
		return coldFirstEventError(limits.FirstEvent).Error()
	default:
		return protocol.IdleTurnLimitReason(limits.Idle)
	}
}

// turnWatch tracks when a turn's idle deadline falls due. Tool executions in
// flight suspend the idle deadline (a long tool call is legitimately silent);
// only the wall-clock cap bounds them. Pure and clock-injected so the policy
// is testable without timers.
type turnWatch struct {
	limits  TurnLimits
	started time.Time
	last    time.Time
	tools   map[string]int
	// details remembers the last announced details of each open tool, so a hung-tool report can name the tool and its command.
	details map[string]adapter.ToolEvent
	// toolReported says this episode's hung-tool report already went out. A new adapter event or a new tool call starts the next episode;
	// partial raw output (touch) only slides the deadline and does not start one.
	toolReported bool
	// busy says a tool process is running that the harness has not announced (see toolProber): like an announced tool it suspends the
	// idle deadline, and it is cleared by the harness's next output or by the process ending.
	busy bool
	// probeAt is when the next tool-process probe is due. It runs 30s after the last output (and every 30s while a tool runs), then backs
	// off to every 60s while no tool runs, so a mostly idle prober harness is not polled as often as a busy one.
	probeAt time.Time
	// ackDue is the deadline for a warm prompt acknowledgement, zero when
	// this attempt has no acknowledgement to wait for or has received one. It
	// bounds silence before the acknowledgement: any output the watch sees
	// pushes it forward with the idle deadline, so a CLI busy with a query of
	// its own before reading this turn's input is not killed.
	ackDue time.Time
	// firstEventDue is the bounded wait for a cold harness's first event
	// (AIMEBU_TURN_FIRST_EVENT), zero when the attempt has no cold first-event
	// deadline or has already emitted an event. Until it clears, it bounds the
	// attempt before the idle and prompt-ack deadlines apply.
	firstEventDue time.Time
}

func newTurnWatch(limits TurnLimits, now time.Time) *turnWatch {
	w := &turnWatch{limits: limits, started: now, last: now, tools: map[string]int{}, details: map[string]adapter.ToolEvent{}}
	w.probeAt = now.Add(w.probeDelay(toolProbeSilentPoll))
	return w
}

// probeDelay clamps a probe interval to the idle limit when that is shorter (tests set very short idle limits).
func (w *turnWatch) probeDelay(interval time.Duration) time.Duration {
	if w.limits.Idle > 0 && w.limits.Idle < interval {
		return w.limits.Idle
	}
	return interval
}

// expectPromptAck arms the prompt-acknowledgement deadline for a turn that
// reports it requires one and has not received it yet.
func (w *turnWatch) expectPromptAck(turn any, now time.Time) {
	if w.limits.Ack <= 0 {
		return
	}
	acker, ok := turn.(adapter.PromptAcker)
	if !ok {
		return
	}
	at, required := acker.PromptAck()
	if required && at.IsZero() {
		w.ackDue = now.Add(w.limits.Ack)
	}
}

// clearAcknowledgedPrompt drops the prompt-acknowledgement deadline once the
// harness has acknowledged the prompt.
func (w *turnWatch) clearAcknowledgedPrompt(turn any) {
	if w.ackDue.IsZero() {
		return
	}
	if acker, ok := turn.(adapter.PromptAcker); ok {
		if at, _ := acker.PromptAck(); !at.IsZero() {
			w.ackDue = time.Time{}
		}
	}
}

// deferAck moves the prompt-acknowledgement deadline with output seen before
// the acknowledgement. It never moves earlier.
func (w *turnWatch) deferAck(at time.Time) {
	if w.ackDue.IsZero() {
		return
	}
	if due := at.Add(w.limits.Ack); due.After(w.ackDue) {
		w.ackDue = due
	}
}

// touch records liveness seen outside the event stream (raw stdout lines).
func (w *turnWatch) touch(at time.Time) {
	if at.After(w.last) {
		w.last = at
		w.deferAck(at)
		w.busy = false
		w.probeAt = at.Add(w.probeDelay(toolProbeSilentPoll))
	}
}

func (w *turnWatch) observe(tools []adapter.ToolEvent, now time.Time) {
	w.last = now
	w.deferAck(now)
	w.busy = false
	w.probeAt = now.Add(w.probeDelay(toolProbeSilentPoll))
	// A new adapter event starts the next hung-tool episode, whether or not it names a tool.
	w.toolReported = false
	for _, tool := range tools {
		if !tool.Done {
			w.tools[tool.ID]++
			if tool.Name != "" || tool.Command != "" || w.tools[tool.ID] == 1 {
				w.details[tool.ID] = tool
			}
		} else if w.tools[tool.ID] > 0 {
			w.tools[tool.ID]--
			if w.tools[tool.ID] == 0 {
				delete(w.tools, tool.ID)
				delete(w.details, tool.ID)
			}
		}
	}
}

// openTool names the tool call a hung-tool report is about: the details of one open tool, if the harness announced any. With several
// concurrent tools the named one is whichever the map iteration reaches first — the report is a notice, not a kill, and any one of the
// open calls still names the silence. ok is false when the watch runs on a tool process instead (OpenCode, Vibe), so the report can
// name neither the tool nor its command.
func (w *turnWatch) openTool() (name, command string, ok bool) {
	for _, tool := range w.details {
		return tool.Name, tool.Command, true
	}
	return "", "", false
}

// toolStallDue says an open tool call (or an unannounced tool process) has gone ToolStall with no adapter event.
func (w *turnWatch) toolStallDue(now time.Time) bool {
	if w.limits.ToolStall <= 0 || w.toolReported || len(w.tools) == 0 && !w.busy {
		return false
	}
	return !now.Before(w.toolStallDeadline())
}

// toolStallNext is when the hung-tool report falls due this episode; ok is false when it cannot fire (no tool open, the threshold is
// disabled, or this episode's report already went out).
func (w *turnWatch) toolStallNext() (deadline time.Time, ok bool) {
	if w.limits.ToolStall <= 0 || w.toolReported || len(w.tools) == 0 && !w.busy {
		return time.Time{}, false
	}
	return w.toolStallDeadline(), true
}

// toolStallDeadline is when the hung-tool report falls due, even when it is already in the past.
func (w *turnWatch) toolStallDeadline() time.Time {
	return w.last.Add(w.limits.ToolStall)
}

// markToolReported records that this episode's hung-tool report went out.
func (w *turnWatch) markToolReported() { w.toolReported = true }

// expectColdFirstEvent arms the cold first-event start deadline for an attempt that has not emitted an event yet.
// started is when the attempt began (before the adapter's Start call), so the deadline counts the start's own time too.
func (w *turnWatch) expectColdFirstEvent(started time.Time) {
	if w.limits.FirstEvent > 0 {
		w.firstEventDue = started.Add(w.limits.FirstEvent)
	}
}

// clearFirstEvent drops the cold first-event deadline once the attempt's first event has arrived.
func (w *turnWatch) clearFirstEvent() {
	w.firstEventDue = time.Time{}
}

// next returns the earliest pending deadline and its reason; ok is false when
// no deadline applies.
func (w *turnWatch) next() (deadline time.Time, reason turnStall, ok bool) {
	if w.limits.Max > 0 {
		deadline, reason, ok = w.started.Add(w.limits.Max), turnStallMax, true
	}
	if !w.firstEventDue.IsZero() {
		// Before the first event, a cold turn's bounded start deadline governs; it must never become an idle stall.
		if !ok || w.firstEventDue.Before(deadline) {
			deadline, reason, ok = w.firstEventDue, turnStallFirstEvent, true
		}
		return deadline, reason, ok
	}
	if w.limits.Idle > 0 && len(w.tools) == 0 && !w.busy {
		idle := w.last.Add(w.limits.Idle)
		if !ok || idle.Before(deadline) {
			deadline, reason, ok = idle, turnStallIdle, true
		}
	}
	if !w.ackDue.IsZero() && (!ok || w.ackDue.Before(deadline)) {
		deadline, reason, ok = w.ackDue, turnStallAck, true
	}
	return deadline, reason, ok
}

// idleDue says the idle deadline has fallen due with no announced tool running.
func (w *turnWatch) idleDue(now time.Time) bool {
	return w.limits.Idle > 0 && len(w.tools) == 0 && !now.Before(w.last.Add(w.limits.Idle))
}

// setBusy records what the process probe saw and schedules the next probe. When the tool process ends the harness is given a fresh idle
// period to say something.
func (w *turnWatch) setBusy(active bool, now time.Time) {
	if w.busy && !active {
		w.last = now
		w.probeAt = now.Add(w.probeDelay(toolProbeIdlePoll))
	} else if active {
		w.probeAt = now.Add(w.probeDelay(toolProbeSilentPoll))
	} else {
		w.probeAt = now.Add(w.probeDelay(toolProbeIdlePoll))
	}
	w.busy = active
}

const (
	// toolProbeSilentPoll is the first probe delay after the harness's last output, and the poll interval while a tool process runs.
	toolProbeSilentPoll = 30 * time.Second
	// toolProbeIdlePoll is the poll interval after a probe found no tool running: a silent idle prober is checked less often.
	toolProbeIdlePoll = 60 * time.Second
)

// toolProber is implemented by a turn of a harness that reports a tool call only once it has finished (OpenCode, Vibe), so that a long
// silent command is not mistaken for a hung harness. since is when the harness last wrote anything: a process that began after it is
// the tool call in flight. Harnesses that announce a tool's start (Claude, Codex, Pi) do not need it.
type toolProber interface {
	ToolProcessSince(since time.Time) bool
}
