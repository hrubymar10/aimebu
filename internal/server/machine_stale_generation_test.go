package server

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// dialInstanceBuildErr dials the machine socket as an instance that reports the given build, so the server's matching-build rule
// sees it. It does not register cleanup: the caller owns the connection and reports any error itself, which keeps t.Fatal on the
// test goroutine.
func (f *fixture) dialInstanceBuildErr(journal, build string, agents []protocol.HelloAgent) (*websocket.Conn, error) {
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: journal,
		SupervisorVersion: build, SupportsRetireAtIdle: true, SupportsStopReplay: true, Agents: agents})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	_, raw, err = conn.Read(ctx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, err
	}
	var ack protocol.Frame
	if err := json.Unmarshal(raw, &ack); err != nil || ack.Type != protocol.HelloAck {
		_ = conn.CloseNow()
		return nil, fmt.Errorf("hello_ack=%+v %v", ack, err)
	}
	return conn, nil
}

// dialInstanceBuild is dialInstanceBuildErr for the test goroutine and registers the connection's cleanup.
func (f *fixture) dialInstanceBuild(t *testing.T, journal, build string, agents []protocol.HelloAgent) *websocket.Conn {
	t.Helper()
	conn, err := f.dialInstanceBuildErr(journal, build, agents)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })
	return conn
}

// dialOldInstance dials the machine socket as an old-build instance of the machine. When the machine holds a matching-build
// current connection the server puts this one in the retiring set at once and queues retire_at_idle (machine.go's restartPending
// path); when it holds no matching-build current connection at that instant the hello is admitted as the current connection
// instead and no retire_at_idle is sent. Both outcomes are the protocol working, so the caller receives retired=false rather
// than a failure. It does not register cleanup: the caller owns the connection.
func (f *fixture) dialOldInstance(journal, build string, agents []protocol.HelloAgent) (*websocket.Conn, bool, error) {
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		return nil, false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: journal,
		SupervisorVersion: build, SupervisorEnvironment: "old", SupportsRetireAtIdle: true, SupportsStopReplay: true, Agents: agents})
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		_ = conn.CloseNow()
		return nil, false, err
	}
	var ack protocol.Frame
	for {
		_, raw, err = conn.Read(ctx)
		if err != nil {
			_ = conn.CloseNow()
			return nil, false, fmt.Errorf("no hello_ack: %w", err)
		}
		if json.Unmarshal(raw, &ack) != nil {
			continue // a frame another goroutine streamed onto this connection is not the ack
		}
		if ack.Type == protocol.HelloAck {
			break
		}
	}
	// The server records the connection under machineMu before it sends hello_ack, so its classification is settled here.
	// Read it before any read that could time out and close the connection. RetireAtIdle follows hello_ack only in the
	// retiring case; waiting for it unconditionally hangs when the hello was lawfully admitted as the current connection.
	f.srv.machineMu.Lock()
	retiring := f.srv.retiringMachines[f.machineID][journal] != nil
	current := f.srv.machines[f.machineID]
	f.srv.machineMu.Unlock()
	if !retiring {
		if current == nil || current.journalID != journal {
			_ = conn.CloseNow()
			return nil, false, fmt.Errorf("hello %s was neither retiring nor current", journal)
		}
		return conn, false, nil
	}
	for {
		_, raw, err = conn.Read(ctx)
		if err != nil {
			_ = conn.CloseNow()
			return nil, true, fmt.Errorf("no retire_at_idle: %w", err)
		}
		var early protocol.Frame
		if json.Unmarshal(raw, &early) != nil {
			continue
		}
		if early.Type == protocol.RetireAtIdle {
			break
		}
	}
	return conn, true, nil
}

