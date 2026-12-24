package server

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// unboundAgentTurn adds an agent on this fixture's machine with one open (pending or exited) server turn owned by the
// helloing journal, for the tests that then revoke it or move it away before a hello still carries its journal turn.
func (f *fixture) unboundAgentTurn(t *testing.T, slug, serverExec string) (store.Agent, store.Turn) {
	t.Helper()
	ctx := context.Background()
	checkoutID := "chk_" + slug
	sessionID := "ses_" + slug
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO role(id,key,label,body,role_key,spawn_defaults_json) VALUES ('role_t6','worker','Worker','','worker',COALESCE((SELECT spawn_defaults_json FROM role WHERE role_key='worker'),'[]'))`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, checkoutID, f.project.ID, f.machineID, filepath.Join(f.project.Folder, slug))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent, err := f.db.CreateAgent(ctx, store.Agent{Slug: slug, ProjectID: f.project.ID, RoleID: "role_t6", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.machineID, CheckoutID: checkoutID, KeyHash: "pending", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','2026-10-13T00:00:00.000000000Z')`, sessionID, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	turn, err := f.db.RecordTurn(ctx, store.Turn{AgentID: agent.ID, SessionID: sessionID, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if serverExec == "running" {
			_, err := tx.Exec(`UPDATE turn SET exec='running', journal_id='journal-unbound', started_at='2026-10-13T00:00:00.000000000Z' WHERE id=?`, turn.ID)
			return err
		}
		_, err := tx.Exec(`UPDATE turn SET exec='exited', journal_id='journal-unbound', ended_at='2026-10-13T00:00:01.000000000Z' WHERE id=?`, turn.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return agent, turn
}

func moveAgentOffMachine(t *testing.T, f *fixture, agentID string) {
	t.Helper()
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_switch_target','remote','hash',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET machine_id='mch_switch_target', generation=generation+1 WHERE id=?`, agentID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// dialInstanceRawAck says hello like dialInstance and returns the hello_ack frame plus its unknown_turns objects as raw
// JSON, so a test can check fields this build's protocol struct may not name yet.
func dialInstanceRawAck(t *testing.T, f *fixture, journal string, agents []protocol.HelloAgent) (*websocket.Conn, protocol.Frame, []map[string]any) {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.CloseNow() })
	writeCommandFrame(t, conn, protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: journal,
		SupervisorVersion: f.srv.Version, SupportsRetireAtIdle: true, SupportsAgentKeys: true, SupportsAgentKeysFrame: true, SupportsWarm: true, SupportsStopReplay: true, SupportsCommands: true, SupportsContainerCommands: true,
		Agents: agents})
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		_, raw, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for hello_ack: %v", err)
		}
		var ack protocol.Frame
		if err := json.Unmarshal(raw, &ack); err != nil {
			t.Fatal(err)
		}
		if ack.Type != protocol.HelloAck {
			continue
		}
		var body struct {
			UnknownTurns []map[string]any `json:"unknown_turns"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			t.Fatal(err)
		}
		return conn, ack, body.UnknownTurns
	}
}

func helloRefusedReason(t *testing.T, f *fixture, journal string, agents []protocol.HelloAgent) string {
	t.Helper()
	header := http.Header{}
	header.Set("X-Machine-ID", f.machineID)
	header.Set("Authorization", "Bearer "+f.machineKey)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: journal,
		SupervisorVersion: f.srv.Version, SupportsRetireAtIdle: true, SupportsAgentKeys: true, SupportsWarm: true, SupportsCommands: true, Agents: agents})
	ctx, cancel := context.WithTimeout(context.Background(), waitGuard)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
		t.Fatal(err)
	}
	if _, _, err = readWithin(t, conn, "refused hello close"); err == nil {
		t.Fatal("the hello was admitted")
	}
	if status := websocket.CloseStatus(err); status != websocket.StatusPolicyViolation {
		t.Fatalf("the hello was not refused with a policy violation: %v", err)
	}
	var closeErr websocket.CloseError
	if errors.As(err, &closeErr) {
		return closeErr.Reason
	}
	return ""
}

// A revoked or moved agent whose journal still carries an open turn must not kill the hello: the turn is checked
// strictly like any other, then dropped and named in hello_ack.unknown_turns so the supervisor settles it. It must not
// enter the connection's bound set or the open map reconciliation reads, while a bound agent's turn drains as usual.
func TestHelloWithUnboundAgentOpenTurnIsAdmitted(t *testing.T) {
	cases := []struct {
		name       string
		journalEx  string
		serverExec string
		unbind     func(t *testing.T, f *fixture, agent store.Agent)
	}{
		{"revoked with exited turn", "exited", "exited", func(t *testing.T, f *fixture, agent store.Agent) {
			if err := f.db.RevokeAgent(context.Background(), agent.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"moved with exited turn", "exited", "exited", func(t *testing.T, f *fixture, agent store.Agent) {
			moveAgentOffMachine(t, f, agent.ID)
		}},
		{"revoked with running turn", "running", "running", func(t *testing.T, f *fixture, agent store.Agent) {
			if err := f.db.RevokeAgent(context.Background(), agent.ID); err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			healthy, healthyTurn, note, _ := f.execution(t)
			stale, staleTurn := f.unboundAgentTurn(t, "gone", tc.serverExec)
			if tc.serverExec == "running" {
				// A revoked agent's server turn is not special: only the journal inventory is stale here.
				if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE turn SET exec='exited', ended_at='2026-10-13T00:00:01.000000000Z' WHERE id=?`, staleTurn.ID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			tc.unbind(t, f, stale)
			if err := f.db.AdmitTurn(context.Background(), store.Admission{TurnID: healthyTurn.ID, AgentID: healthy.ID, MachineID: f.machineID,
				Generation: 0, DesiredRev: 0, NoteIDs: []string{note.ID}, JournalID: "journal-unbound"}); err != nil {
				t.Fatal(err)
			}
			_, ack, rawUnknown := dialInstanceRawAck(t, f, "journal-unbound", []protocol.HelloAgent{
				{AgentID: stale.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{{TurnID: staleTurn.ID, Exec: tc.journalEx, ProcessAlive: tc.journalEx == "running"}}},
				{AgentID: healthy.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{{TurnID: healthyTurn.ID, Exec: "running", ProcessAlive: true}}},
			})
			if len(ack.UnknownTurns) != 1 || len(rawUnknown) != 1 {
				t.Fatalf("the ack did not name exactly the unbound agent's stale turn: %+v", ack.UnknownTurns)
			}
			got := ack.UnknownTurns[0]
			if got.AgentID != stale.ID || got.Generation != 0 || got.TurnID != staleTurn.ID {
				t.Fatalf("stale turn named as %+v, want agent=%s generation=0 turn=%s", got, stale.ID, staleTurn.ID)
			}
			if rawUnknown[0]["reason"] != "unbound_agent" {
				t.Fatalf("stale turn reason = %v, want unbound_agent", rawUnknown[0]["reason"])
			}
			var staleEvents []string
			for _, event := range systemEvents(t, f) {
				if event.Kind == "supervisor_journal_stale_turn" {
					staleEvents = append(staleEvents, event.PayloadJSON)
				}
			}
			if len(staleEvents) != 1 || !strings.Contains(staleEvents[0], staleTurn.ID) {
				t.Fatalf("the stale turn was not recorded once for the system-events feed: %v", staleEvents)
			}
			state, err := f.db.DeliveryState(context.Background(), healthyTurn.ID)
			if err != nil {
				t.Fatal(err)
			}
			if state.Exec != "running" || state.NoteState != "in_turn" {
				t.Fatalf("the bound agent's turn did not drain with the hello: %+v", state)
			}
			if owner := turnOpen(t, f, healthy.ID); owner != "journal-unbound" {
				t.Fatalf("the bound agent's turn is not held by the helloing journal: %q", owner)
			}
			c, err := f.srv.machineForID(f.machineID)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := c.bound[stale.ID]; ok {
				t.Fatalf("the unbound agent %s entered the connection's bound set", stale.ID)
			}
			if c.journaled[staleTurn.ID] != (turnBinding{}) {
				t.Fatalf("the stale turn %s entered the connection's journaled set: %+v", staleTurn.ID, c.journaled[staleTurn.ID])
			}
			// A second hello over the same journal carries no stale turn again: nothing new is named or recorded.
			_, ack2 := dialInstance(t, f, "journal-unbound", f.srv.Version, nil, []protocol.HelloAgent{
				{AgentID: healthy.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{{TurnID: healthyTurn.ID, Exec: "running", ProcessAlive: true}}},
			})
			if len(ack2.UnknownTurns) != 0 {
				t.Fatalf("the second hello named turns again: %+v", ack2.UnknownTurns)
			}
			n := 0
			for _, event := range systemEvents(t, f) {
				if event.Kind == "supervisor_journal_stale_turn" {
					n++
				}
			}
			if n != 1 {
				t.Fatalf("the second hello recorded the stale turn again: %d events", n)
			}
		})
	}
}

