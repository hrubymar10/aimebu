package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// expectHelloRefused says hello and expects the policy-violation close a rejected hello takes.
func expectHelloRefused(t *testing.T, f *fixture, agents []protocol.HelloAgent) {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-refused",
		SupervisorVersion: f.srv.Version, SupportsRetireAtIdle: true, SupportsAgentKeys: true, SupportsWarm: true, SupportsCommands: true, Agents: agents})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	readCtx, readCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer readCancel()
	if _, _, err = conn.Read(readCtx); err == nil {
		t.Fatal("the hello was admitted")
	}
	if status := websocket.CloseStatus(err); status != websocket.StatusPolicyViolation {
		t.Fatalf("the hello was not refused with a policy violation: %v", err)
	}
}

// A journal can name a turn the store does not know (a database restored beside a journal that survived, an import, a turn
// dropped by hand): one such turn must not reject the whole hello, or every turn the journal still carries behind it never
// drains. The unknown turn is dropped and recorded for the system-events feed, and the valid turn is reconciled as usual.
func TestHelloWithOneUnknownTurnDrainsTheValidOnes(t *testing.T) {
	f := newFixture(t)
	agent, turn, note, _ := f.execution(t)
	// The valid turn was dispatched to the instance that now says hello and is still pending: the hello vouches for its live
	// process, so reconciliation claims it (pending becomes running) instead of losing it.
	if err := f.db.AdmitTurn(context.Background(), store.Admission{TurnID: turn.ID, AgentID: agent.ID, MachineID: f.machineID,
		Generation: 0, DesiredRev: 0, NoteIDs: []string{note.ID}, JournalID: "journal-unknown"}); err != nil {
		t.Fatal(err)
	}
	_, ack := dialInstance(t, f, "journal-unknown", f.srv.Version, nil, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0,
		OpenTurns: []protocol.OpenTurn{
			{TurnID: turn.ID, Exec: "running", ProcessAlive: true},
			{TurnID: "trn_the_store_never_recorded", Exec: "running", ProcessAlive: true},
		}}})
	// The ack names only the unknown turn: a turn the store knows is never settled by the supervisor's unknown_turns settle.
	if len(ack.UnknownTurns) != 1 || ack.UnknownTurns[0].TurnID != "trn_the_store_never_recorded" || ack.UnknownTurns[0].AgentID != agent.ID {
		t.Fatalf("the ack did not name exactly the unknown turn: %+v", ack.UnknownTurns)
	}
	var unknown []string
	for _, event := range systemEvents(t, f) {
		if event.Kind == "supervisor_journal_unknown_turn" {
			unknown = append(unknown, event.PayloadJSON)
		}
	}
	if len(unknown) != 1 || !strings.Contains(unknown[0], "trn_the_store_never_recorded") {
		t.Fatalf("the unknown turn was not recorded once for the system-events feed: %v", unknown)
	}
	state, err := f.db.DeliveryState(context.Background(), turn.ID)
	if err != nil {
		t.Fatal(err)
	}
	if state.Exec != "running" || state.NoteState != "in_turn" {
		t.Fatalf("the valid turn did not drain with the hello: %+v", state)
	}
	if owner := turnOpen(t, f, agent.ID); owner != "journal-unknown" {
		t.Fatalf("the valid turn is not held by the helloing journal: %q", owner)
	}
}

// Dropping an unknown turn does not widen the admission: a hello that claims a turn of another generation, or one with no
// turn id at all, is still a policy-violation close, as is the whole hello when every turn it names is unknown-shaped but the
// agent binding itself does not hold.
func TestHelloStillRefusesAMisboundOrEmptyTurn(t *testing.T) {
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	expectHelloRefused(t, f, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 1,
		OpenTurns: []protocol.OpenTurn{{TurnID: turn.ID, Exec: "running", ProcessAlive: true}}}})
	expectHelloRefused(t, f, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0,
		OpenTurns: []protocol.OpenTurn{{TurnID: "", Exec: "running", ProcessAlive: true}}}})
}
