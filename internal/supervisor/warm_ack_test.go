package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// ackFake is a warm adapter whose process either never acknowledges the prompt (unacked) or acknowledges it at once and then
// stays silent for a while before answering (silent). A cold start always answers.
type ackFake struct {
	mu            sync.Mutex
	started       int
	cold          int
	coldSpecs     []adapter.TurnSpec
	session       *ackSession
	unacked       bool
	silent        time.Duration
	queryLines    []string
	queryEvery    time.Duration
	linger        bool
	containerID   string
	answerOnClose bool
}

func (f *ackFake) Catalog() []adapter.CatalogEntry { return nil }
func (f *ackFake) Capabilities(string, adapter.Environment) adapter.Capabilities {
	return adapter.Capabilities{}
}
func (f *ackFake) KeepAliveTool() string { return "claude" }
func (f *ackFake) WarmFingerprint(adapter.TurnSpec) (string, error) {
	return "ack-fp", nil
}
func (f *ackFake) Start(_ context.Context, spec adapter.TurnSpec) (adapter.Turn, error) {
	f.mu.Lock()
	f.cold++
	f.coldSpecs = append(f.coldSpecs, spec)
	f.mu.Unlock()
	return newFakeTurn(true, false), nil
}
func (f *ackFake) StartWarm(context.Context, adapter.TurnSpec) (adapter.WarmSession, error) {
	f.mu.Lock()
	f.started++
	s := &ackSession{
		exited: make(chan struct{}), unacked: f.unacked, silent: f.silent,
		queryLines: append([]string(nil), f.queryLines...), queryEvery: f.queryEvery,
		linger: f.linger, containerID: f.containerID, answerOnClose: f.answerOnClose,
	}
	f.session = s
	f.mu.Unlock()
	return s, nil
}
func (f *ackFake) counts() (started, cold int, specs []adapter.TurnSpec) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.started, f.cold, append([]adapter.TurnSpec(nil), f.coldSpecs...)
}
func (f *ackFake) warmSession() *ackSession {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.session
}

type ackSession struct {
	mu            sync.Mutex
	exited        chan struct{}
	endOnce       sync.Once
	turn          *ackTurn
	unacked       bool
	silent        time.Duration
	queryLines    []string
	queryEvery    time.Duration
	linger        bool
	containerID   string
	answerOnClose bool
}

func (s *ackSession) Fingerprint() string     { return "ack-fp" }
func (s *ackSession) Exited() <-chan struct{} { return s.exited }
func (s *ackSession) Pid() int                { return 4242 }
func (s *ackSession) Alive() bool {
	select {
	case <-s.exited:
		return false
	default:
		return true
	}
}
func (s *ackSession) Container() (string, bool) { return s.containerID, false }
func (s *ackSession) stop() error {
	s.endOnce.Do(func() { close(s.exited) })
	s.mu.Lock()
	t, linger, answerOnClose := s.turn, s.linger, s.answerOnClose
	s.mu.Unlock()
	if t != nil {
		exit := adapter.ExitInfo{ExitCode: -1}
		if answerOnClose {
			t.answer()
			exit = adapter.ExitInfo{TerminalEvent: true}
		}
		t.finish(exit)
	}
	if linger {
		return adapterContainerUnconfirmed
	}
	return nil
}
func (s *ackSession) Close(time.Duration) error { return s.stop() }
func (s *ackSession) Kill() error               { return s.stop() }
func (s *ackSession) Run(adapter.TurnSpec) (adapter.Turn, error) {
	if !s.Alive() {
		return nil, adapter.ErrWarmGone
	}
	t := &ackTurn{events: make(chan adapter.Event, 8), done: make(chan struct{})}
	s.mu.Lock()
	s.turn = t
	unacked, silent := s.unacked, s.silent
	s.mu.Unlock()
	if unacked {
		t.required.Store(true)
		return t, nil
	}
	if silent > 0 {
		t.required.Store(true)
		t.ackAt.Store(time.Now().UnixNano())
		go func() {
			time.Sleep(silent)
			t.answer()
			t.finish(adapter.ExitInfo{TerminalEvent: true})
		}()
		return t, nil
	}
	if len(s.queryLines) > 0 {
		t.required.Store(true)
		go func() {
			for range s.queryLines {
				timer := time.NewTimer(s.queryEvery)
				select {
				case <-t.done:
					timer.Stop()
					return
				case <-timer.C:
				}
				t.lastOutput.Store(time.Now().UnixNano())
			}
			select {
			case <-t.done:
				return
			default:
			}
			t.ackAt.Store(time.Now().UnixNano())
			t.answer()
			t.finish(adapter.ExitInfo{TerminalEvent: true})
		}()
		return t, nil
	}
	return newFakeTurn(true, false), nil
}

