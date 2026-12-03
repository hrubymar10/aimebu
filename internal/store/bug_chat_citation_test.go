package store

import (
	"context"
	"testing"
)

// F005: a bug report's free text may carry "#N" from pasted diagnostics. The report is an agent-authored message in a bug-report chat, and the
// lead-citation grant (content.go, the lead-in-agent-chat rule) used to fire on it: the recipient agent of the configured target gained a
// cross-project citation for any "#N" the report text happened to name, reading a message of the reporter's project through a chat that exists
// to carry the bug report -- not to widen the reporter's project. A message of a bug chat never creates a citation grant now.
func TestBugReportCitationGrantsNothing(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner fallback"
		if configured {
			name = "configured target"
		}
		t.Run(name, func(t *testing.T) {
			f := newDMFixture(t)
			ctx := context.Background()
			target := ""
			if configured {
				target = f.lead2.ID
			}
			var msg Message
			var err error
			if err = f.s.Tx(ctx, func(tx *Tx) (err error) {
				msg, err = tx.InsertMessage(Message{RoomID: f.task1.ID, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "secret context for the p1 room only"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var result BugReportResult
			if err = f.s.Tx(ctx, func(tx *Tx) (err error) {
				result, err = tx.ReportBug(f.lead1.ID, target, BugReport{Summary: "s", Call: "c", Actual: "the failure follows #" + itoa64(msg.No), Expected: "e"})
				return err
			}); err != nil || result.DeliveredTo == "" {
				t.Fatalf("report: %+v %v", result, err)
			}
			var grants int
			if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message_reference_grant g
				JOIN message source ON source.id=g.source_message_id
				JOIN room sr ON sr.id=source.room_id
				WHERE sr.kind='dm' AND sr.project_id=`+agentDMProjectSQL+` AND g.target_no=?`, msg.No).Scan(&grants); err != nil {
				t.Fatal(err)
			}
			if grants != 0 {
				t.Fatalf("%d citation grants from a bug-report message, want 0", grants)
			}
			// The recipient (a lead of p2, when configured) cannot read the cited message cross-project.
			if configured {
				read, err := agentMessageByNo(ctx, f.s.db, f.lead2.ID, f.p2.ID, msg.No, 1000, false)
				if err != nil {
					t.Fatal(err)
				}
				if read.Available {
					t.Fatalf("the bug-chat recipient reads the cited p1 message: %q", read.Body)
				}
			}
			// The report still names the number as text; only the grant is gone.
			if result.No == 0 {
				t.Fatal("the report was not delivered")
			}
		})
	}
}

// A worker's bug report never granted anything (the lead-citation rule needs a lead author); the fix must not change that. This test is a
// guard, not the fix's proof: it passes on the unfixed tree too, because worker-authored messages never entered the grant branches.
func TestBugReportByAWorkerGrantsNothing(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var msg Message
	var err error
	if err = f.s.Tx(ctx, func(tx *Tx) (err error) {
		msg, err = tx.InsertMessage(Message{RoomID: f.task1.ID, AuthorKind: "agent", AuthorID: f.worker1.ID, Body: "secret worker context"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var result BugReportResult
	if err = f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.worker1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "see #" + itoa64(msg.No), Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	read, err := agentMessageByNo(ctx, f.s.db, f.lead2.ID, f.p2.ID, msg.No, 1000, false)
	if err != nil {
		t.Fatal(err)
	}
	if read.Available {
		t.Fatalf("the recipient reads the cited p1 message after a worker's report: %q", read.Body)
	}
}

// The lead-citation rule itself still works outside bug chats: a lead's "#N" in an ordinary chat between two leads of different projects still
// grants the other lead the cited message of its own project.
func TestLeadCitationInAnAgentChatStillGrants(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var msg Message
	var err error
	if err = f.s.Tx(ctx, func(tx *Tx) (err error) {
		msg, err = tx.InsertMessage(Message{RoomID: f.task1.ID, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "context worth citing"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	room := f.open(t, f.lead1, f.lead2).ID
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.InsertMessage(Message{RoomID: room, AuthorKind: "agent", AuthorID: f.lead1.ID, Body: "look at #" + itoa64(msg.No) + " for the details"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	read, err := agentMessageByNo(ctx, f.s.db, f.lead2.ID, f.p2.ID, msg.No, 1000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !read.Available {
		t.Fatal("the lead-citation grant in an ordinary agent chat stopped working")
	}
}

func itoa64(n int64) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
