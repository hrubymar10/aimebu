package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

func personChangeStoreFixture(t *testing.T) (*Store, executionFixture, string, Agent, Agent) {
	t.Helper()
	s, f, owner, lead := workerRecoveryFixture(t)
	dispatcher, err := s.CreateAgent(context.Background(), Agent{Slug: "change-dispatcher", ProjectID: f.project.ID, RoleID: "role_dispatcher_default",
		Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID,
		KeyHash: "change-dispatcher-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	joined, err := s.AgentInRoom(context.Background(), dispatcher.ID, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !joined {
		if err := s.AddMember(context.Background(), f.room.ID, "agent", dispatcher.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	return s, f, owner, lead, dispatcher
}

func TestPersonSwitchAndResumeCoalesceForLeadAndDispatcherInStore(t *testing.T) {
	s, f, owner, lead, dispatcher := personChangeStoreFixture(t)
	for _, change := range []struct{ action, before, after string }{
		{"switched", "fake/test/test/test", "claude/native/anthropic/haiku"},
		{"resumed", "stopped", "active"},
		{"resumed", "stopped", "active"},
	} {
		if err := s.Tx(context.Background(), func(tx *Tx) error {
			return tx.NotePersonAgentChange(f.agent.ID, owner, change.action, change.before, change.after, f.room.ID)
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, recipient := range []Agent{lead, dispatcher} {
		var count int
		var body string
		if err := s.db.QueryRow(`SELECT COUNT(*),MAX(m.body) FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='agent_changed'`, recipient.ID).Scan(&count, &body); err != nil {
			t.Fatal(err)
		}
		if count != 1 || !strings.Contains(body, "switched") || strings.Count(body, "resumed") != 2 {
			t.Fatalf("recipient %s: count=%d body=%q", recipient.ID, count, body)
		}
	}
	var selfCount int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note WHERE agent_id=? AND wake_reason='agent_changed'`, f.agent.ID).Scan(&selfCount); err != nil || selfCount != 0 {
		t.Fatalf("changed agent woke itself: count=%d err=%v", selfCount, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE ?`, f.agent.ID, "%resumed @"+f.agent.ID+"%").Scan(&selfCount); err != nil || selfCount != 0 {
		t.Fatalf("room line woke changed agent: count=%d err=%v", selfCount, err)
	}
	queued, err := s.QueuedAgentIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(queued, lead.ID) || slices.Contains(queued, dispatcher.ID) {
		t.Fatalf("change notes became dispatchable before the coalescing minute: %v", queued)
	}
	if _, err := s.db.Exec(`UPDATE note SET created_at=? WHERE wake_reason='agent_changed'`, time.Now().UTC().Add(-61*time.Second).Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	queued, err = s.QueuedAgentIDs(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(queued, lead.ID) || !slices.Contains(queued, dispatcher.ID) {
		t.Fatalf("change notes did not become dispatchable after the coalescing minute: %v", queued)
	}
}

func TestPersonStopCopiesLeadOutputNoticeToDispatcherInStore(t *testing.T) {
	s, f, owner, lead, dispatcher := personChangeStoreFixture(t)
	if _, err := s.db.Exec(`UPDATE turn SET started_at=? WHERE id=?`, time.Now().UTC().Format(timestampLayout), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	personStop(t, s, f.agent.ID, owner)
	for _, recipient := range []Agent{lead, dispatcher} {
		notes := outputSources(t, s, recipient.ID, "worker_stopped")
		if len(notes) != 1 || notes[0].OutputSource == nil || notes[0].OutputSource.AgentID != f.agent.ID || notes[0].OutputSource.TurnID != f.turn.ID {
			t.Fatalf("recipient %s: stop notes=%+v", recipient.ID, notes)
		}
	}
}
