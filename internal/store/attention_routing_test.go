package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// attentionCardItem reads the Inbox row an attention card raised in roomID for the item's author: the manager it was handed to, the
// deadline while it waits, whether it still carries the attention mark, and the revision answer_ask checks.
func attentionCardItem(t *testing.T, s *Store, agentID, roomID string) (id, managerID, due string, attention int, rev int) {
	t.Helper()
	if err := s.db.QueryRow(`SELECT id,COALESCE(recovery_lead_id,''),COALESCE(lead_due_at,''),COALESCE(json_extract(options_json,'$.attention'),0),rev
		FROM inbox_item WHERE agent_id=? AND room_id=? AND kind='question' AND state='open'`, agentID, roomID).Scan(&id, &managerID, &due, &attention, &rev); err != nil {
		t.Fatal(err)
	}
	return id, managerID, due, attention, rev
}

// attentionCardRaw is an answer whose one message asks for attention without a structured ask, the card the parity with asks covers.
func attentionCardRaw(room, body string) string {
	return fmt.Sprintf(`{"messages":[{"room":%q,"body":%q,"needs_attention":true}]}`, room, body)
}

// A managed agent's attention card without a structured ask is handed to its manager the way its ask is: the item is assigned and due,
// hidden from the people's Inbox, no longer marked attention (an escalated card is an ordinary question item listed in any room), the
// manager is woken with the handover note, no ordinary creation event fires, and the manager answers it with answer_ask.
func TestAttentionCardOfAManagedAgentWaitsForItsManager(t *testing.T) {
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(f.room.ID, "the pin is ready"))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, due, attention, rev := attentionCardItem(t, s, f.agent.ID, f.room.ID)
	if manager != lead.ID || due == "" {
		t.Fatalf("item=%s manager=%q due=%q, want the manager and a deadline", itemID, manager, due)
	}
	if attention != 0 {
		t.Fatalf("item=%s keeps the attention mark (%d): a card its manager escalated must list in the people's Inbox", itemID, attention)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("people inbox=%+v err=%v, want the card with its manager", items, err)
	}
	var body, noticeRoom string
	if err := s.db.QueryRow(`SELECT m.body,m.room_id FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_ask'`, lead.ID).Scan(&body, &noticeRoom); err != nil {
		t.Fatal(err)
	}
	if noticeRoom != f.room.ID || !strings.Contains(body, "Attention card") || !strings.Contains(body, "agent @"+f.agent.ID) || !strings.Contains(body, itemID) {
		t.Fatalf("manager notice=%q room=%s", body, noticeRoom)
	}
	var created, handed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&created); err != nil || created != 0 {
		t.Fatalf("creation events=%d err=%v, want none while routed", created, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='ask_handed_to_manager' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&handed); err != nil || handed != 1 {
		t.Fatalf("handover events=%d err=%v", handed, err)
	}
	answered, _, err := s.AnswerAskAsAgent(ctx, itemID, lead.ID, "card-answer", "merge it", false, rev)
	if err != nil || answered.MessageID == "" {
		t.Fatalf("manager answer=%+v err=%v", answered, err)
	}
	var state string
	if err := s.db.QueryRow(`SELECT state FROM inbox_item WHERE id=?`, itemID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" {
		t.Fatalf("the card settled as %q, want resolved", state)
	}
}

// An agent with no manager keeps its attention card with the people: an agent spawned by a person, and a lead whose own card is not
// routed even when a lead spawned it (workerAskManager's askerIsLead rule).
func TestAttentionCardsWithoutAManagerStayWithThePeople(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	owner := "usr_answers"
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(f.room.ID, "may I merge?")); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, due, attention, _ := attentionCardItem(t, s, f.agent.ID, f.room.ID)
	if manager != "" || due != "" || attention != 1 {
		t.Fatalf("managerless card item=%s manager=%q due=%q attention=%d, want it kept with the people", itemID, manager, due, attention)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox=%+v err=%v, want the card", items, err)
	}
	var created, handed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&created); err != nil || created != 1 {
		t.Fatalf("creation events=%d err=%v", created, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='ask_handed_to_manager' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&handed); err != nil || handed != 0 {
		t.Fatalf("handover events=%d err=%v, want none", handed, err)
	}

	// A lead's own card stays with the people, even when another lead spawned it: only a non-lead's card is handed over.
	first, err := s.CreateAgent(ctx, Agent{Slug: "cardlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "card-lead-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateAgent(ctx, Agent{Slug: "spawnedlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "spawned-lead-key", CreatedBy: first.ID})
	if err != nil {
		t.Fatal(err)
	}
	for index, lead := range []Agent{first, second} {
		if err := s.AddMember(ctx, f.room.ID, "agent", lead.ID); err != nil {
			t.Fatal(err)
		}
		session := fmt.Sprintf("ses_cardlead_%d", index)
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history','now')`, session, lead.ID); err != nil {
			t.Fatal(err)
		}
		turn, err := s.RecordTurn(ctx, Turn{AgentID: lead.ID, SessionID: session, Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
		if err != nil {
			t.Fatal(err)
		}
		if receipt, err := applyCandidate(t, s, turn, lead.ID, 0, attentionCardRaw(f.room.ID, "which branch?")); err != nil || receipt.Result != "committed" {
			t.Fatalf("%s receipt=%+v err=%v", lead.Slug, receipt, err)
		}
		if _, manager, due, attention, _ := attentionCardItem(t, s, lead.ID, f.room.ID); manager != "" || due != "" || attention != 1 {
			t.Fatalf("%s card manager=%q due=%q attention=%d, want it kept with the people", lead.Slug, manager, due, attention)
		}
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 3 {
		t.Fatalf("people inbox=%+v err=%v, want all three cards", items, err)
	}
}

// A manager that cannot take the card (stopped here) leaves it with the people: the finished_unseen label matches what routing does,
// and the item keeps its attention mark with no manager and no deadline.
func TestAnUnavailableManagerLeavesTheAttentionCardWithThePeople(t *testing.T) {
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(f.room.ID, "the pin is ready")); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, due, attention, _ := attentionCardItem(t, s, f.agent.ID, f.room.ID)
	if manager != "" || due != "" || attention != 1 {
		t.Fatalf("item=%s manager=%q due=%q attention=%d, want the card kept with the people", itemID, manager, due, attention)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	view, err := s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.FinishedUnseen {
		t.Fatal("the room does not say finished for the person, though no manager can take the card")
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox=%+v err=%v, want the card", items, err)
	}
}

// A card handed to its manager keeps the people out of it in a task room too: hidden while the manager holds it, and listed in the
// people's Inbox, counting for the room, once the manager escalates it.
func TestAnEscalatedAttentionCardIsListedInTheInboxOfATaskRoom(t *testing.T) {
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	other, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: "other", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, other.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(other.ID, "the pin is ready")); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, _, attention, rev := attentionCardItem(t, s, f.agent.ID, other.ID)
	if manager != lead.ID || attention != 0 {
		t.Fatalf("item=%s manager=%q attention=%d, want the manager and no attention mark", itemID, manager, attention)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("people inbox before the escalation=%+v err=%v, want none", items, err)
	}
	if _, _, err := s.AnswerAskAsAgent(ctx, itemID, lead.ID, "card-escalate", "", true, rev); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox after the escalation=%+v err=%v, want the escalated card", items, err)
	}
	view, err := s.RoomForUserProject(ctx, f.project.ID, owner, other.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.AttentionOpen == 0 {
		t.Fatalf("the task room does not wait for the person after the escalation: %+v", view)
	}
}
