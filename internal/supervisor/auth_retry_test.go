package supervisor

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

const claudeRevokedLogin = "Failed to authenticate: OAuth token revoked. Log in again."
const claudeExpiredLogin = "Failed to authenticate: OAuth access token has expired. Please log in again."

// stampNow returns a credentials.now that reads a stamp a test changes by hand, the way the server's fan-out rewrites the live
// credentials file while a turn that hit the older token is already over.
func stampNow(mu *sync.Mutex, stamp *string) func() (string, string, bool) {
	return func() (string, string, bool) {
		mu.Lock()
		defer mu.Unlock()
		return *stamp, "", true
	}
}

// failingClaudeTurn arms the harness's warm session so its next turn ends with the given error summary and no answer.
func failingClaudeTurn(h *warmHarness, summary string) {
	h.f.mu.Lock()
	h.f.next = "fail"
	h.f.warmErrorSummary = summary
	h.f.mu.Unlock()
}

func TestClaudeTurnRejectedLoginIsRedeliveredOnceOnTheSession(t *testing.T) {
	for _, summary := range []string{claudeRevokedLogin, claudeExpiredLogin} {
		t.Run(summary, func(t *testing.T) {
			h := newWarmHarness(t)
			h.spawn("agt_a")
			failingClaudeTurn(h, summary)
			var mu sync.Mutex
			stamp := "login-2" // the server's rotation reached the credentials file before the exit was classified
			h.cred.now = stampNow(&mu, &stamp)
			var exits []adapter.ExitInfo
			h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exits = append(exits, e); mu.Unlock() }
			h.run("agt_a", func(s *adapter.TurnSpec) {
				s.NativeSessionHandle, s.NativeSessionStarted = "ses-1", true
				s.NotesJSON = json.RawMessage(`[{"note_id":"n1","room_id":"room","from":"usr_x","message_id":"m1","body":"do a thing"}]`)
			})
			h.f.mu.Lock()
			cold, started, specs := h.f.cold, h.f.started, append([]adapter.TurnSpec(nil), h.f.coldSpecs...)
			alive := len(h.f.sessions) > 0 && h.f.sessions[0].Alive()
			h.f.mu.Unlock()
			if cold != 1 || started != 1 {
				t.Fatalf("the turn must be re-delivered once in a process of its own: cold=%d warm=%d", cold, started)
			}
			if alive {
				t.Fatal("the warm process the turn failed in must have ended")
			}
			if len(specs) != 1 {
				t.Fatalf("cold specs=%d", len(specs))
			}
			if !strings.Contains(string(specs[0].NotesJSON), protocol.RetryNoticeInterrupted) {
				t.Fatalf("the re-delivered notes must carry the interrupted-attempt notice: %s", specs[0].NotesJSON)
			}
			if !strings.Contains(string(specs[0].NotesJSON), "do a thing") {
				t.Fatalf("the re-delivered notes must keep the note body: %s", specs[0].NotesJSON)
			}
			if specs[0].NativeSessionHandle == "" || !specs[0].NativeSessionStarted {
				t.Fatalf("the re-delivered turn must run on the same session: handle=%q started=%v", specs[0].NativeSessionHandle, specs[0].NativeSessionStarted)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(exits) != 1 || !exits[0].TerminalEvent {
				t.Fatalf("the re-delivered turn must answer: %+v", exits)
			}
		})
	}
}

