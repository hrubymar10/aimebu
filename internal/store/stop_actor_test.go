package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAgentStopNoticeNamesTheActor(t *testing.T) {
	s, f, owner, lead := workerRecoveryFixture(t)
	actor, err := s.CreateAgent(context.Background(), Agent{Slug: "stop-coordinator", ProjectID: f.project.ID, RoleID: "role_test",
		Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: f.agent.MachineID, CheckoutID: f.agent.CheckoutID,
		KeyHash: "stop-coordinator-key", CreatedBy: owner})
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
	var body string
	if err := s.db.QueryRow(`SELECT m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND n.wake_reason='worker_stopped'`, lead.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "stop-coordinator stopped "+f.agent.Slug) {
		t.Fatalf("agent actor missing from stop notice: %q", body)
	}
}
