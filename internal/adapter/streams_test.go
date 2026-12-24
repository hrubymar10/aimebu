package adapter

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// harnessRun is a scripted harness the way a turn runs it: owned streams, a scan beside the wait, and a reaped guard the
// kill on a real scan error goes through.
type harnessRun struct {
	stdout, stderr *os.File
	scan           *StdoutScan
	cmd            *exec.Cmd
	reaped         atomic.Bool
}

// startHarness starts a script with owned streams the way a turn does.
func startHarness(t *testing.T, body string, handle func(line []byte)) *harnessRun {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "harness")
	if err := testenv.WriteExecutable(path, []byte("#!/bin/sh\n"+body), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(path)
	cmd.Dir = root
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	readStdout, readStderr, start, err := OwnStreams(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err := start(); err != nil {
		t.Fatal(err)
	}
	run := &harnessRun{stdout: readStdout.(*os.File), stderr: readStderr.(*os.File), cmd: cmd}
	run.scan = ScanStdout(run.stdout, cmd.Process.Pid, run.reaped.Load, handle)
	t.Cleanup(func() { run.reaped.Store(true) })
	return run
}

// waitAndDrain waits for the harness the way a turn does, marks the reap, then finishes both drains the same way, and
// returns what the scan reported.
func (h *harnessRun) waitAndDrain(stderrDone chan struct{}, stderrProgress chan struct{}) error {
	_ = h.cmd.Wait()
	h.reaped.Store(true)
	if err := h.scan.Finish(h.stdout, StdoutGrace, nil); err != nil {
		return err
	}
	DrainStderr(stderrDone, h.stderr, stderrProgress, StderrGrace)
	return nil
}

// stderrGoroutine starts the stderr copy the way a turn does and returns the channels DrainStderr waits through. With
// lines it collects what the harness wrote line by line; without, it is the raw copy a turn runs.
func stderrGoroutine(stderr *os.File, lock *sync.Mutex, lines *[]string) (done chan struct{}, progress chan struct{}) {
	done = make(chan struct{})
	progress = make(chan struct{}, 1)
	go func() {
		defer close(done)
		if lines == nil {
			CopyStderr(io.Discard, stderr, progress)
			return
		}
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			lock.Lock()
			*lines = append(*lines, scanner.Text())
			lock.Unlock()
			select {
			case progress <- struct{}{}:
			default:
			}
		}
	}()
	return done, progress
}

// collect returns a line handler that appends every line to a slice.
func collect(lock *sync.Mutex, lines *[]string) func(line []byte) {
	return func(line []byte) {
		lock.Lock()
		defer lock.Unlock()
		*lines = append(*lines, string(line))
	}
}

// A normal exit loses nothing: every line the harness wrote on either stream before it exited is delivered, and both
// drains finish promptly once the process has been reaped.
func TestOwnedStreamsDeliverEverythingOnANormalExit(t *testing.T) {
	var lock sync.Mutex
	var stdoutLines, stderrLines []string
	run := startHarness(t, "printf 'one\\ntwo\\nthree\\n'\nprintf 'err-one\\nerr-two\\n' >&2\n", collect(&lock, &stdoutLines))
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, &lock, &stderrLines)
	if err := run.waitAndDrain(stderrDone, stderrProgress); err != nil {
		t.Fatalf("scan error: %v", err)
	}
	lock.Lock()
	defer lock.Unlock()
	if got, want := strings.Join(stdoutLines, ","), "one,two,three"; got != want {
		t.Fatalf("stdout lines = %q, want %q", got, want)
	}
	if got, want := strings.Join(stderrLines, ","), "err-one,err-two"; got != want {
		t.Fatalf("stderr lines = %q, want %q", got, want)
	}
}

