package server

import (
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// connectOldSupervisor puts a machine online that keeps the conversation log but predates exact-turn reads. It names no new
// capability field, so this test compiles against the base and proves the old-supervisor behavior.
func connectOldSupervisor(o *outputFixture) {
	machine := &machineConn{id: o.machineID, supportsAgentLogs: true, supportsAgentConversation: true, sendQueue: make(chan protocol.Frame, 8), done: make(chan struct{}), pathPending: map[string]chan protocol.Frame{}}
	o.machine = machine
	o.srv.machineMu.Lock()
	o.srv.machines[o.machineID] = machine
	o.srv.machineMu.Unlock()
	go func() {
		for {
			select {
			case request := <-machine.sendQueue:
				o.mu.Lock()
				o.asked = append(o.asked, request)
				answer := o.answer
				o.mu.Unlock()
				machine.harnessMu.Lock()
				waiter := machine.pathPending[request.ReqID]
				machine.harnessMu.Unlock()
				if waiter != nil {
					waiter <- answer(request)
				}
			case <-machine.done:
				return
			}
		}
	}()
	o.t.Cleanup(func() { machine.stop2() })
}

// [behavior-red, existing server entrypoint] An old supervisor's tail page that names an ended turn must not supply a known turn's
// output: the notice is withheld as unreadable with an outdated/uncertain-supervisor reason and carries no tail-derived text.
func TestOldSupervisorKnownTurnNoticeDoesNotUseTailGuess(t *testing.T) {
	o := newOutputFixture(t)
	lead, _ := o.createToolAgentNamed(t, "role_leader_default", "outputlead")
	o.conversationTurn(t, "trn_ended_old", o.room.ID)
	o.conversationTurn(t, "trn_newer", o.room.ID)
	text := "2026-10-22T12:00:03Z assistant a newer turn's answer with no start kept\n"
	o.mu.Lock()
	o.answer = func(request protocol.Frame) protocol.Frame {
		page, _ := json.Marshal(agentlog.Page{Text: text, Bytes: int64(len(text)), Files: 1, Turn: "trn_ended_old", UpdatedAt: time.Date(2026, 10, 22, 12, 0, 9, 0, time.UTC)})
		return protocol.Frame{V: protocol.Version, Type: protocol.AgentLogResult, ReqID: request.ReqID, AgentID: request.AgentID, Details: page}
	}
	o.mu.Unlock()
	connectOldSupervisor(o)
	out, _ := o.srv.noticeWorkerOutput(t.Context(), lead.ID, protocol.OutputSource{AgentID: o.agent.ID, TurnID: "trn_ended_old"})
	raw, _ := json.Marshal(out)
	var view map[string]any
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatal(err)
	}
	reason, _ := view["reason"].(string)
	if out.Withheld != "unreadable" || out.Text != "" || !strings.Contains(reason, "outdated") || !strings.Contains(reason, "uncertain") {
		t.Fatalf("old-supervisor notice: withheld=%q text=%q reason=%q", out.Withheld, out.Text, reason)
	}
}