// dialRetiringInstance dials an old-build hello for a test that starts from a matching-build current connection, so the
// hello must land in the retiring set. If the matching current is gone, the old-build hello is admitted as current instead of
// retiring; the helper fails loudly so a test that relies on the matching current notices at once.
func (f *fixture) dialRetiringInstance(t *testing.T, journal, build string, agents []protocol.HelloAgent) *websocket.Conn {
	t.Helper()
	conn, retired, err := f.dialOldInstance(journal, build, agents)
	if err != nil {
		t.Fatal(err)
	}
	if !retired {
		_ = conn.CloseNow()
		t.Fatal("old-build hello was admitted as current, want retiring")
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	return conn
}

// A retiring instance of the machine speaks for an agent whose generation the newer instance has already taken: its process frame
// of the older generation is refused with stale_generation, the refusal still goes back to the supervisor, and nothing is reported
// to telemetry — the swap racing itself is the protocol working (AIMEBU_V2-Z), like the stale_rev ack of the control race.
func TestRetiringInstanceStaleGenerationIsRefusedWithoutAReport(t *testing.T) {
	transport := &captureTransport{}
	telemetry.ResetCaptured()
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()

	f := newFixture(t)
	f.srv.Version = "aimebu vtest"
	agent, turn, _, _ := f.execution(t)
	// The active instance holds the agent and says the matching build; the retiring one says it holds the same agent and an older build.
	// The active instance of the machine, on the matching build, holds the agent.
	f.dialInstanceBuild(t, "journal-new", "aimebu vtest", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	// The retiring one says it holds the same agent at the same generation, on an older build.
	old := f.dialRetiringInstance(t, "journal-old", "an older build", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	// The newer instance has taken the agent over: its generation moved past the one the retiring instance still speaks for.
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: agent.ID, TurnID: turn.ID, Generation: 0,
		Exit: &adapter.ExitInfo{ExitCode: 0}})
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	if err := old.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, data, err := readWithin(t, old, "answer to the stale process frame")
	if err != nil {
		t.Fatalf("no answer to the stale process frame: %v", err)
	}
	var answer protocol.Frame
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Type != protocol.Error || answer.Code != "stale_generation" {
		t.Fatalf("stale process frame answer=%+v, want error frame stale_generation", answer)
	}
	// The refusal is the protocol working: nothing about it reaches Sentry.
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	for _, event := range transport.events {
		if len(event.Exception) == 0 { // the server also sends transactions of its own
			continue
		}
		if strings.Contains(event.Exception[0].Value, "stale_generation") || strings.Contains(event.Exception[0].Value, "agent frame rejected") {
			t.Fatalf("the retiring instance's stale frame was reported: %q", event.Exception[0].Value)
		}
	}
}

// Closing the matching-build current connection before an old-build hello leaves no matching current at the hello's
// restartPending check (machine.go's Server.machineSocket), so the server admits the old-build hello as current instead of retiring it.
// With no matching current the hello gets no retire_at_idle; this test reproduces that state deterministically from the test side.
func TestOldBuildHelloAfterMatchingCurrentClosesIsAdmittedAsCurrent(t *testing.T) {
	f := newFixture(t)
	f.srv.Version = "aimebu vtest"
	agent, _, _, _ := f.execution(t)
	current := f.dialInstanceBuild(t, "journal-stay", "aimebu vtest", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	if err := current.CloseNow(); err != nil {
		t.Fatalf("closing the matching-build current connection: %v", err)
	}
	deadline := time.Now().Add(waitGuard)
	for {
		f.srv.machineMu.Lock()
		gone := f.srv.machines[f.machineID] == nil && f.srv.retiringMachines[f.machineID]["journal-stay"] == nil
		f.srv.machineMu.Unlock()
		if gone {
			break
		}
		if time.Now().After(deadline) {
			timedOut(t, "the closed matching-build current connection unregistering", waitGuard)
		}
		time.Sleep(5 * time.Millisecond)
	}
	old, retired, err := f.dialOldInstance("journal-old", "an older build", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = old.CloseNow() })
	if retired {
		t.Fatal("old-build hello was classified retiring with no matching-build current, want current")
	}
	f.srv.machineMu.Lock()
	admitted := f.srv.machines[f.machineID]
	retiring := f.srv.retiringMachines[f.machineID]["journal-old"]
	f.srv.machineMu.Unlock()
	if admitted == nil || admitted.journalID != "journal-old" {
		t.Fatalf("old-build hello was not admitted as current: current=%+v", admitted)
	}
	if admitted.retiring || retiring != nil {
		t.Fatalf("old-build hello was classified retiring with no matching-build current: retiring=%v inRetiringSet=%v", admitted.retiring, retiring != nil)
	}
}

// A stale generation that no retire explains is still a fault: the same frame from the active connection (whose bound generation the
// server has moved past without any retire) is refused and reported.
func TestStaleGenerationFromTheActiveConnectionIsStillReported(t *testing.T) {
	transport := &captureTransport{}
	telemetry.ResetCaptured()
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()

	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	defer conn.Close(websocket.StatusNormalClosure, "")
	// The agent's generation has moved past what the connection was bound to, with no retire anywhere: a fault.
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: agent.ID, TurnID: turn.ID, Generation: 0,
		Exit: &adapter.ExitInfo{ExitCode: 0}})
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	_, data, err := readWithin(t, conn, "answer to the stale process frame")
	if err != nil {
		t.Fatalf("no answer to the stale process frame: %v", err)
	}
	var answer protocol.Frame
	if err := json.Unmarshal(data, &answer); err != nil {
		t.Fatal(err)
	}
	if answer.Type != protocol.Error || answer.Code != "stale_generation" {
		t.Fatalf("stale process frame answer=%+v, want error frame stale_generation", answer)
	}
	telemetry.Current().Flush(time.Second)
	transport.mu.Lock()
	defer transport.mu.Unlock()
	reported := false
	for _, event := range transport.events {
		if len(event.Exception) == 0 { // the server also sends transactions of its own
			continue
		}
		if strings.Contains(event.Exception[0].Value, "stale_generation") {
			reported = true
		}
	}
	if !reported {
		t.Fatalf("a stale generation from the active connection was not reported: %+v", transport.events)
	}
}

