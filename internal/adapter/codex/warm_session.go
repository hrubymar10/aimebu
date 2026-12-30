package codex

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

type rpcReply struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type codexWarmSession struct {
	cmd                           *exec.Cmd
	stdin                         io.WriteCloser
	fp, runtimeDir, cwd, authPath string
	compactionConfig              string
	initialAuth                   codexWarmAuth
	containerized                 bool
	otel                          bool                       // the launch carries the host [otel] telemetry settings: the close waits for the exporter's flush
	guardHook                     bool                       // the launch installed the command-guard hook: every thread/start and thread/resume bypasses hook trust
	container                     *adapter.ContainerIdentity // which container the launcher started the process in (nil: it was not asked)
	capture, stdoutCapture        io.Writer
	exited                        chan struct{}
	reap                          adapter.Reaper
	// waitDone is cmd.Wait's own end, run beside the scan (see read): read takes the reap from here instead of waiting
	// behind the scan.
	waitDone chan error
	// stopCh is closed exactly once when the session is asked to end (Close, Kill): the session scan's Finish waits on
	// it instead of the cap while a handler is inside Emit and no turn is active to cancel.
	stopCh   chan struct{}
	stopOnce sync.Once
	tail     adapter.StderrTail

	writeMu                    sync.Mutex
	captureMu                  sync.Mutex
	mu                         sync.Mutex
	pending                    map[int64]chan rpcReply
	nextID                     int64
	cur                        *codexWarmTurn
	threadID                   string
	dead, termSent, hardKilled bool
	exitCode                   int
	lastTotal                  codexTokenUsage
	defaultEffort              string        // model/list's cold default, set before the session is returned
	compactDone                chan struct{} // closed by the thread/compacted notification
	// scanGate is the session's stdout scan, stored by read as soon as the scan exists (adapter.StdoutScan): each turn
	// takes it as its emit gate, and read seals the scan before the exit record of the turn that dies with the process.
	scanGate atomic.Pointer[adapter.StdoutScan]
}

var containerTermGrace = adapter.ContainerLauncherTermGrace
var containerReportedTermGrace = adapter.ContainerReportedTermGrace

// otelFlushGrace bounds how long closing a warm process that carries the host
// [otel] settings waits for Codex's exporter to flush before the process is
// signalled. The installed Codex exports on a batch timer of about ten seconds
// and at shutdown, so the grace covers one batch window plus the export.
const otelFlushGrace = 15 * time.Second

func (w *codexWarmSession) modelDefaultEffort(ctx context.Context, model string) (string, error) {
	params := map[string]any{"includeHidden": true}
	for page := 0; page < 10; page++ {
		var answer struct {
			Data []struct {
				ID                     string `json:"id"`
				DefaultReasoningEffort string `json:"defaultReasoningEffort"`
			} `json:"data"`
			NextCursor string `json:"nextCursor"`
		}
		if err := w.call(ctx, "model/list", params, &answer); err != nil {
			return "", err
		}
		for _, entry := range answer.Data {
			if entry.ID == model && entry.DefaultReasoningEffort != "" {
				return entry.DefaultReasoningEffort, nil
			}
		}
		if answer.NextCursor == "" {
			break
		}
		params["cursor"] = answer.NextCursor
	}
	return "", fmt.Errorf("%w: Codex model %q has no reported default reasoning effort; native and Docker warm mode need it", adapter.ErrNoWarm, model)
}

func newWarmSession(cmd *exec.Cmd, stdin io.WriteCloser, fp, runtimeDir, cwd, authPath string,
	containerized, otel, guardHook bool, capture, stdoutCapture io.Writer) *codexWarmSession {
	initial, _ := readCodexWarmAuth(authPath)
	return &codexWarmSession{cmd: cmd, stdin: stdin, fp: fp, runtimeDir: runtimeDir, authPath: authPath, initialAuth: initial,
		cwd: cwd, containerized: containerized, otel: otel, guardHook: guardHook, capture: capture, stdoutCapture: stdoutCapture,
		exited: make(chan struct{}), stopCh: make(chan struct{}), pending: make(map[int64]chan rpcReply), waitDone: make(chan error, 1)}
}

