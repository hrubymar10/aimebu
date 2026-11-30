package store

import (
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

// A held-answer note ends with the report_bug line only when a message was refused for a reason a corrected answer cannot repair.
func TestHeldNoteReportBugHintFollowsTheHeldReason(t *testing.T) {
	for reason, want := range map[string]bool{"not_member": true, "room_closed": true, "invalid_answer": false, "missed_mention": false} {
		var b strings.Builder
		writeReportBugHint(&b, []HeldMessage{{Reason: reason}})
		if got := b.String() == "\n"+answer.ReportBugHint; got != want || !want && b.Len() != 0 {
			t.Fatalf("%s: hint=%v %q", reason, got, b.String())
		}
	}
	var b strings.Builder
	writeReportBugHint(&b, []HeldMessage{{Reason: "invalid_answer"}, {Reason: "not_member"}, {Reason: "room_closed"}})
	if strings.Count(b.String(), answer.ReportBugHint) != 1 {
		t.Fatalf("%q", b.String())
	}
}
