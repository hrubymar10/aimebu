package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

// structuredCard writes an agent's message with proposed answers (an attention card, no explicit ask) and returns its inbox item.
func structuredCard(t *testing.T, s *Store, f executionFixture) (Message, string, int) {
	t.Helper()
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Pick","needs_attention":true,"proposed_answers":["A","B"]}]}`, f.room.ID)
	if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw); err != nil || receipt.Result != "committed" {
		t.Fatalf("card receipt=%+v err=%v", receipt, err)
	}
	var id, messageID string
	var rev int
	if err := s.db.QueryRow(`SELECT id,message_id,rev FROM inbox_item WHERE room_id=? ORDER BY created_at DESC LIMIT 1`, f.room.ID).Scan(&id, &messageID, &rev); err != nil {
		t.Fatal(err)
	}
	return Message{ID: messageID}, id, rev
}

func TestThreadReplyLeavesStructuredCardAnswerable(t *testing.T) {
	for _, tc := range []struct {
		name, fields, answer string
	}{
		{"proposed answers", `"proposed_answers":["A","B"]`, "B"},
		{"open questions", `"open_questions":[{"question":"Route?","options":["North","South"]}]`, "Q1) a) North"},
		{"plain attention", `"needs_attention":true`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := answerFixture(t, false)
			ctx := context.Background()
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Choose",%s}]}`, f.room.ID, tc.fields)
			if receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw); err != nil || receipt.Result != "committed" {
				t.Fatalf("card receipt=%+v err=%v", receipt, err)
			}
			items, err := s.InboxForUser(ctx, "usr_answers")
			if err != nil || len(items) != 1 {
				t.Fatalf("open card=%+v err=%v", items, err)
			}
			item := items[0]
			if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "Can you clarify?", ReplyTo: item.MessageID}); err != nil {
				t.Fatal(err)
			}
			want := "open"
			if tc.answer == "" {
				want = "superseded"
			}
			if state, _, _ := inboxState(t, s, item.ID); state != want {
				t.Fatalf("after ordinary thread reply state=%q, want %q", state, want)
			}
			if err := s.SettleOrphanedInbox(ctx); err != nil {
				t.Fatal(err)
			}
			if state, _, _ := inboxState(t, s, item.ID); state != want {
				t.Fatalf("after inbox sweep state=%q, want %q", state, want)
			}
			if tc.answer == "" {
				return
			}
			if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "picked", tc.answer, int(item.Rev)); err != nil {
				t.Fatalf("answer through controls: %v", err)
			}
			if state, _, _ := inboxState(t, s, item.ID); state != "resolved" {
				t.Fatalf("after control answer state=%q, want resolved", state)
			}
		})
	}
}

// A card with structured choices keeps them until answered however it left the Inbox: a dismissed (withdrawn) one is still listed for the chat and an
// answer resolves it, as for a superseded one. The Inbox itself (the open items) does not list it.
func TestWithdrawnStructuredCardStaysAnswerable(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	message, id, rev := structuredCard(t, s, f)
	if err := s.DismissInboxItem(ctx, id, "usr_answers", rev); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := inboxState(t, s, id); state != "withdrawn" {
		t.Fatalf("state after dismiss = %q", state)
	}
	if open, err := s.InboxForUser(ctx, "usr_answers"); err != nil || len(open) != 0 {
		t.Fatalf("Inbox (open items) = %+v err=%v", open, err)
	}
	kept, err := s.SupersededAsksForUser(ctx, "usr_answers")
	if err != nil || len(kept) != 1 || kept[0].ID != id || kept[0].State != "withdrawn" || kept[0].MessageID != message.ID {
		t.Fatalf("answerable list = %+v err=%v", kept, err)
	}
	answer, _, err := s.AnswerInbox(ctx, id, "usr_answers", "late", "A", int(kept[0].Rev))
	if err != nil {
		t.Fatalf("answer of a withdrawn structured card: %v", err)
	}
	if answer.ReplyTo != message.ID {
		t.Fatalf("answer replies to %q, want the card's message %q", answer.ReplyTo, message.ID)
	}
	if state, _, _ := inboxState(t, s, id); state != "resolved" {
		t.Fatalf("state after answer = %q", state)
	}
	if _, _, err := s.AnswerInbox(ctx, id, "usr_answers", "again", "B", int(kept[0].Rev)+1); !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("second answer: %v", err)
	}
	if kept, err := s.SupersededAsksForUser(ctx, "usr_answers"); err != nil || len(kept) != 0 {
		t.Fatalf("answered card still listed: %+v err=%v", kept, err)
	}
}