// Container implements adapter.ContainerSession: the container the launcher said it started the process in.
func (w *codexWarmSession) Container() (id string, neverStarted bool) { return w.container.Container() }

func (w *codexWarmSession) Fingerprint() string     { return w.fp }
func (w *codexWarmSession) Exited() <-chan struct{} { return w.exited }
func (w *codexWarmSession) Alive() bool {
	select {
	case <-w.exited:
		return false
	default:
		return true
	}
}
func (w *codexWarmSession) Pid() int {
	if w.cmd.Process == nil {
		return 0
	}
	return w.cmd.Process.Pid
}

func (w *codexWarmSession) send(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	_, err = w.stdin.Write(append(data, '\n'))
	return err
}

func (w *codexWarmSession) notify(method string, params any) error {
	return w.send(map[string]any{"method": method, "params": params})
}

func (w *codexWarmSession) call(ctx context.Context, method string, params any, out any) error {
	w.mu.Lock()
	if w.dead {
		w.mu.Unlock()
		// The caller's context can already be done here (its deadline killed
		// the process): the context's own cause is what the caller classifies,
		// so it wins over the exit.
		if err := contextCause(ctx); err != nil {
			return err
		}
		return adapter.ErrWarmGone
	}
	w.nextID++
	id := w.nextID
	response := make(chan rpcReply, 1)
	w.pending[id] = response
	w.mu.Unlock()
	if err := w.send(map[string]any{"id": id, "method": method, "params": params}); err != nil {
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return err
	}
	// The exit can be observed while the caller's context is already done
	// (an exec.CommandContext deadline kills the process): the context's own
	// cause is then what the caller classifies, so it wins over the exit in
	// every case below.
	select {
	case reply, ok := <-response:
		if !ok {
			if err := contextCause(ctx); err != nil {
				return err
			}
			return adapter.ErrWarmGone
		}
		if reply.Error != nil {
			return fmt.Errorf("Codex %s: %s (%d)", method, reply.Error.Message, reply.Error.Code)
		}
		if out != nil {
			return json.Unmarshal(reply.Result, out)
		}
		return nil
	case <-ctx.Done():
		w.mu.Lock()
		delete(w.pending, id)
		w.mu.Unlock()
		return ctx.Err()
	case <-w.exited:
		if err := contextCause(ctx); err != nil {
			return err
		}
		return adapter.ErrWarmGone
	}
}

