package store

import (
	"context"
	"errors"
	"testing"
)

// A routine notice (the one a compaction posts in every open room of an agent, DMs included) never counts as unread, so it
// must not move a chat in the offers list either: the chat's activity stays at its newest message that counts as unread.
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
