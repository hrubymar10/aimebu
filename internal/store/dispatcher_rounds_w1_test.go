package store

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// A project lead's linked plain reply closes a round even while an expected
// responder is still outstanding: the lead answered, so the dispatcher is not
// stalled waiting on it.
func TestDispatcherStallLeadPlainReplyClosesRoundWithOutstandingResponder(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 @stall-w2 round A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	// The sweep judges a round only once every expected responder has spoken
	// (stall-after-replies), so w2 speaks an interim reply that does not
	// complete its part; the round stays open with w2 outstanding.
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.workers[1].ID, Body: "on it", ReplyTo: a.ID}); err != nil {
		t.Fatal(err)
	}
	f.reply(t, f.workers[0], a, "A done from w1")
	// The lead's linked plain reply closes the round; the non-blocking card
	// addressed to the dispatcher must not suppress that closure, so the card
	// is here and the closure is judged by the canceled_at check below.
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.lead.ID, Body: "@stall-dispatcher nonblocking FYI", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(context.Background(), Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.lead.ID, Body: "hold until 08:30Z, no new jobs", ReplyTo: a.ID}); err != nil {
		t.Fatal(err)
	}
	f.sweep(t)
	f.expectNoNotice(t)
	var canceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&canceled); err != nil {
		t.Fatal(err)
	}
	if canceled == "" {
		t.Fatalf("the lead's plain reply did not close the round with an outstanding responder")
	}
}

// A linked successor assignment does not erase an incomplete round's wait at
// commit time: the round stays open until its last responder completes, and
// only then does the sweep reevaluate the successor and supersede it.
func TestDispatcherStallLinkedCrossRoomSuccessorWaitsForCompletion(t *testing.T) {
	f := newStallFixture(t)
	ctx := context.Background()
	other, err := f.s.CreateRoom(ctx, Room{ProjectID: f.project.ID, ParentID: f.room.ID, Kind: "task", Title: "successor room", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.s.AddMember(ctx, other.ID, "agent", f.workers[2].ID); err != nil {
		t.Fatal(err)
	}
	// The dispatcher commits round B into the successor room, so it must sit there too.
	if err := f.s.AddMember(ctx, other.ID, "agent", f.dispatcher.ID); err != nil {
		t.Fatal(err)
	}
	a := f.assignment(t, "@stall-w1 @stall-w2 round A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	f.reply(t, f.workers[0], a, "A done from w1")
	// A reply_to pointing at another room is dropped by the commit path
	// (answers.go: the message is posted without the reply link), so the
	// successor's causal link to round A is the dispatcher's commit turn
	// consuming round A's assignment note — the turn-consumed evidence the
	// sweep re-derives.
	if _, err := f.s.InsertNote(context.Background(), Note{AgentID: f.dispatcher.ID, MessageID: a.ID, RoomID: f.room.ID, WakeReason: "mention"}); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@%s round B takes over","expects_replies":[%q]}]}`,
		other.ID, f.workers[2].Slug, f.workers[2].ID)
	if receipt, _ := f.commitAnswerWithNotes(t, f.dispatcher, raw, []Message{a}); receipt.Result != "committed" {
		t.Fatalf("round B receipt=%+v", receipt)
	}
	var bID string
	if err := f.s.db.QueryRow(`SELECT assignment_message_id FROM dispatcher_round WHERE room_id=? ORDER BY created_at DESC LIMIT 1`, other.ID).Scan(&bID); err != nil {
		t.Fatal(err)
	}
	var aSuperseded string
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aSuperseded); err != nil {
		t.Fatal(err)
	}
	if aSuperseded != "" {
		t.Fatalf("A superseded_at=%q; want open while w2 is still outstanding", aSuperseded)
	}
	f.reply(t, f.workers[1], a, "A done from w2")
	f.sweep(t)
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aSuperseded); err != nil || aSuperseded == "" {
		t.Fatalf("A superseded_at=%q err=%v; want superseded once complete", aSuperseded, err)
	}
	if got := f.events(t); got != 0 {
		t.Fatalf("events = %d, want 0 (A superseded, B incomplete)", got)
	}
	f.reply(t, f.workers[2], Message{ID: bID, RoomID: other.ID}, "B done")
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, bID) {
		t.Fatalf("B alert lacks its assignment %s: %q", bID, message.Body)
	}
}

