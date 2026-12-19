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

const (
	dmRedirectHeldOpeningText = "Your previous reply was held: none of the messages were sent. You tried to post in another room from a private chat with a person. Reply in this chat instead, or ask the person to name an accessible room with #room and send the answer again."
	dmRedirectNoReferenceHint = "The person must name that room with #room in their message before you may post there."
	dmRedirectNotMemberHint   = "The person who woke this turn cannot enter that room."
	dmRedirectPersonLine      = "An agent reply was held because it was addressed to another room, not this chat; nothing was posted there. Ask the agent to reply here, or name an accessible room with #room in your next message."
)

// dmRedirectHeldParts returns the agent-only redirect note and the public neutral line in a person's chat, and counts every system
// line with the held-reply prefix.
func dmRedirectHeldParts(t *testing.T, s *Store, roomID string) (note, line Message, heldNotes int) {
	t.Helper()
	messages, err := s.ListMessagesAfter(context.Background(), roomID, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundNote, foundLine := false, false
	for _, m := range messages {
		if m.AuthorKind != "system" {
			continue
		}
		if strings.HasPrefix(m.Body, heldReplyNotePrefix) {
			heldNotes++
			if strings.HasPrefix(m.Body, dmRedirectHeldOpeningText) {
				note, foundNote = m, true
			}
		}
		if m.Body == dmRedirectPersonLine {
			line, foundLine = m, true
		}
	}
	if !foundNote || !foundLine {
		t.Fatalf("redirect note=%v line=%v in %+v", foundNote, foundLine, messages)
	}
	return note, line, heldNotes
}

func dmRedirectCards(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='delivery_failed'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A reply held whole by the private-chat redirect gate tells the agent how to reply here and gives the person one neutral system
// line: no Inbox card, no reply text, no room title, no refused insert, and a replay or second write adds nothing.
func TestPersonDMRedirectHoldNotesAgentAndTellsPersonWithoutCard(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		personMember bool
		detail       string
		hint         string
	}{
		{"no room reference", true, personDMRedirectDetailNoReference, dmRedirectNoReferenceHint},
		{"person not a member", false, personDMRedirectDetailNotMember, dmRedirectNotMemberHint},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDMRedirectFixture(t, "")
			ctx := context.Background()
			target, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "Confidential Target", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.s.AddMember(ctx, target.ID, "agent", d.f.agent.ID); err != nil {
				t.Fatal(err)
			}
			if tc.personMember {
				if err := d.s.AddMember(ctx, target.ID, "user", "usr_answers"); err != nil {
					t.Fatal(err)
				}
			} else {
				if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "go to #"+target.ID, d.waking.ID); err != nil {
					t.Fatal(err)
				}
			}
			body := "private draft that must never be copied"
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":%q}]}`, target.ID, body)
			receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
			if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" || receipt.Error != tc.detail {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
			if got, _ := d.s.ListMessagesAfter(ctx, target.ID, 0); len(got) != 0 {
				t.Fatalf("refused reply reached the target room: %+v", got)
			}
			note, line, heldNotes := dmRedirectHeldParts(t, d.s, d.dm.ID)
			if heldNotes != 1 {
				t.Fatalf("held notes=%d, want 1", heldNotes)
			}
			if !strings.HasPrefix(note.Body, dmRedirectHeldOpeningText) || !strings.Contains(note.Body, fmt.Sprintf("- message 1 (%s)", target.ID)) || !strings.Contains(note.Body, tc.hint) {
				t.Fatalf("agent note=%q", note.Body)
			}
			if strings.Contains(note.Body, body) || strings.Contains(note.Body, "Confidential Target") || strings.Contains(note.Body, "not_member") ||
				strings.Contains(note.Body, personDMRedirectDetailNoReference) || strings.Contains(note.Body, personDMRedirectDetailNotMember) {
				t.Fatalf("agent note leaked reply, title or raw reason: %q", note.Body)
			}
			if line.Body != dmRedirectPersonLine || line.TargetsJSON != "[]" || strings.Contains(line.Body, body) || strings.Contains(line.Body, "Confidential Target") {
				t.Fatalf("neutral line=%+v", line)
			}
			if cards := dmRedirectCards(t, d.s); cards != 0 {
				t.Fatalf("delivery_failed cards=%d, want 0", cards)
			}
			if got := openInboxKinds(t, d.s, "usr_answers"); len(got) != 0 {
				t.Fatalf("person Inbox=%v, want empty", got)
			}
			if _, err := d.s.NoteForAgentMessage(ctx, d.f.agent.ID, note.ID); err != nil {
				t.Fatalf("agent was not woken by the redirect note: %v", err)
			}
			var leaked int
			if err := d.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE instr(body, ?)>0 OR instr(body, ?)>0`, body, "Confidential Target").Scan(&leaked); err != nil || leaked != 0 {
				t.Fatalf("leaked messages=%d err=%v", leaked, err)
			}
			// A replay returns the stored receipt and writes neither a second note nor a second neutral line.
			if again, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw); err != nil || again.Result != "held" || again.Error != receipt.Error {
				t.Fatalf("replay=%+v err=%v", again, err)
			}
			if _, _, heldNotes = dmRedirectHeldParts(t, d.s, d.dm.ID); heldNotes != 1 {
				t.Fatalf("held notes after replay=%d, want 1", heldNotes)
			}
			neutral := 0
			for _, m := range mustMessages(t, d.s, d.dm.ID) {
				if m.Body == dmRedirectPersonLine {
					neutral++
				}
			}
			if neutral != 1 {
				t.Fatalf("neutral lines=%d, want 1", neutral)
			}
		})
	}
}

func mustMessages(t *testing.T, s *Store, roomID string) []Message {
	t.Helper()
	messages, err := s.ListMessagesAfter(context.Background(), roomID, 0)
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

// When the agent-only note cannot be written (revoked, closed chat, or a turn already woken by a held-reply note), the redirect
// hold still raises no card and writes no loop; an open chat still gets its own one neutral line for the turn.
func TestPersonDMRedirectHoldFallbackStaysNeutralWithoutCard(t *testing.T) {
	t.Parallel()
	t.Run("revoked agent", func(t *testing.T) {
		t.Parallel()
		d := newDMRedirectFixture(t, "no pointer")
		ctx := context.Background()
		before, err := d.s.ListMessagesAfter(ctx, d.f.room.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.s.db.Exec(`UPDATE agent SET revoked_at=? WHERE id=?`, timestamp(), d.f.agent.ID); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"private draft"}]}`, d.f.room.ID)
		receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		neutral := 0
		for _, m := range mustMessages(t, d.s, d.dm.ID) {
			if strings.HasPrefix(m.Body, heldReplyNotePrefix) {
				t.Fatalf("revoked agent got a held note: %q", m.Body)
			}
			if m.Body == dmRedirectPersonLine {
				neutral++
			}
		}
		if neutral != 1 || dmRedirectCards(t, d.s) != 0 {
			t.Fatalf("neutral lines=%d cards=%d, want 1 and 0", neutral, dmRedirectCards(t, d.s))
		}
		after, err := d.s.ListMessagesAfter(ctx, d.f.room.ID, 0)
		if err != nil || len(after) != len(before) {
			t.Fatalf("target room messages before=%d after=%d err=%v", len(before), len(after), err)
		}
	})
	t.Run("closed chat", func(t *testing.T) {
		t.Parallel()
		d := newDMRedirectFixture(t, "no pointer")
		if _, err := d.s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, d.dm.ID); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"private draft"}]}`, d.f.room.ID)
		receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		for _, m := range mustMessages(t, d.s, d.dm.ID) {
			if strings.HasPrefix(m.Body, heldReplyNotePrefix) || m.Body == dmRedirectPersonLine {
				t.Fatalf("closed chat got a redirect line: %q", m.Body)
			}
		}
		if cards := dmRedirectCards(t, d.s); cards != 0 {
			t.Fatalf("delivery_failed cards=%d, want 0", cards)
		}
	})
	t.Run("turn already woken", func(t *testing.T) {
		t.Parallel()
		d := newDMRedirectFixture(t, "no pointer")
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"private draft"}]}`, d.f.room.ID)
		if receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw); err != nil || receipt.Result != "held" {
			t.Fatalf("first receipt=%+v err=%v", receipt, err)
		}
		note, _, _ := dmRedirectHeldParts(t, d.s, d.dm.ID)
		second := nextNormalTurn(t, d.s, d.f, d.f.turn, note.ID)
		if _, err := d.s.db.Exec(`UPDATE turn SET room_id=? WHERE id=?`, d.dm.ID, second.ID); err != nil {
			t.Fatal(err)
		}
		if receipt, err := applyCandidate(t, d.s, second, d.f.agent.ID, 0, raw); err != nil || receipt.Result != "held" || receipt.HeldReason != "not_member" {
			t.Fatalf("second receipt=%+v err=%v", receipt, err)
		}
		_, _, heldNotes := dmRedirectHeldParts(t, d.s, d.dm.ID)
		if heldNotes != 1 {
			t.Fatalf("held notes=%d, want only the first", heldNotes)
		}
		neutral := 0
		for _, m := range mustMessages(t, d.s, d.dm.ID) {
			if m.Body == dmRedirectPersonLine {
				neutral++
			}
		}
		if neutral != 2 || dmRedirectCards(t, d.s) != 0 {
			t.Fatalf("neutral lines=%d cards=%d, want one per turn and no card", neutral, dmRedirectCards(t, d.s))
		}
	})
}