type ackTurn struct {
	events     chan adapter.Event
	done       chan struct{}
	once       sync.Once
	answerOnce sync.Once
	exit       adapter.ExitInfo
	ackAt      atomic.Int64
	lastOutput atomic.Int64
	required   atomic.Bool
}

func (t *ackTurn) Events() <-chan adapter.Event { return t.events }
func (t *ackTurn) Cancel() error                { return nil }
func (t *ackTurn) LastOutput() time.Time        { return time.Unix(0, t.lastOutput.Load()) }
func (t *ackTurn) answer() {
	t.answerOnce.Do(func() {
		t.events <- adapter.Event{Kind: adapter.EventFinalAnswer, SourceEventID: "answer", Answer: json.RawMessage(`{"messages":[]}`)}
	})
}
func (t *ackTurn) PromptAck() (time.Time, bool) {
	if at := t.ackAt.Load(); at != 0 {
		return time.Unix(0, at), t.required.Load()
	}
	return time.Time{}, t.required.Load()
}
func (t *ackTurn) finish(exit adapter.ExitInfo) {
	t.once.Do(func() {
		t.exit = exit
		t.events <- adapter.Event{Kind: adapter.EventProcessExit, SourceEventID: "exit", Exit: &t.exit}
		close(t.events)
		close(t.done)
	})
}
func (t *ackTurn) Wait() (adapter.ExitInfo, error) {
	<-t.done
	return t.exit, nil
}