func (w *codexWarmSession) read(stdout, stderr io.ReadCloser) {
	output := io.Writer(&w.tail)
	if w.capture != nil {
		output = io.MultiWriter(&w.tail, warmCaptureWriter{w})
	}
	stderrDone := make(chan struct{})
	stderrProgress := make(chan struct{}, 1)
	// The launcher's exec ID line is the identity's, not the harness's output. The filter is closed once the stderr copy
	// ends — on its own, or bounded by the drain below — before the session counts as exited, so an identity that says
	// "never started" has seen everything the launcher wrote.
	filtered := w.container.Filter(output)
	go func() {
		defer close(stderrDone)
		adapter.CopyStderr(filtered, stderr, stderrProgress)
		_ = filtered.Close()
	}()
	// The scan runs beside the wait (warm_launch.go starts it), so reaping the app-server never waits for the stream's
	// end: a descendant that inherited the pipe can withhold EOF indefinitely, and the process's own exit is what ends a
	// turn, not the descendant's.
	scan := adapter.ScanStdout(stdout, w.Pid(), w.reap.Reaped, func(line []byte) {
		kept := append([]byte(nil), line...)
		w.mu.Lock()
		current := w.cur
		w.mu.Unlock()
		if current != nil {
			current.lastOutput.Store(time.Now().UnixNano())
		}
		if w.stdoutCapture != nil {
			_, _ = w.stdoutCapture.Write(append(append([]byte(nil), kept...), '\n'))
		}
		w.handleLine(kept)
	})
	w.scanGate.Store(scan)
	err := <-w.waitDone
	w.reap.MarkReaped()
	// A scan error that no forced close caused has already killed the group (ScanStdout), and Finish's own close ends a
	// scan that a descendant's held pipe would otherwise hold past the session's death. The wait inside Emit is bounded
	// by the active turn's cancel when one is current, by the session's own stop channel when none is.
	w.mu.Lock()
	var cancel <-chan struct{}
	if current := w.cur; current != nil {
		cancel = current.cancelCh
	} else {
		cancel = w.stopCh
	}
	w.mu.Unlock()
	scanError := scan.Finish(stdout, adapter.StdoutGrace, cancel)
	// The scan has ended — its last handler call has returned — before any scan state is read: an abandoned handler
	// can still be routing notifications into the current turn (adapter.StdoutScan.Done).
	<-scan.Done()
	if scanError != nil {
		w.mu.Lock()
		w.hardKilled = true
		w.mu.Unlock()
	}
	adapter.DrainStderr(stderrDone, stderr, stderrProgress, adapter.StderrGrace)
	w.mu.Lock()
	if err != nil {
		if status, ok := err.(*exec.ExitError); ok {
			w.exitCode = status.ExitCode()
		} else {
			w.exitCode = 1
		}
	}
	w.dead = true
	current := w.cur
	w.cur = nil
	for id := range w.pending {
		delete(w.pending, id)
	}
	w.mu.Unlock()
	close(w.exited)
	if current != nil {
		current.reportUsage(true)
		w.mu.Lock()
		if current.hasUsage {
			w.lastTotal = current.total
		}
		w.mu.Unlock()
		// An abandoned scan's last handler may still be parked in this turn's emit; the exit record queued behind it stays
		// last, and finish's close of the events channel must not run until that send has returned (adapter.StdoutScan.Done).
		<-scan.Done()
		// The scan is sealed before the exit record is queued (adapter.StdoutScan.Seal); by the scan's own end no
		// handler call is outstanding, so this closes the turn's emissions for good.
		current.scanGate.Store(scan)
		scan.Seal()
		current.finish(adapter.ExitInfo{ExitCode: w.exitCode, StderrTail: w.tail.String(), ErrorEvent: current.errorText, CancelIntent: current.cancel.Load()}, scanError)
	}
}

func (w *codexWarmSession) handleLine(line []byte) {
	var frame struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(line, &frame) != nil {
		return
	}
	if len(frame.ID) > 0 && frame.Method == "" {
		var id int64
		if json.Unmarshal(frame.ID, &id) != nil {
			return
		}
		w.mu.Lock()
		response := w.pending[id]
		delete(w.pending, id)
		current := w.cur
		w.mu.Unlock()
		if response != nil {
			var reply rpcReply
			if json.Unmarshal(line, &reply) == nil {
				if current != nil && reply.Error == nil {
					var result struct {
						Turn struct {
							ID string `json:"id"`
						} `json:"turn"`
					}
					if json.Unmarshal(reply.Result, &result) == nil && result.Turn.ID != "" {
						current.mu.Lock()
						current.serverTurnID = result.Turn.ID
						current.mu.Unlock()
					}
				}
				response <- reply
			}
		}
		return
	}
	if frame.Method == "" {
		return
	}
	if len(frame.ID) > 0 {
		go w.answerServerRequest(frame.ID, frame.Method, frame.Params)
		return
	}
	w.mu.Lock()
	current := w.cur
	w.mu.Unlock()
	if current != nil {
		current.handleNotification(frame.Method, frame.Params)
		return
	}
	if frame.Method == "thread/compacted" {
		w.mu.Lock()
		done := w.compactDone
		w.mu.Unlock()
		if done != nil {
			select {
			case <-done:
			default:
				close(done)
			}
		}
	}
}

