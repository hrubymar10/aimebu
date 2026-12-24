package adapter

import (
	"bufio"
	"io"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// StdoutGrace bounds how long a turn's stdout scan may sit idle after the harness process has been reaped, and
// StderrGrace bounds the stderr drain's idle wait the same way; StdoutMaxDrain and StderrMaxDrain are the absolute
// post-reap caps the two waits may never outlive. A descendant that inherited a pipe can hold it open past the
// harness's own exit, and neither drain may wait on the descendant: the turn's ProcessExit, and with it the agent's
// turn, would never come. Neither wait is cut while its stream still moves — the stdout scan is only stopped once a
// full grace has passed with no line read or handled, and the stderr copy only once it has idled that long — but
// progress only extends a wait up to its cap, never beyond it, so a descendant that keeps writing is cut at the cap
// and a handler that never returns cannot hold the scan past it either.
const (
	StdoutGrace    = 250 * time.Millisecond
	StderrGrace    = 250 * time.Millisecond
	StdoutMaxDrain = 2 * time.Second
	StderrMaxDrain = 2 * time.Second
)

// abandonSettle is how long Finish, having decided to cut while a handler is still in hand, gives that call to finish
// queueing what it holds, so its emissions land before the exit record the adapter emits once Finish returns.
const abandonSettle = 100 * time.Millisecond

// stuckEmitDelay is how long a single handler must sit inside Emit before Finish treats that emission as stuck and lets
// the turn's cancel cut the scan. The threshold is a 25 ms wall-clock heuristic, not a proof: a passing emission — one
// whose event lands in a channel the consumer still drains — normally takes microseconds, so an ordinary drain never
// comes near it and the turn ends as it would have uncancelled. But a consumer that stalls past it inside an emission
// under an already-closed cancel — a scheduler or consumer pause under load — is cut like a stuck one, and the cut can
// drop the unread tail, the final answer included: that is the price of bounding the blocked one, queued behind a full
// event channel with no consumer, whose wait would otherwise sit past the threshold indefinitely and is the wait only
// the turn's cancel may bound. The threshold is what lets Finish tell the two apart: the emit entry nudge alone cannot,
// since every handled line enters and leaves Emit.
const stuckEmitDelay = 25 * time.Millisecond

// OwnStreams gives a harness command stdout and stderr pipes the adapter owns instead of cmd.StdoutPipe and
// cmd.StderrPipe: os.Pipe ends whose write side the child inherits and start closes once the process is up. cmd.Wait
// then reaps the harness without closing a read end a drain goroutine still reads, and a descendant that inherited a
// write end can hold neither stream open past the harness's own exit — with the exec helpers, Wait waits on nothing the
// adapter reads, but it closes the read ends out from under a drain that runs after the reap, and a StdoutPipe scan
// that must reach EOF before Wait turns the descendant's lifetime into the turn's.
// start wraps cmd.Start: on failure it closes every end, after success only the write ends.
func OwnStreams(cmd *exec.Cmd) (stdout, stderr io.ReadCloser, start func() error, err error) {
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		return nil, nil, nil, err
	}
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		_ = stdoutRead.Close()
		_ = stdoutWrite.Close()
		return nil, nil, nil, err
	}
	cmd.Stdout, cmd.Stderr = stdoutWrite, stderrWrite
	return stdoutRead, stderrRead, func() error {
		if err := cmd.Start(); err != nil {
			_ = stdoutRead.Close()
			_ = stdoutWrite.Close()
			_ = stderrRead.Close()
			_ = stderrWrite.Close()
			return err
		}
		_ = stdoutWrite.Close()
		_ = stderrWrite.Close()
		return nil
	}, nil
}

