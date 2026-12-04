package store

import (
	"context"
	"strings"
	"sync"
	"testing"
)

func TestAgentWithdrawsOnlyOwnOpenAsk(t *testing.T) {
	s, f := answerFixture(t, false)
	item := askForSupersession(t, s, f)
	ctx := context.Background()
	peer, err := s.CreateAgent(ctx, Agent{Slug: "peer", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawAgentAsk(ctx, item.ID, peer.ID, "answered elsewhere"); err != ErrForbidden {
		t.Fatalf("peer: %v", err)
	}
	for _, reason := range []string{"", "  ", strings.Repeat("x", 501)} {
		if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, reason); err != ErrInvalidAskReason {
			t.Fatalf("reason %q: %v", reason, err)
		}
	}
	if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "answered by peer in #123"); err != nil {
		t.Fatal(err)
	}
	state, _, by := inboxState(t, s, item.ID)
	if state != "withdrawn" || by != f.agent.ID {
		t.Fatalf("state=%q by=%q", state, by)
	}
	items, err := s.InboxForUser(ctx, "usr_answers")
	if err != nil || len(items) != 0 {
		t.Fatalf("inbox=%+v err=%v", items, err)
	}
	if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "answer-after-withdraw", "A", int(item.Rev)+1); err != ErrAlreadyWithdrawn {
		t.Fatalf("answer after withdrawal: %v", err)
	}
	if messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0); err != nil || len(messages) < 2 || messages[1].AnswerWithdrawReason != "answered by peer in #123" {
		t.Fatalf("ask reason in chat=%+v err=%v", messages, err)
	}
	var eventReason string
	if err := s.db.QueryRow(`SELECT json_extract(payload_json,'$.reason') FROM event WHERE kind='inbox_item_resolved'
		AND json_extract(payload_json,'$.inbox_item_id')=?`, item.ID).Scan(&eventReason); err != nil || eventReason != "answered by peer in #123" {
		t.Fatalf("resolved event reason=%q err=%v", eventReason, err)
	}
	messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0)
	if err != nil || len(messages) != 3 || messages[2].AuthorKind != "system" || !strings.Contains(messages[2].Body, "answered by peer in #123") {
		t.Fatalf("notice=%+v err=%v", messages, err)
	}
	var storedNotice string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE id=?`, messages[2].ID).Scan(&storedNotice); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(storedNotice, "agt_") || !strings.Contains(storedNotice, f.agent.Slug) {
		t.Fatalf("stored notice should name the agent by slug: %q", storedNotice)
	}
	if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "again"); err != ErrAlreadyWithdrawn {
		t.Fatalf("again: %v", err)
	}
}

func TestAgentCannotWithdrawAnsweredAsk(t *testing.T) {
	s, f := answerFixture(t, false)
	item := askForSupersession(t, s, f)
	if _, _, err := s.AnswerInbox(context.Background(), item.ID, "usr_answers", "answer-first", "A", int(item.Rev)); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawAgentAsk(context.Background(), item.ID, f.agent.ID, "answered elsewhere"); err != ErrAlreadyResolved {
		t.Fatalf("answered: %v", err)
	}
}

func TestAnswerAndAuthorWithdrawFirstCommitWins(t *testing.T) {
	s, f := answerFixture(t, false)
	item := askForSupersession(t, s, f)
	ctx := context.Background()
	start := make(chan struct{})
	var wg sync.WaitGroup
	var answerErr, withdrawErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		_, _, answerErr = s.AnswerInbox(ctx, item.ID, "usr_answers", "race-answer", "A", int(item.Rev))
	}()
	go func() {
		defer wg.Done()
		<-start
		withdrawErr = s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "answered in another room")
	}()
	close(start)
	wg.Wait()
	if !(answerErr == nil && withdrawErr == ErrAlreadyResolved || withdrawErr == nil && answerErr == ErrAlreadyWithdrawn) {
		t.Fatalf("answer=%v withdraw=%v", answerErr, withdrawErr)
	}
	state, _, _ := inboxState(t, s, item.ID)
	if state != "resolved" && state != "withdrawn" {
		t.Fatalf("state=%q", state)
	}
}
