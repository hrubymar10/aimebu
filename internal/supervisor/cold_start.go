package supervisor

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// errColdFirstEventDeadline is why a cold turn fails its bounded start: its harness emitted no first event within the start
// deadline (AIMEBU_TURN_FIRST_EVENT). It maps to StartFailureLauncherDeadline in startFailureCategory and is transient in
// startFailureTransient, so the existing start-retry applies to an initial cold start; it never becomes an idle stall (AIMEBU_TURN_IDLE).
var errColdFirstEventDeadline = errors.New("the cold harness emitted no first event within its start deadline")

func coldFirstEventError(limit time.Duration) error {
	return fmt.Errorf("the cold harness emitted no first event within %s (%s): %w", limit, TurnFirstEventEnv, errColdFirstEventDeadline)
}

// coldFirstEventTerminateGrace is how long the cold first-event deadline waits for a container launcher that confirms
// the end of its session to end it on SIGTERM before the kill (the legacy container launcher cleanup bound; the
// session_end_report path uses adapter.ContainerReportedTermGrace). It is a variable so tests can shorten the wait.
var coldFirstEventTerminateGrace = adapter.ContainerLauncherTermGrace

// coldTerminateGrace is the terminate grace for one cold turn: the reported session-end path has its own shorter bound.
func coldTerminateGrace(spec adapter.TurnSpec) time.Duration {
	grace := coldFirstEventTerminateGrace
	if spec.LauncherReportsSessionEnd && grace > adapter.ContainerReportedTermGrace {
		grace = adapter.ContainerReportedTermGrace
	}
	return grace
}

// coldEndConfirmed says whether a cold first event's turn process is confirmed gone before any retry or ProcessAlive=false
// report. A clean launcher exit 0, a terminate the launcher answered with exit 143, or a launcher that never started its
// process confirms the end; for a containerized turn Docker's own state of a container ID seen before the end (gone,
// removing, exited or dead) confirms it too. A non-containerized process is reaped by Wait. Anything else is unconfirmed
// and is never treated as gone.
func coldEndConfirmed(terminated bool, exit adapter.ExitInfo, containerID string, neverStarted, seen bool, state func(string) (string, error)) bool {
	if exit.ExitCode == 0 {
		return true
	}
	if terminated && exit.ExitCode == 143 {
		return true
	}
	if neverStarted {
		return true
	}
	if !seen || !adapter.ValidDockerContainerID(containerID) {
		return false
	}
	got, err := state(containerID)
	if err != nil {
		return false
	}
	return got == "" || got == "removing" || got == "exited" || got == "dead"
}

// startColdProcess starts a cold turn through the adapter and returns it with its structured attempt pending until its
// first event or its failure is logged. A cold start that never emits a first event is ended by the run loop within
// AIMEBU_TURN_FIRST_EVENT and reported as a classified start failure only after its end is confirmed (or with its process
// reported still alive when the end is unconfirmed); a launcher that ended before its exec is already a start error from
// the adapter and never returns a live-looking turn. retryFirstEvent says the delivery's start-retry may re-start this turn after a
// cold first-event deadline (an initial cold attempt); a cold restart of a warm turn that never acknowledged its prompt
// is already that turn's retry and is not retried again.
func (c *Client) startColdProcess(ctx context.Context, spec adapter.TurnSpec, retryFirstEvent bool) (adapter.Turn, error) {
	startedAt := c.attemptNow()
	turn, startErr := c.Adapter.Start(ctx, spec)
	startDuration := c.attemptNow().Sub(startedAt)
	if startErr != nil {
		c.logTurnAttempt(turnAttemptLog{TurnID: spec.TurnID, Route: "cold", Warm: false, Harness: harnessLabel(spec),
			StartedAt: startedAt, StartDuration: startDuration, FailureClass: startFailureLogClass(startErr)})
		return nil, startErr
	}
	if turn != nil {
		if cs, ok := turn.(interface{ Container() (string, bool) }); ok {
			if _, neverStarted := cs.Container(); neverStarted {
				adapter.AbortStartedTurn(turn)
				err := adapter.ErrLauncherNeverStarted
				c.logTurnAttempt(turnAttemptLog{TurnID: spec.TurnID, Route: "cold", Warm: false, Harness: harnessLabel(spec),
					StartedAt: startedAt, StartDuration: startDuration, FailureClass: startFailureLogClass(err)})
				return nil, err
			}
		}
	}
	attempt := &turnAttemptLog{TurnID: spec.TurnID, Route: "cold", Warm: false, Harness: harnessLabel(spec),
		StartedAt: startedAt, StartDuration: startDuration, RetryFirstEvent: retryFirstEvent}
	// A keep-alive ping has its own scope and cancel path; its attempt is still logged on its first event or exit, and
	// so is a cold turn with AIMEBU_TURN_FIRST_EVENT disabled.
	return wrapColdAttempt(turn, attempt), nil
}