// What cannot receive an answer stays final: a closed room, a removed agent, and a card without structured choices.
func TestWithdrawnCardStaysFinalWhenNothingCanAnswer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, s *Store, f executionFixture, id string)
	}{
		{"room closed", func(t *testing.T, s *Store, f executionFixture, _ string) {
			if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"agent removed", func(t *testing.T, s *Store, f executionFixture, _ string) {
			if _, err := s.db.Exec(`UPDATE agent SET revoked_at='now' WHERE id=?`, f.agent.ID); err != nil {
				t.Fatal(err)
			}
		}},
		{"no structured choices", func(t *testing.T, s *Store, _ executionFixture, id string) {
			if _, err := s.db.Exec(`UPDATE message SET proposed_answers_json=NULL WHERE id=(SELECT message_id FROM inbox_item WHERE id=?)`, id); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := answerFixture(t, false)
			ctx := context.Background()
			_, id, rev := structuredCard(t, s, f)
			if err := s.DismissInboxItem(ctx, id, "usr_answers", rev); err != nil {
				t.Fatal(err)
			}
			tc.setup(t, s, f, id)
			if kept, err := s.SupersededAsksForUser(ctx, "usr_answers"); err != nil || len(kept) != 0 {
				t.Fatalf("listed: %+v err=%v", kept, err)
			}
			if _, _, err := s.AnswerInbox(ctx, id, "usr_answers", "late", "A", rev+1); !errors.Is(err, ErrAlreadyWithdrawn) {
				t.Fatalf("answer: %v", err)
			}
		})
	}
}

// A system withdrawal is final even after the room reopens: a card withdrawn with a system resolver, a withdraw reason, or no resolver at all
// is not listed as answerable and cannot be answered.
func TestSystemWithdrawnStructuredCardStaysFinalAfterRoomReopen(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup string
	}{
		{"system resolver", `state='withdrawn',rev=rev+1,resolved_by='system (chat archived)',resolved_at='now'`},
		{"withdraw reason", `state='withdrawn',rev=rev+1,resolved_by=NULL,resolved_at='now',options_json=json_set(COALESCE(options_json,'{}'),'$.withdraw_reason','room closed')`},
		{"no resolver", `state='withdrawn',rev=rev+1,resolved_by=NULL,resolved_at='now'`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := answerFixture(t, false)
			ctx := context.Background()
			_, id, rev := structuredCard(t, s, f)
			if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE inbox_item SET `+tc.setup+` WHERE id=?`, id); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE room SET lifecycle='open' WHERE id=?`, f.room.ID); err != nil {
				t.Fatal(err)
			}
			if kept, err := s.SupersededAsksForUser(ctx, "usr_answers"); err != nil || len(kept) != 0 {
				t.Fatalf("listed after reopen: %+v err=%v", kept, err)
			}
			if _, _, err := s.AnswerInbox(ctx, id, "usr_answers", "late", "A", rev+1); !errors.Is(err, ErrAlreadyWithdrawn) {
				t.Fatalf("answer after reopen: %v", err)
			}
		})
	}
}