// A slow consumer is not a stalled stream: the harness exits while the handler of an earlier line is still running, and
// everything it wrote before the exit — line two here — is still delivered once the handler returns, however far past
// the grace the handler runs. A grace may only cut a stream that has stopped moving.
func TestSlowHandlerKeepsTheScanGoingPastTheGrace(t *testing.T) {
	var lock sync.Mutex
	var stdoutLines []string
	slow := collect(&lock, &stdoutLines)
	run := startHarness(t, "printf 'one\\n'\nsleep 0.05\nprintf 'two\\n'\n", func(line []byte) {
		if string(line) == "one" {
			time.Sleep(time.Second)
		}
		slow(line)
	})
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, &lock, nil)
	if err := run.waitAndDrain(stderrDone, stderrProgress); err != nil {
		t.Fatalf("scan error: %v", err)
	}
	lock.Lock()
	defer lock.Unlock()
	if got, want := strings.Join(stdoutLines, ","), "one,two"; got != want {
		t.Fatalf("stdout lines = %q, want %q", got, want)
	}
	if _, err := run.stdout.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stdout read end is not closed after the scan ended: %v", err)
	}
}

// A descendant that inherited stdout keeps the pipe open after the harness's exit: the scan must still finish, bounded,
// with no error, and every line the harness wrote must be delivered before the descendant holds anything.
func TestStdoutScanFinishesWhenADescendantHoldsThePipe(t *testing.T) {
	var lock sync.Mutex
	var stdoutLines []string
	run := startHarness(t, "printf 'one\\ntwo\\n'\nsleep 30 >/dev/null 2>&1 &\nprintf '%s' \"$!\" > descendant.pid\n", collect(&lock, &stdoutLines))
	killDescendantAfter(t, run.cmd.Dir+"/descendant.pid")
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, &lock, nil)
	done := make(chan error, 1)
	started := time.Now()
	go func() { done <- run.waitAndDrain(stderrDone, stderrProgress) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("a forced close must not be a scan error, got %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the scan did not finish bounded after the harness was reaped")
	}
	// The turn is bounded by the grace, not by the descendant: once the last line was handled, one grace is all a held
	// pipe may add (with slack for the scheduling around it).
	if elapsed := time.Since(started); elapsed > StdoutGrace+3*time.Second {
		t.Fatalf("the scan took %v to end once the harness was reaped, want about the %v grace", elapsed, StdoutGrace)
	}
	if _, err := run.stdout.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stdout read end is not closed after the scan ended: %v", err)
	}
	lock.Lock()
	defer lock.Unlock()
	if got, want := strings.Join(stdoutLines, ","), "one,two"; got != want {
		t.Fatalf("stdout lines = %q, want %q", got, want)
	}
}

// A finished turn leaves no descriptor behind: once both drains have ended, the owned read ends are closed, on the
// normal path as anywhere else.
func TestOwnedStreamsReadEndsAreClosedAfterTheDrain(t *testing.T) {
	var lock sync.Mutex
	var stdoutLines []string
	run := startHarness(t, "printf 'one\\n'\n", collect(&lock, &stdoutLines))
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, &lock, nil)
	if err := run.waitAndDrain(stderrDone, stderrProgress); err != nil {
		t.Fatalf("scan error: %v", err)
	}
	if _, err := run.stdout.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stdout read end is not closed after the drain: %v", err)
	}
	if _, err := run.stderr.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stderr read end is not closed after the drain: %v", err)
	}
}

// The stderr drain closes the read end once the copy is done, and bounds a descendant that holds it: on a normal exit
// the copy ends on its own and the close follows; under a held pipe the grace closes it and the turn still ends.
func TestDrainStderrClosesTheReadEnd(t *testing.T) {
	var lock sync.Mutex
	var stdoutLines []string
	run := startHarness(t, "printf 'err-one\\n' >&2\n", collect(&lock, &stdoutLines))
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, &lock, nil)
	DrainStderr(stderrDone, run.stderr, stderrProgress, StderrGrace)
	if _, err := run.stderr.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stderr read end is not closed after the drain: %v", err)
	}
	lock.Lock()
	defer lock.Unlock()
	if got, want := strings.Join(stdoutLines, ","), ""; got != want {
		t.Fatalf("stdout lines = %q, want %q", got, want)
	}
}