// awaitCompaction waits for the app-server to report the compaction that
// compact/start began.
func (w *codexWarmSession) awaitCompaction(ctx context.Context) error {
	w.mu.Lock()
	done := w.compactDone
	w.mu.Unlock()
	if done == nil {
		return errors.New("no Codex compaction is in flight")
	}
	select {
	case <-done:
		return nil
	// The exit can be observed while the context is already done (the
	// caller's context owns the process, so its end kills the app-server):
	// the context's own cause is what the caller classifies, so it wins over
	// the exit.
	case <-ctx.Done():
		return fmt.Errorf("Codex did not report the compaction: %w", ctx.Err())
	case <-w.exited:
		if err := contextCause(ctx); err != nil {
			return fmt.Errorf("Codex did not report the compaction: %w", err)
		}
		return adapter.ErrWarmGone
	}
}

func (w *codexWarmSession) answerServerRequest(id json.RawMessage, method string, params json.RawMessage) {
	// A warm process never performs an unattended approval or login flow.
	var result any
	var rpcError any
	switch method {
	case "item/commandExecution/requestApproval", "item/fileChange/requestApproval", "item/permissions/requestApproval":
		result = map[string]string{"decision": "decline"}
	case "mcpServer/elicitation/request":
		result = map[string]string{"action": "cancel"}
	case "account/chatgptAuthTokens/refresh":
		result, rpcError = w.refreshAuthTokens(params)
	default:
		rpcError = map[string]any{"code": -32601, "message": "method not supported by aimebu"}
	}
	_, _ = warmCaptureWriter{w}.Write([]byte("Codex app-server request " + method + " answered without user action\n"))
	response := map[string]any{"id": id}
	if rpcError != nil {
		response["error"] = rpcError
	} else {
		response["result"] = result
	}
	_ = w.send(response)
}

type warmCaptureWriter struct{ w *codexWarmSession }

func (writer warmCaptureWriter) Write(data []byte) (int, error) {
	if writer.w.capture == nil {
		return len(data), nil
	}
	writer.w.captureMu.Lock()
	defer writer.w.captureMu.Unlock()
	return writer.w.capture.Write(data)
}

func (w *codexWarmSession) waitExit(d time.Duration) bool {
	if d <= 0 {
		d = time.Second
	}
	select {
	case <-w.exited:
		return true
	case <-time.After(d):
		return false
	}
}
func (w *codexWarmSession) killGroup() {
	w.mu.Lock()
	w.hardKilled = true
	w.mu.Unlock()
	if pid := w.Pid(); pid > 0 {
		_ = adapter.SignalGroup(pid, syscall.SIGKILL, w.reap.Reaped)
	}
}

