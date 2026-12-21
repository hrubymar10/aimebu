package server

import (
	"fmt"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func setConversationStartStatus(t *testing.T, o *outputFixture, turnID, status string) {
	t.Helper()
	payload := fmt.Sprintf(`{"turn_id":%q}`, turnID)
	if status != "" {
		payload = fmt.Sprintf(`{"turn_id":%q,"conversation_start":%q}`, turnID, status)
	}
	if _, err := o.exec(`UPDATE event SET payload_json=? WHERE turn_id=? AND kind='turn_ack_accepted'`, payload, turnID); err != nil {
		t.Fatal(err)
	}
}

func resetNoticeRequests(o *outputFixture) {
	o.mu.Lock()
	o.asked = nil
	o.mu.Unlock()
}

// [compile-red / new-contract, server layer] A known turn's notice maps the durable start status and the exact-read result:
// written + turn_not_found is output_rotated; failed/unavailable are unreadable with the start-marker reason and no log read;
// unknown and a supervisor without supports_agent_log_turn are unreadable with the outdated/uncertain reason and no log read.
func TestNoticeOutputMapsStartStatusAndExactTurnResult(t *testing.T) {
	o := newOutputFixture(t)
	lead, _ := o.createToolAgentNamed(t, "role_leader_default", "outputlead")
	for _, id := range []string{"trn_written", "trn_failed", "trn_unavailable", "trn_unknown", "trn_old"} {
		o.conversationTurn(t, id, o.room.ID)
	}
	o.mu.Lock()
	o.answer = func(request protocol.Frame) protocol.Frame {
		if request.LogTurnID == "trn_written" {
			return protocol.Frame{V: protocol.Version, Type: protocol.AgentLogResult, ReqID: request.ReqID, AgentID: request.AgentID, Code: "turn_not_found", Message: "the turn is no longer in the retained conversation log"}
		}
		t.Errorf("unexpected log read for turn %q", request.LogTurnID)
		return protocol.Frame{V: protocol.Version, Type: protocol.AgentLogResult, ReqID: request.ReqID, AgentID: request.AgentID, Code: "log_failed"}
	}
	o.mu.Unlock()

	notice := func(turnID string) *protocol.WorkerOutput {
		t.Helper()
		out, _ := o.srv.noticeWorkerOutput(t.Context(), lead.ID, protocol.OutputSource{AgentID: o.agent.ID, TurnID: turnID})
		return out
	}

	resetNoticeRequests(o)
	out := notice("trn_written")
	asked := o.requests()
	if out.Withheld != noticeOutputRotated || out.Reason != noticeOutputRotatedReason || out.Text != "" ||
		len(asked) != 1 || asked[0].LogTurnID != "trn_written" || asked[0].LogStream != string(agentlog.StreamConversation) {
		t.Fatalf("written + turn_not_found: out=%+v asked=%+v", out, asked)
	}

	for _, status := range []string{"failed", "unavailable"} {
		t.Run(status, func(t *testing.T) {
			turnID := "trn_" + status
			setConversationStartStatus(t, o, turnID, status)
			resetNoticeRequests(o)
			out := notice(turnID)
			if out.Withheld != noticeOutputUnreadable || out.Reason != noticeStartMarkerReason || out.Text != "" || len(o.requests()) != 0 {
				t.Fatalf("%s: out=%+v asked=%+v", status, out, o.requests())
			}
		})
	}

	t.Run("unknown", func(t *testing.T) {
		setConversationStartStatus(t, o, "trn_unknown", "")
		resetNoticeRequests(o)
		out := notice("trn_unknown")
		if out.Withheld != noticeOutputUnreadable || out.Reason != noticeOutdatedSupervisorReason || out.Text != "" || len(o.requests()) != 0 {
			t.Fatalf("unknown: out=%+v asked=%+v", out, o.requests())
		}
	})

	t.Run("old supervisor", func(t *testing.T) {
		connectOldSupervisor(o)
		resetNoticeRequests(o)
		out := notice("trn_old")
		raw, _ := json.Marshal(out)
		var view map[string]any
		if err := json.Unmarshal(raw, &view); err != nil {
			t.Fatal(err)
		}
		reason, _ := view["reason"].(string)
		if out.Withheld != noticeOutputUnreadable || !strings.Contains(reason, "outdated") || !strings.Contains(reason, "uncertain") || out.Text != "" || len(o.requests()) != 0 {
			t.Fatalf("old supervisor: out=%+v reason=%q asked=%+v", out, reason, o.requests())
		}
	})
}
