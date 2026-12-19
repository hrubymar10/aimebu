package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

func latestDropNote(t *testing.T, s *Store, roomID string) Message {
	t.Helper()
	messages, err := s.ListMessagesAfter(context.Background(), roomID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for i := len(messages) - 1; i >= 0; i-- {
		if strings.HasPrefix(messages[i].Body, droppedReplyNotePrefix) {
			return messages[i]
		}
	}
	t.Fatalf("no dropped-reply note in %+v", messages)
	return Message{}
}

func TestDropNoteForDispatcherCarriesValidationDetailAndMessageRooms(t *testing.T) {
	t.Run("semantic validator detail", func(t *testing.T) {
		f := newStallFixture(t)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"status","expects_replies":[%q]}]}`, f.room.ID, f.workers[1].ID)
		want := "message 0: expects_replies is only allowed on a dispatcher's assignment message"
		first, _ := f.commitAnswer(t, f.workers[0], raw)
		if first.Result != "held" || first.Error != want {
			t.Fatalf("first receipt=%+v, want held with %q", first, want)
		}
		repairNote := heldNote(t, f.s, f.room.ID)
		receipt, turn := f.commitAnswerWithNotes(t, f.workers[0], raw, []Message{repairNote})
		if receipt.Result != "held" || receipt.HeldReason != "correction_unavailable" || receipt.Error != want || receipt.ErrorClass != "semantic" {
			t.Fatalf("receipt=%+v, want held with %q", receipt, want)
		}
		note := latestDropNote(t, f.s, f.room.ID)
		if !strings.Contains(note.Body, "message 0 ("+f.room.ID+"): "+want) || !strings.Contains(note.Body, "one corrected JSON answer object") {
			t.Fatalf("drop note=%q, want the validator reason and message index/room", note.Body)
		}
		if strings.Contains(note.Body, "status") {
			t.Fatalf("drop note quoted the candidate text: %q", note.Body)
		}
		var cards int
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM inbox_item WHERE kind='delivery_failed' AND turn_id=?`, turn.ID).Scan(&cards); err != nil || cards != 1 {
			t.Fatalf("delivery_failed cards=%d err=%v, want 1", cards, err)
		}
		// Replaying the failed delivery cannot add a second drop note.
		if err := f.s.Tx(context.Background(), func(tx *Tx) error {
			parent, err := tx.answerTurn(turn.ID)
			if err != nil {
				return err
			}
			return tx.deliveryFailedInbox(parent, true, false)
		}); err != nil {
			t.Fatal(err)
		}
		var notes int
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE ?`, f.room.ID, droppedReplyNotePrefix+"%").Scan(&notes); err != nil || notes != 1 {
			t.Fatalf("drop notes=%d err=%v, want 1 after replay", notes, err)
		}
	})
	t.Run("three messages unknown room", func(t *testing.T) {
		f := newStallFixture(t)
		bad := "room_<script>"
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"first"},{"room":%q,"body":"second"},{"room":%q,"body":"third"}]}`, f.room.ID, bad, f.room.ID)
		first, _ := f.commitAnswer(t, f.workers[0], raw)
		if first.Result != "held" || !strings.Contains(first.Error, "message 1 targets an unknown room room_?script?") {
			t.Fatalf("first receipt=%+v, want canonical unknown-room detail", first)
		}
		repairNote := heldNote(t, f.s, f.room.ID)
		receipt, _ := f.commitAnswerWithNotes(t, f.workers[0], raw, []Message{repairNote})
		if receipt.Result != "held" || !strings.Contains(receipt.Error, "message 1 targets an unknown room room_?script?") {
			t.Fatalf("receipt=%+v, want canonical unknown-room detail", receipt)
		}
		if strings.Contains(repairNote.Body, "<script>") || !strings.Contains(repairNote.Body, receipt.Error) {
			t.Fatalf("held note=%q, want safe room token and canonical reason %q", repairNote.Body, receipt.Error)
		}
		note := latestDropNote(t, f.s, f.room.ID)
		if strings.Contains(note.Body, "<script>") || !strings.Contains(note.Body, receipt.Error) {
			t.Fatalf("drop note=%q, want safe room token and canonical reason %q", note.Body, receipt.Error)
		}
		for i := 0; i < 3; i++ {
			if !strings.Contains(note.Body, fmt.Sprintf("message %d (", i)) {
				t.Fatalf("drop note missing zero-based message %d: %q", i, note.Body)
			}
		}
		if strings.Contains(note.Body, "message 3 (") {
			t.Fatalf("drop note indexed past the three messages: %q", note.Body)
		}
	})
	t.Run("missed mention lists every message once", func(t *testing.T) {
		s, f := answerFixture(t, false)
		ctx := context.Background()
		peer, err := s.CreateAgent(ctx, Agent{Slug: "absent-peer", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash-absent", CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		var parts []string
		for i := 0; i < 9; i++ {
			parts = append(parts, fmt.Sprintf(`{"room":%q,"body":"@absent-peer status %d"}`, f.room.ID, i))
		}
		raw := `{"messages":[` + strings.Join(parts, ",") + `]}`
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || receipt.HeldKind != "missed_mention" {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		first := heldNote(t, s, f.room.ID)
		var heldCount int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE ?`, f.room.ID, heldReplyNotePrefix+"%").Scan(&heldCount); err != nil || heldCount != 1 {
			t.Fatalf("held notes=%d err=%v, want 1", heldCount, err)
		}
		for i := 0; i < 9; i++ {
			if !strings.Contains(first.Body, fmt.Sprintf("message %d (", i)) {
				t.Fatalf("missed-mention note missing message %d: %q", i, first.Body)
			}
		}
		if !strings.Contains(first.Body, peer.ID) || !strings.Contains(first.Body, "dm_agent") {
			t.Fatalf("missed-mention note=%q, want the resolved agent id and dm_agent action", first.Body)
		}
		second := nextNormalTurn(t, s, f, f.turn, first.ID)
		if receipt, err := applyCandidate(t, s, second, f.agent.ID, 0, raw); err != nil || receipt.Result != "held" {
			t.Fatalf("second receipt=%+v err=%v", receipt, err)
		}
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE ?`, f.room.ID, heldReplyNotePrefix+"%").Scan(&heldCount); err != nil || heldCount != 1 {
			t.Fatalf("held notes after repair=%d err=%v, want 1", heldCount, err)
		}
		drop := latestDropNote(t, s, f.room.ID)
		for i := 0; i < 9; i++ {
			if !strings.Contains(drop.Body, fmt.Sprintf("message %d (", i)) {
				t.Fatalf("drop note missing message %d: %q", i, drop.Body)
			}
		}
		var droppedCount int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE ?`, f.room.ID, droppedReplyNotePrefix+"%").Scan(&droppedCount); err != nil || droppedCount != 1 {
			t.Fatalf("drop notes=%d err=%v, want 1", droppedCount, err)
		}
		if !strings.Contains(strings.ToLower(drop.Body), "resolve the mentions or contact the agent with dm_agent") || drop.Summary != "Dropped: mentioned an address that cannot be reached here" {
			t.Fatalf("drop note=%q summary=%q, want the missed-mention action and summary", drop.Body, drop.Summary)
		}
	})
	t.Run("handoff without outcome", func(t *testing.T) {
		s, f := answerFixture(t, false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"finished the work","handoff":true}]}`, f.room.ID)
		if _, err := s.db.Exec(`UPDATE turn SET handoff_outcome_required=1 WHERE id=?`, f.turn.ID); err != nil {
			t.Fatal(err)
		}
		want := "message 0 is a handoff without an outcome; set outcome to done, partial or failed"
		first, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || first.Result != "held" || first.Error != want || first.ErrorClass != "semantic" {
			t.Fatalf("first receipt=%+v err=%v", first, err)
		}
		firstNote := heldNote(t, s, f.room.ID)
		second := nextNormalTurn(t, s, f, f.turn, firstNote.ID)
		if _, err := s.db.Exec(`UPDATE turn SET handoff_outcome_required=1 WHERE id=?`, second.ID); err != nil {
			t.Fatal(err)
		}
		receipt, err := applyCandidate(t, s, second, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || receipt.Error != want {
			t.Fatalf("second receipt=%+v err=%v", receipt, err)
		}
		drop := latestDropNote(t, s, f.room.ID)
		if !strings.Contains(drop.Body, "message 0 ("+f.room.ID+"): "+want) || !strings.Contains(drop.Body, "one corrected JSON answer object") {
			t.Fatalf("drop note=%q, want the outcome reason and resend action", drop.Body)
		}
		var skipped int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='answer_drop_note_skipped' AND project_id=? AND agent_id=?`, f.project.ID, f.agent.ID).Scan(&skipped); err != nil {
			t.Fatal(err)
		}
		if skipped != 0 {
			t.Fatalf("skipped event count=%d, want none when a member room is open", skipped)
		}
	})
	t.Run("no open member room records skip event", func(t *testing.T) {
		s, f := answerFixture(t, false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"status","expects_replies":[%q]}]}`, f.room.ID, f.agent.ID)
		first, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || first.Result != "held" {
			t.Fatalf("first receipt=%+v err=%v", first, err)
		}
		firstNote := heldNote(t, s, f.room.ID)
		second := nextNormalTurn(t, s, f, f.turn, firstNote.ID)
		if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, f.room.ID); err != nil {
			t.Fatal(err)
		}
		if receipt, err := applyCandidate(t, s, second, f.agent.ID, 0, raw); err != nil || receipt.Result != "held" {
			t.Fatalf("second receipt=%+v err=%v", receipt, err)
		}
		var payload string
		if err := s.db.QueryRow(`SELECT payload_json FROM event WHERE kind='answer_drop_note_skipped' AND turn_id=?`, second.ID).Scan(&payload); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(payload, "no_open_member_room") {
			t.Fatalf("skip event payload=%q, want no_open_member_room", payload)
		}
		var notes int
		if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE ?`, f.room.ID, droppedReplyNotePrefix+"%").Scan(&notes); err != nil || notes != 0 {
			t.Fatalf("drop notes=%d err=%v, want none without an open member room", notes, err)
		}
	})
}

func TestAnswerHeldRetryNoteCarriesValidatorReason(t *testing.T) {
	s, f, _, lead := workerRecoveryFixture(t)
	ctx := context.Background()
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"status","expects_replies":[%q]}]}`, f.room.ID, lead.ID)
	want := "message 0: expects_replies is only allowed on a dispatcher's assignment message"
	receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.Error != want || receipt.ErrorClass != "semantic" {
		t.Fatalf("first receipt=%+v err=%v", receipt, err)
	}
	first := heldNote(t, s, f.room.ID)
	if !strings.Contains(first.Body, want) || strings.Contains(first.Body, "it was not one valid JSON answer object") {
		t.Fatalf("first held note=%q, want exact validator reason", first.Body)
	}
	second := nextNormalTurn(t, s, f, f.turn, first.ID)
	receipt, err = applyCandidate(t, s, second, f.agent.ID, 0, raw)
	if err != nil || receipt.Result != "held" || receipt.Error != want || receipt.ErrorClass != "semantic" {
		t.Fatalf("second receipt=%+v err=%v", receipt, err)
	}
	drop := latestDropNote(t, s, f.room.ID)
	if !strings.Contains(drop.Body, want) {
		t.Fatalf("drop note=%q, want validator reason %q", drop.Body, want)
	}
	recoveries, err := s.ListLeadRecoveries(ctx, lead.ID, f.project.ID)
	if err != nil || len(recoveries) != 1 || recoveries[0].Reason != answerHeldReason || !strings.Contains(recoveries[0].Evidence, want) {
		t.Fatalf("lead recoveries=%+v err=%v", recoveries, err)
	}
	var leadNote string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_recovery'
		ORDER BY n.id DESC LIMIT 1`, lead.ID).Scan(&leadNote); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(leadNote, "Reason: "+want) {
		t.Fatalf("lead note=%q, want exact validator reason", leadNote)
	}
	if _, _, err := s.DecideRecoveryAsAgent(ctx, recoveries[0].ID, lead.ID, "k-retry-validator", "retry", "", recoveries[0].Rev); err != nil {
		t.Fatalf("retry: %v", err)
	}
	var retryNote string
	if err := s.db.QueryRow(`SELECT body FROM message WHERE room_id=? AND body LIKE ? ORDER BY seq DESC LIMIT 1`, f.room.ID, heldReplyNotePrefix+"%").Scan(&retryNote); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(retryNote, "could not be delivered: "+want) || strings.Contains(retryNote, "it was not one valid JSON answer object") {
		t.Fatalf("retry note=%q, want exact validator reason", retryNote)
	}
	var heldKind string
	if err := s.db.QueryRow(`SELECT COALESCE(json_extract(result_json,'$.held_kind'),'') FROM receipt WHERE turn_id=? ORDER BY created_at DESC LIMIT 1`, f.turn.ID).Scan(&heldKind); err != nil && err != sql.ErrNoRows {
		t.Fatal(err)
	}
}

func TestRecoveryEvidenceCapOnlyNonHeld(t *testing.T) {
	long := strings.Repeat("x", 600)
	if got := recoveryEvidence(long); len([]rune(got)) != 241 || !strings.HasSuffix(got, "…") {
		t.Fatalf("recoveryEvidence length=%d, want 240 runes plus ellipsis", len([]rune(got)))
	}
	if got := heldDetail(long); len([]rune(got)) != 481 || !strings.HasSuffix(got, "…") {
		t.Fatalf("heldDetail length=%d, want 480 runes plus ellipsis", len([]rune(got)))
	}
}

func TestMissedMentionHeldKindAction(t *testing.T) {
	summary, action := droppedReplyAction(AnswerReceipt{HeldKind: "missed_mention", HeldReason: "correction_unavailable", Error: "message 0: @peer does not name a member of this room"})
	if summary != "Dropped: mentioned an address that cannot be reached here" || !strings.Contains(action, "resolve the mentions or contact the agent with dm_agent") {
		t.Fatalf("missed-mention action summary=%q action=%q", summary, action)
	}
	legacySummary, legacyAction := droppedReplyAction(AnswerReceipt{HeldReason: "correction_unavailable", Error: "message 0: @peer does not name a member of this room; valid mentions: @worker"})
	if legacySummary != "Dropped: the reply could not be delivered" || !strings.Contains(legacyAction, "one corrected JSON answer object") || strings.Contains(legacyAction, "resolve the mentions") {
		t.Fatalf("legacy receipt action summary=%q action=%q", legacySummary, legacyAction)
	}
}

func TestDroppedReplyActionsFollowCause(t *testing.T) {
	for name, tc := range map[string]struct {
		receipt      AnswerReceipt
		wantSummary  string
		wantAction   string
		wantNoAction string
	}{
		"semantic validation": {AnswerReceipt{HeldKind: "invalid_answer", HeldReason: "correction_unavailable", Error: "message 0 needs at least two proposed answers"}, "Dropped: the reply could not be delivered", "send one corrected JSON answer object", "fix the room"},
		"not a member":        {AnswerReceipt{HeldReason: "not_member", Error: "The agent is not a member of this room."}, "Dropped: the target room refused the reply", "fix the room membership or choose an open room", "corrected JSON answer"},
		"room closed":         {AnswerReceipt{HeldReason: "room_closed", Error: "This room is closing or closed."}, "Dropped: the target room refused the reply", "fix the room membership or choose an open room", "corrected JSON answer"},
		"dispatch failed":     {AnswerReceipt{HeldReason: "invalid_after_correction", Error: "dispatch_failed"}, "Dropped: the correction could not run", "the correction could not dispatch or run", "corrected JSON answer"},
	} {
		t.Run(name, func(t *testing.T) {
			summary, action := droppedReplyAction(tc.receipt)
			if summary != tc.wantSummary || !strings.Contains(action, tc.wantAction) || strings.Contains(action, tc.wantNoAction) {
				t.Fatalf("summary=%q action=%q, want summary %q action %q without %q", summary, action, tc.wantSummary, tc.wantAction, tc.wantNoAction)
			}
		})
	}
}

func TestUnknownRoomDetailCap(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		room, err := s.CreateRoom(ctx, Room{ProjectID: f.project.ID, Kind: "task", Title: fmt.Sprintf("cap %d", i), CreatedBy: "usr_answers"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(ctx, room.ID, "agent", f.agent.ID); err != nil {
			t.Fatal(err)
		}
	}
	var detail string
	var total int
	if err := s.Tx(ctx, func(tx *Tx) error {
		rooms, err := tx.agentRoomSnapshot(f.agent.ID)
		if err != nil {
			return err
		}
		total = len(rooms)
		detail, err = tx.unknownRoomDetail(f.agent.ID, "room_<script>"+strings.Repeat("x", 200), 3)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if total <= 16 {
		t.Fatalf("fixture rooms=%d, want more than the cap", total)
	}
	if !strings.HasPrefix(detail, "message 3 targets an unknown room room_?script?") {
		t.Fatalf("detail=%q, want sanitized target and index", detail)
	}
	if strings.Contains(detail, "<script>") || strings.Contains(detail, strings.Repeat("x", 200)) {
		t.Fatalf("detail quoted unsafe target text: %q", detail)
	}
	if want := fmt.Sprintf("and %d more", total-16); !strings.Contains(detail, want) {
		t.Fatalf("detail=%q, want %q beyond the 16-room cap", detail, want)
	}
}
