package server

import (
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A supervisor reports a turn whose tool call has stayed open with no events: the turn keeps running, and the agent's manager is woken
// with a notice that names the agent, the tool and its command line (redacted again on the server). The frame is never acknowledged.
func TestToolStallWakesTheAgentManager(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, turn, _, _ := f.execution(t)
	lead, _ := f.createToolAgentNamed(t, "role_leader_default", "toolstalllead")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE agent SET assigner_agent_id=? WHERE id=?`, lead.ID, agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	writeRawMachineFrame(t, conn, map[string]any{"v": 2, "type": "tool_stalled", "agent_id": agent.ID, "generation": 0, "turn_id": turn.ID,
		"tool_stall": map[string]any{"agent_id": agent.ID, "generation": 0, "turn_id": turn.ID, "tool": "bash",
			"command": "timeout 300 cargo test | tail -8 aak_secret", "stalled_seconds": 910}})
	deadline := time.Now().Add(10 * time.Second)
	var body string
	for {
		messages, err := f.db.ListMessagesLatest(t.Context(), f.room.ID, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, message := range messages {
			if strings.Contains(message.Body, "tool call open") {
				body = message.Body
			}
		}
		if body != "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the manager was not woken")
		}
		time.Sleep(20 * time.Millisecond)
	}
	for _, want := range []string{"@" + agent.Slug, "bash", "cargo test", "15 min"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the notice is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "aak_secret") {
		t.Fatalf("the notice carries a secret:\n%s", body)
	}
	note, err := f.db.NoteForAgentMessage(t.Context(), lead.ID, latestMessageID(t, f, f.room.ID))
	if err != nil {
		t.Fatalf("the manager was not woken: %v", err)
	}
	if note.WakeReason != "tool_stalled" {
		t.Fatalf("wake reason %q", note.WakeReason)
	}
	// The report changes no turn state.
	state, err := f.db.DeliveryState(t.Context(), turn.ID)
	if err != nil || state.Exec != "pending" && state.Exec != "running" {
		t.Fatalf("a tool stall changed the turn: %+v err=%v", state, err)
	}
}

// A hung-tool report is never answered with an error frame, not even a failed one: a report of a turn the server does not know is only
// logged, and the connection goes on answering pings.
func TestToolStallFailureSendsNoErrorFrame(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	conn := f.dialMachine(t, []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}})
	writeRawMachineFrame(t, conn, map[string]any{"v": 2, "type": "tool_stalled", "agent_id": agent.ID, "generation": 0, "turn_id": "turn_gone",
		"tool_stall": map[string]any{"agent_id": agent.ID, "generation": 0, "turn_id": "turn_gone", "tool": "bash", "stalled_seconds": 900}})
	writeRawMachineFrame(t, conn, map[string]any{"v": 2, "type": "ping"})
	deadline := time.Now().Add(10 * time.Second)
	for {
		frame := readRawMachineFrame(t, conn, func(frame map[string]any) bool {
			return frame["type"] == "pong" || frame["type"] == "error"
		})
		if frame["type"] == "error" {
			t.Fatalf("a failed tool stall was answered with an error frame: %v", frame)
		}
		if frame["type"] == "pong" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no pong")
		}
	}
}