// Another incomplete declared round by the same dispatcher in the same room
// records a wait for a completed round: while round B — addressed to a
// different responder and issued before A's completing reply — still owes its
// reply, round A alerts nothing and stays open; once B completes, the
// independent rounds alert each on its own.
func TestDispatcherStallWaitRoundSuppressesCompletedRoundUntilItClears(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 round A", []string{f.workers[0].ID}, "")
	b := f.assignment(t, "@stall-w2 round B in parallel", []string{f.workers[1].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	f.sweep(t)
	f.expectNoNotice(t)
	var aSuperseded, aCanceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,''),COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&aSuperseded, &aCanceled); err != nil {
		t.Fatal(err)
	}
	if aSuperseded != "" || aCanceled != "" {
		t.Fatalf("A superseded_at=%q canceled_at=%q; want open while B is incomplete", aSuperseded, aCanceled)
	}
	f.reply(t, f.workers[1], b, "B done")
	f.sweep(t)
	if got := f.events(t); got != 2 {
		t.Fatalf("events after B completed = %d, want 2 (A and B alert independently)", got)
	}
}

// The stall notice tells the dispatcher how to record a wait next time.
func TestDispatcherStallNoticeAdvisesRecordingWait(t *testing.T) {
	f := newStallFixture(t)
	a := f.assignment(t, "@stall-w1 task A", []string{f.workers[0].ID}, "")
	f.reply(t, f.workers[0], a, "A done")
	f.sweep(t)
	message, _ := f.expectNotice(t)
	if !strings.Contains(message.Body, "To record a wait, keep a declared assignment open in this room, ask a blocking question, or obtain a lead hold.") {
		t.Fatalf("notice lacks the wait advice: %q", message.Body)
	}
}

// An overlapping declared successor in the same room supersedes the completed
// older round at commit time; a nonoverlapping one cancels it.
func TestDispatcherStallCommitPathSuccessorOverlapDecidesEnd(t *testing.T) {
	f := newStallFixture(t)
	raw := func(body string, expects ...string) string {
		msg := map[string]any{"room": f.room.ID, "body": body, "expects_replies": expects}
		data, _ := json.Marshal(map[string]any{"messages": []map[string]any{msg}})
		return string(data)
	}
	a := f.assignment(t, "@stall-w1 @stall-w2 round A", []string{f.workers[0].ID, f.workers[1].ID}, "")
	f.reply(t, f.workers[0], a, "A done from w1")
	f.reply(t, f.workers[1], a, "A done from w2")
	if receipt, _ := f.commitAnswer(t, f.dispatcher, raw("@stall-w2 round B shares w2", f.workers[1].ID)); receipt.Result != "committed" {
		t.Fatalf("overlapping successor receipt=%+v", receipt)
	}
	var superseded string
	if err := f.s.db.QueryRow(`SELECT COALESCE(superseded_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, a.ID).Scan(&superseded); err != nil || superseded == "" {
		t.Fatalf("overlapping successor superseded_at=%q err=%v", superseded, err)
	}
	c := f.assignment(t, "@stall-w3 @stall-w4 round C", []string{f.workers[2].ID, f.workers[3].ID}, "")
	f.reply(t, f.workers[2], c, "C done from w3")
	f.reply(t, f.workers[3], c, "C done from w4")
	if receipt, _ := f.commitAnswer(t, f.dispatcher, raw("@stall-w1 round D moves on", f.workers[0].ID)); receipt.Result != "committed" {
		t.Fatalf("nonoverlapping successor receipt=%+v", receipt)
	}
	var canceled string
	if err := f.s.db.QueryRow(`SELECT COALESCE(canceled_at,'') FROM dispatcher_round WHERE assignment_message_id=?`, c.ID).Scan(&canceled); err != nil || canceled == "" {
		t.Fatalf("nonoverlapping successor canceled_at=%q err=%v", canceled, err)
	}
}