func TestClaudeTurnRejectedLoginWithoutANewerTokenFailsFast(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	failingClaudeTurn(h, claudeRevokedLogin)
	var mu sync.Mutex
	stamp := "login-1" // no newer token reached the file: the login was revoked for good
	h.cred.now = stampNow(&mu, &stamp)
	clock := newFakeTurnClock()
	h.c.turnClockNow = clock.Now
	h.c.turnClockAfter = clock.After
	var exits []adapter.ExitInfo
	h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exits = append(exits, e); mu.Unlock() }
	// The wait is driven by the turn clock: the driver advances one fake second every real millisecond until the turn settles, so the
	// wait's deadline is the test's doing, not the scheduler's. Extra advances only fire timers nobody waits on.
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for i := 0; i < 2000; i++ {
			select {
			case <-stop:
				return
			case <-ticker.C:
				clock.advance(time.Second)
			}
		}
	}()
	h.run("agt_a", nil)
	close(stop)
	h.f.mu.Lock()
	cold := h.f.cold
	h.f.mu.Unlock()
	if cold != 0 {
		t.Fatalf("a login nothing replaced must not be retried: cold=%d", cold)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(exits) != 1 || exits[0].TerminalEvent || exits[0].CancelIntent {
		t.Fatalf("the turn must fail as it stood: %+v", exits)
	}
	if !strings.Contains(exits[0].ErrorSummary, "no newer token reached") || !strings.Contains(exits[0].ErrorSummary, "log in again") {
		t.Fatalf("the failure must name the file and the remedy: %q", exits[0].ErrorSummary)
	}
}

func TestClaudeTurnSecondRejectedLoginIsNotRetriedAgain(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	failingClaudeTurn(h, claudeRevokedLogin)
	var mu sync.Mutex
	stamp := "login-2"
	h.cred.now = stampNow(&mu, &stamp)
	// The re-delivered turn fails with the same rejected login: no second re-delivery, no loop.
	h.f.mu.Lock()
	h.f.coldFail, h.f.coldErrorSummary = true, claudeRevokedLogin
	h.f.mu.Unlock()
	var exits []adapter.ExitInfo
	h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exits = append(exits, e); mu.Unlock() }
	h.run("agt_a", nil)
	h.f.mu.Lock()
	cold := h.f.cold
	h.f.mu.Unlock()
	if cold != 1 {
		t.Fatalf("exactly one re-delivery: cold=%d", cold)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(exits) != 1 || exits[0].TerminalEvent || !strings.Contains(exits[0].ErrorSummary, claudeRevokedLogin) {
		t.Fatalf("the second failure must stand as it is: %+v", exits)
	}
}

func TestClaudeAuthRetryWantedScopes(t *testing.T) {
	t.Parallel()
	revoked := adapter.ExitInfo{ExitCode: 1, ErrorSummary: claudeRevokedLogin, ErrorEvent: `{"is_error":true}`}
	delivery := protocol.Delivery{AgentID: "agt_a", Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "claude"}}
	spec := adapter.TurnSpec{Agent: adapter.AgentSpec{Tool: "claude"}}
	if !claudeAuthRetryWanted(delivery, spec, revoked, false) {
		t.Fatal("a normal claude turn's rejected login must be wanted")
	}
	if claudeAuthRetryWanted(delivery, spec, revoked, true) {
		t.Fatal("a turn already re-delivered must not be wanted again")
	}
	if claudeAuthRetryWanted(delivery, spec, adapter.ExitInfo{ErrorSummary: "Overloaded: try again later"}, false) {
		t.Fatal("an unrelated error must not be wanted")
	}
	ping := spec
	ping.KeepAlive = true
	if claudeAuthRetryWanted(delivery, ping, revoked, false) {
		t.Fatal("a keep-alive ping is not work and must not be re-delivered")
	}
	correction := delivery
	correction.Mode = adapter.ModeCorrection
	if claudeAuthRetryWanted(correction, spec, revoked, false) {
		t.Fatal("a correction has its own course and must not be re-delivered")
	}
	answered := revoked
	answered.TerminalEvent = true
	if claudeAuthRetryWanted(delivery, spec, answered, false) {
		t.Fatal("an answered turn must not be re-delivered")
	}
	cancelled := revoked
	cancelled.CancelIntent = true
	if claudeAuthRetryWanted(delivery, spec, cancelled, false) {
		t.Fatal("a cancelled turn must not be re-delivered")
	}
	codex := spec
	codex.Agent.Tool = "codex"
	codexDelivery := delivery
	codexDelivery.Agent.Tool = "codex"
	if claudeAuthRetryWanted(codexDelivery, codex, revoked, false) {
		t.Fatal("codex re-reads its live target on a 401 and must not be re-delivered")
	}
	fork := spec
	fork.ForkSession = true
	if claudeAuthRetryWanted(delivery, fork, revoked, false) {
		t.Fatal("a fork has its own course and must not be re-delivered")
	}
	limited := revoked
	limited.LimitStall = true
	if claudeAuthRetryWanted(delivery, spec, limited, false) {
		t.Fatal("a limit-stall exit is the watchdog's own continuation and must not be re-delivered")
	}
}

