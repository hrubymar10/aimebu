package store

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The system notes people read beside the agents they repair (the held-answer
// repair notes of answers.go and the stop notices of stop_notice.go) carry a
// short human `summary`, and the stop notices a `summary_link`, so the web can
// show people the line instead of the protocol body, which is stored unchanged.
// These tests pin the summary on every producer and the byte-identical body of
// the stop notice.

// finalAnswerHeldNote finds the missed-mention repair note, whose body opens with the missed-mention prefix rather than heldReplyNotePrefix.
func finalAnswerHeldNote(t *testing.T, s *Store, roomID string) Message {
	t.Helper()
	messages, err := s.ListMessagesAfter(context.Background(), roomID, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range messages {
		if strings.HasPrefix(m.Body, "Your final answer was held in message ") {
			return m
		}
	}
	t.Fatalf("no missed-mention note in %+v", messages)
	return Message{}
}

func TestHeldAnswerNotesCarryASummary(t *testing.T) {
	t.Run("invalid reply", func(t *testing.T) {
		s, f := answerFixture(t, false)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, "Handoff: all done, see the branch.")
		if err != nil || receipt.Result != "held" {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		note := heldNote(t, s, f.room.ID)
		if note.Summary != "Held: the reply could not be sent" || note.SummaryLink != "" {
			t.Fatalf("summary=%q link=%q", note.Summary, note.SummaryLink)
		}
	})
	t.Run("absent agent mention", func(t *testing.T) {
		s, f := answerFixture(t, false)
		if _, err := s.CreateAgent(context.Background(), Agent{Slug: "peer", ProjectID: f.project.ID, RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: "chk_test", KeyHash: "hash", CreatedBy: "usr_test"}); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@peer please review"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		note := finalAnswerHeldNote(t, s, f.room.ID)
		if note.Summary != "Held: mentioned an agent outside this room" || note.SummaryLink != "" {
			t.Fatalf("summary=%q link=%q", note.Summary, note.SummaryLink)
		}
	})
	t.Run("unresolved mention", func(t *testing.T) {
		s, f := answerFixture(t, false)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@agt_nobody please review"}]}`, f.room.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" || !strings.Contains(receipt.Error, "; valid mentions: ") {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		note := finalAnswerHeldNote(t, s, f.room.ID)
		if note.Summary != "Held: mentioned an address that does not exist here" || note.SummaryLink != "" {
			t.Fatalf("summary=%q link=%q", note.Summary, note.SummaryLink)
		}
	})
	t.Run("partly held reply", func(t *testing.T) {
		s, f := answerFixture(t, false)
		other := otherProjectRoom(t, s)
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"hello person"},{"room":%q,"body":"hello agent over there"}]}`, f.room.ID, other.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "committed" || len(receipt.HeldMessages) != 1 {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		messages, err := s.ListMessagesAfter(context.Background(), f.room.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range messages {
			if strings.HasPrefix(m.Body, partialHeldNotePrefix) {
				if m.Summary != "Held: part of the reply was not sent" || m.SummaryLink != "" {
					t.Fatalf("summary=%q link=%q", m.Summary, m.SummaryLink)
				}
				return
			}
		}
		t.Fatalf("no partial-hold note in %+v", messages)
	})
	t.Run("message to another agent refused", func(t *testing.T) {
		s, f := answerFixture(t, false)
		other := otherProjectRoom(t, s)
		if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,last_seen) VALUES ('mch_other','host2','hash',1,0,?)`, timestamp()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_other','prj_other','mch_other','/tmp/other/checkout')`); err != nil {
			t.Fatal(err)
		}
		peer, err := s.CreateAgent(context.Background(), Agent{Slug: "peer", ProjectID: "prj_other", RoleID: "role_test", Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_other", CheckoutID: "chk_other", KeyHash: "hash", CreatedBy: "usr_test"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddMember(context.Background(), other.ID, "agent", peer.ID); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"@peer please review"}]}`, other.ID)
		receipt, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw)
		if err != nil || receipt.Result != "held" {
			t.Fatalf("receipt=%+v err=%v", receipt, err)
		}
		messages, err := s.ListMessagesAfter(context.Background(), f.room.ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range messages {
			if strings.Contains(m.Body, "no person was asked about it") {
				if m.Summary != "Held: a message to another agent was not delivered" || m.SummaryLink != "" {
					t.Fatalf("summary=%q link=%q", m.Summary, m.SummaryLink)
				}
				return
			}
		}
		t.Fatalf("no undeliverable note in %+v", messages)
	})
}

func TestStopNoticeCarriesSummaryAndLink(t *testing.T) {
	s, f, _, lead := workerRecoveryFixture(t)
	actor, err := s.CreateAgent(context.Background(), Agent{Slug: "stop-coordinator", ProjectID: f.project.ID, RoleID: "role_test",
		Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID,
		KeyHash: "stop-coordinator-key", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, time.Now().UTC().Format(timestampLayout), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		return tx.NoteLeadOfStopUnlessActor(f.agent.ID, actor.ID)
	}); err != nil {
		t.Fatal(err)
	}
	var summary, link, roomID string
	if err := s.db.QueryRow(`SELECT m.summary,COALESCE(m.summary_link,''),m.room_id FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND n.wake_reason='worker_stopped'`, lead.ID).Scan(&summary, &link, &roomID); err != nil {
		t.Fatal(err)
	}
	if summary != fmt.Sprintf("%s stopped %s", actor.Slug, f.agent.Slug) {
		t.Fatalf("summary=%q", summary)
	}
	if link != fmt.Sprintf("/api/rooms/%s/agents/%s/output", roomID, f.agent.ID) || !strings.HasPrefix(link, "/") {
		t.Fatalf("link=%q", link)
	}
}

// Migration 177 adds the summary columns through ensureMessageSummaryColumns, whose pragma check makes a replayed migration skip the
// ALTERs (the replay failure an earlier migration hit on a non-idempotent CREATE INDEX). Running it twice on the same database changes
// nothing the second time.
func TestMigration177AddsMessageSummaryColumns(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m177.sqlite"), 176)
	defer db.Close()
	for pass := 0; pass < 2; pass++ {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := ensureMessageSummaryColumns(context.Background(), tx); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		for _, column := range []string{"summary", "summary_link"} {
			var present int
			if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('message') WHERE name=?`, column).Scan(&present); err != nil {
				t.Fatal(err)
			}
			if present != 1 {
				t.Fatalf("pass %d: column %s missing", pass, column)
			}
		}
	}
}
