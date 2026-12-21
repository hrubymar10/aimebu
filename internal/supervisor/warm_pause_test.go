package supervisor

import (
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// Pausing an agent (desired not_accepting) ends its already-idle warm process at once: docs/supervisor.md promises
// a warm process is ended on stop and pause alike, and the agent card must not go on showing the process warm
// while the agent is paused. The key is kept: a paused agent can be resumed without a key handover.
func TestWarmPauseEndsTheIdleProcess(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.run("agt_a", nil)
	if !h.idle("agt_a") || !h.f.sessions[0].Alive() {
		t.Fatal("setup: the process is not idle")
	}
	if deferred := h.c.handleControl(protocol.Frame{V: protocol.Version, Type: protocol.Control, AgentID: "agt_a", Generation: 1, DesiredState: "not_accepting", DesiredRev: 2}); deferred {
		t.Fatal("a pause with no running turn must not defer its acknowledgement")
	}
	if h.f.sessions[0].Alive() {
		t.Fatal("the paused agent's idle warm process is still alive")
	}
	state := h.c.WarmState()
	if _, idle := state.Idle["agt_a"]; idle || state.Busy != 0 {
		t.Fatalf("the paused agent must leave no warm process behind: %+v", state)
	}
	if int(h.c.warmLive.Load()) != 0 {
		t.Fatalf("the paused agent's process still counts as live: %d", h.c.warmLive.Load())
	}
	h.c.mu.Lock()
	_, keyHeld := h.c.agentKeys["agt_a"]
	h.c.mu.Unlock()
	if !keyHeld {
		t.Fatal("a pause must keep the agent's key")
	}
}

// A pause that lands while the agent runs a turn lets the turn finish and ends the process then: the stop path's
// behavior, already decided by warmKeepable requiring an active desired state. Regression coverage, green on the parent.
func TestWarmPausedBusyTurnEndsAtTurnEnd(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.f.runHold = true // the turn ends only when its process does
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.run("agt_a", nil)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		h.c.mu.Lock()
		running := h.c.running["agt_a"] != nil
		h.c.mu.Unlock()
		if running || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	h.f.mu.Lock()
	held := h.f.sessions[0].held
	h.f.mu.Unlock()
	if held == nil {
		t.Fatal("setup: the turn is not running in the warm process")
	}
	h.c.handleControl(protocol.Frame{V: protocol.Version, Type: protocol.Control, AgentID: "agt_a", Generation: 1, DesiredState: "not_accepting", DesiredRev: 2})
	held.end(false)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the paused turn did not end")
	}
	endDeadline := time.Now().Add(5 * time.Second)
	for h.f.sessions[0].Alive() && time.Now().Before(endDeadline) {
		time.Sleep(time.Millisecond)
	}
	if h.f.sessions[0].Alive() {
		t.Fatal("the process of a turn whose agent was paused mid-turn must end when the turn ends")
	}
}

// A changed warm window re-arms every idle entry's timer and reports the deadline the timer is actually armed for:
// shortening the window must evict at the new time, and the card's sleeping-at must say when that is, not when the
// old window would have ended.
func TestWarmWindowChangeRearmsTheIdleTimer(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.run("agt_a", nil)
	idleBegan := h.c.WarmState().Idle["agt_a"].Add(-5 * time.Minute) // the window the harness starts with
	before := len(h.timers)
	seconds := 60
	h.c.applyWarmIdle(&seconds)
	if !h.f.sessions[0].Alive() {
		t.Fatal("a nonzero window change must not end the idle process")
	}
	if len(h.timers) != before+1 {
		t.Fatalf("the idle timer must be armed again: %d timers before, %d after", before, len(h.timers))
	}
	rearmed := h.timers[len(h.timers)-1]
	if rearmed.d != 60*time.Second {
		t.Fatalf("the re-armed timer waits %s, want the new window", rearmed.d)
	}
	want := idleBegan.Add(60 * time.Second)
	idleEnd, idle := h.c.WarmState().Idle["agt_a"]
	if !idle {
		t.Fatal("the process is still idle")
	}
	if diff := idleEnd.Sub(want); diff > time.Second || diff < -time.Second {
		t.Fatalf("reported idle end %s, want the armed deadline about %s (idle began %s)", idleEnd, want, idleBegan)
	}
	if rearmed.stopped {
		t.Fatal("the re-armed timer must still be live")
	}
	// The old timer firing late must not end the process.
	if before > 0 {
		h.timers[0].f()
		if !h.f.sessions[0].Alive() {
			t.Fatal("a late timer of the old window ended the process")
		}
	}
	// The re-armed timer ends the process at the new window.
	rearmed.f()
	if h.f.sessions[0].Alive() {
		t.Fatal("the re-armed timer did not end the process at the new window")
	}
}

// A window shortened past the time already spent idle evicts at once: the armed wait is floored at zero.
func TestWarmShortenedWindowAlreadySpentEvictsAtOnce(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.run("agt_a", nil)
	// The process has been idle for four minutes: the idle seat's own start moves back under the slot's lock.
	h.c.mu.Lock()
	pool := h.c.warmPool
	h.c.mu.Unlock()
	pool.mu.Lock()
	slot := pool.slots["agt_a"]
	pool.mu.Unlock()
	slot.mu.Lock()
	slot.idle.idleAt = h.now.Add(-4 * time.Minute)
	slot.mu.Unlock()
	seconds := 60
	h.c.applyWarmIdle(&seconds)
	// The harness's timers fire by hand: the re-armed one waits zero, so it is the last one armed.
	rearmed := h.timers[len(h.timers)-1]
	if rearmed.d != 0 {
		t.Fatalf("a window already spent arms a zero wait, got %s", rearmed.d)
	}
	rearmed.f()
	endDeadline := time.Now().Add(5 * time.Second)
	for h.f.sessions[0].Alive() && time.Now().Before(endDeadline) {
		time.Sleep(time.Millisecond)
	}
	if h.f.sessions[0].Alive() {
		t.Fatal("a window shortened past the idle time already spent must evict at once")
	}
}

// The report of an idle entry carries the deadline its timer is armed for, through WarmReport as the card reads it.
func TestWarmReportCarriesTheArmedDeadline(t *testing.T) {
	h := newWarmHarness(t)
	h.spawn("agt_a")
	h.run("agt_a", nil)
	seconds := 60
	h.c.applyWarmIdle(&seconds)
	report := h.c.WarmReport()
	if len(report.Agents) != 1 {
		t.Fatalf("report agents = %d", len(report.Agents))
	}
	state := h.c.WarmState()
	if report.Agents[0].SleepsAt == "" {
		t.Fatal("the report must carry sleeps_at")
	}
	var reported time.Time
	if err := json.Unmarshal([]byte(`"`+report.Agents[0].SleepsAt+`"`), &reported); err != nil {
		t.Fatal(err)
	}
	want := state.Idle["agt_a"]
	if diff := reported.Sub(want); diff > time.Second || diff < -time.Second {
		t.Fatalf("report sleeps_at %s, want the state's idle end %s", reported, want)
	}
}
