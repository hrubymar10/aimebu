package store

import (
	"context"
	"sync"
	"testing"
)

// watchBugChatLookups registers the messageInBugChat seam and returns both the per-room count of the lookups the test's own messages were
// charged and the restore. The count is mutex-guarded and keyed by room, so the InsertMessage calls of parallel sibling tests — which see
// no registration, or another room's id — cannot disturb it.
func watchBugChatLookups(t *testing.T) (lookups func(roomID string) int, restore func()) {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}
	note := func(roomID string) {
		mu.Lock()
		counts[roomID]++
		mu.Unlock()
	}
	bugChatLookupWatch.Store(&note)
	return func(roomID string) int {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		return counts[roomID]
	}, func() { bugChatLookupWatch.Store(nil) }
}

// The bug-chat lookup of InsertMessage (messageInBugChat, a room read inside the write transaction) runs only for a message that cites
// something AND whose author is a lead or a grant-eligible flow role, because both grant branches are no-ops otherwise. The test pins both
// sides of the narrowing: the skipped reads (a worker's citing message, any message without citations) and the kept ones (a lead's citing
// message in an agent chat, whose grant must still land, and one in a bug-report chat, where the read runs and its result cuts the grant
// off — F005).
func TestBugChatLookupRunsOnlyWhereAGrantCouldFire(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	lookups, restore := watchBugChatLookups(t)
	t.Cleanup(restore)
	var msg Message
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		msg, err = tx.InsertMessage(Message{RoomID: f.task1.ID, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "context worth citing"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A worker's message citing something: not a lead, and p1 has no flow template to make its worker grant-eligible, so both grant
	// branches are no-ops and the room read buys nothing.
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.InsertMessage(Message{RoomID: f.task1.ID, AuthorKind: "agent", AuthorID: f.worker1.ID, Body: "see #" + itoa64(msg.No) + " anyway"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := lookups(f.task1.ID); n != 0 {
		t.Fatalf("a worker's citing message ran %d bug-chat lookups, want 0", n)
	}
	// A lead's message without citations: no refs, no grant branch can fire, no read.
	var quiet Message
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		quiet, err = tx.InsertMessage(Message{RoomID: f.task1.ID, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "no citations here"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := lookups(f.task1.ID); n != 0 {
		t.Fatalf("a lead's message without citations ran %d bug-chat lookups, want 0", n)
	}
	var stray int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message_reference_grant WHERE source_message_id=?`, quiet.ID).Scan(&stray); err != nil {
		t.Fatal(err)
	}
	if stray != 0 {
		t.Fatalf("a message that cites nothing created %d grants, want 0", stray)
	}
	// A lead's citing message in a chat between agents: the lookup runs, once, and the grant it guards still lands — the other lead reads
	// the cited message of the author's project.
	room := f.open(t, f.lead1, f.lead2)
	var citing Message
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		citing, err = tx.InsertMessage(Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "look at #" + itoa64(msg.No) + " for the details"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := lookups(room.ID); n != 1 {
		t.Fatalf("a lead's citing message in an agent chat ran %d bug-chat lookups, want 1", n)
	}
	var grants int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message_reference_grant WHERE source_message_id=? AND target_no=?`, citing.ID, msg.No).Scan(&grants); err != nil {
		t.Fatal(err)
	}
	if grants != 1 {
		t.Fatalf("the lead's citation created %d grants, want 1", grants)
	}
	read, err := agentMessageByNo(ctx, f.s.db, f.lead2.ID, f.p2.ID, msg.No, 1000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !read.Available {
		t.Fatal("the other lead cannot read the message the citation granted")
	}
	// The bug-report chat is what the lookup exists for: a lead's citing message in it runs the lookup, and the read's result cuts the
	// grant off (F005) — the chat is the instance owner's alone.
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var bugRoom string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&bugRoom); err != nil {
		t.Fatal(err)
	}
	var follow Message
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		follow, err = tx.InsertMessage(Message{RoomID: bugRoom, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "the failure follows #" + itoa64(msg.No)})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n := lookups(bugRoom); n != 1 {
		t.Fatalf("a lead's citing message in the bug chat ran %d bug-chat lookups, want 1", n)
	}
	var bugGrants int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message_reference_grant WHERE source_message_id=? AND target_no=?`, follow.ID, msg.No).Scan(&bugGrants); err != nil {
		t.Fatal(err)
	}
	if bugGrants != 0 {
		t.Fatalf("the bug chat's citation created %d grants, want 0 (F005)", bugGrants)
	}
}