// StdoutScan is a line scan of a harness's stdout that runs beside the process wait, so reaping the harness never waits
// for the stream's end: a descendant that inherited the pipe can withhold EOF indefinitely, and the harness's exit is
// what ends a turn, not the descendant's.
type StdoutScan struct {
	forced    chan struct{} // closed when Finish stops waiting and closes the pipe
	done      chan error    // the scan's own error, nil at EOF or after a cut
	progress  chan struct{} // a handler completed: Finish re-derives what it may wait for
	ended     chan struct{} // closed when the scan goroutine has ended: the last handler call has returned
	closeRead sync.Once     // the read end is closed exactly once, on the scan's own end and on a cut alike

	mu           sync.Mutex
	busy         bool          // a line is in hand: between the scanner returning it and handle returning
	lastProgress time.Time     // the last handler completion; a cut's idle wait is measured from the later of this and the reap
	abandoned    bool          // Finish gave up: later handler calls are dropped before they run
	emitting     int           // handlers inside Emit right now: Finish neither cuts at the cap nor counts the cap while one is
	emitSince    time.Time     // when the first of the current Emit calls started (valid while emitting > 0)
	emitWait     time.Duration // the total time handlers have spent inside Emit, added back to Finish's cap

	// sealMu guards sealed on its own, apart from the scan's state above: an emission runs holding this lock, and a
	// handler blocked in a full event channel must not keep Finish from cutting and abandoning the scan — only Seal,
	// which is where the turn waits for that emission to land, waits behind it.
	sealMu sync.Mutex
	sealed bool // the adapter is emitting its exit record: Emit drops everything from here on
}

// scanTestPause, when non-nil, is called by the scanner after it has read a line and before it takes the lock that
// decides drop-or-handle, so a test can hold the scanner exactly at the step Finish's cut must not slip past. nil in
// production; only tests set it.
var scanTestPause func()

// ScanStdout starts the scan. handle receives every line as the scanner read it and must be done with the line before it
// returns: the scanner reuses its buffer. On a scan error that no cut caused, the process group pgid is killed — a live
// child would otherwise block forever writing into the unread pipe, and Wait would never return — guarded by reaped, so
// a post-reap error cannot signal a group id another process may already own (SignalGroup).
func ScanStdout(stdout io.Reader, pgid int, reaped func() bool, handle func(line []byte)) *StdoutScan {
	s := &StdoutScan{forced: make(chan struct{}), done: make(chan error, 1), progress: make(chan struct{}, 1), ended: make(chan struct{}), lastProgress: time.Now()}
	go func() {
		defer close(s.ended)
		scanner := bufio.NewScanner(stdout)
		scanner.Buffer(make([]byte, 64*1024), 8*1024*1024)
		for scanner.Scan() {
			if scanTestPause != nil {
				scanTestPause()
			}
			s.mu.Lock()
			if s.abandoned {
				// Finish cut the scan: this call was read before the close landed, and the turn it belonged to has
				// already been allowed to end. Drop it and stop reading — the goroutine ends here instead of feeding
				// a turn that is over.
				s.mu.Unlock()
				break
			}
			// One locked step decides both: the line is dropped if the scan is already abandoned, and otherwise
			// marked in hand before the lock goes, so Finish's cut — which re-reads busy and sets abandoned under
			// this same lock — can never observe an idle scan while a handler call is about to start, and no
			// handler can start after the cut.
			s.busy, s.lastProgress = true, time.Now()
			s.mu.Unlock()
			handle(scanner.Bytes())
			s.released()
		}
		if err := scanner.Err(); err != nil {
			select {
			case <-s.forced: // the pipe was closed under the scanner: that is the end of the stream, not a scan error
			default:
				s.done <- err
				if pgid != 0 {
					_ = SignalGroup(pgid, syscall.SIGKILL, reaped)
				}
				return
			}
		}
		s.done <- nil
	}()
	return s
}

// released records that handle returned: the idle clock restarts, and Finish — waiting on the progress channel —
// re-derives what it may still wait for.
func (s *StdoutScan) released() {
	s.mu.Lock()
	s.busy, s.lastProgress = false, time.Now()
	s.mu.Unlock()
	s.nudge()
}

