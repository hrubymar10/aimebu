package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// The server side of docs/design/answers.md: what an ordinary reply, an option, a custom answer, a second answer, a withdrawal and a replacement do to an ask.

func askMessageState(t *testing.T, s *Store, f executionFixture, item InboxEntry) Message {
	t.Helper()
	messages, err := s.ListMessagesAfter(context.Background(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if message.ID == item.MessageID {
			return message
		}
	}
	t.Fatal("the ask message is not in the room")
	return Message{}
}

// Rule 2 (the owner's sequence): a reply with words of his own, in the ask's thread or plain in the room, is a clarification. The ask stays open with its options; the
// agent gets the reply as a normal message; picking an option afterwards still answers, once.
func TestAnOrdinaryReplyLeavesTheAskOpenAndAnOptionStillAnswers(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	item := askForSupersession(t, s, f)
	for _, reply := range []Message{
		{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "@" + f.agent.Slug + " what does B cost?", ReplyTo: item.MessageID},
		{RoomID: f.room.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: "B? or something else"},
	} {
		if _, err := s.InsertMessage(ctx, reply); err != nil {
			t.Fatal(err)
		}
	}
	if state, rev, _ := inboxState(t, s, item.ID); state != "open" || rev != 0 {
		t.Fatalf("after a clarification the ask is %q rev %d, want open rev 0", state, rev)
	}
	if message := askMessageState(t, s, f, item); message.AnswerState != "open" || message.AnswerBody != "" {
		t.Fatalf("the ask message after a clarification: state %q body %q", message.AnswerState, message.AnswerBody)
	}
	answer, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "pick-b", "@"+f.agent.Slug+" B", 0)
	if err != nil {
		t.Fatal(err)
	}
	message := askMessageState(t, s, f, item)
	if message.AnswerState != "resolved" || message.AnswerMessageNo != answer.No || message.AnswerAuthorName != "owner" || message.AnswerAt == "" || message.AnswerAt != answer.CreatedAt {
		t.Fatalf("the answered ask message: state %q no %d (answer %d) by %q at %q (answer at %q)", message.AnswerState, message.AnswerMessageNo, answer.No, message.AnswerAuthorName, message.AnswerAt, answer.CreatedAt)
	}
}

// Rule 3, the agent's side: the agent gets the answer once, and its note says whether the answer is one of its options or the person's own.
func TestTheAgentGetsTheAnswerOnceAndKnowsOptionFromCustom(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"option", "@one B", "it is one of the options you offered"},
		{"option with the mention left out", "B", "it is one of the options you offered"},
		{"edited option", "@one B, but next week", "it is the person's own answer, not one of your options"},
		{"custom", "@one neither: ship C", "it is the person's own answer, not one of your options"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, project, room, one, _ := wakeFixture(t)
			ctx := context.Background()
			if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_wake','owner','hash','{}','now')`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_wake','owner')`, project.ID); err != nil {
				t.Fatal(err)
			}
			ask, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: one.ID, Body: "Which?", AskJSON: `{"kind":"question","text":"Which?","options":["A","B"]}`})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,agent_id,requester_kind,requester_id,kind,created_at) VALUES ('inb_kind',?,?,?,?,'agent',?,'question','now')`, project.ID, room.ID, ask.ID, one.ID, one.ID); err != nil {
				t.Fatal(err)
			}
			answer, _, err := s.AnswerInbox(ctx, "inb_kind", "usr_wake", "key", tc.body, 0)
			if err != nil {
				t.Fatal(err)
			}
			notes := deliveredNotes(t, s, one.ID)
			if len(notes) != 1 || notes[0].MessageID != answer.ID {
				t.Fatalf("the agent got %+v, want the answer once", notes)
			}
			if !strings.HasPrefix(notes[0].Why, "an answer to your question: ") || !strings.HasSuffix(notes[0].Why, tc.want) {
				t.Fatalf("why = %q, want it to end with %q", notes[0].Why, tc.want)
			}
			var rows int
			if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE message_id=?`, answer.ID).Scan(&rows); err != nil || rows != 1 {
				t.Fatalf("the answer is %d notes (%v), want one", rows, err)
			}
		})
	}
}

// Rule 4: the first answer wins. A second person's answer is refused and the ask message names the first answer for everybody.
func TestTheFirstAnswerWins(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_second','second','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_second','owner')`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	item := askForSupersession(t, s, f)
	first, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "first", "@"+f.agent.Slug+" A", 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_second", "second", "@"+f.agent.Slug+" B", 0); !errors.Is(err, ErrAlreadyResolved) {
		t.Fatalf("the second answer: %v, want already_resolved", err)
	}
	message := askMessageState(t, s, f, item)
	if message.AnswerState != "resolved" || message.AnswerAuthorName != "owner" || message.AnswerMessageNo != first.No || plainAnswerText(message.AnswerBody) != "A" {
		t.Fatalf("the others see: state %q by %q no %d body %q", message.AnswerState, message.AnswerAuthorName, message.AnswerMessageNo, message.AnswerBody)
	}
	if items, err := s.InboxForUser(ctx, "usr_second"); err != nil || len(items) != 0 {
		t.Fatalf("the card stays in the second person's Inbox: %+v %v", items, err)
	}
}

// Rule 5: a withdrawn ask leaves the Inbox and the message says it was withdrawn, with the reason; no answer is possible afterwards.
func TestAWithdrawnAskLeavesTheInboxAndRefusesAnswers(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	item := askForSupersession(t, s, f)
	if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "the person's reply was the decision"); err != nil {
		t.Fatal(err)
	}
	if items, err := s.InboxForUser(ctx, "usr_answers"); err != nil || len(items) != 0 {
		t.Fatalf("a withdrawn ask is still in the Inbox: %+v %v", items, err)
	}
	if message := askMessageState(t, s, f, item); message.AnswerState != "withdrawn" || message.AnswerWithdrawReason != "the person's reply was the decision" {
		t.Fatalf("the ask message: state %q reason %q", message.AnswerState, message.AnswerWithdrawReason)
	}
	if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "late", "A", 1); !errors.Is(err, ErrAlreadyWithdrawn) {
		t.Fatalf("answering a withdrawn ask: %v, want already_withdrawn", err)
	}
}

// Rule 6: when the agent asks again, the old ask is replaced: it leaves the Inbox and its message says so.
func TestARepeatedQuestionReplacesTheOldOne(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	old := askForSupersession(t, s, f)
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "Which one, again?", AskJSON: `{"kind":"question","text":"Which?","options":["A","B","C"]}`}); err != nil {
		t.Fatal(err)
	}
	if state, _, by := inboxState(t, s, old.ID); state != "superseded" || by != f.agent.ID {
		t.Fatalf("the old ask is %q by %q, want superseded by the asking agent", state, by)
	}
	if message := askMessageState(t, s, f, old); message.AnswerState != "superseded" {
		t.Fatalf("the old ask message says %q, want superseded", message.AnswerState)
	}
	for _, item := range func() []InboxEntry { items, _ := s.InboxForUser(ctx, "usr_answers"); return items }() {
		if item.ID == old.ID {
			t.Fatal("the replaced ask is still listed as an open Inbox card")
		}
	}
}