// killDescendantAfter kills the background child the script recorded in path when the test ends, so the suite leaves no
// sleeps behind, and waits until the pid file exists so the descendant is provably alive while the test runs.
func killDescendantAfter(t *testing.T, path string) {
	t.Helper()
	t.Cleanup(func() {
		data, err := os.ReadFile(path)
		if err != nil {
			return
		}
		if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && pid != 0 {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatal("the descendant pid was never recorded")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A scan error that no forced close caused kills the process group before the wait can return: a live child would
// otherwise block forever writing into the unread pipe, and Wait would never return.
func TestStdoutScanErrorKillsTheProcessGroup(t *testing.T) {
	var killedMutex sync.Mutex
	var killed []string
	restore := recordKills(t, &killedMutex, &killed)
	defer restore()
	var lock sync.Mutex
	var stdoutLines []string
	run := startHarness(t, "printf 'short\\n'\nhead -c 9437184 /dev/zero | tr '\\0' a\nprintf '\\n'\nsleep 30\n", collect(&lock, &stdoutLines))
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, &lock, nil)
	done := make(chan error, 1)
	go func() { done <- run.waitAndDrain(stderrDone, stderrProgress) }()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("an oversized line must be a scan error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the scan error did not end the turn")
	}
	lock.Lock()
	got := strings.Join(stdoutLines, ",")
	lock.Unlock()
	if got != "short" {
		t.Fatalf("stdout lines = %q, want the lines before the error", got)
	}
	killedMutex.Lock()
	defer killedMutex.Unlock()
	if len(killed) == 0 {
		t.Fatal("the process group was never killed on the scan error")
	}
}

// recordKills replaces the kill var SignalGroup signals through for the duration of the test.
func recordKills(t *testing.T, mutex *sync.Mutex, killed *[]string) func() {
	t.Helper()
	original := kill
	kill = func(pid int, sig syscall.Signal) error {
		mutex.Lock()
		*killed = append(*killed, sig.String())
		mutex.Unlock()
		return original(pid, sig)
	}
	return func() { kill = original }
}

// lastLinePipe models a harness that ran quiet longer than the grace and then wrote its final bytes as it exited: at
// the reap the bytes are already in the pipe, but the scanner has not read them yet (a scheduling delay). A close
// discards what is unread, like a kernel pipe.
type lastLinePipe struct {
	mu     sync.Mutex
	buf    []byte
	data   bool
	ready  chan struct{}
	closed chan struct{}
	once   sync.Once
}

func newLastLinePipe() *lastLinePipe {
	return &lastLinePipe{ready: make(chan struct{}), closed: make(chan struct{})}
}

func (p *lastLinePipe) put(s string) {
	p.mu.Lock()
	p.buf, p.data = []byte(s), true
	p.mu.Unlock()
	close(p.ready)
}

func (p *lastLinePipe) Read(b []byte) (int, error) {
	<-p.ready
	time.Sleep(20 * time.Millisecond) // the scanner is not scheduled the moment the bytes land
	select {
	case <-p.closed:
		return 0, io.ErrClosedPipe
	default:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.data {
		return 0, io.EOF
	}
	n := copy(b, p.buf)
	p.buf = p.buf[n:]
	if len(p.buf) == 0 {
		p.data = false
		return n, io.EOF
	}
	return n, nil
}

func (p *lastLinePipe) Close() error {
	p.once.Do(func() {
		p.mu.Lock()
		p.data = false
		p.mu.Unlock()
		close(p.closed)
	})
	return nil
}

// The idle clock starts at the reap, not at the scan's start: a harness that ran quiet longer than the grace and then
// wrote its final bytes as it exited still gets a full grace of post-reap drain, so its last line is never lost to a
// cut that fires the moment the reap is observed.
func TestIdleHarnessKeepsItsFinalLine(t *testing.T) {
	p := newLastLinePipe()
	var mu sync.Mutex
	var lines []string
	scan := ScanStdout(p, 0, func() bool { return true }, func(line []byte) {
		mu.Lock()
		lines = append(lines, string(line))
		mu.Unlock()
	})
	time.Sleep(StdoutGrace + 100*time.Millisecond) // the harness ran quiet longer than the grace before it exited
	p.put("final\n")                               // its last bytes, already written at the reap
	if err := scan.Finish(p, StdoutGrace, nil); err != nil {
		t.Fatalf("scan error: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(lines) != 1 || lines[0] != "final" {
		t.Fatalf("a normal exit after idle lost the final line: lines=%q", lines)
	}
}

// A descendant that inherited stdout and keeps writing after the harness's exit is cut at the absolute post-reap cap,
// not never: the chatter resets the idle clock on every line, so only the cap ends the scan, and the turn with it.
func TestFinishCutsAChattyDescendantAtTheCap(t *testing.T) {
	var lock sync.Mutex
	var lines []string
	body := "printf 'one\\n'\n( while sleep 0.1; do echo chatter; done ) &\nprintf '%s' \"$!\" > descendant.pid\n"
	run := startHarness(t, body, collect(&lock, &lines))
	killDescendantAfter(t, run.cmd.Dir+"/descendant.pid")
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, nil, nil)
	_ = run.cmd.Wait()
	run.reaped.Store(true)
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- run.scan.Finish(run.stdout, StdoutGrace, nil) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(StdoutMaxDrain + 3*time.Second):
		t.Fatal("a descendant that keeps writing held the scan past the absolute cap")
	}
	// The cap, not the first quiet moment, ended it: the chatter kept the scan going well past the grace.
	if elapsed := time.Since(started); elapsed < StdoutGrace {
		t.Fatalf("the scan was cut after %v, before the idle grace had even passed", elapsed)
	}
	DrainStderr(stderrDone, run.stderr, stderrProgress, StderrGrace)
	if err != nil {
		t.Fatalf("a cut is not a scan error, got %v", err)
	}
	lock.Lock()
	defer lock.Unlock()
	// The harness's own line is delivered; chatter written before the cap may be too — the cap, not the first quiet
	// moment, is what ended the scan.
	if len(lines) == 0 || lines[0] != "one" {
		t.Fatalf("stdout lines = %q, want the harness's own line first", lines)
	}
}

// A handler that never returns cannot hold Finish past the absolute cap: the read end is closed, Finish returns without
// the handler, and the scan is abandoned so the turn's end does not hang on a consumer that stopped draining.
func TestFinishReturnsWhenTheHandlerIsBlocked(t *testing.T) {
	release := make(chan struct{})
	run := startHarness(t, "printf 'one\\n'\n", func(line []byte) {
		<-release
	})
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, nil, nil)
	_ = run.cmd.Wait()
	run.reaped.Store(true)
	started := time.Now()
	done := make(chan error, 1)
	go func() { done <- run.scan.Finish(run.stdout, StdoutGrace, nil) }()
	var err error
	select {
	case err = <-done:
	case <-time.After(StdoutMaxDrain + 3*time.Second):
		close(release)
		<-done
		DrainStderr(stderrDone, run.stderr, stderrProgress, StderrGrace)
		t.Fatal("Finish did not return while the handler was blocked: nothing bounds a busy scan past the cap")
	}
	// The cap is what bounded it, not an early cut.
	if elapsed := time.Since(started); elapsed < StdoutMaxDrain-300*time.Millisecond {
		t.Fatalf("Finish returned after %v, before the absolute cap had passed", elapsed)
	}
	close(release)
	DrainStderr(stderrDone, run.stderr, stderrProgress, StderrGrace)
	if err != nil {
		t.Fatalf("a cut is not a scan error, got %v", err)
	}
}

// emitGate stores the scan a test's handler emits through: the handler may fire before the test has the scan in hand,
// and an emission through a nil gate is simply not made.
type emitGate struct {
	scan atomic.Pointer[StdoutScan]
}

func (g *emitGate) Emit(fn func()) {
	if s := g.scan.Load(); s != nil {
		s.Emit(fn)
	}
}

// insideEmit reports whether a handler is inside Emit right now, so a test can hold its setup until the wait it means
// to exercise has begun.
func insideEmit(scan *StdoutScan) bool {
	scan.mu.Lock()
	defer scan.mu.Unlock()
	return scan.emitting > 0
}

// A handler inside Emit is queueing the turn's own output into the event channel: it is waited for past the absolute
// cap — its emissions are the turn's answer, not a stalled stream — and the time it spends there is added back to the
// cap, so the line waiting in the pipe behind it is still delivered once the consumer releases the handler.
func TestFinishWaitsForAHandlerInsideEmitPastTheCap(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() //nolint:errcheck
	var gate emitGate
	release := make(chan struct{})
	var mu sync.Mutex
	var lines []string
	scan := ScanStdout(pr, 0, func() bool { return true }, func(line []byte) {
		text := string(line)
		gate.Emit(func() {
			if text == "one" {
				<-release // the consumer is not draining: the emission cannot land until it does
			}
			mu.Lock()
			lines = append(lines, text)
			mu.Unlock()
		})
	})
	gate.scan.Store(scan)
	if _, err := pw.Write([]byte("one\n")); err != nil {
		t.Fatal(err)
	}
	// The handler is now inside Emit, blocked on the release; the next line waits in the pipe behind it.
	deadline := time.Now().Add(5 * time.Second)
	for !insideEmit(scan) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !insideEmit(scan) {
		t.Fatal("the handler never reached its emission")
	}
	if _, err := pw.Write([]byte("two\n")); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	started := time.Now()
	go func() { finished <- scan.Finish(pr, StdoutGrace, nil) }()
	// Past the absolute cap the wait is still going: a handler inside Emit is not cut at the cap.
	time.Sleep(StdoutMaxDrain + 300*time.Millisecond)
	select {
	case err := <-finished:
		t.Fatalf("Finish cut a handler inside Emit at the cap after %v: %v", time.Since(started), err)
	default:
	}
	// The consumer releases: the emission lands, the line behind it is drained within the cap the emit time extended,
	// and the scan ends on its own.
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("scan error: %v", err)
		}
	case <-time.After(StdoutMaxDrain + 3*time.Second):
		t.Fatal("Finish did not return once the consumer had drained")
	}
	mu.Lock()
	defer mu.Unlock()
	if got, want := strings.Join(lines, ","), "one,two"; got != want {
		t.Fatalf("stdout lines = %q, want %q: the answer or the line behind it was dropped", got, want)
	}
}

