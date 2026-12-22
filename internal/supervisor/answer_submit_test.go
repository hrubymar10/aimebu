package supervisor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// The answer-submit path: an answer a harness accepted through its answer-tool endpoint is journaled and settled exactly
// like a stdout answer, and a harness that answers only through the endpoint and then hangs still ends as answered.

// answerSubmitFixtureServer plays the server for one supervisor: it records every frame the supervisor sends and receipts
// each answer frame as committed, the way the server's own settlement does.
func answerSubmitFixtureServer(t *testing.T) (string, chan protocol.Frame) {
	t.Helper()
	frames := make(chan protocol.Frame, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			frame, err := readFrame(r.Context(), conn)
			if err != nil {
				return
			}
			select {
			case frames <- frame:
			default:
			}
			if frame.Type != protocol.Answer {
				continue
			}
			receipt, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Receipt, TurnID: frame.TurnID,
				AnswerRev: frame.AnswerRev, Digest: frame.Digest, Result: "committed"})
			if err := conn.Write(r.Context(), websocket.MessageText, receipt); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return "ws" + server.URL[len("http"):], frames
}

// answerSubmitClient is a client with one admitted turn of the agent "agent" (generation 2) and a hanging harness, the
// state an answer_submit arrives in.
func answerSubmitClient(t *testing.T, journal *Journal, turn adapter.Turn, turnID string) *Client {
	return answerSubmitClientAtGeneration(t, journal, turn, turnID, 2)
}

// answerSubmitClientAtGeneration is answerSubmitClient with the agent's desired snapshot at the given generation, the
// generation the turn's delivery was admitted for.
func answerSubmitClientAtGeneration(t *testing.T, journal *Journal, turn adapter.Turn, turnID string, generation int) *Client {
	t.Helper()
	client := NewClient("machine", "key", "http://127.0.0.1:1", journal, adapter.NewFake())
	client.TurnLimits = TurnLimitOverrides{Idle: durationPtr(time.Hour), Max: durationPtr(0)}
	client.desired["agent"] = protocol.DesiredAgent{AgentID: "agent", Generation: generation, Desired: "active", DesiredRev: 3}
	client.active["agent"] = turnID
	client.running["agent"] = turn
	client.noteActiveTurn("agent", activeTurn{turnID: turnID, generation: generation, mode: adapter.ModeNormal, answerTool: true, answerAccepted: make(chan struct{})})
	return client
}

// dialAnswerSubmitServer dials the fixture server and runs, on the client side, the part of the read loop this path
// depends on: a receipt frame releases the answer_submit that waits for it.
func dialAnswerSubmitServer(t *testing.T, ctx context.Context, client *Client, url string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	go func() {
		for {
			frame, err := readFrame(ctx, conn)
			if err != nil {
				return
			}
			if frame.Type == protocol.Receipt {
				receipt := protocol.ReceiptBody{TurnID: frame.TurnID, AnswerRev: frame.AnswerRev, Digest: frame.Digest, Result: frame.Result}
				if err := client.Journal.RecordReceipt(ctx, receipt); err != nil {
					t.Errorf("record the receipt: %v", err)
					return
				}
				client.signalAnswerSubmitWaiters(receipt)
				continue
			}
		}
	}()
	return conn
}

// submitAnswer applies one answer_submit the way the read loop does: the handler runs off it, its result is sent after it.
func submitAnswer(t *testing.T, client *Client, conn *websocket.Conn, reqID, turnID, candidate string) {
	submitAnswerAtGeneration(t, client, conn, reqID, turnID, candidate, 2)
}

// submitAnswerAtGeneration applies one answer_submit that names the given generation.
func submitAnswerAtGeneration(t *testing.T, client *Client, conn *websocket.Conn, reqID, turnID, candidate string, generation int) {
	t.Helper()
	go func() {
		result := client.handleAnswerSubmit(context.Background(), conn, protocol.Frame{V: protocol.Version,
			Type: protocol.AnswerSubmit, ReqID: reqID, AgentID: "agent", Generation: generation, TurnID: turnID, Candidate: candidate})
		_ = client.send(context.Background(), conn, result)
	}()
}

