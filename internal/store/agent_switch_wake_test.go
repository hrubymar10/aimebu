package store

import (
	"context"
	"strings"
	"testing"
)

// The two switch notices a cutover addresses to the switched agent alone — the kept switch's one-line model notice and the
// handoff summary the automatic path writes — wake it for their own reason, not as "an answer to your question": the agent
// asked nothing. A real inbox answer keeps that reason and its text.
func TestSwitchNoticesWakeTheAgentForTheirOwnReason(t *testing.T) {
	const wantWhy = "your harness or model was switched: read this notice before you continue"
	t.Run("a kept switch", func(t *testing.T) {
		s, _, room, agent := keepFixture(t)
		beginKeepSwitch(t, s, room, agent, false)
		if _, err := s.db.Exec(`UPDATE switch_handoff SET status='kept' WHERE agent_id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdvanceAgentSwitches(context.Background()); err != nil {
			t.Fatalf("a kept switch must advance: %v", err)
		}
		if err := s.ConfirmSpawn(context.Background(), agent.ID, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdvanceAgentSwitches(context.Background()); err != nil {
			t.Fatal(err)
		}
		notes := deliveredNotes(t, s, agent.ID)
		if len(notes) != 1 {
			t.Fatalf("notes = %+v, want the kept-switch notice alone", notes)
		}
		if notes[0].Why != wantWhy {
			t.Fatalf("why = %q, want %q", notes[0].Why, wantWhy)
		}
		var wake string
		if err := s.db.QueryRow(`SELECT wake_reason FROM note WHERE agent_id=?`, agent.ID).Scan(&wake); err != nil {
			t.Fatal(err)
		}
		if wake != agentSwitchWakeReason {
			t.Fatalf("wake_reason = %q, want %q", wake, agentSwitchWakeReason)
		}
	})
	t.Run("a switch with an automatic summary", func(t *testing.T) {
		s, _, room, agent := keepFixture(t)
		beginSeededSwitch(t, s, room, agent, "usr_switch_keep")
		if _, err := s.db.Exec(`UPDATE switch_handoff SET status='ready',source='automatic',body_json='{}' WHERE agent_id=?`, agent.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdvanceAgentSwitches(context.Background()); err != nil {
			t.Fatalf("an automatic switch must advance: %v", err)
		}
		if err := s.ConfirmSpawn(context.Background(), agent.ID, 1); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AdvanceAgentSwitches(context.Background()); err != nil {
			t.Fatal(err)
		}
		notes := deliveredNotes(t, s, agent.ID)
		if len(notes) != 1 {
			t.Fatalf("notes = %+v, want the handoff summary alone", notes)
		}
		if notes[0].Why != wantWhy {
			t.Fatalf("why = %q, want %q", notes[0].Why, wantWhy)
		}
		var wake string
		if err := s.db.QueryRow(`SELECT wake_reason FROM note WHERE agent_id=?`, agent.ID).Scan(&wake); err != nil {
			t.Fatal(err)
		}
		if wake != agentSwitchWakeReason {
			t.Fatalf("wake_reason = %q, want %q", wake, agentSwitchWakeReason)
		}
	})
	t.Run("a real inbox answer keeps its text", func(t *testing.T) {
		s, project, room, one, _ := wakeFixture(t)
		ctx := context.Background()
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_switch_wake','owner','hash','{}','now')`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_switch_wake','owner')`, project.ID); err != nil {
			t.Fatal(err)
		}
		ask, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "Which?", AskJSON: `{"kind":"question","text":"Which?","options":["A","B"]}`})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at) VALUES ('inb_switch_wake',?,?,?,?,'agent',?,'question','now')`, project.ID, room.ID, ask.ID, one.ID, one.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AnswerInbox(ctx, "inb_switch_wake", "usr_switch_wake", "key", "A", 0); err != nil {
			t.Fatal(err)
		}
		notes := deliveredNotes(t, s, one.ID)
		if len(notes) != 1 {
			t.Fatalf("notes = %+v, want the answer alone", notes)
		}
		if !strings.HasPrefix(notes[0].Why, "an answer to your question") {
			t.Fatalf("why = %q, want the inbox answer's own text", notes[0].Why)
		}
	})
}
