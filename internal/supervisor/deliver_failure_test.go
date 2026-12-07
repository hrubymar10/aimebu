package supervisor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/claude"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// machinePeer is a scripted server side of the machine socket. Each accepted
// connection answers hello with ack(hello), then forwards supervisor frames
// to in and writes frames from out until drop is signalled.
type machinePeer struct {
	server *httptest.Server
	hellos chan protocol.Frame
	in     chan protocol.Frame
	out    chan protocol.Frame
	drop   chan struct{}
	// ended closes when a RunOnce this peer serves has returned, so next stops waiting for a frame nothing can send any more.
	ended   chan struct{}
	endOnce sync.Once
}

func newMachinePeer(t *testing.T, ack func(hello protocol.Frame) protocol.Frame) *machinePeer {
	t.Helper()
	p := &machinePeer{hellos: make(chan protocol.Frame, 8), in: make(chan protocol.Frame, 64), out: make(chan protocol.Frame, 16), drop: make(chan struct{}, 1), ended: make(chan struct{})}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(protocol.MaxMachineFrameBytes)
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		hello, err := readFrame(ctx, conn)
		if err != nil {
			return
		}
		p.hellos <- hello
		raw, _ := json.Marshal(ack(hello))
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			return
		}
		go func() {
			defer cancel()
			for {
				frame, err := readFrame(ctx, conn)
				if err != nil {
					return
				}
				select {
				case p.in <- frame:
				case <-ctx.Done():
					return
				}
			}
		}()
		for {
			select {
			case <-ctx.Done():
				return
			case <-p.drop:
				return
			case frame := <-p.out:
				raw, _ := json.Marshal(frame)
				if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
					return
				}
			}
		}
	}))
	t.Cleanup(p.server.Close)
	return p
}

// peerFrameLimit is for a hang, not for a slow machine: a supervisor that has accepted a delivery sends its frame within about a second on an idle
// machine, but the full race gate gave a 10 s limit out at 12.5 s (TestAnswerFrameCarriesTheTurnsAnswerTool/another_harness). A deadline only
// detects a hang (CONTRIBUTING.md), so this one is far above anything the supervisor does before it sends the frame.
const peerFrameLimit = 2 * time.Minute

// ran marks the RunOnce this peer serves as returned and passes its error on; call it as done <- peer.ran(c.RunOnce(ctx)).
func (p *machinePeer) ran(err error) error {
	p.endOnce.Do(func() { close(p.ended) })
	return err
}

func (p *machinePeer) next(t *testing.T, want string) protocol.Frame {
	t.Helper()
	frame, err := p.wait(peerFrameLimit, want)
	if err != nil {
		t.Fatal(err)
	}
	return frame
}

// wait is next without the testing.T, so a test can ask what next does when no frame will come.
func (p *machinePeer) wait(limit time.Duration, want string) (protocol.Frame, error) {
	timeout := time.After(limit)
	for {
		select {
		case frame := <-p.in:
			if frame.Type == want {
				return frame, nil
			}
		case <-p.ended:
			// Frames the supervisor sent before it returned are still queued; look at them before giving up.
			for {
				select {
				case frame := <-p.in:
					if frame.Type == want {
						return frame, nil
					}
				default:
					return protocol.Frame{}, fmt.Errorf("RunOnce returned before a %q frame came from supervisor", want)
				}
			}
		case <-timeout:
			return protocol.Frame{}, fmt.Errorf("no %q frame from supervisor", want)
		}
	}
}

func activeAck(agentID string) func(protocol.Frame) protocol.Frame {
	return func(protocol.Frame) protocol.Frame {
		return protocol.Frame{V: protocol.Version, Type: protocol.HelloAck,
			Desired: []protocol.DesiredAgent{{AgentID: agentID, Desired: "active"}}}
	}
}

func testDelivery(agentID, turnID, tool, variant, checkout string) protocol.Frame {
	return protocol.DeliverFrame(protocol.Delivery{AgentID: agentID, TurnID: turnID, Mode: adapter.ModeNormal,
		Agent:        adapter.AgentSpec{ID: agentID, Tool: tool, Variant: variant, Model: "test"},
		CheckoutPath: checkout, Context: json.RawMessage(`{"role_body":"worker"}`),
		Notes: []protocol.DeliveryNote{{NoteID: "note-" + turnID, RoomID: "room", MessageID: "msg", Body: "task", From: "owner"}}})
}