// The cancel cuts only a stuck emission. Closed before Finish enters, it must cut a handler that is sitting inside Emit
// past stuckEmitDelay — a consumer that never drains may not hold the turn's end past its own cancel — and it must
// leave an ordinary drain alone: a cancel after the process has ended is a no-op, and the lines the scan has not yet
// handled are still delivered within the grace and the cap.
func TestFinishWithAnAlreadyClosedCancel(t *testing.T) {
	t.Run("cuts a handler stuck inside Emit", func(t *testing.T) {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pw.Close() //nolint:errcheck
		var gate emitGate
		release := make(chan struct{})
		var mu sync.Mutex
		var lines []string
		scan := ScanStdout(pr, 0, func() bool { return true }, func(line []byte) {
			text := string(line)
			gate.Emit(func() {
				if text == "one" {
					<-release
				}
				mu.Lock()
				lines = append(lines, text)
				mu.Unlock()
			})
		})
		gate.scan.Store(scan)
		if _, err := pw.Write([]byte("one\ntwo\n")); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for !insideEmit(scan) && time.Now().Before(deadline) {
			time.Sleep(2 * time.Millisecond)
		}
		if !insideEmit(scan) {
			t.Fatal("the handler never reached its emission")
		}
		// The emission is already past the threshold: the handler entered Emit before the write of "two" was even
		// picked up, and the wait below only adds to its stay. The cancel is closed before Finish enters.
		time.Sleep(stuckEmitDelay + 20*time.Millisecond)
		cancel := make(chan struct{})
		close(cancel)
		started := time.Now()
		finished := make(chan error, 1)
		go func() { finished <- scan.Finish(pr, StdoutGrace, cancel) }()
		select {
		case err := <-finished:
			if err != nil {
				t.Fatalf("a cancel cut is not a scan error, got %v", err)
			}
		case <-time.After(2 * time.Second):
			close(release)
			<-scan.Done()
			t.Fatal("Finish did not cut a stuck emission on an already-closed cancel")
		}
		if elapsed := time.Since(started); elapsed > stuckEmitDelay+abandonSettle+time.Second {
			t.Fatalf("Finish returned %v after the cancel: the cut did not bound the wait", elapsed)
		}
		close(release) // the abandoned handler is released and returns; the goroutine stops reading behind it
		<-scan.Done()
		mu.Lock()
		defer mu.Unlock()
		if len(lines) == 0 || lines[0] != "one" || len(lines) > 2 {
			t.Fatalf("lines = %q, want the held line first and no backlog beyond what was read", lines)
		}
	})
	t.Run("drains normally when no handler is inside Emit", func(t *testing.T) {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer pw.Close() //nolint:errcheck
		var handled atomic.Int64
		parked := make(chan struct{})
		release := make(chan struct{})
		var once sync.Once
		// The scanner is held at the seam between reading a line and deciding what to do with it, so Finish enters on a
		// scan with three lines read and none handled: no handler inside Emit, no line in hand — exactly the state a
		// cancel after the process has ended finds.
		scanTestPause = func() {
			once.Do(func() {
				close(parked)
				<-release
			})
		}
		defer func() { scanTestPause = nil }()
		scan := ScanStdout(pr, 0, func() bool { return true }, func(line []byte) {
			handled.Add(1)
		})
		if _, err := pw.Write([]byte("one\ntwo\nthree\n")); err != nil {
			t.Fatal(err)
		}
		select {
		case <-parked:
		case <-time.After(5 * time.Second):
			t.Fatal("the scanner never reached the seam")
		}
		cancel := make(chan struct{})
		close(cancel)
		finished := make(chan error, 1)
		// A grace of 2s, not StdoutGrace: the beat below must sit inside the idle grace with room to spare even on a
		// slow machine, and the point here is the no-op, not the grace's length — the cap still bounds the drain.
		go func() { finished <- scan.Finish(pr, 2*time.Second, cancel) }()
		// The cancel is already closed, and nothing is in hand: the cut must not have fired on entry. The scanner is
		// let go after a beat well inside the grace — long enough for an entry cut (which fires at once) to have
		// landed and closed the read end, short enough to leave the whole drain inside the grace.
		time.Sleep(50 * time.Millisecond)
		close(release)
		select {
		case err := <-finished:
			if err != nil {
				t.Fatalf("scan error: %v", err)
			}
		case <-time.After(StdoutMaxDrain + 3*time.Second):
			t.Fatal("Finish did not return after the drain")
		}
		<-scan.Done()
		if got := handled.Load(); got != 3 {
			t.Fatalf("a cancel closed before Finish entered dropped the drain: handled %d of 3 lines", got)
		}
	})
}