// Dropping an unbound agent's open turn does not loosen the strict checks applied to it: a malformed or misbound
// open turn still closes the hello with a policy violation, as does an unbound agent with no open turn to explain it.
func TestHelloStillRefusesAMisboundOrMissingUnboundTurn(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		agents func(t *testing.T, f *fixture) []protocol.HelloAgent
	}{
		{"no open turns", "invalid agent binding", func(t *testing.T, f *fixture) []protocol.HelloAgent {
			stale, _ := f.unboundAgentTurn(t, "gone", "exited")
			if err := f.db.RevokeAgent(context.Background(), stale.ID); err != nil {
				t.Fatal(err)
			}
			return []protocol.HelloAgent{{AgentID: stale.ID, Generation: 0}}
		}},
		{"empty turn id", "empty journal turn id", func(t *testing.T, f *fixture) []protocol.HelloAgent {
			stale, _ := f.unboundAgentTurn(t, "gone", "exited")
			if err := f.db.RevokeAgent(context.Background(), stale.ID); err != nil {
				t.Fatal(err)
			}
			return []protocol.HelloAgent{{AgentID: stale.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{{TurnID: "", Exec: "exited"}}}}
		}},
		{"wrong generation", "invalid journal turn binding", func(t *testing.T, f *fixture) []protocol.HelloAgent {
			stale, turn := f.unboundAgentTurn(t, "gone", "exited")
			if err := f.db.RevokeAgent(context.Background(), stale.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE turn SET generation=1 WHERE id=?`, turn.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return []protocol.HelloAgent{{AgentID: stale.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{{TurnID: turn.ID, Exec: "exited"}}}}
		}},
		{"wrong owner", "invalid journal turn owner", func(t *testing.T, f *fixture) []protocol.HelloAgent {
			stale, turn := f.unboundAgentTurn(t, "gone", "exited")
			if err := f.db.RevokeAgent(context.Background(), stale.ID); err != nil {
				t.Fatal(err)
			}
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE turn SET journal_id='journal-other' WHERE id=?`, turn.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return []protocol.HelloAgent{{AgentID: stale.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{{TurnID: turn.ID, Exec: "exited"}}}}
		}},
		{"duplicate turn", "duplicate journal turn", func(t *testing.T, f *fixture) []protocol.HelloAgent {
			stale, turn := f.unboundAgentTurn(t, "gone", "exited")
			if err := f.db.RevokeAgent(context.Background(), stale.ID); err != nil {
				t.Fatal(err)
			}
			turnItem := protocol.OpenTurn{TurnID: turn.ID, Exec: "exited"}
			return []protocol.HelloAgent{{AgentID: stale.ID, Generation: 0, OpenTurns: []protocol.OpenTurn{turnItem, turnItem}}}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.execution(t)
			agents := tc.agents(t, f)
			if reason := helloRefusedReason(t, f, "journal-unbound", agents); reason != tc.reason {
				t.Fatalf("the hello was closed with %q, want %q", reason, tc.reason)
			}
		})
	}
}