// signalStop closes the session's stop channel exactly once: the session has been asked to end, so the scan's wait
// inside Emit — while no turn is active to cancel — is bounded by the session's own end rather than the cap.
func (w *codexWarmSession) signalStop() { w.stopOnce.Do(func() { close(w.stopCh) }) }
func (w *codexWarmSession) confirmed() error {
	if !w.containerized {
		return nil
	}
	if w.reap.Reaped() {
		w.container.WaitEndReport(time.Second)
	}
	if w.container.EndConfirmed() {
		return nil
	}
	w.mu.Lock()
	code, killed, term := w.exitCode, w.hardKilled, w.termSent
	w.mu.Unlock()
	// launch.sh preserves a zero docker exec exit through synchronous cleanup,
	// including when TERM arrives during that cleanup; its 143 path verifies stop.
	if !killed && (code == 0 || (term && code == 143)) {
		return nil
	}
	return errors.New("Codex process in container is not confirmed gone")
}
func (w *codexWarmSession) EndEvidence() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.reap.Reaped() {
		return fmt.Sprintf("exit=unknown term_sent=%t kill_sent=%t", w.termSent, w.hardKilled)
	}
	return fmt.Sprintf("exit=%d term_sent=%t kill_sent=%t", w.exitCode, w.termSent, w.hardKilled)
}
func (w *codexWarmSession) ContainerToken() string { return w.container.Token() }
func (w *codexWarmSession) EndReportEnabled() bool { return w.container.ReportEnabled() }
func (w *codexWarmSession) Close(grace time.Duration) error {
	w.signalStop()
	idle := true
	if w.otel {
		// Every other access of cur holds mu; Close can run while a turn is
		// being fed or another retire is closing, so read it under mu too.
		w.mu.Lock()
		idle = w.cur == nil
		w.mu.Unlock()
	}
	if w.otel && idle {
		// The exporter Codex runs flushes on a batch timer and at shutdown;
		// closing stdin starts the graceful shutdown, so give an idle process
		// room to flush the last turn's telemetry before it is signalled. A
		// process that exits sooner is not waited for longer. A close while a
		// turn is running (an interrupt) keeps the caller's grace: the turn's
		// end must not wait for an exporter's batch window (F009).
		grace = max(grace, otelFlushGrace)
	}
	_ = w.stdin.Close()
	if !w.waitEnd(grace) {
		w.mu.Lock()
		w.termSent = true
		w.mu.Unlock()
		if w.containerized {
			if !w.reap.Reaped() {
				_ = w.cmd.Process.Signal(syscall.SIGTERM)
			}
		} else if pid := w.Pid(); pid > 0 {
			_ = adapter.SignalGroup(pid, syscall.SIGTERM, w.reap.Reaped)
		}
		wait := grace
		if w.container.Ended() != nil {
			wait = max(wait, containerReportedTermGrace)
		} else if w.containerized {
			wait = max(wait, containerTermGrace)
		}
		if !w.waitEnd(wait) {
			return w.Kill()
		}
	}
	return w.confirmed()
}

func (w *codexWarmSession) waitEnd(d time.Duration) bool {
	select {
	case <-w.exited:
		return true
	case <-w.container.Ended():
		return true
	case <-time.After(d):
		return false
	}
}
func (w *codexWarmSession) Kill() error {
	w.signalStop()
	w.mu.Lock()
	w.hardKilled = true
	w.mu.Unlock()
	w.killGroup()
	if !w.waitExit(10 * time.Second) {
		return fmt.Errorf("warm Codex process did not end after kill")
	}
	return w.confirmed()
}

// causeSettle is how long a wait that has observed the process's end gives a
// caller's cancel to reach the context the wait is on. The exec watcher kills
// the process the moment the caller's context is done, and a parent's cancel
// reaches a child a moment after the parent's own Done closes (cancel marks
// the parent first, closes its Done, then cancels its children), so the
// process can be reaped and seen ended while the waiting context is not yet
// marked. Under load that moment can span the whole kill; the settle keeps the
// context's cause ahead of the process's end whenever the end was the
// context's doing.
const causeSettle = 10 * time.Millisecond

// contextCause reports the waiting context's cause when the context is done,
// when its deadline is already due, or when its cancel lands within
// causeSettle, and nil when the context is still live and the process's end is
// its own.
func contextCause(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// A due deadline is read from the clock: the deadline the caller armed and
	// the kill it sends are the same event, and the clock says so before the
	// context's own Err does.
	if deadline, ok := ctx.Deadline(); ok && !time.Now().Before(deadline) {
		return context.DeadlineExceeded
	}
	done := ctx.Done()
	if done == nil {
		return nil
	}
	timer := time.NewTimer(causeSettle)
	defer timer.Stop()
	select {
	case <-done:
		return ctx.Err()
	case <-timer.C:
	}
	return nil
}