// waitAnswerSubmitResult waits for one answer_submit_result on frames, skipping other frames by putting them back, so
// later assertions still see them.
func waitAnswerSubmitResult(t *testing.T, frames chan protocol.Frame, want string) protocol.Frame {
	t.Helper()
	var skipped []protocol.Frame
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case frame := <-frames:
			if frame.Type != protocol.AnswerSubmitResult {
				skipped = append(skipped, frame)
				continue
			}
			if frame.Result != want {
				t.Fatalf("answer_submit_result %q, want %q", frame.Result, want)
			}
			for _, frame := range skipped {
				frames <- frame
			}
			return frame
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("no answer_submit_result %q arrived", want)
		}
		time.Sleep(time.Millisecond)
	}
}

// waitAnswerFrame waits for the next answer frame on frames and returns it.
func waitAnswerFrame(t *testing.T, frames chan protocol.Frame) protocol.Frame {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Answer {
				return frame
			}
			continue
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("no answer frame arrived")
		}
		time.Sleep(time.Millisecond)
	}
}

// answerSubmitOneReceiptServer is answerSubmitFixtureServer that receipts only the first answer frame it sees; a replayed
// answer gets no second receipt on the wire, the way a server that has already settled the answer may answer nothing more.
func answerSubmitOneReceiptServer(t *testing.T) (string, chan protocol.Frame) {
	t.Helper()
	frames := make(chan protocol.Frame, 16)
	var receipted atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			frame, err := readFrame(r.Context(), conn)
			if err != nil {
				return
			}
			select {
			case frames <- frame:
			default:
			}
			if frame.Type != protocol.Answer || !receipted.CompareAndSwap(false, true) {
				continue
			}
			receipt, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Receipt, TurnID: frame.TurnID,
				AnswerRev: frame.AnswerRev, Digest: frame.Digest, Result: "committed"})
			if err := conn.Write(r.Context(), websocket.MessageText, receipt); err != nil {
				return
			}
		}
	}))
	t.Cleanup(server.Close)
	return "ws" + server.URL[len("http"):], frames
}

func TestAnswerSubmitEndsASilentHarnessAsAnswered(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	turnID := "turn-submit"
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: "agent", Generation: 2, Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	url, frames := answerSubmitFixtureServer(t)
	clock := newFakeTurnClock()
	client := answerSubmitClient(t, journal, &answeredHangTurn{events: make(chan adapter.Event), done: make(chan struct{})}, turnID)
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = 200 * time.Millisecond
	t.Cleanup(func() { answerStopGrace = oldGrace })
	conn := dialAnswerSubmitServer(t, ctx, client, url)
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", Generation: 2, TurnID: turnID, Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "fake"}}, client.running["agent"])
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	// The harness answers only through the endpoint and writes nothing to stdout.
	candidate := `{"messages":[{"room":"room_x","body":"done"}]}`
	submitAnswer(t, client, conn, "req-1", turnID, candidate)
	waitAnswerSubmitResult(t, frames, "committed")
	// The answer is journaled and the turn ended as answered within the grace, without anything on stdout.
	waitGraceArmed(t, clock, 5*time.Second)
	clock.advance(time.Second)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("a harness that answered through the endpoint and hung was never ended")
	}
	exits, err := journal.PendingExits(ctx)
	if err != nil || len(exits) != 1 {
		t.Fatalf("exits=%+v %v", exits, err)
	}
	if !exits[0].Exit.TerminalEvent || exits[0].Exit.ExitCode != 0 || exits[0].Exit.CancelIntent {
		t.Fatalf("a submit-ended turn must end answered with exit 0: %+v", exits[0].Exit)
	}
	var answers, receipts int
	if err := journal.db.QueryRow(`SELECT (SELECT COUNT(*) FROM answer), (SELECT COUNT(*) FROM receipt)`).Scan(&answers, &receipts); err != nil || answers != 1 || receipts != 1 {
		t.Fatalf("answers=%d receipts=%d %v", answers, receipts, err)
	}
	sentAnswer := 0
	for {
		select {
		case frame := <-frames:
			if frame.Type == protocol.Answer {
				sentAnswer++
				if frame.Digest == "" || frame.Candidate != candidate || frame.AnswerTool == nil || !*frame.AnswerTool {
					t.Fatalf("answer frame: %+v", frame)
				}
			}
			continue
		default:
		}
		break
	}
	if sentAnswer != 1 {
		t.Fatalf("the submit sent %d answer frames, want one", sentAnswer)
	}
}

