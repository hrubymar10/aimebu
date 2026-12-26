package supervisor

import (
	"context"
	"errors"
	"io"
	"log"
	"regexp"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// A harness launcher that fails a turn's start with a transient state — the host's Docker daemon is not running
// (markDockerDownStart classifies it), or the launcher's own message says its harness container is not started —
// describes the machine, not the turn: a person brings the container back (it stays down until it is rebuilt, and
// no restart policy brings it up on its own), which takes a few minutes. Such a start is therefore retried with a
// back-off for a bounded window before the failure counts, and only while nothing has launched: a start that
// succeeded and whose process then ended this way is a turn that started, and it is never started again
// (container_retry.go).
var (
	// startRetryLimit is how long a start waits, from its first transient failure, before the failure counts.
	startRetryLimit = time.Minute
	// startRetryEvery is the pause before the first new start; it doubles up to startRetryMax, which keeps about
	// five tries inside the window.
	startRetryEvery = 2 * time.Second
	// startRetryMax caps the doubling of the back-off.
	startRetryMax = 30 * time.Second
	// startRetryTick is how often a wait asks whether the agent was stopped, so a stop ends the wait at once
	// whatever is left of the pause.
	startRetryTick = 250 * time.Millisecond
)

// The start-failure wait of a probe-timeout start is bounded by two layers whose waits must not multiply: the
// adapter's probe budget (adapter.LauncherProbeBudget of attempts and pauses inside one start, with one attempt
// of adapter.LauncherProbeAttempt past it) and this loop, which retries a transient failure while startRetryLimit
// (60 s) from the first such failure has not passed, with a pause of at most startRetryMax (30 s) before the next
// one. The wait from the first transient failure stays under startRetryLimit + startRetryMax + LauncherProbeBudget
// + LauncherProbeAttempt + cmdprobe.Grace (60 + 30 + 24 + 10 + 1 = 125 s): a start the loop admitted before the
// window's end runs its own probe budget out past it, and the launcher the attempt killed can hold the probe's
// output pipe for cmdprobe.Grace (1 s) while the deadline is already spent, so the grace is part of that one
// start's cost. Measured from the turn's start, the first start's own probe wait comes on top (another
// LauncherProbeBudget + LauncherProbeAttempt + cmdprobe.Grace), so the worst case a turn waits before its
// definite start failure is about 160 s. The recovery is one. A cold first-event deadline (errColdFirstEventDeadline)
// is also transient here, but its bound is its own first-event wait; while the deadline is armed it precedes this
// retry window, and a cold first-event failure enters this window only after the deadline has fired and the turn's
// container end is confirmed (see runTurnRestartable). A launcher that exited before its docker exec because its
// container is being replaced takes the container-restart wait instead (launcherContainerReplacing).

// startRetryText matches what a launcher prints while its transient environment is not ready yet. Matching here,
// at the detection, is what makes the retry; a report call must never match message text.
var startRetryText = regexp.MustCompile(`(?i)(docker is not running|harness is not started)`)

// startFailureTransient says a failed start's error is one of the transient launcher states: the Docker daemon
// down (the error markDockerDownStart wraps, which exists only for a containerized delivery), the typed container
// timeout (adapter.ErrHarnessContainerTimeout, retried at most once), the launcher's own transient message in
// the error's text, or an exhausted launcher-probe budget (adapter.ErrLauncherProbeTimeout: the adapter waited out
// its own probe budget inside that start, and the window that is left of this one covers the next start's probe).
func startFailureTransient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, adapter.ErrDockerUnavailable) || errors.Is(err, adapter.ErrHarnessContainerTimeout) ||
		errors.Is(err, adapter.ErrLauncherProbeTimeout) || errors.Is(err, errColdFirstEventDeadline) {
		return true
	}
	return startRetryText.MatchString(err.Error())
}

