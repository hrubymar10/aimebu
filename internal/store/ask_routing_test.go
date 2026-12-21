package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// askFixture seeds a worker whose manager is an active lead seated in its room, the shape a dispatcher-spawned worker has.
func askFixture(t *testing.T) (*Store, executionFixture, string, Agent) {
	t.Helper()
	s, f := answerFixture(t, false)
	lead, err := s.CreateAgent(context.Background(), Agent{Slug: "asklead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "ask-lead-key", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET created_by=?,assigner_agent_id=? WHERE id=?`, lead.ID, lead.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if joined, err := s.AgentInRoom(context.Background(), lead.ID, f.room.ID); err != nil {
		t.Fatal(err)
	} else if !joined {
		if err := s.AddMember(context.Background(), f.room.ID, "agent", lead.ID); err != nil {
			t.Fatal(err)
		}
	}
	return s, f, "usr_answers", lead
}

func askAnswerRaw(room string) string {
	return fmt.Sprintf(`{"messages":[{"room":%q,"body":"blocked","ask":{"kind":"question","text":"Which branch?","options":["main","next"],"free_text":false}}]}`, room)
}

func openAskItem(t *testing.T, s *Store, agentID string) (string, string, string) {
	t.Helper()
	var itemID, leadID, due string
	if err := s.db.QueryRow(`SELECT id,COALESCE(recovery_lead_id,''),COALESCE(lead_due_at,'') FROM inbox_item WHERE agent_id=? AND kind='question' AND state='open'`, agentID).Scan(&itemID, &leadID, &due); err != nil {
		t.Fatal(err)
	}
	return itemID, leadID, due
}

// A worker's ask waits for its manager: the item is assigned and due, the people's Inbox hides it, the manager is woken in
// the room it shares with the worker, and no ordinary creation event fires.
func TestWorkerAskWaitsForItsManager(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := askFixture(t)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, routedLead, due := openAskItem(t, s, f.agent.ID)
	if routedLead != lead.ID || due == "" {
		t.Fatalf("item=%s lead=%q due=%q, want the manager and a deadline", itemID, routedLead, due)
	}
	if items, err := s.InboxForUser(context.Background(), owner); err != nil || len(items) != 0 {
		t.Fatalf("people inbox=%+v err=%v, want the routed ask hidden", items, err)
	}
	var body, noticeRoom string
	if err := s.db.QueryRow(`SELECT m.body,m.room_id FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_ask'`, lead.ID).Scan(&body, &noticeRoom); err != nil {
		t.Fatal(err)
	}
	if noticeRoom != f.room.ID || !strings.Contains(body, "agent @"+f.agent.ID) || !strings.Contains(body, "room #"+f.room.ID) || !strings.Contains(body, itemID) {
		t.Fatalf("manager notice=%q room=%s", body, noticeRoom)
	}
	var created int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&created); err != nil || created != 0 {
		t.Fatalf("creation events=%d err=%v, want none while routed", created, err)
	}
	var handed int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='ask_handed_to_manager' AND json_extract(payload_json,'$.inbox_item_id')=?`, itemID).Scan(&handed); err != nil || handed != 1 {
		t.Fatalf("handover events=%d err=%v", handed, err)
	}
}

// A worker without a manager, and a lead's own ask, go to the people as today.
func TestAskWithoutManagerOrFromALeadGoesToPeople(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID)); err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if _, leadID, due := openAskItem(t, s, f.agent.ID); leadID != "" || due != "" {
		t.Fatalf("managerless ask routed to %q due %q", leadID, due)
	}
	items, err := s.InboxForUser(context.Background(), "usr_answers")
	if err != nil || len(items) != 1 {
		t.Fatalf("people inbox=%+v err=%v", items, err)
	}

	lead, err := s.CreateAgent(context.Background(), Agent{Slug: "plainlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "k", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(context.Background(), f.room.ID, "agent", lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_lead',?,0,'fresh_with_history','now')`, lead.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(context.Background(), Turn{AgentID: lead.ID, SessionID: "ses_lead", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if receipt, err := applyCandidate(t, s, turn, lead.ID, 0, askAnswerRaw(f.room.ID)); err != nil || receipt.Result != "committed" {
		t.Fatalf("lead receipt=%+v err=%v", receipt, err)
	}
	if _, leadID, due := openAskItem(t, s, lead.ID); leadID != "" || due != "" {
		t.Fatalf("lead ask routed to %q due %q", leadID, due)
	}
}

// The sweep escalates a routed ask after its interval, at once when the manager cannot act, and the setting off leaves new asks with the people.
func TestWorkerAskEscalatesWhenDue(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := askFixture(t)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	if err := s.SweepWorkerAsks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if items, err := s.InboxForUser(context.Background(), owner); err != nil || len(items) != 0 {
		t.Fatalf("people inbox before the deadline=%+v err=%v", items, err)
	}
	if _, err := s.db.Exec(`UPDATE inbox_item SET lead_due_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, itemID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerAsks(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox after the deadline=%+v err=%v", items, err)
	}
	var due string
	if err := s.db.QueryRow(`SELECT COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&due); err != nil || due != "" {
		t.Fatalf("lead_due_at=%q err=%v, want cleared", due, err)
	}
	var created int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=? AND json_extract(payload_json,'$.reason')='ask_escalation'`, itemID).Scan(&created); err != nil || created != 1 {
		t.Fatalf("escalation events=%d err=%v", created, err)
	}
}

// A manager that stopped after the handoff cannot answer, so the sweep escalates its item at once, deadline or not. An ask raised
// while the manager is already stopped has no active healthy manager and goes to the people directly.
func TestWorkerAskEscalatesWhenManagerStopped(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := askFixture(t)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, routedLead, _ := openAskItem(t, s, f.agent.ID)
	if routedLead != lead.ID {
		t.Fatalf("item=%s lead=%q", itemID, routedLead)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SweepWorkerAsks(context.Background()); err != nil {
		t.Fatal(err)
	}
	if items, err := s.InboxForUser(context.Background(), owner); err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox with a stopped manager=%+v err=%v", items, err)
	}
}

// Routing off leaves the ask with the people from the start.
func TestWorkerAskStaysWithPeopleWhenRoutingOff(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := askFixture(t)
	if _, err := s.db.Exec(`UPDATE settings_project SET worker_recovery_to_lead=0 WHERE project_id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if _, routedLead, due := openAskItem(t, s, f.agent.ID); routedLead != "" || due != "" {
		t.Fatalf("routed to %q due %q, want the people", routedLead, due)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("people inbox=%+v err=%v", items, err)
	}
}

// The manager answers an ask the way a person does: the reply joins the ask's conversation, targets the worker, resolves the
// item, and a person could not answer it while it waited.
func TestManagerAnswersWorkerAsk(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := askFixture(t)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	rev, err := s.RecoveryItemRevision(context.Background(), itemID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AnswerInbox(context.Background(), itemID, owner, "person-early", "mine", rev); !errors.Is(err, ErrAskWithManager) {
		t.Fatalf("person answer err=%v, want ErrAskWithManager", err)
	}
	answer, reused, err := s.AnswerAskAsAgent(context.Background(), itemID, lead.ID, "lead-answer", "take main", false, rev)
	if err != nil || reused || answer.Escalated || answer.MessageID == "" {
		t.Fatalf("answer=%+v reused=%v err=%v", answer, reused, err)
	}
	var state, resolvedBy, answerID string
	if err := s.db.QueryRow(`SELECT state,COALESCE(resolved_by,''),COALESCE(answer_message_id,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &resolvedBy, &answerID); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || resolvedBy != lead.ID || answerID != answer.MessageID {
		t.Fatalf("item state=%s by=%s answer=%s", state, resolvedBy, answerID)
	}
	var authorKind, replyTo string
	if err := s.db.QueryRow(`SELECT author_kind,COALESCE(reply_to,'') FROM message WHERE id=?`, answer.MessageID).Scan(&authorKind, &replyTo); err != nil {
		t.Fatal(err)
	}
	if authorKind != "agent" || replyTo == "" {
		t.Fatalf("answer message author=%s reply=%q", authorKind, replyTo)
	}
	var workers int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND message_id=?`, f.agent.ID, answer.MessageID).Scan(&workers); err != nil {
		t.Fatal(err)
	}
	var targets string
	if err := s.db.QueryRow(`SELECT targets_json FROM message WHERE id=?`, answer.MessageID).Scan(&targets); err != nil {
		t.Fatal(err)
	}
	if workers != 1 || !strings.Contains(targets, f.agent.ID) {
		t.Fatalf("worker wake note=%d targets=%s", workers, targets)
	}
	again, reused, err := s.AnswerAskAsAgent(context.Background(), itemID, lead.ID, "lead-answer", "take main", false, rev)
	if err != nil || !reused || again.MessageID != answer.MessageID {
		t.Fatalf("replay=%+v reused=%v err=%v", again, reused, err)
	}
	if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, lead.ID, "lead-answer", "different", false, rev); !errors.Is(err, ErrConflict) {
		t.Fatalf("conflicting replay err=%v", err)
	}
	// After the answer a person reaches the resolved item through the ordinary refusal.
	if _, _, err := s.AnswerInbox(context.Background(), itemID, owner, "person-late", "mine", rev+1); !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("late person answer err=%v", err)
	}
}

// The manager hands a stubborn ask to the people explicitly; a person then answers it there.
func TestManagerEscalatesWorkerAsk(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := askFixture(t)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	rev, err := s.RecoveryItemRevision(context.Background(), itemID)
	if err != nil {
		t.Fatal(err)
	}
	result, reused, err := s.AnswerAskAsAgent(context.Background(), itemID, lead.ID, "lead-escalate", "", true, rev)
	if err != nil || reused || !result.Escalated || result.MessageID != "" {
		t.Fatalf("escalation=%+v reused=%v err=%v", result, reused, err)
	}
	var due string
	if err := s.db.QueryRow(`SELECT COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&due); err != nil || due != "" {
		t.Fatalf("lead_due_at=%q err=%v, want cleared", due, err)
	}
	var created int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=? AND json_extract(payload_json,'$.reason')='manager_escalation'`, itemID).Scan(&created); err != nil || created != 1 {
		t.Fatalf("escalation events=%d err=%v", created, err)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 || items[0].ID != itemID {
		t.Fatalf("people inbox=%+v err=%v", items, err)
	}
	if _, _, err := s.AnswerInbox(context.Background(), itemID, owner, "person-answer", "main it is", result.Rev); err != nil {
		t.Fatalf("person answer after escalation: %v", err)
	}
}

// answer_ask tells a manager the item's state before who it was assigned to, and names missing items and non-asks distinctly from an
// ineligible caller.
func TestAnswerAskDistinguishesMissingWrongKindAndClosedStates(t *testing.T) {
	makeOtherLead := func(t *testing.T, s *Store, f executionFixture) Agent {
		t.Helper()
		other, err := s.CreateAgent(context.Background(), Agent{Slug: "otherlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "other-lead-key", CreatedBy: "usr_answers"})
		if err != nil {
			t.Fatal(err)
		}
		return other
	}
	routeAsk := func(t *testing.T, s *Store, f executionFixture) (string, int) {
		t.Helper()
		if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID)); err != nil || receipt.Result != "committed" {
			t.Fatalf("ask receipt=%+v err=%v", receipt, err)
		}
		itemID, _, _ := openAskItem(t, s, f.agent.ID)
		rev, err := s.RecoveryItemRevision(context.Background(), itemID)
		if err != nil {
			t.Fatal(err)
		}
		return itemID, rev
	}
	t.Run("missing", func(t *testing.T) {
		s, _, _, lead := askFixture(t)
		if _, _, err := s.AnswerAskAsAgent(context.Background(), "inb_missing", lead.ID, "k", "mine", false, 0); !errors.Is(err, ErrAskNotFound) {
			t.Fatalf("missing item err=%v, want ErrAskNotFound", err)
		}
	})
	t.Run("wrong kind", func(t *testing.T) {
		s, f, _, lead := askFixture(t)
		if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,kind,state,requester_kind,requester_id,lead_due_at,recovery_lead_id,created_at)
			VALUES ('inb_wrong',?,?,?,'recovery','open','agent',?,'2099-01-01T00:00:00.000000000Z',?,'now')`, f.project.ID, f.room.ID, f.agent.ID, f.agent.ID, lead.ID); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AnswerAskAsAgent(context.Background(), "inb_wrong", lead.ID, "k", "mine", false, 0); !errors.Is(err, ErrNotAnAsk) {
			t.Fatalf("wrong kind err=%v, want ErrNotAnAsk", err)
		}
	})
	t.Run("resolved assigned to another manager", func(t *testing.T) {
		s, f, _, lead := askFixture(t)
		other := makeOtherLead(t, s, f)
		itemID, rev := routeAsk(t, s, f)
		if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, lead.ID, "lead-answer", "main", false, rev); err != nil {
			t.Fatalf("assigned manager answer: %v", err)
		}
		if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, other.ID, "other-answer", "next", false, rev+1); !errors.Is(err, ErrAlreadyResolved) {
			t.Fatalf("resolved ask for another lead err=%v, want ErrAlreadyResolved", err)
		}
	})
	t.Run("withdrawn assigned to another manager", func(t *testing.T) {
		s, f, _, _ := askFixture(t)
		other := makeOtherLead(t, s, f)
		itemID, rev := routeAsk(t, s, f)
		if err := s.WithdrawAgentAsk(context.Background(), itemID, f.agent.ID, "moot"); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, other.ID, "other-answer", "next", false, rev+1); !errors.Is(err, ErrAlreadyWithdrawn) {
			t.Fatalf("withdrawn ask for another lead err=%v, want ErrAlreadyWithdrawn", err)
		}
	})
	t.Run("open assigned to another manager", func(t *testing.T) {
		s, f, _, lead := askFixture(t)
		other := makeOtherLead(t, s, f)
		itemID, rev := routeAsk(t, s, f)
		_, _, err := s.AnswerAskAsAgent(context.Background(), itemID, other.ID, "other-answer", "next", false, rev)
		var assigned *AssignedToManagerError
		if !errors.As(err, &assigned) || assigned.ManagerID != lead.ID {
			t.Fatalf("open ask for another lead err=%v, want assigned to %s", err, lead.ID)
		}
	})
}

// A manager that is not the one the item waits for, and a plain worker, may not answer an ask.
func TestAnswerAskRefusesOutsiders(t *testing.T) {
	t.Parallel()
	s, f, _, lead := askFixture(t)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	rev, err := s.RecoveryItemRevision(context.Background(), itemID)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := s.CreateAgent(context.Background(), Agent{Slug: "otherlead", ProjectID: f.project.ID, RoleID: "role_leader_default", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID, KeyHash: "k2", CreatedBy: "usr_answers"}); err != nil {
		t.Fatal(err)
	} else if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, other.ID, "k", "mine", false, rev); err == nil {
		t.Fatalf("other lead answered %+v, want a refusal", other)
	} else {
		var assigned *AssignedToManagerError
		if !errors.As(err, &assigned) || assigned.ManagerID != lead.ID {
			t.Fatalf("other lead err=%v, want assigned to %s", err, lead.ID)
		}
	}
	if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, f.agent.ID, "k", "mine", false, rev); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker err=%v, want forbidden", err)
	}
	if _, _, err := s.AnswerAskAsAgent(context.Background(), itemID, lead.ID, "k", "mine", false, rev+5); !errors.Is(err, ErrStaleInboxRev) {
		t.Fatalf("stale rev err=%v", err)
	}
}

// A routed ask its author superseded waits for nobody: the supersession clears the manager deadline in the same close, the
// ask lists for the chat again, and a person's late answer still resolves it and wakes the asking agent.
func TestSupersededRoutedAskClearsItsManagerWait(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := askFixture(t)
	ctx := context.Background()
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	itemID, _, due := openAskItem(t, s, f.agent.ID)
	var messageID string
	if err := s.db.QueryRow(`SELECT message_id FROM inbox_item WHERE id=?`, itemID).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	if due == "" {
		t.Fatalf("item=%s due=%q, want a routed ask with a deadline", itemID, due)
	}
	// The same question asked again supersedes the older form.
	if receipt, err := applyCandidate(t, s, askSupersedeTurn(t, s, f), f.agent.ID, 0, askAnswerRaw(f.room.ID)); err != nil || receipt.Result != "committed" {
		t.Fatalf("re-ask receipt=%+v err=%v", receipt, err)
	}
	var state, kept string
	if err := s.db.QueryRow(`SELECT state,COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &kept); err != nil {
		t.Fatal(err)
	}
	if state != "superseded" || kept != "" {
		t.Fatalf("superseded ask state=%q lead_due_at=%q, want superseded with the deadline cleared", state, kept)
	}
	asks, err := s.SupersededAsksForUser(ctx, owner)
	if err != nil || len(asks) != 1 || asks[0].ID != itemID || asks[0].State != "superseded" || asks[0].MessageID != messageID {
		t.Fatalf("answerable list=%+v err=%v, want the superseded ask", asks, err)
	}
	answer, reused, err := s.AnswerInbox(ctx, itemID, owner, "late-answer", "main", int(asks[0].Rev))
	if err != nil || reused {
		t.Fatalf("late answer: reused=%v err=%v", reused, err)
	}
	if answer.ReplyTo != messageID {
		t.Fatalf("answer reply_to=%q, want the ask %q", answer.ReplyTo, messageID)
	}
	if _, err := s.NoteForAgentMessage(ctx, f.agent.ID, answer.ID); err != nil {
		t.Fatalf("asking agent was not woken: %v", err)
	}
}

// The manager's answer_ask still works on an ask the author superseded: a body answer resolves it, and escalate:true stays
// open-only and refuses a superseded ask.
func TestManagerAnswersSupersededAsk(t *testing.T) {
	t.Parallel()
	s, f, _, lead := askFixture(t)
	ctx := context.Background()
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	if receipt, err := applyCandidate(t, s, askSupersedeTurn(t, s, f), f.agent.ID, 0, askAnswerRaw(f.room.ID)); err != nil || receipt.Result != "committed" {
		t.Fatalf("re-ask receipt=%+v err=%v", receipt, err)
	}
	rev, err := s.RecoveryItemRevision(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AnswerAskAsAgent(ctx, itemID, lead.ID, "lead-escalate", "", true, rev); !errors.Is(err, ErrAlreadySuperseded) {
		t.Fatalf("escalate of a superseded ask err=%v, want already superseded", err)
	}
	answer, reused, err := s.AnswerAskAsAgent(ctx, itemID, lead.ID, "lead-answer", "take main", false, rev)
	if err != nil || reused || answer.Escalated || answer.MessageID == "" {
		t.Fatalf("manager answer=%+v reused=%v err=%v", answer, reused, err)
	}
	var state, by string
	if err := s.db.QueryRow(`SELECT state,COALESCE(resolved_by,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &by); err != nil {
		t.Fatal(err)
	}
	if state != "resolved" || by != lead.ID {
		t.Fatalf("answered superseded ask state=%q by=%q, want resolved by the manager", state, by)
	}
}

// A routed structured attention card its author superseded with a newer card clears the manager deadline too, and answers
// through the people's answer route like any superseded card.
func TestSupersededAttentionCardClearsItsManagerWait(t *testing.T) {
	t.Parallel()
	s, f, owner, _ := askFixture(t)
	ctx := context.Background()
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"the pin is ready","needs_attention":true,"proposed_answers":["ship","hold"]}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("card receipt=%+v err=%v", receipt, err)
	}
	itemID, manager, due, _, _ := attentionCardItem(t, s, f.agent.ID, f.room.ID)
	if manager == "" || due == "" {
		t.Fatalf("item=%s manager=%q due=%q, want a routed card with a deadline", itemID, manager, due)
	}
	if receipt, err := applyCandidate(t, s, askSupersedeTurn(t, s, f), f.agent.ID, 0, attentionCardRaw(f.room.ID, "the pin is ready, again")); err != nil || receipt.Result != "committed" {
		t.Fatalf("newer card receipt=%+v err=%v", receipt, err)
	}
	var state, kept string
	if err := s.db.QueryRow(`SELECT state,COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &kept); err != nil {
		t.Fatal(err)
	}
	if state != "superseded" || kept != "" {
		t.Fatalf("superseded card state=%q lead_due_at=%q, want superseded with the deadline cleared", state, kept)
	}
	asks, err := s.SupersededAsksForUser(ctx, owner)
	if err != nil || len(asks) != 1 || asks[0].ID != itemID {
		t.Fatalf("answerable list=%+v err=%v, want the superseded card", asks, err)
	}
	if _, _, err := s.AnswerInbox(ctx, itemID, owner, "late-card", "ship", int(asks[0].Rev)); err != nil {
		t.Fatalf("late answer of the superseded card: %v", err)
	}
}

// The settle sweep's supersede closes a routed ask with the deadline cleared, like the message-time path does.
func TestSettleSupersedesARoutedAskAndClearsItsDeadline(t *testing.T) {
	t.Parallel()
	s, f, _, _ := askFixture(t)
	ctx := context.Background()
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	if receipt, err := applyCandidate(t, s, askSupersedeTurn(t, s, f), f.agent.ID, 0, askAnswerRaw(f.room.ID)); err != nil || receipt.Result != "committed" {
		t.Fatalf("re-ask receipt=%+v err=%v", receipt, err)
	}
	// Reset the row to open so only the settle sweep closes it: the message-time supersede has already run.
	if _, err := s.db.Exec(`UPDATE inbox_item SET state='open' WHERE id=?`, itemID); err != nil {
		t.Fatal(err)
	}
	if err := s.SettleOrphanedInbox(ctx); err != nil {
		t.Fatal(err)
	}
	var state, kept string
	if err := s.db.QueryRow(`SELECT state,COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &kept); err != nil {
		t.Fatal(err)
	}
	if state != "superseded" || kept != "" {
		t.Fatalf("settled ask state=%q lead_due_at=%q, want superseded with the deadline cleared", state, kept)
	}
}