// Mixed refusal classes and ordinary target failures in a person's chat still raise the delivery-failure card, with no redirect
// note or neutral line; only a whole hold made solely by the person-DM redirect gate takes the neutral path.
func TestPersonDMRedirectMixedAndOrdinaryHoldsStillRaiseCard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, d dmRedirectFixture) (string, string)
	}{
		{"mixed gate and ordinary membership", func(t *testing.T, d dmRedirectFixture) (string, string) {
			ctx := context.Background()
			a, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "A", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range []string{"agent", "user"} {
				if err := d.s.AddMember(ctx, a.ID, member, map[string]string{"agent": d.f.agent.ID, "user": "usr_answers"}[member]); err != nil {
					t.Fatal(err)
				}
			}
			b, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "B", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			if err := d.s.AddMember(ctx, b.ID, "user", "usr_answers"); err != nil {
				t.Fatal(err)
			}
			return a.ID, b.ID
		}},
		{"mixed gate and closed room", func(t *testing.T, d dmRedirectFixture) (string, string) {
			ctx := context.Background()
			a, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "A", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range []string{"agent", "user"} {
				if err := d.s.AddMember(ctx, a.ID, member, map[string]string{"agent": d.f.agent.ID, "user": "usr_answers"}[member]); err != nil {
					t.Fatal(err)
				}
			}
			b, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "B", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range []string{"agent", "user"} {
				if err := d.s.AddMember(ctx, b.ID, member, map[string]string{"agent": d.f.agent.ID, "user": "usr_answers"}[member]); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := d.s.db.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, b.ID); err != nil {
				t.Fatal(err)
			}
			return a.ID, b.ID
		}},
		{"mixed gate and outside project", func(t *testing.T, d dmRedirectFixture) (string, string) {
			ctx := context.Background()
			a, err := d.s.CreateRoom(ctx, Room{ProjectID: d.f.project.ID, Kind: "task", Title: "A", CreatedBy: "usr_test"})
			if err != nil {
				t.Fatal(err)
			}
			for _, member := range []string{"agent", "user"} {
				if err := d.s.AddMember(ctx, a.ID, member, map[string]string{"agent": d.f.agent.ID, "user": "usr_answers"}[member]); err != nil {
					t.Fatal(err)
				}
			}
			b := otherProjectRoom(t, d.s)
			if _, err := d.s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?, 'owner')`, b.ProjectID, "usr_answers"); err != nil {
				t.Fatal(err)
			}
			if err := d.s.AddMember(ctx, b.ID, "user", "usr_answers"); err != nil {
				t.Fatal(err)
			}
			if err := d.s.AddMember(ctx, b.ID, "agent", d.f.agent.ID); err != nil {
				t.Fatal(err)
			}
			return a.ID, b.ID
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDMRedirectFixture(t, "")
			a, b := tc.setup(t, d)
			if _, err := d.s.db.Exec(`UPDATE message SET body=? WHERE id=?`, "also see #"+b, d.waking.ID); err != nil {
				t.Fatal(err)
			}
			raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"one"},{"room":%q,"body":"two"}]}`, a, b)
			receipt, err := applyCandidate(t, d.s, d.f.turn, d.f.agent.ID, 0, raw)
			if err != nil || receipt.Result != "held" {
				t.Fatalf("receipt=%+v err=%v", receipt, err)
			}
			if cards := dmRedirectCards(t, d.s); cards != 1 {
				t.Fatalf("delivery_failed cards=%d, want 1", cards)
			}
			for _, m := range mustMessages(t, d.s, d.dm.ID) {
				if strings.HasPrefix(m.Body, heldReplyNotePrefix) || m.Body == dmRedirectPersonLine {
					t.Fatalf("mixed hold took the neutral path: %q", m.Body)
				}
			}
			if got := openInboxKinds(t, d.s, "usr_answers"); strings.Join(got, ",") != "delivery_failed" {
				t.Fatalf("person Inbox=%v, want delivery_failed", got)
			}
			for _, roomID := range []string{a, b} {
				if got := mustMessages(t, d.s, roomID); len(got) != 0 {
					t.Fatalf("mixed hold posted into %s: %+v", roomID, got)
				}
			}
		})
	}
}
