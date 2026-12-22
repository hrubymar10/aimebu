package store

import (
	"context"
	"errors"
	"testing"
)

// A routine notice (the one a compaction posts in every open room of an agent, DMs included) never counts as unread, so it
// must not move a chat in the offers list either: the chat's activity stays at its newest message a person or agent wrote.
func TestAgentDMOfferOrderIgnoresRoutineNotice(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	newer := f.open(t, f.lead1, f.worker2)
	older := f.open(t, f.worker2, f.lead2)
	for _, spec := range []struct {
		roomID string
		at     string
	}{{newer.ID, "2026-01-05T00:00:00.000Z"}, {older.ID, "2026-01-02T00:00:00.000Z"}} {
		if _, err := f.s.InsertMessage(ctx, Message{RoomID: spec.roomID, AuthorKind: "user", AuthorID: f.bob, Body: "said something"}); err != nil {
			t.Fatal(err)
		}
		// Everything the chat holds sits at its real message's time.
		if _, err := f.s.db.Exec(`UPDATE message SET created_at=? WHERE room_id=?`, spec.at, spec.roomID); err != nil {
			t.Fatal(err)
		}
	}
	offers := func() []AgentDMOffer {
		got, err := f.s.AgentDMOffers(ctx, f.bob)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := offers()
	if len(before) != 2 || before[0].ID != newer.ID || before[1].ID != older.ID {
		t.Fatalf("the offers start newest first: %+v", before)
	}
	// The agent's compaction posts its notice in every open room it is in, both chats here.
	if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.postAgentContextNotice(f.worker2.ID, "compacted") }); err != nil {
		t.Fatal(err)
	}
	after := offers()
	if len(after) != 2 || after[0].ID != newer.ID || after[1].ID != older.ID {
		t.Fatalf("the routine notice moved a chat: %+v", after)
	}
	if after[1].LastActivityAt != "2026-01-02T00:00:00.000Z" {
		t.Fatalf("the routine notice moved the chat's activity to %q", after[1].LastActivityAt)
	}
}

func TestAgentDMClosedChatIsNeitherOfferedNorJoinable(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	room := f.open(t, f.lead1, f.worker2)
	offers, err := f.s.AgentDMOffers(ctx, f.bob)
	if err != nil || len(offers) != 1 || offers[0].ID != room.ID {
		t.Fatalf("an open chat: %+v err=%v", offers, err)
	}
	f.join(t, room.ID, f.alice)
	if _, err := f.s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	if offers, err := f.s.AgentDMOffers(ctx, f.bob); err != nil || len(offers) != 0 {
		t.Fatalf("a closed chat is offered: %+v err=%v", offers, err)
	}
	if err := f.s.JoinAgentDM(ctx, f.bob, room.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a closed chat was joined: %v", err)
	}
	// Someone who was in it keeps reading what was said.
	if err := f.s.UserRoomAccess(ctx, f.alice, room.ID); err != nil {
		t.Fatalf("a member lost a closed chat: %v", err)
	}
	if rooms, err := f.s.AgentDMsForUser(ctx, f.alice); err != nil || len(rooms) != 1 {
		t.Fatalf("a member's list: %+v err=%v", rooms, err)
	}
}

// A server-written system notice that is not routine (an operational alert, a recovery handoff, a scheduled-note line)
// never counts as unread, and it must not move a chat in the offers list either: the chat's activity stays at its newest
// message a person or agent wrote, and a real agent message does move it and counts as unread.
func TestAgentDMOfferOrderIgnoresSystemNotice(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	newer := f.open(t, f.lead1, f.worker2)
	older := f.open(t, f.worker2, f.lead2)
	for _, spec := range []struct {
		roomID string
		at     string
	}{{newer.ID, "2026-01-05T00:00:00.000Z"}, {older.ID, "2026-01-02T00:00:00.000Z"}} {
		if _, err := f.s.InsertMessage(ctx, Message{RoomID: spec.roomID, AuthorKind: "user", AuthorID: f.bob, Body: "said something"}); err != nil {
			t.Fatal(err)
		}
		// Everything the chat holds sits at its real message's time.
		if _, err := f.s.db.Exec(`UPDATE message SET created_at=? WHERE room_id=?`, spec.at, spec.roomID); err != nil {
			t.Fatal(err)
		}
	}
	offers := func() []AgentDMOffer {
		got, err := f.s.AgentDMOffers(ctx, f.bob)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	before := offers()
	if len(before) != 2 || before[0].ID != newer.ID || before[1].ID != older.ID {
		t.Fatalf("the offers start newest first: %+v", before)
	}
	// A non-routine system notice (the disk-space line is one) lands in the older chat.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: older.ID, AuthorKind: "system", AuthorID: "system", Body: "Volume / is low on space"}); err != nil {
		t.Fatal(err)
	}
	after := offers()
	if len(after) != 2 || after[0].ID != newer.ID || after[1].ID != older.ID {
		t.Fatalf("the system notice moved a chat: %+v", after)
	}
	if after[1].LastActivityAt != "2026-01-02T00:00:00.000Z" {
		t.Fatalf("the system notice moved the chat's activity to %q", after[1].LastActivityAt)
	}
	// A real message from an agent advances the chat's activity and moves it up the offers list.
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: older.ID, AuthorKind: "agent", AuthorID: f.worker2.ID, Body: "answered"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE message SET created_at='2026-01-07T00:00:00.000Z' WHERE room_id=? AND body='answered'`, older.ID); err != nil {
		t.Fatal(err)
	}
	moved := offers()
	if len(moved) != 2 || moved[0].ID != older.ID || moved[1].ID != newer.ID {
		t.Fatalf("the agent reply did not move the chat: %+v", moved)
	}
	if moved[0].LastActivityAt != "2026-01-07T00:00:00.000Z" {
		t.Fatalf("the agent reply did not advance the chat's activity: %q", moved[0].LastActivityAt)
	}
	// A member's own list keeps the chat's activity and counts only the agent reply as unread, not the system alert.
	// Joining first would drop the chat from the offers, so this comes last.
	f.join(t, older.ID, f.bob)
	joined, err := f.s.AgentDMsForUser(ctx, f.bob)
	if err != nil || len(joined) != 1 || joined[0].ID != older.ID {
		t.Fatalf("the joined chat: %+v err=%v", joined, err)
	}
	if joined[0].LastActivityAt != "2026-01-07T00:00:00.000Z" {
		t.Fatalf("the joined chat's activity is %q", joined[0].LastActivityAt)
	}
	if joined[0].UnreadCount != 1 {
		t.Fatalf("unread should be only the agent reply, not the system notice (%+v)", joined[0])
	}
}