func TestNotesWithRetryNoticeMarksEveryNote(t *testing.T) {
	t.Parallel()
	notes := json.RawMessage(`[{"note_id":"n1","body":"first"},{"note_id":"n2","body":"second","retry_notice":"already marked"}]`)
	got := notesWithRetryNotice(notes)
	var parsed []protocol.DeliveryNote
	if err := json.Unmarshal(got, &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed) != 2 {
		t.Fatalf("notes=%d", len(parsed))
	}
	for _, note := range parsed {
		if note.RetryNotice != protocol.RetryNoticeInterrupted {
			t.Fatalf("note %s retry_notice=%q", note.NoteID, note.RetryNotice)
		}
	}
	if len(notesWithRetryNotice(nil)) != 0 {
		t.Fatal("no notes stay no notes")
	}
	if got := notesWithRetryNotice(json.RawMessage(`not json`)); string(got) != "not json" {
		t.Fatalf("unreadable notes are delivered as they are: %s", got)
	}
}

func TestClaudeAuthFailNoteNamesTheCredentialsFile(t *testing.T) {
	t.Setenv("TEST_AUTH_NOTE_DIR", "/tmp/claude-home")
	spec := adapter.TurnSpec{LauncherEnvRefs: map[string]string{"CLAUDE_CONFIG_DIR": "TEST_AUTH_NOTE_DIR"}}
	note := claudeAuthFailNote(spec)
	if !strings.Contains(note, "/tmp/claude-home/.credentials.json") || !strings.Contains(note, "within 30 s") {
		t.Fatalf("note=%q", note)
	}
	t.Setenv("TEST_AUTH_NOTE_HOME", "/tmp/only-home")
	t.Setenv("CLAUDE_CONFIG_DIR", "") // the harness's own config home must not win over the launcher's HOME reference
	home := adapter.TurnSpec{LauncherEnvRefs: map[string]string{"HOME": "TEST_AUTH_NOTE_HOME"}}
	if note := claudeAuthFailNote(home); !strings.Contains(note, "/tmp/only-home/.claude/.credentials.json") {
		t.Fatalf("note=%q", note)
	}
}

// stopDuringWait turns the agent's stop on the first time the wait reads the credentials stamp, so the stop lands inside the wait
// itself, after the turn failed and before any newer login could arrive.
func stopDuringWait(h *warmHarness) {
	h.cred.now = func() (string, string, bool) {
		h.c.mu.Lock()
		h.c.stopping = true
		h.c.mu.Unlock()
		return "login-1", "", true
	}
}

// interruptDuringWait requests a turn interrupt for the agent's open turn the first time the wait reads the stamp.
func interruptDuringWait(h *warmHarness) {
	h.cred.now = func() (string, string, bool) {
		h.c.mu.Lock()
		turnID := h.c.active["agt_a"]
		if h.c.turnInterrupts == nil {
			h.c.turnInterrupts = map[string]*turnInterrupt{}
		}
		h.c.turnInterrupts["agt_a"] = &turnInterrupt{turnID: turnID, released: make(chan struct{})}
		h.c.mu.Unlock()
		return "login-1", "", true
	}
}