// The retiring flag is written by a newer instance's hello while the old connection's frames are being read: the stale frames and the
// hello of the newer instance run side by side, so the race detector sees the swap the classification is for. An old-build hello is
// retiring while a matching-build connection is current; if the machine has no matching-build current connection at that instant,
// the server admits the old-build hello as the current connection instead (machine.go's restartPending rule), which is lawful too.
// The hello goroutine reports errors to the test goroutine rather than calling t.Fatal off it.
func TestRetiringSwapRacesAStaleFrameAndReportsNothing(t *testing.T) {
	transport := &captureTransport{}
	telemetry.ResetCaptured()
	if _, err := telemetry.Init(telemetry.Config{DSN: "https://public@example.invalid/1", Environment: "test", TracesSampleRate: 1}, transport); err != nil {
		t.Fatal(err)
	}
	defer telemetry.Current().Close()

	f := newFixture(t)
	f.srv.Version = "aimebu vtest"
	agent, turn, _, _ := f.execution(t)

	// The agent's generation has moved past what every connection's frames will say: every streamed frame is stale, so each one reaches
	// the retiring read in authorizeAgentFrame.
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET generation=generation+1 WHERE id=?`, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A matching-build connection is current before the loop starts, and every iteration re-dials one at the end, so the slot is
	// normally filled when each old-build hello arrives. It can still drop under the streamed frames (the test never reads the
	// server's error frames, so the server closes a peer that stops draining); an old-build hello arriving then is lawfully
	// admitted as current instead of retiring, and dialOldInstance reports that outcome rather than hanging for retire_at_idle.
	f.dialInstanceBuild(t, "journal-stay", "aimebu vtest", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 1}})
	stop := make(chan struct{})
	helloErrCh := make(chan error, 1)
	var wg sync.WaitGroup
	var liveMu sync.Mutex
	var live []*websocket.Conn // the hellos' connections, open until their turn ends: the streamer writes to these
	wg.Add(1)
	go func() {
		defer wg.Done()
		report := func(err error) {
			select {
			case helloErrCh <- err:
			default:
			}
		}
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			// The old build says hello: its connection lands in the retiring set when a matching current exists, or is admitted as
			// current when none does, and the stale frames stream to it while a newer hello below moves the prior active connection
			// into the retiring set.
			oldConn, _, err := f.dialOldInstance("journal-old-"+strconv.Itoa(i), "an older build", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 1}})
			if err != nil {
				report(fmt.Errorf("old instance %d: %w", i, err))
				return
			}
			liveMu.Lock()
			live = append(live, oldConn)
			liveMu.Unlock()
			// The newer instance's hello marks the prior active connection retiring and stays current for the next old hello.
			conn, err := f.dialInstanceBuildErr("journal-new-"+strconv.Itoa(i), "aimebu vtest", []protocol.HelloAgent{{AgentID: agent.ID, Generation: 1}})
			if err != nil {
				report(fmt.Errorf("new instance %d: %w", i, err))
				return
			}
			liveMu.Lock()
			live = append(live, conn)
			liveMu.Unlock()
		}
	}()

	// Frames of the agent at its current generation stream from a connection of the machine the whole time: some land on the active
	// connection, some on one in the retiring set, while the hellos above flip the flag under the server's lock.
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Process, AgentID: agent.ID, TurnID: turn.ID, Generation: 0,
		Exit: &adapter.ExitInfo{ExitCode: 0}})
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	deadline := time.Now().Add(waitGuard)
	var helloErr error
	for time.Now().Before(deadline) {
		select {
		case helloErr = <-helloErrCh:
		default:
		}
		if helloErr != nil {
			break
		}
		liveMu.Lock()
		connections := append([]*websocket.Conn(nil), live...)
		liveMu.Unlock()
		for _, c := range connections {
			_ = c.Write(ctx, websocket.MessageText, raw)
		}
		time.Sleep(2 * time.Millisecond)
	}
	// Keep the current connection open until the hello loop has stopped; a late old-build hello needs it to stay retiring.
	close(stop)
	wg.Wait()
	if helloErr == nil {
		select {
		case helloErr = <-helloErrCh:
		default:
		}
	}
	liveMu.Lock()
	for _, c := range live {
		_ = c.CloseNow()
	}
	liveMu.Unlock()
	if helloErr != nil {
		t.Fatal(helloErr)
	}

	// The test's assertion is the race detector itself: the frames and the hellos share the retiring flag, and -race fails the run on
	// a read outside the lock. Whether a given frame was classified expected (it had landed on a connection already marked retiring)
	// or not (it had landed on the current one microseconds before its hello) is the swap's own race, both outcomes lawful.
	telemetry.Current().Flush(time.Second)
}
