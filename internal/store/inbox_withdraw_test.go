package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	if err != nil || len(messages) != 3 || messages[2].AuthorKind != "system" || messages[2].Body != "@worker withdrew a question" || strings.Contains(messages[2].Body, item.ID) {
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
	if _, err := s.db.Exec(`UPDATE inbox_item SET resolved_by='system' WHERE id=?`, item.ID); err != nil {
		t.Fatal(err)
	}
	if messages, err := s.ListMessagesAfter(ctx, f.room.ID, 0); err != nil || len(messages) < 2 || messages[1].AnswerWithdrawAuthorName != "" {
		t.Fatalf("system withdrawal attributed to ask author: messages=%+v err=%v", messages, err)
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

func TestAgentCannotWithdrawBoundaryApprovalAsAsk(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	var itemID string
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		itemID, err = tx.createBoundaryPending(f.project.ID, f.room.ID, f.agent.ID,
			f.agent.MachineID, "/remote/project", "spawn", "agent", f.agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawAgentAsk(ctx, itemID, f.agent.ID, "no longer needed"); err != ErrForbidden {
		t.Fatalf("boundary approval withdrawal: %v", err)
	}
	var itemState, boundaryState string
	if err := s.db.QueryRow(`SELECT i.state,b.state FROM inbox_item i JOIN boundary_pending b ON b.inbox_id=i.id
		WHERE i.id=?`, itemID).Scan(&itemState, &boundaryState); err != nil {
		t.Fatal(err)
	}
	if itemState != "open" || boundaryState != "open" {
		t.Fatalf("boundary approval states: inbox=%q boundary=%q", itemState, boundaryState)
	}
}

// attentionCardFor gives the fixture agent an open attention card (needs_attention, proposed answers, no ask object) in the fixture room,
// written through the real answer path, and returns its inbox item.
func attentionCardFor(t *testing.T, s *Store, f executionFixture) InboxEntry {
	t.Helper()
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"Card question","needs_attention":true,"proposed_answers":["yes","no"]}]}`, f.room.ID)
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" {
		t.Fatalf("card receipt=%+v err=%v", receipt, err)
	}
	items, err := s.InboxForUser(context.Background(), "usr_answers")
	if err != nil || len(items) != 1 {
		t.Fatalf("open card=%+v err=%v", items, err)
	}
	return items[0]
}

func TestAgentWithdrawsOwnAttentionCardByNo(t *testing.T) {
	s, f := answerFixture(t, false)
	item := attentionCardFor(t, s, f)
	ctx := context.Background()
	var no int64
	if err := s.db.QueryRow(`SELECT m.no FROM inbox_item i JOIN message m ON m.id=i.message_id WHERE i.id=?`, item.ID).Scan(&no); err != nil {
		t.Fatal(err)
	}
	peer, err := s.CreateAgent(ctx, Agent{Slug: "peer", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_answers"})
	if err != nil {
		t.Fatal(err)
	}
	// The author may withdraw by message number; another agent's number is unreachable (not found among its own items).
	if err := s.WithdrawAgentAskByNo(ctx, no, peer.ID, "not mine"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("peer by no: %v", err)
	}
	if err := s.WithdrawAgentAskByNo(ctx, no, f.agent.ID, "moot, decided elsewhere"); err != nil {
		t.Fatalf("by no: %v", err)
	}
	state, _, by := inboxState(t, s, item.ID)
	if state != "withdrawn" || by != f.agent.ID {
		t.Fatalf("state=%q by=%q", state, by)
	}
	if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "answer-after-withdraw", "yes", int(item.Rev)+1); err != ErrAlreadyWithdrawn {
		t.Fatalf("answer after card withdrawal: %v", err)
	}
	if err := s.WithdrawAgentAskByNo(ctx, no, f.agent.ID, "again"); err == nil {
		t.Fatal("second withdraw by no succeeded")
	}
}

func TestAgentWithdrawsAttentionCardByItemID(t *testing.T) {
	s, f := answerFixture(t, false)
	item := attentionCardFor(t, s, f)
	ctx := context.Background()
	if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "moot, decided elsewhere"); err != nil {
		t.Fatalf("card by item id: %v", err)
	}
	state, _, _ := inboxState(t, s, item.ID)
	if state != "withdrawn" {
		t.Fatalf("state=%q", state)
	}
}

func TestAgentCannotWithdrawSettledCardByNo(t *testing.T) {
	s, f := answerFixture(t, false)
	item := attentionCardFor(t, s, f)
	ctx := context.Background()
	if _, _, err := s.AnswerInbox(ctx, item.ID, "usr_answers", "answered", "yes", int(item.Rev)); err != nil {
		t.Fatal(err)
	}
	var no int64
	if err := s.db.QueryRow(`SELECT m.no FROM inbox_item i JOIN message m ON m.id=i.message_id WHERE i.id=?`, item.ID).Scan(&no); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawAgentAskByNo(ctx, no, f.agent.ID, "late"); err == nil {
		t.Fatal("settled card withdrawn by no")
	}
	if err := s.WithdrawAgentAsk(ctx, item.ID, f.agent.ID, "late"); err != ErrAlreadyResolved {
		t.Fatalf("settled card by item id: %v", err)
	}
}

func TestWithdrawByNoUnknownAndInvalid(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if err := s.WithdrawAgentAskByNo(ctx, 424242, f.agent.ID, "no such card"); err == nil || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unknown no: %v", err)
	}
	item := attentionCardFor(t, s, f)
	for _, reason := range []string{"", "  ", strings.Repeat("x", 501)} {
		if err := s.WithdrawAgentAskByNo(ctx, 1, f.agent.ID, reason); err != ErrInvalidAskReason {
			t.Fatalf("reason %q: %v", reason, err)
		}
	}
	var no int64
	if err := s.db.QueryRow(`SELECT m.no FROM inbox_item i JOIN message m ON m.id=i.message_id WHERE i.id=?`, item.ID).Scan(&no); err != nil {
		t.Fatal(err)
	}
	if err := s.WithdrawAgentAskByNo(ctx, 0, f.agent.ID, "zero"); err == nil {
		t.Fatal("no=0 withdrew something")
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