func TestAnswerSubmitSameDigestReplaysAndConflictStays(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	turnID := "turn-submit2"
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: "agent", Generation: 2, Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	url, frames := answerSubmitFixtureServer(t)
	clock := newFakeTurnClock()
	events := make(chan adapter.Event)
	done := make(chan struct{})
	turn := &answeredHangTurn{events: events, done: done}
	client := answerSubmitClient(t, journal, turn, turnID)
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = time.Hour // this turn ends by its own exit, not by the grace
	t.Cleanup(func() { answerStopGrace = oldGrace })
	conn := dialAnswerSubmitServer(t, ctx, client, url)
	client.currentConn = conn // the replayed stdout answer goes out on the current connection
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", Generation: 2, TurnID: turnID, Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "fake"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	candidate := `{"messages":[{"room":"room_x","body":"done"}]}`
	submitAnswer(t, client, conn, "req-1", turnID, candidate)
	waitAnswerSubmitResult(t, frames, "committed")
	first := waitAnswerFrame(t, frames)
	// A harness that also answered on stdout (the Pi sequence): the same digest replays, nothing conflicts.
	events <- adapter.Event{Kind: adapter.EventFinalAnswer, Answer: []byte(candidate)}
	second := waitAnswerFrame(t, frames)
	if second.Digest != first.Digest || second.AnswerRev != first.AnswerRev {
		t.Fatalf("the replayed answer %v differs from the submitted one %v", second, first)
	}
	// A second, different candidate is a conflict: the first durable answer stands.
	submitAnswer(t, client, conn, "req-2", turnID, `{"messages":[{"room":"room_x","body":"different"}]}`)
	waitAnswerSubmitResult(t, frames, "conflict")

	// The harness ends by itself; its own exit stands.
	close(events)
	close(done)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never ended")
	}
	var answers int
	if err := journal.db.QueryRow(`SELECT COUNT(*) FROM answer`).Scan(&answers); err != nil || answers != 1 {
		t.Fatalf("answers=%d %v", answers, err)
	}
}

// TestAnswerSubmitGenerationMustMatchTheAdmittedTurn submits against a turn admitted at generation 1: the frame at that
// generation is applied, and one at any other generation is refused as not_running, never answered.
func TestAnswerSubmitGenerationMustMatchTheAdmittedTurn(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	turnID := "turn-submit-gen"
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: "agent", Generation: 1, Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	url, frames := answerSubmitFixtureServer(t)
	clock := newFakeTurnClock()
	events := make(chan adapter.Event)
	done := make(chan struct{})
	turn := &answeredHangTurn{events: events, done: done}
	client := answerSubmitClientAtGeneration(t, journal, turn, turnID, 1)
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = time.Hour // the turn ends by its own exit; the generation refusals must not end it
	t.Cleanup(func() { answerStopGrace = oldGrace })
	conn := dialAnswerSubmitServer(t, ctx, client, url)
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", Generation: 1, TurnID: turnID, Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "fake"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	candidate := `{"messages":[{"room":"room_x","body":"done"}]}`
	submitAnswerAtGeneration(t, client, conn, "req-gen-1", turnID, candidate, 1)
	waitAnswerSubmitResult(t, frames, "committed")
	// Another generation's frame is not this turn's submit, whatever its candidate.
	submitAnswerAtGeneration(t, client, conn, "req-gen-0", turnID, candidate, 0)
	waitAnswerSubmitResult(t, frames, "not_running")
	submitAnswerAtGeneration(t, client, conn, "req-gen-2", turnID, candidate, 2)
	waitAnswerSubmitResult(t, frames, "not_running")
	// The refused frames answered nothing: the turn still runs and ends by its own exit.
	close(events)
	close(done)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never ended")
	}
	var answers int
	if err := journal.db.QueryRow(`SELECT COUNT(*) FROM answer`).Scan(&answers); err != nil || answers != 1 {
		t.Fatalf("answers=%d, want only the admitted generation's %v", answers, err)
	}
}

