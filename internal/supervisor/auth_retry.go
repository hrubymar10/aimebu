package supervisor

import (
	"context"
	"path/filepath"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

const (
	// authStampWait is how long a turn whose Claude login was rejected waits for a newer login to reach the credentials file. The server
	// spends the refresh token and fans the rotation out to the live file moments after the CLI that made it exits, while the turn that
	// hit the revoked token is already over; the wait covers that gap. Bounded, so a login that was revoked with nothing coming
	// (a signed-out account) fails fast instead of hanging the turn.
	authStampWait = 30 * time.Second
	// authStampPoll is how often the wait re-reads the credentials stamp.
	authStampPoll = time.Second
)

// claudeAuthRetryWanted says whether a turn that just ended is the kind the one auth re-delivery exists for: an ordinary claude turn (a
// keep-alive ping is not work, a correction and a fork have their own courses) that ended, without an answer or a cancel, on error evidence
// naming a rejected or expired login, and that has not been re-delivered for auth yet. The caller still checks the credentials stamp: only a
// login that was actually replaced under the turn is retried.
func claudeAuthRetryWanted(delivery protocol.Delivery, spec adapter.TurnSpec, exit adapter.ExitInfo, authRetried bool) bool {
	if authRetried || spec.KeepAlive || spec.ForkSession || delivery.Mode != adapter.ModeNormal || spec.Agent.Tool != "claude" {
		return false
	}
	return !exit.TerminalEvent && !exit.CancelIntent && !exit.LimitStall &&
		adapter.ClaudeAuthRejected(exit.ErrorSummary, exit.ErrorEvent, exit.StderrTail)
}

// credentialStampChanged says the credentials file a turn started under now holds a different login. A stamp that cannot be read is not a
// change: the re-delivery needs a newer login on disk, not a missing one.
func credentialStampChanged(start string, cred credentials) bool {
	if cred.now == nil {
		return false
	}
	stamp, _, ok := cred.now()
	return ok && stamp != "" && stamp != start
}

// authStampWaitResult is what the wait for a newer login ended with: the login arrived, the whole wait passed without one, or a stop, a
// turn interrupt or a lost connection ended it before the wait was over. The last two must not read as a timeout: the fail-fast note
// names a 30 s wait that never happened.
type authStampWaitResult int

const (
	authStampArrived authStampWaitResult = iota
	authStampTimedOut
	authStampEndedEarly
)

// waitRotatedCredential waits, for at most authStampWait, for the credentials file a claude turn started under to hold a newer login (the
// server's commit and fan-out of a rotation land while the rejected turn is already over). It says how the wait ended. A stop, a turn
// interrupt or a lost connection ends the wait early: the turn then settles as it stands, and the caller must not treat that as a timeout.
func (c *Client) waitRotatedCredential(ctx context.Context, start string, cred credentials, now func() time.Time, after func(time.Duration) <-chan time.Time, agentID, turnID string) authStampWaitResult {
	deadline := now().Add(authStampWait)
	for {
		if credentialStampChanged(start, cred) {
			return authStampArrived
		}
		if !now().Before(deadline) {
			return authStampTimedOut
		}
		if c.stoppedWhileWaiting(agentID) || c.pendingTurnInterrupt(agentID, turnID) != nil {
			return authStampEndedEarly
		}
		select {
		case <-ctx.Done():
			return authStampEndedEarly
		case <-after(authStampPoll):
		}
	}
}

// claudeAuthFailNote is the actionable note a turn fails with when the login it ran under was rejected and no newer token reached the
// credentials file within the wait: it names the file and what ends the state.
func claudeAuthFailNote(spec adapter.TurnSpec) string {
	file := ".credentials.json"
	if dir, _, ok := claudeLoginDir(spec); ok {
		file = filepath.Join(dir, ".credentials.json")
	}
	return "the Claude login was revoked and no newer token reached " + file + " within 30 s; log in again or check Settings → Server → Accounts"
}

// notesWithRetryNotice re-marshals a turn's notes with the interrupted-attempt notice on each one, so the model a re-delivered turn goes to
// knows the previous attempt may have done part of the work. Notes that cannot be re-read are delivered as they are.
func notesWithRetryNotice(notes json.RawMessage) json.RawMessage {
	if len(notes) == 0 {
		return notes
	}
	var parsed []protocol.DeliveryNote
	if err := json.Unmarshal(notes, &parsed); err != nil || len(parsed) == 0 {
		return notes
	}
	for i := range parsed {
		parsed[i].RetryNotice = protocol.RetryNoticeInterrupted
	}
	out, err := json.Marshal(parsed)
	if err != nil {
		return notes
	}
	return out
}

// authRetryTurn is the one re-delivery of a claude turn whose login was rejected under it. It waits for a newer login to reach the
// credentials file; when one does, it ends the failed attempt's warm process (a failed turn never keeps it) and starts the same turn once
// more on the same session, its notes carrying the interrupted-attempt notice. When no newer login comes within the wait, the exit fails
// fast with the note that names the file and the setting to check, and the server raises a credential_alert from the evidence. A warm process
// whose end cannot be confirmed, a stop or an interrupt, and a start that fails all leave the turn as it stands: a second process is never
// started on a session whose first may still be on it. next is nil when the exit stands; the returned exit may carry the added note.
func (c *Client) authRetryTurn(ctx context.Context, delivery protocol.Delivery, spec adapter.TurnSpec, turn adapter.Turn, exit adapter.ExitInfo, restarts turnRestarts, warmSettled *bool, now func() time.Time, after func(time.Duration) <-chan time.Time) (adapter.Turn, adapter.ExitInfo) {
	cred := restarts.cred
	wait := authStampArrived // a stamp that already changed during the turn needs no wait
	if !credentialStampChanged(cred.stamp, cred) {
		wait = c.waitRotatedCredential(ctx, cred.stamp, cred, now, after, delivery.AgentID, delivery.TurnID)
	}
	if wait == authStampEndedEarly {
		// A stop, a turn interrupt or a lost connection ended the wait before it was over: the turn settles as it stands, with none of
		// the timeout evidence. A stop reads as the cancelled exit the ack-stall branch beside this one writes; an interrupt and a
		// cancelled context leave the exit to their own courses.
		if c.stoppedWhileWaiting(delivery.AgentID) {
			exit = adapter.ExitInfo{ExitCode: 130, CancelIntent: true, StderrTail: errStoppedWhileWaiting.Error()}
		}
		return nil, exit
	}
	if wait == authStampTimedOut {
		note := claudeAuthFailNote(spec)
		exit.ErrorSummary = strings.TrimSpace(exit.ErrorSummary + " " + note)
		exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\n" + note)
		return nil, exit
	}
	if c.stoppedWhileWaiting(delivery.AgentID) || c.pendingTurnInterrupt(delivery.AgentID, delivery.TurnID) != nil {
		return nil, exit
	}
	// The newer login is on disk: the failed attempt's process must be off the session before another starts on it.
	exit.ProcessAlive = c.warmTurnEnded(turn, exit)
	*warmSettled = true
	if !warmTurnConfirmedGone(turn) {
		note := adapter.SanitizeStderr("the Claude login was rotated under the turn, but its warm process could not be confirmed ended, so the turn was not started again on its session")
		exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\n" + note)
		return nil, exit
	}
	next, startErr := restarts.auth()
	if startErr != nil {
		note := adapter.SanitizeStderr("the Claude login was rotated under the turn, but the turn could not be started again on its session: " + startErr.Error())
		exit.StderrTail = strings.TrimSpace(exit.StderrTail + "\n" + note)
		return nil, exit
	}
	return next, exit
}