// startTurnRetried starts a turn for a delivery, and retries a start whose launcher failed with a transient state
// (startFailureTransient) until startRetryLimit has passed since the first such failure; the last error is the one
// the definite start failure reports. The turn's admission slot (handleDeliver) stays held the whole time: the
// agent is busy starting, and reportStartFailure frees the slot the way it always has (client.go, the delete
// guarded by the turn id) once the last failure is journaled. A stop of the agent, or of the supervisor, ends the
// wait at once with errStoppedWhileWaiting, which reports the stop's cancel (reportStoppedBeforeStart); a
// connection that ended during the wait returns the last start error, which settles the turn the way any failed
// start is settled.
func (c *Client) startTurnRetried(ctx context.Context, delivery protocol.Delivery, spec adapter.TurnSpec, sink io.Writer, cred credentials) (adapter.Turn, error) {
	if c.beforeStartTurn != nil {
		if err := c.beforeStartTurn(); err != nil {
			return nil, err
		}
	}
	start := func() (adapter.Turn, error) {
		return c.startTurn(ctx, spec, sink, cred)
	}
	turn, err := start()
	if err == nil || errors.Is(err, errStoppedWhileWaiting) {
		return turn, err
	}
	err = c.markDockerDownStart(delivery, err)
	// A launcher that found its container being replaced exits before its docker exec; that is the same transient
	// container rebuild as a turn whose process ended that way (containerRetry.go), so it is retried under the same
	// bounded window instead of being reported as a definite docker_harness_not_started start failure.
	var containerUntil time.Time
	// A container-layer timeout is retried once only: the first attempt plus one retry. The first attempt's
	// own layer deadline does not consume startRetryLimit, so the window cannot bound this cause by itself.
	timeoutRetried := false
	var until time.Time
	pause := startRetryEvery
	for {
		if launcherContainerReplacing(err) && !errors.Is(err, adapter.ErrDockerUnavailable) {
			if containerUntil.IsZero() {
				containerUntil = time.Now().Add(containerRestartLimit)
				log.Printf("agent %s turn %s: the harness container is being replaced (%s); the turn is started again for up to %v",
					delivery.AgentID, delivery.TurnID, containerReplacedText.FindString(err.Error()), containerRestartLimit)
			}
			if !time.Now().Before(containerUntil) {
				return nil, err
			}
			stopped, gone := c.startRetryWait(ctx, delivery.AgentID, containerRestartEvery)
			if stopped {
				return nil, errStoppedWhileWaiting
			}
			if gone || c.pendingTurnInterrupt(delivery.AgentID, delivery.TurnID) != nil {
				return nil, err
			}
			turn, err = start()
			if err == nil || errors.Is(err, errStoppedWhileWaiting) {
				return turn, err
			}
			err = c.markDockerDownStart(delivery, err)
			continue
		}
		if !startFailureTransient(err) {
			return nil, err
		}
		if until.IsZero() {
			until = time.Now().Add(startRetryLimit)
			log.Printf("agent %s turn %s: the harness start failed with a transient state (%s); the start is retried for up to %v",
				delivery.AgentID, delivery.TurnID, adapter.SanitizeStderr(err.Error()), startRetryLimit)
		}
		if errors.Is(err, adapter.ErrHarnessContainerTimeout) {
			if timeoutRetried {
				return nil, err // the retry-once cap for this cause: at most two starts
			}
			timeoutRetried = true
		}
		if !time.Now().Before(until) {
			return nil, err
		}
		if c.startRetryBackoff != nil {
			c.startRetryBackoff()
		}
		stopped, gone := c.startRetryWait(ctx, delivery.AgentID, pause)
		if stopped {
			return nil, errStoppedWhileWaiting
		}
		if gone || c.pendingTurnInterrupt(delivery.AgentID, delivery.TurnID) != nil {
			return nil, err // asked to be cut while it waited: nothing is started for it, and the failure stands
		}
		turn, err = start()
		if err == nil || errors.Is(err, errStoppedWhileWaiting) {
			return turn, err
		}
		err = c.markDockerDownStart(delivery, err)
		if pause *= 2; pause > startRetryMax {
			pause = startRetryMax
		}
	}
}

// launcherContainerReplacing says a failed start's launcher exited before its docker exec because its harness
// container is being replaced: ErrLauncherNeverStarted carrying the launcher's stderr about the container.
func launcherContainerReplacing(err error) bool {
	return err != nil && errors.Is(err, adapter.ErrLauncherNeverStarted) && containerReplacedText.MatchString(err.Error())
}

// startRetryWait waits out the pause before the next start of a retried start. stopped says the agent was stopped,
// or the supervisor is stopping, while it waited — the wait ends at once, whatever was left of the pause; gone says
// the delivery's connection ended during it, which ends the wait with the failure it already has.
func (c *Client) startRetryWait(ctx context.Context, agentID string, wait time.Duration) (stopped, gone bool) {
	if c.stoppedWhileWaiting(agentID) {
		return true, false
	}
	deadline := time.NewTimer(wait)
	defer deadline.Stop()
	tick := time.NewTicker(startRetryTick)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return false, true
		case <-deadline.C:
			return false, false
		case <-tick.C:
			if c.stoppedWhileWaiting(agentID) {
				return true, false
			}
		}
	}
}