func ackTurnLimits(t *testing.T, idle, ack string) TurnLimitOverrides {
	t.Helper()
	limits, err := TurnLimitsFromEnv(func(key string) string {
		switch key {
		case TurnIdleEnv:
			return idle
		case "AIMEBU_TURN_ACK":
			return ack
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	return limits
}

// A warm process that accepts the prompt but never repeats it is killed at the prompt-acknowledgement deadline and the same turn
// completes in a cold process, without waiting for the idle deadline.
func TestWarmTurnWithoutPromptAckRerunsCold(t *testing.T) {
	h := newWarmHarness(t)
	fake := &ackFake{unacked: true}
	h.c.Adapter = fake
	h.c.TurnLimits = ackTurnLimits(t, "500ms", "80ms")
	h.spawn("agt_a")
	began := time.Now()
	h.run("agt_a", nil)
	if elapsed := time.Since(began); elapsed > 10*time.Second {
		t.Fatalf("the unacknowledged warm turn took %s", elapsed)
	}
	started, cold, specs := fake.counts()
	if started != 1 || cold != 1 {
		t.Fatalf("started=%d cold=%d, want one warm attempt and one cold retry", started, cold)
	}
	if len(specs) != 1 || specs[0].TurnID != "turn_b" {
		t.Fatalf("cold specs = %+v", specs)
	}
	if session := fake.warmSession(); session == nil || session.Alive() {
		t.Fatalf("the warm process was not ended: %+v", session)
	}
	if h.idle("agt_a") {
		t.Fatal("the killed warm process must not be kept idle")
	}
	answers, err := h.c.Journal.PendingAnswers(context.Background())
	if err != nil || len(answers) != 1 || string(answers[0].Candidate) != `{"messages":[]}` {
		t.Fatalf("answers=%+v err=%v", answers, err)
	}
	found := false
	for _, err := range h.errs {
		if strings.Contains(err.Error(), "never acknowledged its prompt") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the prompt-ack kill was not reported: %v", h.errs)
	}
}

// A turn whose prompt is acknowledged early stays alive while it thinks silently past the acknowledgement deadline.
func TestWarmTurnAcknowledgedPromptSurvivesLongSilence(t *testing.T) {
	h := newWarmHarness(t)
	fake := &ackFake{silent: 220 * time.Millisecond}
	h.c.Adapter = fake
	h.c.TurnLimits = ackTurnLimits(t, "5s", "80ms")
	h.spawn("agt_a")
	h.run("agt_a", nil)
	started, cold, _ := fake.counts()
	if started != 1 || cold != 0 {
		t.Fatalf("started=%d cold=%d, want the acknowledged turn to stay warm", started, cold)
	}
	if !h.idle("agt_a") {
		t.Fatal("the acknowledged warm turn did not keep its process idle")
	}
	answers, err := h.c.Journal.PendingAnswers(context.Background())
	if err != nil || len(answers) != 1 || string(answers[0].Candidate) != `{"messages":[]}` {
		t.Fatalf("answers=%+v err=%v", answers, err)
	}
	for _, err := range h.errs {
		if strings.Contains(err.Error(), "never acknowledged its prompt") {
			t.Fatalf("an acknowledged prompt was reported as unacknowledged: %v", err)
		}
	}
}

// The prompt-acknowledgement kill goes to Sentry as a warning under its own fixed phrase, separate from the idle-stall fingerprint.
func TestWarmPromptAckStallReportsOwnSentryFingerprint(t *testing.T) {
	transport := &captureTransport{}
	tel, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", Release: "v1", TracesSampleRate: 1}, transport)
	if err != nil || tel == nil {
		t.Fatalf("Init: %v %v", tel, err)
	}
	t.Cleanup(tel.Close)
	telemetry.ResetCaptured()
	h := newWarmHarness(t)
	h.c.Adapter = &ackFake{unacked: true}
	h.c.TurnLimits = ackTurnLimits(t, "500ms", "80ms")
	h.spawn("agt_a")
	h.run("agt_a", nil)
	telemetry.Current().Flush(time.Second)
	var ack, idle bool
	for _, event := range transport.sent() {
		fp := strings.Join(event.Fingerprint, " ")
		if strings.Contains(fp, "a warm turn never acknowledged its prompt; killing warm process") {
			ack = true
			if got := fmt.Sprintf("%v", event.Level); got != "warning" {
				t.Fatalf("prompt-ack report level = %q", got)
			}
			if event.Tags["area"] != "supervisor" {
				t.Fatalf("prompt-ack report tags = %v", event.Tags)
			}
		}
		if strings.Contains(fp, "a turn stalled; killing harness") {
			idle = true
		}
	}
	if !ack {
		t.Fatalf("no prompt-ack report among %d events", len(transport.sent()))
	}
	if idle {
		t.Fatal("the prompt-ack kill shared the idle-stall fingerprint")
	}
}

// A healthy warm CLI whose own query runs before it repeats this turn's input is still acknowledging work: output during the
// query (the lines of the recorded warm_task_query_before_input fixture before the replay) pushes the prompt-ack deadline
// forward, so the query may outlast AIMEBU_TURN_ACK without the turn being killed and rerun cold. A noisy CLI that never
// echoes is left to the idle and wall-clock deadlines.
func TestWarmPromptAckDefersWhileTheCLIRunsItsOwnQuery(t *testing.T) {
	path := filepath.Join("..", "adapter", "claude", "testdata", "stream", "warm_task_query_before_input.jsonl")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var before []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.Contains(line, `"isReplay":true`) {
			break
		}
		before = append(before, line)
	}
	if len(before) < 4 {
		t.Fatalf("fixture has %d lines before the repeat of the turn's input", len(before))
	}
	h := newWarmHarness(t)
	fake := &ackFake{queryLines: before, queryEvery: 70 * time.Millisecond}
	h.c.Adapter = fake
	h.c.TurnLimits = ackTurnLimits(t, "5s", "500ms")
	h.spawn("agt_a")
	h.run("agt_a", nil)
	started, cold, _ := fake.counts()
	if started != 1 || cold != 0 {
		t.Fatalf("started=%d cold=%d, want the slow query to stay in its warm process", started, cold)
	}
	if !h.idle("agt_a") {
		t.Fatal("the answered warm turn did not keep its process idle")
	}
	answers, err := h.c.Journal.PendingAnswers(context.Background())
	if err != nil || len(answers) != 1 || string(answers[0].Candidate) != `{"messages":[]}` {
		t.Fatalf("answers=%+v err=%v", answers, err)
	}
	for _, err := range h.errs {
		if strings.Contains(err.Error(), "never acknowledged its prompt") {
			t.Fatalf("a CLI busy with its own query was reported as unacknowledged: %v", err)
		}
	}
}

// When the warm process's end cannot be confirmed (a containerized session whose launcher did not confirm it), the turn is not
// retried cold while the old process may still be alive on the session; it fails with a clear reason instead.
func TestWarmPromptAckUnconfirmedContainerDoesNotStartCold(t *testing.T) {
	h, _ := containerHarness(t, 20*time.Millisecond)
	h.c.warmStuckWait = time.Second
	fake := &ackFake{unacked: true, linger: true, containerID: containerOne}
	h.c.Adapter = fake
	h.c.TurnLimits = ackTurnLimits(t, "5s", "80ms")
	h.run("agt_a", containerTurn)
	started, cold, _ := fake.counts()
	if started != 1 || cold != 0 {
		t.Fatalf("started=%d cold=%d, want no cold process while the old one is unconfirmed", started, cold)
	}
	exits, err := h.c.Journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v err=%v", exits, err)
	}
	exit := exits[0].Exit
	if !strings.Contains(exit.ErrorEvent, "could not be confirmed ended") || !strings.Contains(exit.ErrorEvent, "no second process was started") {
		t.Fatalf("exit does not explain the refused cold retry: %+v", exit)
	}
	if exit.LimitStall {
		t.Fatalf("an unconfirmed end is a failure, not a limit stall: %+v", exit)
	}
}

// If the answer is already in hand when the prompt-acknowledgement kill takes effect, the answer-stop grace governs: the turn is
// settled as answered and is never rerun cold.
func TestWarmPromptAckAnswerInHandSkipsColdRerun(t *testing.T) {
	h := newWarmHarness(t)
	fake := &ackFake{unacked: true, answerOnClose: true}
	h.c.Adapter = fake
	h.c.TurnLimits = ackTurnLimits(t, "5s", "80ms")
	h.spawn("agt_a")
	h.run("agt_a", nil)
	started, cold, _ := fake.counts()
	if started != 1 || cold != 0 {
		t.Fatalf("started=%d cold=%d, want no cold rerun after the answer was journaled", started, cold)
	}
	answers, err := h.c.Journal.PendingAnswers(context.Background())
	if err != nil || len(answers) != 1 || string(answers[0].Candidate) != `{"messages":[]}` {
		t.Fatalf("answers=%+v err=%v", answers, err)
	}
	exits, err := h.c.Journal.PendingExits(context.Background())
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v err=%v", exits, err)
	}
	if !exits[0].Exit.TerminalEvent || exits[0].Exit.LimitStall {
		t.Fatalf("the answered turn must settle answered, not as a stall: %+v", exits[0].Exit)
	}
}
