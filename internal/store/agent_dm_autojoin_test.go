package store

import (
	"context"
	"testing"
	"time"
)

func (f dmFixture) setAutoJoin(t *testing.T, user, value string) {
	t.Helper()
	if err := f.s.SetUserPreferences(context.Background(), user, map[string]string{JoinAgentChatsPref: value}); err != nil {
		t.Fatal(err)
	}
}

func (f dmFixture) isMember(t *testing.T, roomID, user string) bool {
	t.Helper()
	var in bool
	if err := f.s.db.QueryRow(`SELECT EXISTS (SELECT 1 FROM room_member WHERE room_id=? AND member_kind='user' AND member_id=? AND left_at IS NULL)`, roomID, user).Scan(&in); err != nil {
		t.Fatal(err)
	}
	return in
}

func (f dmFixture) offered(t *testing.T, user string) int {
	t.Helper()
	offers, err := f.s.AgentDMOffers(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	return len(offers)
}

func TestAutoJoinIsOffByDefault(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	room := f.open(t, f.lead1, f.worker2)
	if f.isMember(t, room.ID, f.bob) || f.offered(t, f.bob) != 1 {
		t.Fatal("a person who never chose the option was joined to a chat")
	}
}

func TestAutoJoinTurnedOnJoinsTheChatsAPersonMayJoin(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	across := f.open(t, f.lead1, f.worker2)
	own := f.open(t, f.lead1, f.worker1)
	f.setAutoJoin(t, f.bob, "1")
	if !f.isMember(t, across.ID, f.bob) {
		t.Fatal("the chat bob may join was not joined")
	}
	if f.isMember(t, own.ID, f.bob) || f.offered(t, f.bob) != 0 {
		t.Fatal("a chat bob has no footing in was joined or still offered")
	}
	if f.isMember(t, across.ID, f.alice) {
		t.Fatal("someone who did not choose the option was joined")
	}
	// The join says so in the chat, as the manual one does.
	var lines int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body=?`, across.ID, f.bob+" joined the chat.").Scan(&lines); err != nil || lines != 1 {
		t.Fatalf("join lines: %d err=%v", lines, err)
	}
	// Setting it on again changes nothing (no second line).
	f.setAutoJoin(t, f.bob, "1")
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system' AND body=?`, across.ID, f.bob+" joined the chat.").Scan(&lines); err != nil || lines != 1 {
		t.Fatalf("join lines after a repeat: %d err=%v", lines, err)
	}
}

func TestAutoJoinJoinsANewChatOnlyWhileOn(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	f.setAutoJoin(t, f.bob, "1")
	f.setAutoJoin(t, f.carol, "1")
	first := f.open(t, f.lead1, f.worker2)
	if !f.isMember(t, first.ID, f.bob) {
		t.Fatal("a new chat was not joined while the option is on")
	}
	if f.isMember(t, first.ID, f.carol) {
		t.Fatal("a person with no footing in the chat was joined")
	}
	if f.isMember(t, first.ID, f.vera) {
		t.Fatal("a person who did not choose the option was joined")
	}
	f.setAutoJoin(t, f.bob, "0")
	second := f.open(t, f.worker1, f.lead2)
	if f.isMember(t, second.ID, f.bob) || f.offered(t, f.bob) != 1 {
		t.Fatal("a new chat was joined while the option is off")
	}
}

func TestAutoJoinTurnedOffRemovesNobody(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	room := f.open(t, f.lead1, f.worker2)
	f.setAutoJoin(t, f.bob, "1")
	f.setAutoJoin(t, f.bob, "0")
	if !f.isMember(t, room.ID, f.bob) {
		t.Fatal("turning the option off took the person out of a chat")
	}
}

func TestAutoJoinJoinsAChatThatReopens(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	room := f.open(t, f.lead1, f.worker2)
	if _, err := f.s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room.ID); err != nil {
		t.Fatal(err)
	}
	f.setAutoJoin(t, f.bob, "1")
	if f.isMember(t, room.ID, f.bob) {
		t.Fatal("an archived chat was joined")
	}
	if err := f.s.Tx(context.Background(), func(tx *Tx) error {
		return tx.reopenAgentChat(room.ID, "agent_resumed", f.worker2.ID, agentChatResumedLine)
	}); err != nil {
		t.Fatal(err)
	}
	if !f.isMember(t, room.ID, f.bob) {
		t.Fatal("a chat that became joinable was not joined")
	}
}

// A person whose automatic join is refused must not break the chat's own transaction, nor stop the people after them.
func TestAutoJoinSkipsAPersonWhoCannotJoin(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	// alice (first in order) chose the option but has no footing in a chat between two agents of the second project; bob has.
	f.setAutoJoin(t, f.alice, "1")
	f.setAutoJoin(t, f.bob, "1")
	room := f.open(t, f.lead2, f.worker2)
	if f.isMember(t, room.ID, f.alice) {
		t.Fatal("a person with no footing was joined")
	}
	if !f.isMember(t, room.ID, f.bob) {
		t.Fatal("the person after the refused one was not joined")
	}
}

func TestAutoJoinJoinsAPersonWhoRedeemsAnInvite(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	ctx := context.Background()
	room := f.open(t, f.lead1, f.worker2)
	if f.isMember(t, room.ID, f.carol) {
		t.Fatal("carol is already in the chat")
	}
	f.setAutoJoin(t, f.carol, "1")
	if f.isMember(t, room.ID, f.carol) {
		t.Fatal("a person with no footing was joined by turning the option on")
	}
	if _, err := f.s.CreateUserInvite(ctx, f.alice, "join", f.p1.ID, "viewer", "", "hash-carol", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.s.RedeemUserInvite(ctx, "hash-carol", "", "", "", f.carol, time.Now()); err != nil {
		t.Fatalf("the redeem failed: %v", err)
	}
	if !f.isMember(t, room.ID, f.carol) {
		t.Fatal("redeeming an invite into the project did not join the chat")
	}
}