// TestAnswerSubmitAppliesTheFrameTheServerBuilds feeds handleAnswerSubmit the frame the server's endpoint builds, the
// way it travels the wire: marshalled on the server side and decoded again before the read loop hands it over.
func TestAnswerSubmitAppliesTheFrameTheServerBuilds(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	turnID := "turn-submit-e2e"
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: "agent", Generation: 2, Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	url, frames := answerSubmitFixtureServer(t)
	clock := newFakeTurnClock()
	events := make(chan adapter.Event)
	done := make(chan struct{})
	turn := &answeredHangTurn{events: events, done: done}
	client := answerSubmitClient(t, journal, turn, turnID)
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = time.Hour
	t.Cleanup(func() { answerStopGrace = oldGrace })
	conn := dialAnswerSubmitServer(t, ctx, client, url)
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", Generation: 2, TurnID: turnID, Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "fake"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	// The fields the endpoint sets, in the shape the wire carries: the digest is the candidate's, the generation is the
	// turn's, and no answer tool flag travels on the submit.
	candidate := `{"messages":[{"room":"room_x","body":"done"}]}`
	sum := sha256.Sum256([]byte(candidate))
	wire, err := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.AnswerSubmit, ReqID: "req-server-e2e",
		AgentID: "agent", Generation: 2, TurnID: turnID, Digest: hex.EncodeToString(sum[:]), Candidate: candidate})
	if err != nil {
		t.Fatal(err)
	}
	var frame protocol.Frame
	if err := json.Unmarshal(wire, &frame); err != nil {
		t.Fatal(err)
	}
	go func() {
		result := client.handleAnswerSubmit(ctx, conn, frame)
		_ = client.send(ctx, conn, result)
	}()
	sent := waitAnswerFrame(t, frames)
	if sent.Digest != frame.Digest || sent.Candidate != candidate || sent.AnswerTool == nil || !*sent.AnswerTool {
		t.Fatalf("the applied answer frame: %+v", sent)
	}
	result := waitAnswerSubmitResult(t, frames, "committed")
	if result.ReqID != frame.ReqID || result.TurnID != turnID || result.Digest != frame.Digest {
		t.Fatalf("result frame: %+v, want the submit echoed back", result)
	}
	var digest string
	if err := journal.db.QueryRow(`SELECT digest FROM answer WHERE turn_id=?`, turnID).Scan(&digest); err != nil || digest != frame.Digest {
		t.Fatalf("journaled digest %q %v, want the server-built frame's", digest, err)
	}

	close(events)
	close(done)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never ended")
	}
}

// TestAnswerSubmitAnswersFromARecordedReceipt submits the same durable answer twice while the server receipts only the
// first answer frame: the second submit must settle from the receipt already recorded for the revision, not wait for a
// wire receipt that never comes again.
func TestAnswerSubmitAnswersFromARecordedReceipt(t *testing.T) {
	ctx := context.Background()
	journal := openTestJournal(t)
	turnID := "turn-submit-receipt"
	if _, err := journal.RecordStart(ctx, StartRecord{TurnID: turnID, AgentID: "agent", Generation: 2, Mode: "normal", SpecJSON: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	url, frames := answerSubmitOneReceiptServer(t)
	clock := newFakeTurnClock()
	events := make(chan adapter.Event)
	done := make(chan struct{})
	turn := &answeredHangTurn{events: events, done: done}
	client := answerSubmitClient(t, journal, turn, turnID)
	client.turnClockNow = clock.Now
	client.turnClockAfter = clock.After
	oldGrace := answerStopGrace
	answerStopGrace = time.Hour // the turn ends by its own exit; the submits must not end it
	t.Cleanup(func() { answerStopGrace = oldGrace })
	conn := dialAnswerSubmitServer(t, ctx, client, url)
	client.turns.Add(1)
	go client.runTurn(ctx, protocol.Delivery{AgentID: "agent", Generation: 2, TurnID: turnID, Mode: adapter.ModeNormal, Agent: adapter.AgentSpec{Tool: "fake"}}, turn)
	finished := make(chan struct{})
	go func() { client.turns.Wait(); close(finished) }()

	candidate := `{"messages":[{"room":"room_x","body":"done"}]}`
	submitAnswer(t, client, conn, "req-1", turnID, candidate)
	waitAnswerSubmitResult(t, frames, "committed")
	// The same candidate submits again (a harness retry over a new connection): the receipt is already recorded.
	submitAnswer(t, client, conn, "req-2", turnID, candidate)
	waitAnswerSubmitResult(t, frames, "committed")
	// The recorded-receipt return path leaves no waiter behind: the map entry is gone once the handler answered.
	client.answerSubmitMu.Lock()
	left := len(client.answerSubmitWaiters)
	client.answerSubmitMu.Unlock()
	if left != 0 {
		t.Fatalf("%d answer_submit waiters left after the recorded-receipt submits", left)
	}

	close(events)
	close(done)
	select {
	case <-finished:
	case <-time.After(10 * time.Second):
		t.Fatal("the turn never ended")
	}
}