func TestStartFailureIsJournaledAndKeepsMachineConnection(t *testing.T) {
	// Keep NewClient's harness discovery away from any real CLI on PATH.
	t.Setenv("PATH", t.TempDir())
	cases := []struct {
		name, variant string
		adapter       adapter.Adapter
		checkout      func(t *testing.T) string
		exitCode      int
		evidence      string
	}{
		{name: "missing executable", variant: "native", adapter: claude.New(), exitCode: 127, evidence: "missing-claude",
			checkout: func(t *testing.T) string { return t.TempDir() }},
		{name: "unusable docker checkout", variant: "docker", adapter: claude.NewDocker(), exitCode: 1, evidence: ".aimebu",
			checkout: func(t *testing.T) string {
				dir := t.TempDir()
				if err := os.WriteFile(filepath.Join(dir, ".aimebu"), []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
				return dir
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			const agentID = "agt_start"
			peer := newMachinePeer(t, activeAck(agentID))
			j, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			c := NewClient("machine", "key", peer.server.URL, j, tc.adapter)
			c.OnError = func(error) {}
			if err := c.setAgentKey(agentID, "aak_"+strings.Repeat("s", 43)); err != nil {
				t.Fatal(err)
			}
			for i := range c.Harnesses {
				if c.Harnesses[i].Tool == "claude" && c.Harnesses[i].Variant == tc.variant {
					c.Harnesses[i].Available = true
					c.Harnesses[i].LauncherPath = filepath.Join(t.TempDir(), "missing-claude")
				}
			}
			done := make(chan error, 1)
			go func() { done <- peer.ran(c.RunOnce(ctx)) }()
			peer.out <- testDelivery(agentID, "turn-start-fail", "claude", tc.variant, tc.checkout(t))
			process := peer.next(t, protocol.Process)
			if process.TurnID != "turn-start-fail" || process.Exit == nil || process.Exit.TerminalEvent ||
				process.Exit.ExitCode != tc.exitCode || !strings.Contains(process.Exit.StderrTail, "harness failed to start") ||
				!strings.Contains(process.Exit.StderrTail, tc.evidence) || !process.Exit.DefiniteFailure || !process.Exit.StartFailure ||
				!strings.Contains(process.Exit.ErrorSummary, tc.evidence) {
				t.Fatalf("start failure exit=%+v", process.Exit)
			}
			peer.out <- protocol.Frame{V: protocol.Version, Type: protocol.Ping}
			peer.next(t, protocol.Pong)
			select {
			case err := <-done:
				t.Fatalf("start failure dropped the machine connection: %v", err)
			default:
			}
			exits, err := j.PendingExits(ctx)
			if err != nil || len(exits) != 1 || exits[0].TurnID != "turn-start-fail" || !strings.Contains(exits[0].Exit.StderrTail, tc.evidence) {
				t.Fatalf("journaled exits=%+v %v", exits, err)
			}
			// A warm-capable delivery runs in a goroutine (client.go:966), so the slot's release can race the Pong the frame loop answers:
			// wait for it instead of checking once. The slot must still end up free while the connection stays up.
			deadline := time.Now().Add(5 * time.Second)
			for {
				c.mu.Lock()
				busy := c.active[agentID]
				c.mu.Unlock()
				if busy == "" {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("admission slot still held by %q", busy)
				}
				time.Sleep(time.Millisecond)
			}
			cancel()
			<-done
		})
	}
}

// waitSlot waits until the agent's admission slot holds the wanted turn ("" means free), within waitGuard.
func waitSlot(t *testing.T, c *Client, agentID, want string) {
	t.Helper()
	deadline := time.After(waitGuard)
	for {
		c.mu.Lock()
		got := c.active[agentID]
		c.mu.Unlock()
		if got == want {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("admission slot of %s is %q, want %q", agentID, got, want)
		case <-time.After(time.Millisecond):
		}
	}
}

// The start-failure release and handleDeliver's deferred cleanup must not take a follow-up turn's slot: after the failed turn's exit
// frame the agent's next delivery can be admitted while the failed delivery's winding down, and a delete that does not check which
// turn the slot belongs to frees the new turn while it runs (a third delivery would then be admitted on top of it). Red on 298d7a66,
// whose deferred cleanup deleted the follow-up's slot.
//
// The failed delivery runs on the frame loop (a fake harness is not warm-capable), so the test holds the loop with the hook and admits
// the follow-up from its own goroutine over a second raw connection, the way a warm-capable machine's goroutine and the frame loop would
// interleave.
func TestStartFailureReleaseKeepsTheFollowUpsSlot(t *testing.T) {
	ctx := context.Background()
	j, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	const agentID = "agt_release"
	fake := adapter.NewFake()
	// turn-start-fail has no script, so its harness start fails and reportStartFailure reports it; turn-follow-up runs until its gate
	// closes and ends on its own.
	hold := make(chan struct{})
	gate := make(chan struct{})
	fake.Script("turn-follow-up",
		adapter.Step{Kind: adapter.StepGate, Gate: gate},
		adapter.Step{Kind: adapter.StepEmit, Event: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: json.RawMessage(`{"messages":[]}`)}},
		adapter.Step{Kind: adapter.StepExit, Exit: adapter.ExitInfo{TerminalEvent: true}})
	peer := newMachinePeer(t, activeAck(agentID))
	c := NewClient("machine", "key", peer.server.URL, j, fake)
	c.OnError = func(error) {}
	if err := c.setAgentKey(agentID, "aak_"+strings.Repeat("s", 43)); err != nil {
		t.Fatal(err)
	}
	// Hold the failed delivery after its exit frame went out, before handleDeliver's deferred cleanup can run.
	released := make(chan struct{})
	c.startFailureSent = func() { close(released); <-hold }
	runClient(t, c, true)
	peer.out <- testDelivery(agentID, "turn-start-fail", "fake", "test", t.TempDir())
	peer.next(t, protocol.Process) // the start failure's exit frame
	select {
	case <-released:
	case <-time.After(waitGuard):
		t.Fatal("the failed delivery never reached its exit-frame send")
	}
	// Admit the follow-up from here, on a second connection the peer also serves: the frame loop is held by the hook.
	conn2, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(peer.server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn2.CloseNow()
	delivered := make(chan error, 1)
	go func() {
		delivered <- c.handleDeliver(ctx, conn2, testDelivery(agentID, "turn-follow-up", "fake", "test", t.TempDir()).Delivery())
	}()
	deadline := time.After(waitGuard)
	for {
		c.mu.Lock()
		got := c.active[agentID]
		c.mu.Unlock()
		if got == "turn-follow-up" {
			break
		}
		select {
		case err := <-delivered:
			t.Fatalf("the follow-up delivery ended without being admitted: %v", err)
		case <-deadline:
			t.Fatalf("the follow-up delivery was not admitted within %s", waitGuard)
		case <-time.After(time.Millisecond):
		}
	}
	close(hold)                               // the failed delivery's cleanup runs now
	waitSlot(t, c, agentID, "turn-follow-up") // and must not have taken the follow-up's slot
	close(gate)                               // the follow-up's turn ends on its own
	peer.next(t, protocol.Process)            // its exit frame
	waitSlot(t, c, agentID, "")               // freed by its own end, not by the old winding-down
	if err := <-delivered; err != nil {
		t.Fatalf("the follow-up delivery failed: %v", err)
	}
}

func TestJournalFailureKillsAndWaitsForHarness(t *testing.T) {
	cases := []struct {
		name   string
		inject func(ctx context.Context, j *Journal, turnID string) error
		emit   adapter.Event
	}{
		{name: "event", emit: adapter.Event{Kind: adapter.EventActivity, SourceEventID: "dup", Summary: "working"},
			inject: func(ctx context.Context, j *Journal, turnID string) error {
				return j.RecordEvent(ctx, turnID, "dup", "activity", "something else", json.RawMessage(`{}`))
			}},
		{name: "answer", emit: adapter.Event{Kind: adapter.EventFinalAnswer, Answer: json.RawMessage(`{"messages":[]}`)},
			inject: func(ctx context.Context, j *Journal, turnID string) error {
				_, err := j.RecordAnswer(ctx, turnID, 0, "conflicting-digest", json.RawMessage(`{}`), false)
				return err
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			j, err := openJournalForTest(ctx, filepath.Join(t.TempDir(), "journal.sqlite"))
			if err != nil {
				t.Fatal(err)
			}
			defer j.Close()
			const turnID = "turn-journal-fail"
			if _, err := j.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: "agent", Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
				t.Fatal(err)
			}
			// A conflicting row makes the turn's own write fail deterministically.
			if err := tc.inject(ctx, j, turnID); err != nil {
				t.Fatal(err)
			}
			fake := adapter.NewFake()
			fake.Script(turnID, adapter.Step{Kind: adapter.StepEmit, Event: tc.emit}, adapter.Step{Kind: adapter.StepHang})
			turn, err := fake.Start(ctx, adapter.TurnSpec{TurnID: turnID, Mode: adapter.ModeNormal})
			if err != nil {
				t.Fatal(err)
			}
			client := NewClient("machine", "key", "http://127.0.0.1:1", j, fake)
			client.OnError = func(error) {}
			client.active["agent"] = turnID
			client.running["agent"] = turn
			client.turns.Add(1)
			finished := make(chan struct{})
			go func() {
				client.runTurn(ctx, protocol.Delivery{AgentID: "agent", TurnID: turnID}, turn)
				close(finished)
			}()
			select {
			case <-finished:
			case <-time.After(10 * time.Second):
				t.Fatal("runTurn did not return after the journal write failed")
			}
			exited := make(chan struct{})
			go func() { _, _ = turn.Wait(); close(exited) }()
			select {
			case <-exited:
			case <-time.After(5 * time.Second):
				t.Fatal("harness kept running untracked after the journal write failed")
			}
			exits, err := j.PendingExits(ctx)
			if err != nil || len(exits) != 1 || exits[0].Exit.TerminalEvent || exits[0].Exit.CancelIntent ||
				!strings.Contains(exits[0].Exit.StderrTail, "journal write failed") {
				t.Fatalf("journaled exit=%+v %v", exits, err)
			}
		})
	}
}