// The turn's cancel bounds the wait for a handler inside Emit: with the handler still blocked in its emission, closing
// the cancel — and nothing else — makes Finish return within the settle, not on the handler's release and not at the
// cap. Only then is the handler released, and the scan's end awaited.
func TestFinishCutsInsideEmitWhenTheTurnIsCancelled(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() //nolint:errcheck
	var gate emitGate
	release := make(chan struct{})
	var mu sync.Mutex
	var lines []string
	scan := ScanStdout(pr, 0, func() bool { return true }, func(line []byte) {
		text := string(line)
		gate.Emit(func() {
			if text == "one" {
				<-release
			}
			mu.Lock()
			lines = append(lines, text)
			mu.Unlock()
		})
	})
	gate.scan.Store(scan)
	if _, err := pw.Write([]byte("one\ntwo\n")); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !insideEmit(scan) && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !insideEmit(scan) {
		t.Fatal("the handler never reached its emission")
	}
	cancel := make(chan struct{})
	finished := make(chan error, 1)
	started := time.Now()
	go func() { finished <- scan.Finish(pr, StdoutGrace, cancel) }()
	close(cancel) // the turn's cancel: the only thing that may end Finish while the handler stays blocked
	// The handler stays blocked in Emit until the assertions below are done: only the cancel can end Finish, so this
	// is the cancel cut and nothing else — a handler that never returns inside Emit is the other branch of the same
	// cut, covered by TestFinishReturnsWhenTheHandlerIsBlocked (no cancel, the cap).
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("a cancel cut is not a scan error, got %v", err)
		}
	case <-time.After(2 * time.Second):
		close(release)
		<-scan.Done()
		t.Fatal("Finish did not return on the turn's cancel while the handler was still blocked in Emit")
	}
	if elapsed := time.Since(started); elapsed > stuckEmitDelay+abandonSettle+500*time.Millisecond {
		t.Fatalf("Finish returned %v after the cancel: the cut did not bound the wait", elapsed)
	}
	close(release) // the abandoned handler is released and returns; the goroutine stops reading behind it
	<-scan.Done()
	mu.Lock()
	defer mu.Unlock()
	// The cut is what the test proves — Finish bounded by the cancel while the handler was still blocked. The released
	// emission lands after the cut, so what survives is the line it held and at most the one behind it.
	if len(lines) == 0 || lines[0] != "one" || len(lines) > 2 {
		t.Fatalf("lines = %q, want the held line first and no backlog beyond what was read", lines)
	}
}

