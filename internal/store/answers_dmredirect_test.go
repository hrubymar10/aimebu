package store

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// dmRedirectFixture turns the answer fixture's task-room turn into one woken in the private chat between the person usr_answers and the
// worker, with a waking message by that person stored in the chat and tied to the turn.
type dmRedirectFixture struct {
	s      *Store
	f      executionFixture
	dm     Room
	waking Message
}

func newDMRedirectFixture(t *testing.T, wakingBody string) dmRedirectFixture {
	t.Helper()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	dm, err := s.OpenDM(ctx, "usr_answers", f.agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "user", "usr_answers"); err != nil {
		t.Fatal(err)
	}
	waking, err := s.InsertMessage(ctx, Message{RoomID: dm.ID, AuthorKind: "user", AuthorID: "usr_answers", Body: wakingBody})
	if err != nil {
		t.Fatal(err)
	}
	// A person's plain message in their DM wakes the agent at once (queueMessageWakes), so the note already exists; tie it to the turn.
	note, err := s.NoteForAgentMessage(ctx, f.agent.ID, waking.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, f.turn.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET room_id=? WHERE id=?`, dm.ID, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	return dmRedirectFixture{s: s, f: f, dm: dm, waking: waking}
}

// The person's waking message names a room with a live #room_<id> reference and both are members: the turn may also post there.
func TestPersonDMReplyFollowsLiveRoomReference(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "no pointer")
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "please also report in #"+d.f.room.ID, d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, d.f.room.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 1 || len(receipt.HeldMessages) != 0 {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), d.f.room.ID, 0)
	if err != nil || len(messages) != 2 || messages[1].Body != "reporting as asked" {
		t.Fatalf("task room messages=%+v err=%v", messages, err)
	}
}

// A reference inside a code span is not live prose: it grants nothing.
func TestPersonDMReplyIgnoresRoomReferenceInCodeSpan(t *testing.T) {
	t.Parallel()
	d0 := newDMRedirectFixture(t, "no pointer")
	d := newDMRedirectFixture(t, "the id `#"+d0.f.room.ID+"` is not a pointer")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, d.f.room.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), d.f.room.ID, 0)
	if err != nil || len(messages) != 1 {
		t.Fatalf("task room messages=%+v err=%v", messages, err)
	}
}

// Without a live reference in the person's waking message the reply stays in the chat.
func TestPersonDMReplyWithoutRoomReferenceIsRefused(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "no pointer in here")
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, d.f.room.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if !strings.Contains(receipt.Error, "must stay in that chat") {
		t.Fatalf("refusal text=%q", receipt.Error)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), d.f.room.ID, 0)
	if err != nil || len(messages) != 1 {
		t.Fatalf("task room messages=%+v err=%v", messages, err)
	}
}

// A reference to a room the person is not a member of grants nothing even though the agent is a member.
func TestPersonDMReplyWhenPersonIsNotAMemberIsRefused(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "")
	ctx := context.Background()
	task, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "members only", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.s.AddMember(ctx, task.ID, "agent", d.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "go to #"+task.ID, d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, task.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), task.ID, 0)
	if err != nil || len(messages) != 0 {
		t.Fatalf("task room messages=%+v err=%v", messages, err)
	}
}

// A reference to a room of another project is refused by the ordinary project rule even when the person is a member there.
func TestPersonDMReplyReferenceToAnotherProjectIsRefused(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "")
	other := otherProjectRoom(t, d.s)
	if err := d.s.AddMember(context.Background(), other.ID, "user", "usr_answers"); err != nil {
		t.Fatal(err)
	}
	if err := d.s.AddMember(context.Background(), other.ID, "agent", d.f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "go to #"+other.ID, d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, other.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	// The footing check is the redirect's own: a person with a seat in a room of another project but no membership there is refused at
	// the redirect, with its not-a-member text, before the ordinary project rule is reached.
	if !strings.Contains(receipt.Error, "not a member of that room") {
		t.Fatalf("refusal text=%q", receipt.Error)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), other.ID, 0)
	if err != nil || len(messages) != 0 {
		t.Fatalf("other room messages=%+v err=%v", messages, err)
	}
}

// The person's membership alone is not enough: the agent must be a member of the referenced room too, and keeps the ordinary refusal text.
func TestPersonDMReplyWhenAgentIsNotAMemberIsRefused(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "")
	ctx := context.Background()
	task, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "no agent seat", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.s.AddMember(ctx, task.ID, "user", "usr_answers"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "go to #"+task.ID, d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, task.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	if !strings.Contains(receipt.Error, "The agent is not a member of this room.") || strings.Contains(receipt.Error, "person") {
		t.Fatalf("refusal text=%q", receipt.Error)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), task.ID, 0)
	if err != nil || len(messages) != 0 {
		t.Fatalf("task room messages=%+v err=%v", messages, err)
	}
}

// A mixed reply delivers both halves: the chat keeps its part, the referenced room receives the other.
func TestPersonDMReplyCanSpanChatAndReferencedRoom(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "no pointer")
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "report in #"+d.f.room.ID+" please", d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"noted here"},{"room":%q,"body":"reporting as asked"}]}`, d.dm.ID, d.f.room.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "committed" || len(receipt.MessageIDs) != 2 || len(receipt.HeldMessages) != 0 {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	chat, err := d.s.ListMessagesAfter(context.Background(), d.dm.ID, 0)
	if err != nil || len(chat) != 2 || chat[1].Body != "noted here" {
		t.Fatalf("chat messages=%+v err=%v", chat, err)
	}
	room, err := d.s.ListMessagesAfter(context.Background(), d.f.room.ID, 0)
	if err != nil || len(room) != 2 || room[1].Body != "reporting as asked" {
		t.Fatalf("task room messages=%+v err=%v", room, err)
	}
}

// A turn woken in a chat between agents keeps its own rule: the reference allowance is about chats with a person.
func TestAgentChatReplyStillNeedsItsOwnTurnRoom(t *testing.T) {
	t.Parallel()
	d := newDMReplyFixture(t)
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"into a chat I am not in"}]}`, d.other.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
}

// The room seat alone does not carry the redirect: a person removed from the room's project between the waking message and the answer
// has no footing left, so the reply is held like any not-a-member refusal.
func TestPersonDMReplyAfterMembershipRemovedIsRefused(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "")
	if _, err := d.s.db.Exec(`DELETE FROM membership WHERE project_id=? AND user_id='usr_answers'`, d.f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "go to #"+d.f.room.ID, d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, d.f.room.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), d.f.room.ID, 0)
	if err != nil || len(messages) != 1 {
		t.Fatalf("task room messages=%+v err=%v, want only the waking message", messages, err)
	}
}

// A deactivated account has no footing either, seat or not.
func TestPersonDMReplyWhenPersonIsDisabledIsRefused(t *testing.T) {
	t.Parallel()
	d := newDMRedirectFixture(t, "")
	if _, err := d.s.db.Exec(`UPDATE user SET disabled_at='2026-11-28T00:00:00.000000000Z' WHERE id='usr_answers'`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "go to #"+d.f.room.ID, d.waking.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"reporting as asked"}]}`, d.f.room.ID)
	receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
		t.Fatalf("receipt=%+v err=%v", receipt, err)
	}
	messages, err := d.s.ListMessagesAfter(context.Background(), d.f.room.ID, 0)
	if err != nil || len(messages) != 1 {
		t.Fatalf("task room messages=%+v err=%v, want only the waking message", messages, err)
	}
}
