package store

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
)

// F004 (Option C): an Inbox item raised in a non-bug chat between agents is shown to every person who is a member of that chat and to every
// owner or operator of the item's project, member or not; seeing it does not widen who may decide it. The event gate already read that rule
// (chat members see the chat's events; the item's-project owner/operator see a recovery item's inbox changes without membership), so this test
// pins all four probe users on BOTH the Inbox and the event feed, so the two cannot drift apart again.
func TestAgentChatItemVisibilityMatchesTheEventGate(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	// A non-bug agent chat: lead1 (p1) with lead2 (p2).
	room := f.open(t, f.lead1, f.lead2).ID
	rec, err := json.Marshal(inboxAsk{Text: "chat recovery", Options: []string{"Resume", "Abandon"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_ac_r',?,?,?,?,?,'recovery',?,?)`, f.p1.ID, room, f.lead1.ID, "agent", f.lead1.ID, string(rec), timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: f.p1.ID, RoomID: room, AgentID: f.lead1.ID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": "inb_ac_r", "kind": "recovery"})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// An approval raised in the same chat: the Inbox shows an approval to the asking project's OWNERS only (inbox.go's approval clause), so the
	// event gate must show it to exactly those owners too -- the one rule for both readers. The approval row needs its boundary_pending row
	// (the approval clause at inbox.go:122 requires one), so the test inserts one bound to the lead's own machine, after the item row it references.
	appr, err := json.Marshal(inboxAsk{Text: "chat approval", Options: []string{"Approve", "Reject"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_ac_a',?,?,?,?,?,'approval',?,?)`, f.p1.ID, room, f.lead1.ID, "agent", f.lead1.ID, string(appr), timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO boundary_pending(inbox_id,agent_id,machine_id,canonical_path,operation,mapped_root,requested_by_kind,requested_by_id,created_at)
		VALUES ('inb_ac_a',?,?,'/tmp/appr-path','spawn','','agent',?,?)`, f.lead1.ID, f.lead1.MachineID, f.lead1.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: f.p1.ID, RoomID: room, AgentID: f.lead1.ID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": "inb_ac_a", "kind": "approval"})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.AppendEvent(Event{Kind: "message_created", ProjectID: AgentDMProjectID, RoomID: room, AgentID: f.lead1.ID,
			PayloadJSON: payloadJSON(map[string]string{"message_id": "msg_ac"})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Everyone joins the chat, then vera (a p2 viewer, so no item-project role) leaves: the member case and the non-member owner/operator case
	// are both pinned.
	f.join(t, room, f.owner, f.alice, f.bob, f.vera)
	type expectation struct {
		inbox  bool // sees the recovery item in the Inbox
		events bool // receives the chat's events
	}
	asMember := map[string]expectation{
		f.owner: {true, true}, // a chat member sees the card (Option C), whoever their project role
		f.alice: {true, true}, // p1 owner: card + events
		f.bob:   {true, true}, // p2 operator: card + events as a chat member
		f.vera:  {true, true}, // p2 viewer: card + events as a chat member
	}
	// opr, a p1 OPERATOR, joins the chat: an approval is shown to owners only (inbox.go:113), so opr pins the split -- the recovery and the
	// question reach her, the approval does not, and the event gate must not leak it either.
	if _, err := f.s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_opr','usr_opr','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,?)`, f.p1.ID, "usr_opr", "operator"); err != nil {
		t.Fatal(err)
	}
	f.join(t, room, "usr_opr")
	for _, person := range []struct{ name, id string }{{"instance owner", f.owner}, {"alice (p1 owner)", f.alice}, {"bob (p2 operator)", f.bob}, {"vera (p2 viewer)", f.vera}, {"opr (p1 operator)", "usr_opr"}} {
		want := asMember[person.id]
		if person.id == "usr_opr" {
			// opr sees the recovery and question cards (roles of the asking project) and the chat's events, but never the approval.
			want = expectation{true, true}
		}
		items, err := f.s.InboxForUser(ctx, person.id)
		if err != nil {
			t.Fatal(err)
		}
		seen := false
		for _, item := range items {
			seen = seen || item.ID == "inb_ac_r"
		}
		if seen != want.inbox {
			t.Errorf("%s as a chat member: inbox item=%v, want %v", person.name, seen, want.inbox)
		}
		// The approval row: as a chat member, only the asking project's owner (alice) sees the card, and its event reaches exactly her.
		wantApproval := person.id == f.alice
		seenA := false
		for _, item := range items {
			seenA = seenA || item.ID == "inb_ac_a"
		}
		if seenA != wantApproval {
			t.Errorf("%s as a chat member: approval item=%v, want %v", person.name, seenA, wantApproval)
		}
		events, err := f.s.EventsAfter(ctx, person.id, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		approvalEvents := 0
		for _, e := range events {
			// room_created is the offers-list signal (anyone with a footing sees that the chat exists, api.go), not one of the chat's events.
			if e.RoomID == room && e.Kind != "room_created" {
				got++
				if containsJSON(e.PayloadJSON, "inb_ac_a") {
					approvalEvents++
				}
			}
		}
		if (got > 0) != want.events {
			t.Errorf("%s as a chat member: %d chat events, want events=%v", person.name, got, want.events)
		}
		if approvalEvents != 0 && !wantApproval {
			t.Errorf("%s as a chat member: %d approval events but approval item=%v", person.name, approvalEvents, seenA)
		}
		if approvalEvents == 0 && wantApproval {
			t.Errorf("%s as a chat member: sees the approval card but 0 approval events", person.name)
		}
	}
	// Everyone leaves the chat: only the item's-project owner/operator keeps the card and its events.
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(tx.ctx, `UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='user'`, timestamp(), room)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	asNonMember := map[string]expectation{
		f.owner:   {false, false}, // no p1 role: nothing
		f.alice:   {true, true},   // p1 owner: card + its events without membership
		f.bob:     {false, false}, // p2 operator: nothing (the item is p1's)
		f.vera:    {false, false}, // p2 viewer: nothing
		"usr_opr": {true, true},   // p1 operator: the recovery card and its events without membership (the recovery clause admits operators)
	}
	for _, person := range []struct{ name, id string }{{"instance owner", f.owner}, {"alice (p1 owner)", f.alice}, {"bob (p2 operator)", f.bob}, {"vera (p2 viewer)", f.vera}, {"opr (p1 operator)", "usr_opr"}} {
		want := asNonMember[person.id]
		items, err := f.s.InboxForUser(ctx, person.id)
		if err != nil {
			t.Fatal(err)
		}
		seen := false
		for _, item := range items {
			seen = seen || item.ID == "inb_ac_r"
		}
		if seen != want.inbox {
			t.Errorf("%s after leaving the chat: inbox item=%v, want %v", person.name, seen, want.inbox)
		}
		// The approval row after leaving: only the asking project's owner keeps the card and its event.
		seenA := false
		for _, item := range items {
			seenA = seenA || item.ID == "inb_ac_a"
		}
		if seenA != wantApprovalNonMember(person.id, f.alice) {
			t.Errorf("%s after leaving the chat: approval item=%v, want %v", person.name, seenA, person.id == f.alice)
		}
		events, err := f.s.EventsAfter(ctx, person.id, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		got := 0
		approvalEvents := 0
		for _, e := range events {
			// room_created is the offers-list signal (anyone with a footing sees that the chat exists, api.go), not one of the chat's events.
			if e.RoomID == room && e.Kind != "room_created" {
				got++
				if containsJSON(e.PayloadJSON, "inb_ac_a") {
					approvalEvents++
				}
			}
		}
		if (got > 0) != want.events {
			t.Errorf("%s after leaving the chat: %d chat events, want events=%v", person.name, got, want.events)
		}
		if approvalEvents != 0 && person.id != f.alice {
			t.Errorf("%s after leaving the chat: %d approval events without an asking-project owner role", person.name, approvalEvents)
		}
		if approvalEvents == 0 && person.id == f.alice {
			t.Errorf("%s after leaving the chat: keeps the approval card but 0 approval events", person.name)
		}
	}
	// Seeing the card does not widen who may decide it: vera (a p2 viewer, while a member) reads the card and the decide path refuses her, and
	// the entry carries can_decide=false so the web card hides the controls.
	f.join(t, room, f.vera)
	items, err := f.s.InboxForUser(ctx, f.vera)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	var rev int64
	for _, item := range items {
		if item.ID == "inb_ac_r" {
			seen, rev = true, item.Rev
			if item.CanDecide {
				t.Error("vera's entry says can_decide=true; the web card would show controls she cannot use")
			}
		}
	}
	if !seen {
		t.Fatal("vera (a chat member) does not see the item")
	}
	if _, _, err := f.s.DecideRecovery(ctx, "inb_ac_r", f.vera, "vera-decide", "abandon", int(rev)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("vera decided a recovery she cannot decide: err=%v", err)
	}
}

// The read-count statements run the same visibility clause with the same placeholder count, and the F004 clause added one: this test calls
// MarkRoomRead and the attention count for a chat member with an open item in the chat, so a placeholder miscount fails here instead of at
// runtime in the browser.
func TestAgentChatItemReadCountsAndMarkRead(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	room := f.open(t, f.lead1, f.lead2).ID
	rec, err := json.Marshal(inboxAsk{Text: "chat recovery", Options: []string{"Resume", "Abandon"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_ac_rc',?,?,?,?,?,'recovery',?,?)`, f.p1.ID, room, f.lead1.ID, "agent", f.lead1.ID, string(rec), timestamp()); err != nil {
		t.Fatal(err)
	}
	// alice (the item's-project owner) and bob (a p2 operator, a chat member with no p1 role) both see the card.
	f.join(t, room, f.alice, f.bob)
	for _, person := range []struct{ name, id string }{{"alice", f.alice}, {"bob", f.bob}} {
		counts, err := f.s.attentionByRoom(ctx, person.id)
		if err != nil {
			t.Fatalf("%s attentionByRoom: %v", person.name, err)
		}
		if counts[room] != 1 {
			t.Errorf("%s attention count for the chat = %d, want 1", person.name, counts[room])
		}
		// MarkRoomRead runs the seen-marking statement (the one whose placeholder count F004 broke first).
		if _, err := f.s.MarkRoomRead(ctx, person.id, room, 1<<40); err != nil {
			t.Fatalf("%s MarkRoomRead: %v", person.name, err)
		}
		counts, err = f.s.attentionByRoom(ctx, person.id)
		if err != nil {
			t.Fatalf("%s attentionByRoom after mark-read: %v", person.name, err)
		}
		if counts[room] != 0 {
			t.Errorf("%s attention count after mark-read = %d, want 0", person.name, counts[room])
		}
	}
}

// A QUESTION raised in an agent chat keeps the question rule: it is visible to the asking project's owners and operators (who must be in the
// chat to decide it) and to nobody else — not to a chat member without a role in the asking project, and its inbox_item_created event reaches
// the same people on the event gate, so the event gate and the Inbox cannot drift apart on questions either.
func TestAgentChatQuestionStaysWithTheQuestionRule(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	room := f.open(t, f.lead1, f.lead2).ID
	ask, err := json.Marshal(inboxAsk{Text: "chat question", Options: []string{"A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_ac_q',?,?,?,?,?,'question',?,?)`, f.p1.ID, room, f.lead1.ID, "agent", f.lead1.ID, string(ask), timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: f.p1.ID, RoomID: room, AgentID: f.lead1.ID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": "inb_ac_q", "kind": "question"})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Everyone joins the chat, then alice (the asking project's owner) leaves: bob and vera are chat members with no p1 role, the owner is
	// not a member at all — the question is visible to none of them, and its item_created event reaches none of them.
	f.join(t, room, f.owner, f.alice, f.bob, f.vera)
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(tx.ctx, `UPDATE room_member SET left_at=? WHERE room_id=? AND member_kind='user' AND member_id=?`, timestamp(), room, f.alice)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, person := range []struct{ name, id string }{{"instance owner", f.owner}, {"bob (p2 operator)", f.bob}, {"vera (p2 viewer)", f.vera}} {
		items, err := f.s.InboxForUser(ctx, person.id)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID == "inb_ac_q" {
				t.Errorf("%s (not an asking-project role) sees the question", person.name)
			}
		}
		events, err := f.s.EventsAfter(ctx, person.id, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if e.Kind == "inbox_item_created" && containsJSON(e.PayloadJSON, "inb_ac_q") {
				t.Errorf("%s (not an asking-project role) receives the question's inbox_item_created", person.name)
			}
		}
	}
	// Nobody among the joiners sees the question (alice left; the owner, bob and vera hold no asking-project role). The asking project's
	// owner or operator IN the chat would: bob (p2 operator) is not in the asking project; rejoin alice to show the question rule works.
	f.join(t, room, f.alice)
	items, err := f.s.InboxForUser(ctx, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	for _, item := range items {
		seen = seen || item.ID == "inb_ac_q"
	}
	if !seen {
		t.Fatal("alice (the asking project's owner, back in the chat) does not see the question")
	}
}

func containsJSON(payload, id string) bool {
	return len(payload) > 0 && (payload == id || len(payload) >= len(id) && (index(payload, id) >= 0))
}

// wantApprovalNonMember says whether a person keeps the approval card after leaving the chat: only the asking project's owner does (the
// approval clause in inbox.go needs the owner role; an operator's approval rights stop at the chat's door).
func wantApprovalNonMember(personID, aliceID string) bool {
	return personID == aliceID
}

func index(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// A seat in a non-bug agent chat shows its recovery only while the seat still has the chat's footing: the room_member row alone survives
// SetProjectMember with an empty role (users.go removes only the membership row), and the card would otherwise outlive the access every
// other reader asks (UserRoomAccess). A member who still has a footing keeps the card.
func TestAgentChatRecoveryStopsAtTheChatFooting(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	// A non-bug agent chat: lead1 (p1) with lead2 (p2).
	room := f.open(t, f.lead1, f.lead2).ID
	rec, err := json.Marshal(inboxAsk{Text: "chat recovery", Options: []string{"Resume", "Abandon"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_ac_r',?,?,?,?,?,'recovery',?,?)`, f.p1.ID, room, f.lead1.ID, "agent", f.lead1.ID, string(rec), timestamp()); err != nil {
		t.Fatal(err)
	}
	f.join(t, room, f.vera)
	sees := func(user string) bool {
		t.Helper()
		items, err := f.s.InboxForUser(ctx, user)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			if item.ID == "inb_ac_r" {
				return true
			}
		}
		return false
	}
	if !sees(f.vera) {
		t.Fatal("vera (a chat member with a footing) does not see the chat's recovery")
	}
	// Vera loses her p2 membership: the seat stays, the footing goes, and the card must go with it.
	if _, err := f.s.db.Exec(`DELETE FROM membership WHERE project_id=? AND user_id=?`, f.p2.ID, f.vera); err != nil {
		t.Fatal(err)
	}
	if err := f.s.UserRoomAccess(ctx, f.vera, room); !errors.Is(err, ErrForbidden) {
		t.Fatalf("vera without a project membership still reads the chat: %v", err)
	}
	if sees(f.vera) {
		t.Error("vera without a project membership still sees the chat's recovery card")
	}
	// Alice (p1's owner, so a footing through the asking agent's project) joins and keeps the card.
	f.join(t, room, f.alice)
	if !sees(f.alice) {
		t.Error("alice (p1's owner, seated in the chat) does not see the chat's recovery")
	}
}