// A chatty descendant behind a slow consumer is tracked, not cut: the handler is inside Emit most of the time, so the
// cap — extended by the emit time — does not end the scan while the consumer still drains, however long that takes;
// the turn's cancel is what ends it. On the cap the descendant's chatter would cut the turn's own answer off.
func TestFinishTracksAChattyDescendantBehindASlowConsumerUntilTheCancel(t *testing.T) {
	var gate emitGate
	body := "printf 'one\\n'\n( while sleep 0.05; do echo chatter; done ) &\nprintf '%s' \"$!\" > descendant.pid\n"
	run := startHarness(t, body, func(line []byte) {
		gate.Emit(func() { time.Sleep(50 * time.Millisecond) }) // a consumer that drains, slowly
	})
	gate.scan.Store(run.scan)
	killDescendantAfter(t, run.cmd.Dir+"/descendant.pid")
	stderrDone, stderrProgress := stderrGoroutine(run.stderr, nil, nil)
	_ = run.cmd.Wait()
	run.reaped.Store(true)
	cancel := make(chan struct{})
	finished := make(chan error, 1)
	go func() { finished <- run.scan.Finish(run.stdout, StdoutGrace, cancel) }()
	// Past the absolute cap the scan is still tracking the consumer's pace: a handler inside Emit is not cut at the cap.
	time.Sleep(StdoutMaxDrain + 500*time.Millisecond)
	select {
	case err := <-finished:
		t.Fatalf("Finish cut a scan whose handler was inside Emit at the cap: %v", err)
	default:
	}
	close(cancel)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("a cancel cut is not a scan error, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Finish did not return on the turn's cancel")
	}
	DrainStderr(stderrDone, run.stderr, stderrProgress, StderrGrace)
}

