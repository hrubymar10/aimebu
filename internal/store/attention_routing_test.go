package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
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

// A card the routing record shows with the people keeps the room label whatever its manager's live state does. One created while the
// manager was stopped is never routed and nothing re-routes it (the sweep only touches cards a manager holds), so the label keeps
// showing it after the manager comes back, in step with the Inbox item that was there all along.
func TestFinishedUnseenKeepsAnUnroutedCardWhenItsManagerComesBack(t *testing.T) {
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
	if _, err := s.db.Exec(`UPDATE agent SET desired='active' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	view, err = s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.FinishedUnseen {
		t.Fatal("the room drops the card when its manager comes back, though the card never left the people's Inbox")
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox=%+v err=%v, want the card", items, err)
	}
}

// An escalated card reaches the people while its manager is healthy: the sweep hands it over and clears the deadline, and the label
// follows that record instead of staying suppressed behind a manager that no longer holds the card.
func TestFinishedUnseenShowsAnEscalatedCardWhileItsManagerIsHealthy(t *testing.T) {
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(f.room.ID, "the pin is ready")); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, due, attention, _ := attentionCardItem(t, s, f.agent.ID, f.room.ID)
	if manager != lead.ID || due == "" || attention != 0 {
		t.Fatalf("item=%s manager=%q due=%q attention=%d, want the card with its manager", itemID, manager, due, attention)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if view, err := s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID); err != nil {
		t.Fatal(err)
	} else if view.FinishedUnseen {
		t.Fatal("the room says finished for the person while the card waits for its manager")
	}
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, itemID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerAsks(ctx); err != nil {
		t.Fatal(err)
	}
	var cleared string
	if err := s.db.QueryRow(`SELECT COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&cleared); err != nil || cleared != "" {
		t.Fatalf("lead_due_at=%q err=%v, want cleared by the sweep", cleared, err)
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox=%+v err=%v, want the escalated card", items, err)
	}
	view, err := s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.FinishedUnseen {
		t.Fatal("the room keeps the escalated card suppressed behind its healthy manager")
	}
}

// A manager that stops after taking a card leaves it recorded with itself until the sweep hands it over: the label follows the record
// and stays down, in step with the Inbox that still hides the card.
func TestFinishedUnseenStaysDownWhileTheCardWaitsForAStoppedManager(t *testing.T) {
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(f.room.ID, "the pin is ready")); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, due, _, _ := attentionCardItem(t, s, f.agent.ID, f.room.ID)
	if manager != lead.ID || due == "" {
		t.Fatalf("item=%s manager=%q due=%q, want the card with its manager", itemID, manager, due)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if view, err := s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID); err != nil {
		t.Fatal(err)
	} else if view.FinishedUnseen {
		t.Fatal("the room says finished for the person while the card waits for its manager")
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	view, err := s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.FinishedUnseen {
		t.Fatal("the room says finished while the card is still recorded with its manager")
	}
	if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 0 {
		t.Fatalf("people inbox=%+v err=%v, want the card still hidden with its manager", items, err)
	}
}

// The rule the recorded-routing label must not disturb: a managed agent's handoff card without an ask waits for its manager and marks
// neither the room nor the agent card for the person, and a message that names the person marks both. An ask itself never reaches this
// label (the answer pipeline drops needs_attention from a message that carries an ask), so the parity is about attention cards.
func TestFinishedUnseenAttentionCardRoutingParity(t *testing.T) {
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, attentionCardRaw(f.room.ID, "the pin is ready")); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if itemID, manager, due, _, _ := attentionCardItem(t, s, f.agent.ID, f.room.ID); manager != lead.ID || due == "" {
		t.Fatalf("item=%s manager=%q due=%q, want the card handed to the manager", itemID, manager, due)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	view, err := s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.FinishedUnseen {
		t.Fatal("the room says finished for the person for a card its manager holds")
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "the pin is ready, @" + owner, OnlyTargets: []string{owner}}); err != nil {
		t.Fatal(err)
	}
	view, err = s.RoomForUserProject(ctx, f.project.ID, owner, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.FinishedUnseen {
		t.Fatal("the room misses a message that names the person")
	}
	states, err := s.AgentRoomStates(ctx, f.room.ID, owner, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range states.Agents {
		if state.Card.ID != f.agent.ID {
			continue
		}
		if !state.Card.FinishedUnseen {
			t.Fatal("the agent card misses a message that names the person")
		}
		break
	}
}
