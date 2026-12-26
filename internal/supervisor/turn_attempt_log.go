package supervisor

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// turnAttemptLog is one harness start attempt: what ran, how long its start took, when its first event came and, when it failed,
// which class the failure had. The supervisor log writes it as one key=value line so the logs alone answer what ran between two
// timestamps, for a cold start and for a warm one alike.
type turnAttemptLog struct {
	TurnID        string
	Route         string // "cold" or "warm"
	Warm          bool
	Harness       string
	StartedAt     time.Time
	StartDuration time.Duration
	// FirstEventLatency is nil when the attempt produced no first event (a failed start or a warm turn ended before one).
	FirstEventLatency *time.Duration
	FailureClass      string
	// RetryFirstEvent says the delivery's start retry may re-start this cold turn after the first-event deadline; it is not logged.
	RetryFirstEvent bool
}

func (c *Client) attemptNow() time.Time {
	if c.turnClockNow != nil {
		return c.turnClockNow()
	}
	if c.warmNow != nil {
		return c.warmNow()
	}
	return time.Now()
}

func (c *Client) logTurnAttempt(a turnAttemptLog) {
	first := "none"
	if a.FirstEventLatency != nil {
		first = a.FirstEventLatency.String()
	}
	class := a.FailureClass
	if class == "" {
		class = "none"
	}
	log.Printf("supervisor: turn attempt turn_id=%s route=%s warm=%t harness=%s start_duration=%s first_event_latency=%s failure_class=%s",
		oneLine(a.TurnID), a.Route, a.Warm, a.Harness, a.StartDuration.String(), first, class)
}

func harnessLabel(spec adapter.TurnSpec) string {
	tool, variant := spec.Agent.Tool, spec.Agent.Variant
	if tool == "" {
		tool = "unknown"
	}
	if variant == "" {
		variant = "native"
	}
	return oneLine(tool) + "/" + oneLine(variant)
}

func startFailureLogClass(err error) string {
	if err == nil {
		return "none"
	}
	switch {
	case errors.Is(err, errColdFirstEventDeadline):
		return string(StartFailureLauncherDeadline)
	case errors.Is(err, adapter.ErrLauncherNeverStarted):
		return string(StartFailureDockerHarnessNotStarted)
	case errors.Is(err, errStoppedWhileWaiting):
		return "stopped_while_waiting"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "context_canceled"
	}
	return string(startFailureCategory(err, adapter.ExitInfo{}))
}

func (c *Client) logWarmFirstEvent(turn adapter.Turn, event adapter.Event) {
	wt, ok := turn.(*warmTurn)
	if !ok || wt.attempt == nil || event.Kind == adapter.EventProcessExit {
		return
	}
	a := wt.attempt
	wt.attempt = nil
	latency := c.attemptNow().Sub(a.StartedAt)
	a.FirstEventLatency = &latency
	a.FailureClass = "none"
	c.logTurnAttempt(*a)
}

func (c *Client) logWarmFailure(turn adapter.Turn, class string) {
	wt, ok := turn.(*warmTurn)
	if !ok || wt.attempt == nil {
		return
	}
	a := wt.attempt
	wt.attempt = nil
	a.FirstEventLatency = nil
	a.FailureClass = class
	c.logTurnAttempt(*a)
}

func (c *Client) logColdFirstEvent(turn adapter.Turn, event adapter.Event) {
	ct := coldAttemptOf(turn)
	if ct == nil || ct.attempt == nil || event.Kind == adapter.EventProcessExit {
		return
	}
	a := ct.attempt
	ct.attempt = nil
	latency := c.attemptNow().Sub(a.StartedAt)
	a.FirstEventLatency = &latency
	a.FailureClass = "none"
	c.logTurnAttempt(*a)
}

func (c *Client) logColdFailure(turn adapter.Turn, class string) {
	ct := coldAttemptOf(turn)
	if ct == nil || ct.attempt == nil {
		return
	}
	a := ct.attempt
	ct.attempt = nil
	a.FirstEventLatency = nil
	a.FailureClass = class
	c.logTurnAttempt(*a)
}

// logWarmStartFailure logs a warm process start attempt that failed before a warm turn could be handed out.
func (c *Client) logWarmStartFailure(spec adapter.TurnSpec, startedAt time.Time, err error) {
	c.logTurnAttempt(turnAttemptLog{TurnID: spec.TurnID, Route: "warm", Warm: true, Harness: harnessLabel(spec),
		StartedAt: startedAt, StartDuration: c.attemptNow().Sub(startedAt), FailureClass: startFailureLogClass(err)})
}