// slowSink is a stderr destination that takes pause to accept every write, the way a slow sink slows the copy.
type slowSink struct {
	got   *atomic.Int64
	pause time.Duration
}

func (s slowSink) Write(b []byte) (int, error) {
	time.Sleep(s.pause)
	s.got.Add(int64(len(b)))
	return len(b), nil
}

// The stderr drain is bounded the way the stdout scan is: a copy that is still moving is not cut at the flat grace —
// the idle clock restarts on every read and write — and only the absolute cap or a stopped copy ends it.
func TestDrainStderrKeepsAMovingCopyPastTheGrace(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for i := 0; i < 4; i++ {
			_, _ = pw.Write([]byte(strings.Repeat("x", 1024) + "\n"))
			time.Sleep(100 * time.Millisecond)
		}
		_ = pw.Close()
	}()
	var got atomic.Int64
	done := make(chan struct{})
	progress := make(chan struct{}, 1)
	go func() {
		defer close(done)
		CopyStderr(slowSink{got: &got, pause: 100 * time.Millisecond}, pr, progress)
	}()
	DrainStderr(done, pr, progress, StderrGrace)
	if n := got.Load(); n < 4096 {
		t.Fatalf("DrainStderr cut a copy that was still moving: %d of 4100 bytes", n)
	}
	if _, err := pr.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stderr read end is not closed after the drain: %v", err)
	}
}