// A superseded ask in a closed room cannot be acted on there, so the answerable list drops it until the room reopens.
func TestSupersededAskInClosedRoomIsNotListed(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	_, older, _ := structuredCard(t, s, f)
	newer, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "Newer", NeedsAttention: true, ProposedAnswersJSON: `["C","D"]`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_closed_newer',?,?,?,?,'agent',?,'question','2999-01-01T00:00:00.000000000Z')`, f.project.ID, f.room.ID, newer.ID, f.agent.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if state, _, _ := inboxState(t, s, older); state != "superseded" {
		t.Fatalf("older card = %q, want superseded", state)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.SupersededAsksForUser(ctx, "usr_answers"); err != nil || len(kept) != 0 {
		t.Fatalf("closed room list = %+v err=%v, want empty", kept, err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='open' WHERE id=?`, f.room.ID); err != nil {
		t.Fatal(err)
	}
	if kept, err := s.SupersededAsksForUser(ctx, "usr_answers"); err != nil || len(kept) != 1 || kept[0].ID != older {
		t.Fatalf("reopened room list = %+v err=%v, want the superseded card", kept, err)
	}
}

// The Inbox's own rules do not change: it lists the open cards only, an agent's newer card in a room replaces its older ones (they leave the Inbox
// as superseded, still answerable in the chat), and a card dismissed from the Inbox leaves it for good. Keeping choices answerable in the chat adds
// nothing to the Inbox's list or counts.
func TestInboxStillListsOnlyTheLatestOpenCard(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	_, older, _ := structuredCard(t, s, f)
	newer, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "Newer", NeedsAttention: true, ProposedAnswersJSON: `["C","D"]`})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_newer',?,?,?,?,'agent',?,'question','2999-01-01T00:00:00.000000000Z')`, f.project.ID, f.room.ID, newer.ID, f.agent.ID, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	open, err := s.InboxForUser(ctx, "usr_answers")
	if err != nil || len(open) != 1 || open[0].ID == older || open[0].State != "open" {
		t.Fatalf("Inbox = %+v err=%v, want only the newer open card", open, err)
	}
	if state, _, _ := inboxState(t, s, older); state != "superseded" {
		t.Fatalf("older card = %q, want superseded", state)
	}
	if err := s.DismissInboxItem(ctx, open[0].ID, "usr_answers", int(open[0].Rev)); err != nil {
		t.Fatal(err)
	}
	if open, err := s.InboxForUser(ctx, "usr_answers"); err != nil || len(open) != 0 {
		t.Fatalf("Inbox after dismissing the latest = %+v err=%v", open, err)
	}
	kept, err := s.SupersededAsksForUser(ctx, "usr_answers")
	if err != nil || len(kept) != 2 {
		t.Fatalf("chat list = %+v err=%v, want both cards kept answerable", kept, err)
	}
}

// A routed structured attention card the person dismissed keeps its choices answerable: the dismiss clears the manager
// deadline in the same close, the card lists for the chat again, and an answer resolves it. An explicit routed ask stays
// terminal, and the manager's answer_ask refuses the dismissed item either way.
func TestDismissedRoutedStructuredCardStaysAnswerable(t *testing.T) {
	for _, tc := range []struct {
		name, fields, answer string
	}{
		{"proposed answers", `"proposed_answers":["ship","hold"]`, "ship"},
		{"open questions", `"open_questions":[{"question":"Route?","options":["North","South"]}]`, "Q1) a) North"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, owner, lead := askFixture(t)
			ctx := context.Background()
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Waiting on the pin","needs_attention":true,%s}]}`, f.room.ID, tc.fields)
			receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
			if err != nil || receipt.Result != "committed" {
				t.Fatalf("card receipt=%+v err=%v", receipt, err)
			}
			itemID, manager, due, _, rev := attentionCardItem(t, s, f.agent.ID, f.room.ID)
			if manager != lead.ID || due == "" {
				t.Fatalf("item=%s manager=%q due=%q, want a routed card with a deadline", itemID, manager, due)
			}
			if err := s.DismissInboxItem(ctx, itemID, owner, rev); err != nil {
				t.Fatalf("dismiss of a routed card: %v", err)
			}
			var state, kept, by string
			if err := s.db.QueryRow(`SELECT state,COALESCE(lead_due_at,''),COALESCE(resolved_by,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &kept, &by); err != nil {
				t.Fatal(err)
			}
			if state != "withdrawn" || kept != "" || by != owner {
				t.Fatalf("dismissed card state=%q lead_due_at=%q by=%q, want withdrawn with the deadline cleared by the owner", state, kept, by)
			}
			asks, err := s.SupersededAsksForUser(ctx, owner)
			if err != nil || len(asks) != 1 || asks[0].ID != itemID {
				t.Fatalf("answerable list=%+v err=%v, want the dismissed card", asks, err)
			}
			answer, reused, err := s.AnswerInbox(ctx, itemID, owner, "late-dismissed", tc.answer, int(asks[0].Rev))
			if err != nil || reused {
				t.Fatalf("answer of the dismissed card: reused=%v err=%v", reused, err)
			}
			if state, _, _ := inboxState(t, s, itemID); state != "resolved" {
				t.Fatalf("answered dismissed card state=%q, want resolved", state)
			}
			_ = answer
		})
	}
}

// A routed explicit ask the person dismissed stays terminal: withdrawn, deadline cleared, refused to the person and to the
// manager alike.
func TestDismissedRoutedExplicitAskStaysTerminal(t *testing.T) {
	t.Parallel()
	s, f, owner, lead := askFixture(t)
	ctx := context.Background()
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	itemID, _, due := openAskItem(t, s, f.agent.ID)
	if due == "" {
		t.Fatalf("item=%s, want a routed ask with a deadline", itemID)
	}
	if err := s.DismissInboxItem(ctx, itemID, owner, 0); err != nil {
		t.Fatalf("dismiss of a routed ask: %v", err)
	}
	var state, kept string
	if err := s.db.QueryRow(`SELECT state,COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &kept); err != nil {
		t.Fatal(err)
	}
	if state != "withdrawn" || kept != "" {
		t.Fatalf("dismissed ask state=%q lead_due_at=%q, want withdrawn with the deadline cleared", state, kept)
	}
	if _, _, err := s.AnswerInbox(ctx, itemID, owner, "late", "A", 1); !errors.Is(err, ErrAlreadyWithdrawn) {
		t.Fatalf("person answer err=%v, want already withdrawn", err)
	}
	rev, err := s.RecoveryItemRevision(ctx, itemID)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AnswerAskAsAgent(ctx, itemID, lead.ID, "late-manager", "main", false, rev); !errors.Is(err, ErrAlreadyWithdrawn) {
		t.Fatalf("manager answer err=%v, want already withdrawn", err)
	}
}

// A routed ask its author withdraws (withdraw_ask) clears the manager deadline in the same close.
func TestWithdrawRoutedAskClearsTheManagerHold(t *testing.T) {
	t.Parallel()
	s, f, _, _ := askFixture(t)
	ctx := context.Background()
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, askAnswerRaw(f.room.ID))
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("ask receipt=%+v err=%v", receipt, err)
	}
	itemID, _, _ := openAskItem(t, s, f.agent.ID)
	if err := s.WithdrawAgentAsk(ctx, itemID, f.agent.ID, "moot"); err != nil {
		t.Fatalf("withdraw of a routed ask: %v", err)
	}
	var state, kept string
	if err := s.db.QueryRow(`SELECT state,COALESCE(lead_due_at,'') FROM inbox_item WHERE id=?`, itemID).Scan(&state, &kept); err != nil {
		t.Fatal(err)
	}
	if state != "withdrawn" || kept != "" {
		t.Fatalf("withdrawn ask state=%q lead_due_at=%q, want withdrawn with the deadline cleared", state, kept)
	}
}