// coldFirstEventTurn carries the pending structured attempt of a cold turn until its first event or first-event deadline is logged.
type coldFirstEventTurn struct {
	adapter.Turn
	attempt *turnAttemptLog
}

func (t *coldFirstEventTurn) Events() <-chan adapter.Event { return t.Turn.Events() }

func (t *coldFirstEventTurn) Kill() error {
	if killer, ok := t.Turn.(interface{ Kill() error }); ok {
		return killer.Kill()
	}
	return t.Turn.Cancel()
}

func (t *coldFirstEventTurn) ProcessIdentity() (int, int) {
	if identified, ok := t.Turn.(adapter.ProcessIdentified); ok {
		return identified.ProcessIdentity()
	}
	return 0, 0
}

func (t *coldFirstEventTurn) LastOutput() time.Time {
	if lo, ok := t.Turn.(interface{ LastOutput() time.Time }); ok {
		return lo.LastOutput()
	}
	return time.Time{}
}

func (t *coldFirstEventTurn) Container() (string, bool) {
	if cs, ok := t.Turn.(interface{ Container() (string, bool) }); ok {
		return cs.Container()
	}
	return "", false
}

func (t *coldFirstEventTurn) PromptAck() (time.Time, bool) {
	if acker, ok := t.Turn.(adapter.PromptAcker); ok {
		return acker.PromptAck()
	}
	return time.Time{}, false
}

type coldFirstEventProbe struct{ *coldFirstEventTurn }

func (t *coldFirstEventProbe) ToolProcessSince(since time.Time) bool {
	return t.Turn.(interface{ ToolProcessSince(time.Time) bool }).ToolProcessSince(since)
}

type coldFirstEventTerminate struct{ *coldFirstEventTurn }

func (t *coldFirstEventTerminate) Terminate(grace time.Duration) bool {
	return t.Turn.(interface{ Terminate(time.Duration) bool }).Terminate(grace)
}

type coldFirstEventProbeTerminate struct{ *coldFirstEventProbe }

func (t *coldFirstEventProbeTerminate) Terminate(grace time.Duration) bool {
	return t.Turn.(interface{ Terminate(time.Duration) bool }).Terminate(grace)
}

func wrapColdAttempt(turn adapter.Turn, attempt *turnAttemptLog) adapter.Turn {
	return wrapColdTurn(&coldFirstEventTurn{Turn: turn, attempt: attempt})
}

func wrapColdTurn(base *coldFirstEventTurn) adapter.Turn {
	turn := base.Turn
	_, hasProbe := turn.(interface{ ToolProcessSince(time.Time) bool })
	_, hasTerminate := turn.(interface{ Terminate(time.Duration) bool })
	switch {
	case hasProbe && hasTerminate:
		return &coldFirstEventProbeTerminate{coldFirstEventProbe: &coldFirstEventProbe{coldFirstEventTurn: base}}
	case hasProbe:
		return &coldFirstEventProbe{coldFirstEventTurn: base}
	case hasTerminate:
		return &coldFirstEventTerminate{coldFirstEventTurn: base}
	default:
		return base
	}
}

func coldAttemptOf(turn adapter.Turn) *coldFirstEventTurn {
	switch t := turn.(type) {
	case *coldFirstEventTurn:
		return t
	case *coldFirstEventProbe:
		return t.coldFirstEventTurn
	case *coldFirstEventTerminate:
		return t.coldFirstEventTurn
	case *coldFirstEventProbeTerminate:
		return t.coldFirstEventProbe.coldFirstEventTurn
	}
	return nil
}