// A descendant that keeps a stderr copy moving forever is cut at the absolute post-reap cap: the drain ends bounded, the
// read end closes, and the turn is not held by the descendant.
func TestDrainStderrCutsAChattyDescendantAtTheCap(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			if _, err := pw.Write([]byte("chatter\n")); err != nil {
				return
			}
			time.Sleep(50 * time.Millisecond)
		}
	}()
	done := make(chan struct{})
	progress := make(chan struct{}, 1)
	go func() {
		defer close(done)
		CopyStderr(io.Discard, pr, progress)
	}()
	started := time.Now()
	DrainStderr(done, pr, progress, StderrGrace)
	if elapsed := time.Since(started); elapsed > StderrMaxDrain+3*time.Second {
		t.Fatalf("a descendant that keeps writing held the drain past the absolute cap: %v", elapsed)
	}
	if _, err := pr.Stat(); !errors.Is(err, fs.ErrClosed) {
		t.Fatalf("the stderr read end is not closed after the drain: %v", err)
	}
}

// cutProbeReader wraps a pipe reader and records whether it has been closed: only the cut closes it, so the test can
// wait for the cut to have landed before it lets the scanner go on.
type cutProbeReader struct {
	io.Reader
	io.Closer
	closed atomic.Bool
}

func (r *cutProbeReader) Close() error {
	r.closed.Store(true)
	return r.Closer.Close()
}

// Finish must never run a handler call that starts after the cut: the scanner's abandoned check and its busy
// transition are one locked step, and Finish re-reads busy and marks the scan abandoned under the same lock, so
// exactly one of the two wins. The scanner is held at that step by the test seam (scanTestPause) while the cut lands,
// and once the read end is closed — the cut's own act — the scanner is let go: the merged step drops the line without
// running handle, and Finish returns on the scan's own end instead of waiting on a handler that started after the cut.
func TestFinishDropsAHandlerCallThatStartsAfterTheCut(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() //nolint:errcheck
	reader := &cutProbeReader{Reader: pr, Closer: pr}
	var handled atomic.Bool
	parked := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	scanTestPause = func() {
		once.Do(func() {
			close(parked)
			<-release
		})
	}
	defer func() { scanTestPause = nil }()
	scan := ScanStdout(reader, 0, func() bool { return true }, func(line []byte) {
		handled.Store(true)
	})
	// One line, so the scanner reads it and parks at the seam before deciding what to do with it.
	if _, err := pw.Write([]byte("one line\n")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-parked:
	case <-time.After(5 * time.Second):
		t.Fatal("the scanner never reached the seam")
	}
	finished := make(chan error, 1)
	go func() { finished <- scan.Finish(reader, time.Millisecond, nil) }()
	// The cut closes the read end; wait for that before releasing the scanner, so the scanner resumes onto a cut that
	// has fully landed.
	deadline := time.Now().Add(5 * time.Second)
	for !reader.closed.Load() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !reader.closed.Load() {
		t.Fatal("the cut never closed the read end")
	}
	close(release)
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("Finish after the cut: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Finish waited on a handler that started after the cut")
	}
	if handled.Load() {
		t.Fatal("the cut did not drop the line the scanner had already read: handle ran after the cut")
	}
}

// Seal drops every emission made through Emit from the moment it is called, and an emission made before it completes
// under the seal's own lock, so nothing can land past the exit record the adapter emits once it has sealed.
func TestSealDropsEmissionsFromTheMomentItIsCalled(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close() //nolint:errcheck
	scan := ScanStdout(pr, 0, func() bool { return true }, func(line []byte) {})
	ran := false
	if ok := scan.Emit(func() { ran = true }); !ok || !ran {
		t.Fatalf("Emit did not run a caller before the seal")
	}
	// An idle scan is cut once its grace has passed; the cut leaves the scan sealed-ready but not sealed.
	if err := scan.Finish(pr, time.Millisecond, nil); err != nil {
		t.Fatalf("Finish on an idle scan: %v", err)
	}
	scan.Seal()
	ran = false
	if ok := scan.Emit(func() { ran = true }); ok || ran {
		t.Fatalf("Emit ran a caller after the seal")
	}
}