// Finish waits for the scan to end, and is called once the harness has been reaped: from here the idle clock runs from
// the later of the last handler completion and the reap, so there is always a full grace of post-reap drain before the
// first cut and a final line the harness left in the pipe is never lost. The wait is bounded twice over: it is never cut
// while the scan still makes progress — a line waiting in the pipe, or one whose handle is still running, keeps it going
// — but progress may only extend the wait to the absolute post-reap cap (StdoutMaxDrain) measured from the reap, and a
// handler that never returns is not waited past that cap either. One wait is exempt: a handler inside Emit, queueing the
// turn's own output into a full event channel, is the turn's progress — its emissions are the turn's answer, and cutting
// it would drop a finished turn's answer behind a consumer that merely stalled — so the cap neither bounds that wait nor
// counts the handler's time in Emit against it; the turn's own cancel does — but only once that emission is stuck,
// past stuckEmitDelay inside Emit: a passing emission normally takes microseconds, so a cancel that lands while the
// scan drains — a cancel after the process has ended, the adapters' contract's no-op — ends nothing; but the threshold
// is a wall-clock heuristic, and a consumer that stalls past it inside an emission under an already-closed cancel is
// cut with the blocked ones, the unread tail dropped with it. A cancel closed before a handler enters Emit still cuts, once that
// emission crosses the threshold: the entry nudge makes Finish re-derive the state, and the not-yet-stuck wait
// carries the threshold moment as its deadline, so no busy loop is needed on an already-closed channel. cancel is the
// channel the adapter closes when the turn is asked to end (its Cancel, its context's end). The time handlers spent inside Emit is added back to the cap, so the backlog a stalled consumer held up
// still gets the full cap to drain once the consumer returns. A handler blocked on anything else — a sink, a slow
// parse — keeps the cap. At the cut the read end is closed, which ends the scanner, and the scan is marked abandoned:
// later handler calls are dropped before they run, so nothing queues behind the line in hand, and once that call returns
// the goroutine stops reading and ends — it does not leak. A call still in hand at the cut gets a short settle to finish
// queueing what it holds, so its emissions land before the exit record the adapter emits once Finish returns. The exit
// record itself is guarded by Seal: the adapter seals the scan right before it emits, and from then on Emit drops
// everything, so no emission can queue behind the exit record whatever a still-running handler does. A cut is the end
// of the stream, not an error, so what was parsed before it — an answer included — keeps its meaning, and the read end
// is closed on the scan's own end just as on a cut, so a finished turn never leaks the descriptor.
// Done reports the scan goroutine's own end: it closes once the last handler call has returned and the goroutine has
// stopped reading. Finish may return before that — an abandoned handler in hand is given a settle, not a wait — so an
// adapter waits on Done before it reads anything the handler wrote, and before it closes the channel its handlers emit
// into, or the last blocked send races the close.
func (s *StdoutScan) Done() <-chan struct{} { return s.ended }

// Seal closes the scan to emissions. The adapter calls it once, right before it emits its exit record: an emission
// the handler paths make through Emit from here on is dropped, so the exit record stays the last event the consumer
// sees whatever a handler cut loose by the cap does after it. Seal waits behind an emission that is already in flight
// — one holding Emit's lock, blocked in a full event channel — so that emission still lands before the exit record;
// that wait is bounded by the consumer draining the channel, the same liveness the exit record's own send needs.
func (s *StdoutScan) Seal() {
	s.sealMu.Lock()
	defer s.sealMu.Unlock()
	s.sealed = true
}

// Emit runs fn unless the scan has been sealed, under the same lock Seal takes: an emission either completes wholly
// before the adapter seals — landing before the exit record — or is dropped, and never queues behind it. It reports
// whether fn ran. fn must not call back into the scan.
// While fn runs the scan records that a handler is inside Emit, and the time it spends there: a handler queueing the
// turn's own output into a full event channel is the turn's progress, not a stalled stream, so Finish neither counts
// that time against the cap nor cuts at the cap while it lasts — only the turn's cancel bounds it — and the time is
// added back to the cap afterwards, so the backlog a stalled consumer held up still gets the full cap to drain once
// it returns. The entry and the exit both nudge Finish, so a waiting Finish re-derives what it may wait for.
func (s *StdoutScan) Emit(fn func()) bool {
	s.sealMu.Lock()
	defer s.sealMu.Unlock()
	if s.sealed {
		return false
	}
	s.mu.Lock()
	s.emitting++
	if s.emitting == 1 {
		s.emitSince = time.Now()
	}
	s.mu.Unlock()
	s.nudge()
	defer func() {
		s.mu.Lock()
		s.emitting--
		if s.emitting == 0 {
			s.emitWait += time.Since(s.emitSince)
		}
		s.mu.Unlock()
		s.nudge()
	}()
	fn()
	return true
}

