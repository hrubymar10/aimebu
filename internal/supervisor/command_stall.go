package supervisor

import (
	"context"
	"fmt"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// commandStallWatchInterval is how often a running job's output growth is checked when Client.CommandStallInterval is unset: small next to
// the smallest stall threshold the server admits (a minute), so a note is never late by more than a fraction of the threshold.
const commandStallWatchInterval = 30 * time.Second

// armStall arms one job's stall watchdog: the threshold the server resolved, and when the output last grew (the job's start, until the
// first poll reads the log).
func (j *commandJob) armStall(seconds int, since time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stallSeconds, j.stallSince, j.stallSig, j.stallSampled, j.stallNotified = seconds, since, "", false, false
}

// stallView is the job's stall state for one watchdog poll.
func (j *commandJob) stallView() (seconds int, sig string, since time.Time, notified, sampled bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.stallSeconds, j.stallSig, j.stallSince, j.stallNotified, j.stallSampled
}

// setStallBaseline records the first poll's signature without touching the clock: the silence has been running since the job's start (or
// adoption), not since this poll.
func (j *commandJob) setStallBaseline(sig string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stallSig, j.stallSampled = sig, true
}

// setStallGrowth records that the output grew: the episode is over, and the next one may only start after the new silence.
func (j *commandJob) setStallGrowth(sig string, at time.Time) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stallSig, j.stallSampled, j.stallSince, j.stallNotified = sig, true, at, false
}

// markStallNotified records that this episode's note went out.
func (j *commandJob) markStallNotified() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stallNotified = true
}

// disarmStall stops watching the job: its silence can no longer be proven (see commandStallSignature).
func (j *commandJob) disarmStall() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stallSeconds = 0
}

// watchCommandStall watches one running job's output for growth and reports a stall to the server, which posts the job's owner one note
// per stall episode. The watch ends with the job: when it is detached (left to a replacement) or no longer held (it ended).
func (c *Client) watchCommandStall(ctx context.Context, job *commandJob) {
	interval := c.CommandStallInterval
	if interval <= 0 {
		interval = commandStallWatchInterval
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(interval):
		}
		if !c.watchCommandStallOnce(job) {
			return
		}
	}
}

// watchCommandStallOnce is one poll of the stall watchdog. It says whether the watch continues.
func (c *Client) watchCommandStallOnce(job *commandJob) bool {
	if job.isDetached() {
		return false
	}
	if current := c.runner().get(job.spec.JobID); current != job {
		return false // the job ended, or another holder took it over
	}
	seconds, sig, since, notified, sampled := job.stallView()
	if seconds <= 0 {
		return false
	}
	signature, capped, err := c.commandStallSignature(job)
	if err != nil {
		return true // the log cannot be read right now: keep the last state, and try again on the next poll
	}
	if capped {
		// A log this process does not write (the job's own log writer) is frozen once it reaches its cap, so its size can no longer
		// prove silence: watching it would call a printing job stalled.
		c.report("a job's capped log ends its stall watch", fmt.Errorf("job %s: the log reached its cap, so its silence can no longer be proven", job.spec.JobID))
		job.disarmStall()
		return false
	}
	now := time.Now()
	if !sampled {
		job.setStallBaseline(signature)
	} else if signature != sig {
		job.setStallGrowth(signature, now)
		return true
	}
	if notified || now.Sub(since) < time.Duration(seconds)*time.Second {
		return true
	}
	return c.reportCommandStall(job, now.Sub(since))
}

// reportCommandStall sends one stall report for a job whose output has been silent past its threshold. A report the connection could not
// carry is tried again on the next poll, still within the same episode; only a sent one ends it.
func (c *Client) reportCommandStall(job *commandJob, silent time.Duration) bool {
	stall := protocol.CommandStall{JobID: job.spec.JobID, AgentID: job.spec.AgentID, Generation: job.spec.Generation,
		StalledSeconds: int(silent.Seconds()), Tail: c.commandStallTail(job)}
	if c.stallSink != nil {
		c.stallSink(stall)
	} else if err := c.sendCurrent(context.Background(), protocol.Frame{V: protocol.Version, Type: protocol.CommandStalled,
		AgentID: stall.AgentID, Generation: stall.Generation, JobID: stall.JobID, CommandStall: &stall}); err != nil {
		c.report("a command's stall could not be reported", fmt.Errorf("job %s: %w", stall.JobID, err))
		return true
	}
	job.markStallNotified()
	return true
}

// commandStallTail is the redacted tail of the job's output the stall note shows.
func (c *Client) commandStallTail(job *commandJob) string {
	if job.log != nil {
		return adapter.RedactSecrets(job.log.watchTail())
	}
	if tail, _, _, err := tailFile(job.logPath, commandTailBytes); err == nil {
		return adapter.RedactSecrets(tail)
	}
	return ""
}

// commandStallSignature is how one poll tells an output that grew from one that did not: a job whose log this process writes is read from
// the log's own counters (written bytes, and the end of the tail, so a capped log that still prints is still seen growing); any other job's
// log is read from the file's size, which proves silence only while the log is under its cap.
func (c *Client) commandStallSignature(job *commandJob) (signature string, capped bool, err error) {
	if job.log != nil {
		written, tailEnd := job.log.watchSignature()
		return fmt.Sprintf("%d:%s", written, tailEnd), false, nil
	}
	size, err := commandLogSize(job.logPath)
	if err != nil {
		return "", false, err
	}
	return fmt.Sprintf("%d", size), size >= commandLogMaxBytes, nil
}

// commandLogSize stats one job's log through the same boundary every log read goes through (openJobLog): only a regular job log inside the
// checkout's .aimebu/commands, none of it a symlink.
func commandLogSize(path string) (int64, error) {
	file, err := openJobLog(path)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