// A stop that lands during the wait ends it early: the turn settles as the deliberate stop's cancelled exit (the one the ack-stall
// branch writes), with none of the "no newer token reached the file within 30 s" evidence a real timeout earns, and no second process.
func TestClaudeTurnAuthWaitEndedByAStopReadsAsCancelled(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	failingClaudeTurn(h, claudeRevokedLogin)
	stopDuringWait(h)
	var mu sync.Mutex
	var exits []adapter.ExitInfo
	h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exits = append(exits, e); mu.Unlock() }
	h.run("agt_a", nil)
	mu.Lock()
	defer mu.Unlock()
	if len(exits) != 1 {
		t.Fatalf("exits=%d", len(exits))
	}
	exit := exits[0]
	if !exit.CancelIntent || exit.ExitCode != 130 || exit.StderrTail != errStoppedWhileWaiting.Error() {
		t.Fatalf("a stop during the wait must read as the stop's cancelled exit: %+v", exit)
	}
	if strings.Contains(exit.ErrorSummary, "no newer token reached") || strings.Contains(exit.StderrTail, "no newer token reached") {
		t.Fatalf("an ended-early wait must not carry the timeout evidence: %q", exit.ErrorSummary)
	}
	h.f.mu.Lock()
	cold := h.f.cold
	h.f.mu.Unlock()
	if cold != 0 {
		t.Fatalf("a stopped agent's turn must not be re-delivered: cold=%d", cold)
	}
}

// A turn interrupt that lands during the wait ends it early: the exit stands as the failing turn left it, with no timeout evidence
// and no re-delivery; the interrupt's own course takes over from here.
func TestClaudeTurnAuthWaitEndedByAnInterruptLeavesTheExit(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	failingClaudeTurn(h, claudeRevokedLogin)
	interruptDuringWait(h)
	var mu sync.Mutex
	var exits []adapter.ExitInfo
	h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exits = append(exits, e); mu.Unlock() }
	h.run("agt_a", nil)
	mu.Lock()
	defer mu.Unlock()
	if len(exits) != 1 {
		t.Fatalf("exits=%d", len(exits))
	}
	exit := exits[0]
	if exit.CancelIntent || exit.ExitCode != 1 || strings.Contains(exit.ErrorSummary, "no newer token reached") {
		t.Fatalf("an interrupt during the wait must leave the exit as it stands: %+v", exit)
	}
	h.f.mu.Lock()
	cold := h.f.cold
	h.f.mu.Unlock()
	if cold != 0 {
		t.Fatalf("an interrupted turn must not be re-delivered: cold=%d", cold)
	}
}

// A cancelled context ends the wait early the same way: the exit stands, no timeout evidence, no re-delivery.
func TestClaudeTurnAuthWaitEndedByACancelledContextLeavesTheExit(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	failingClaudeTurn(h, claudeRevokedLogin)
	ctx, cancel := context.WithCancel(context.Background())
	h.cred.now = func() (string, string, bool) {
		cancel()
		return "login-1", "", true
	}
	defer cancel()
	var mu sync.Mutex
	var exits []adapter.ExitInfo
	h.c.processSink = func(_ string, e adapter.ExitInfo) { mu.Lock(); exits = append(exits, e); mu.Unlock() }
	h.runCtx(ctx, "agt_a", nil)
	mu.Lock()
	defer mu.Unlock()
	if len(exits) != 1 {
		t.Fatalf("exits=%d", len(exits))
	}
	exit := exits[0]
	if exit.CancelIntent || strings.Contains(exit.ErrorSummary, "no newer token reached") {
		t.Fatalf("a cancelled context during the wait must leave the exit as it stands: %+v", exit)
	}
	h.f.mu.Lock()
	cold := h.f.cold
	h.f.mu.Unlock()
	if cold != 0 {
		t.Fatalf("a cancelled turn must not be re-delivered: cold=%d", cold)
	}
}