// nudge wakes Finish: the state its next wait is derived from has changed. The channel holds one token, so a nudge a
// busy Finish cannot take yet is kept for its next loop instead of lost.
func (s *StdoutScan) nudge() {
	select {
	case s.progress <- struct{}{}:
	default:
	}
}

func (s *StdoutScan) Finish(stdout io.Closer, grace time.Duration, cancel <-chan struct{}) error {
	reap := time.Now()
	for {
		s.mu.Lock()
		busy, idle, emitting, emitWait, emitSince := s.busy, s.lastProgress, s.emitting > 0, s.emitWait, s.emitSince
		s.mu.Unlock()
		if reap.After(idle) {
			idle = reap
		}
		// The effective cap is the absolute cap plus the time handlers spent inside Emit: a consumer that stalls holds
		// the handler — and the backlog behind it — for that long, and the resumed backlog still gets the full cap.
		capAt := reap.Add(StdoutMaxDrain).Add(emitWait)
		// The cancel is armed only while an emission is stuck: past stuckEmitDelay inside Emit, queued behind a full
		// event channel, it is the one wait only the turn's cancel may bound. A passing emission normally takes
		// microseconds, so a cancel closed while the scan drains — the reap-window cancel of the adapters' contract —
		// is a no-op on the drain; the threshold is a wall-clock heuristic, so a consumer that stalls past it inside
		// an emission under an already-closed cancel is cut with it, the unread tail dropped.
		stuck := emitting && time.Since(emitSince) >= stuckEmitDelay
		var deadline time.Time
		switch {
		case busy && emitting:
			// A handler is inside Emit, queueing the turn's own output into the event channel: it is waited for, and —
			// once the emission is stuck — the turn's cancel, never the cap, bounds the wait. Until the threshold the
			// wait runs to the arming moment, so a cancel already closed cuts as soon as the emission qualifies.
			if !stuck {
				deadline = emitSince.Add(stuckEmitDelay)
			}
		case busy:
			// A handler in hand may never return; the turn's end may not hang on it, so only the cap bounds this wait.
			deadline = capAt
		default:
			deadline = idle.Add(grace)
			if capAt.Before(deadline) {
				deadline = capAt
			}
		}
		var timer *time.Timer
		var timeout <-chan time.Time
		if !deadline.IsZero() {
			timer = time.NewTimer(time.Until(deadline))
			timeout = timer.C
		}
		var cancelWait <-chan struct{}
		if stuck {
			cancelWait = cancel
		}
		select {
		case err := <-s.done:
			if timer != nil {
				timer.Stop()
			}
			s.closeRead.Do(func() { _ = stdout.Close() })
			return err
		case <-s.progress:
			if timer != nil {
				timer.Stop()
			}
			continue
		case <-cancelWait:
			if timer != nil {
				timer.Stop()
			}
			// The turn is over, and a stuck emission is what the cut is for: the emissions it still holds are dropped
			// by the seal, and a consumer that never drains may not hold the turn's end past its own cancel. The
			// marking and the busy read are one locked step, so a handler that is about to start is dropped, not
			// waited for.
			s.mu.Lock()
			s.abandoned = true
			busy = s.busy
			s.mu.Unlock()
			close(s.forced)
			s.closeRead.Do(func() { _ = stdout.Close() })
			if !busy {
				return <-s.done
			}
			// A handler was in hand at the cut: give it a moment to finish queueing what it holds, then return without
			// it — the turn's end may not wait on a handler that never comes back.
			settle := time.NewTimer(abandonSettle)
			select {
			case err := <-s.done:
				settle.Stop()
				return err
			case <-settle.C:
				return nil
			}
		case <-timeout:
		}
		// The deadline passed. Progress may have landed between the state read above and now; re-read before cutting —
		// emitWait too: a handler that entered and left Emit since the cap was computed has extended it, and the cut
		// must compare against the cap as it stands now, not the stale one.
		s.mu.Lock()
		busy, idle, emitting, emitWait = s.busy, s.lastProgress, s.emitting > 0, s.emitWait
		if reap.After(idle) {
			idle = reap
		}
		capAt = reap.Add(StdoutMaxDrain).Add(emitWait)
		now := time.Now()
		if busy && emitting {
			// A handler entered Emit since the deadline was computed: it is waited for now, and the cancel bounds it.
			s.mu.Unlock()
			continue
		}
		if now.Before(capAt) && (busy || now.Before(idle.Add(grace))) {
			// Still inside both bounds: the scan moved since the deadline was computed — keep waiting within them.
			s.mu.Unlock()
			continue
		}
		// The re-read and the marking are one locked step, the mirror of the scanner's own: the scanner marks a line
		// in hand under this same lock, so exactly one of the two wins — a handler in hand is settled below, and no
		// handler can start after the marking to make the wait on the scan's end unbounded.
		s.abandoned = true
		s.mu.Unlock()
		close(s.forced)
		s.closeRead.Do(func() { _ = stdout.Close() })
		if !busy {
			return <-s.done
		}
		// A handler was in hand at the cut: give it a moment to finish queueing what it holds, then return without it —
		// the turn's end may not wait on a handler that never comes back.
		settle := time.NewTimer(abandonSettle)
		select {
		case err := <-s.done:
			settle.Stop()
			return err
		case <-settle.C:
			return nil
		}
	}
}

// CopyStderr is the body of the stderr copy goroutine the adapters run beside a turn: it copies the harness's stderr
// into dst until the read end ends the copy, ticking progress after every read and write, which is what
// adapter.DrainStderr reads as the copy's progress once the harness has been reaped.
func CopyStderr(dst io.Writer, src io.Reader, progress chan<- struct{}) {
	tick := func() {
		select {
		case progress <- struct{}{}:
		default:
		}
	}
	buf := make([]byte, 32*1024)
	for {
		n, err := src.Read(buf)
		if n > 0 {
			tick()
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
			tick()
		}
		if err != nil {
			return
		}
	}
}

// DrainStderr waits for the stderr copy to end, and is called once the harness has been reaped: from here the idle clock
// runs from the later of the copy's last progress and the reap, so there is always a full grace of post-reap drain
// before the first cut. The wait is bounded twice over, like the stdout scan's: it is never cut while the copy still
// moves, but progress may only extend the wait to the absolute post-reap cap (StderrMaxDrain) measured from the reap,
// and a copy that has stopped moving is cut once a full grace has passed. The cut closes the read end, which ends the
// copy, and the read end is closed exactly once (sync.Once), on the copy's own end and on a cut alike, so a finished
// turn never leaks the descriptor. What the harness wrote before its exit is still drained; what a descendant writes
// after it is not waited for past the cap. One wait stays unbounded all the same: a sink blocked in Write cannot be
// interrupted by closing the read end, so the cut ends a copy stuck inside its sink's Write only when that Write
// returns — the production sink is a local file append, which does not block.
func DrainStderr(stderrDone <-chan struct{}, stderr io.Closer, progress <-chan struct{}, grace time.Duration) {
	var once sync.Once
	cut := func() { once.Do(func() { _ = stderr.Close() }) }
	reap := time.Now()
	capAt := reap.Add(StderrMaxDrain)
	idle := reap
	for {
		deadline := idle.Add(grace)
		if capAt.Before(deadline) {
			deadline = capAt
		}
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-stderrDone:
			timer.Stop()
			cut()
			return
		case <-progress:
			timer.Stop()
			idle = time.Now()
			continue
		case <-timer.C:
		}
		// The deadline passed. Progress may have landed between the state above and now; re-read before cutting.
		select {
		case <-progress:
			idle = time.Now()
			continue
		default:
		}
		now := time.Now()
		if now.Before(capAt) && now.Before(idle.Add(grace)) {
			continue
		}
		cut()
		<-stderrDone
		return
	}
}
