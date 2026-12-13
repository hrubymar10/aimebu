package store

import (
	"context"
	"testing"
	"time"
)

// The one switch off (the v2.0 default) keeps a stored preference out of every
// delivery and out of the turn snapshot: the launch uses the harness default,
// and the stored value itself is not rewritten.
func TestDispatchEffortSwitchOffIgnoresTheStoredPreference(t *testing.T) {
	t.Setenv("AIMEBU_EFFORT", "0")
	s, _, room, worker, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude',effort_preference='high' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "work"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, worker.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch: ready=%t %v", ready, err)
	}
	if delivery.Agent.Effort != nil {
		t.Fatalf("the switch off must send no effort, got %q", *delivery.Agent.Effort)
	}
	var effective, provider any
	var source string
	if err := s.db.QueryRow(`SELECT effort_effective,effort_source,effort_provider_value FROM turn WHERE id=?`, delivery.TurnID).
		Scan(&effective, &source, &provider); err != nil {
		t.Fatal(err)
	}
	if effective != nil || provider != nil || source != "unknown" {
		t.Fatalf("turn snapshot = %v %q %v, want unknown with no level", effective, source, provider)
	}
	var stored *string
	if err := s.db.QueryRow(`SELECT effort_preference FROM agent WHERE id=?`, worker.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == nil || *stored != "high" {
		t.Fatal("the stored preference must stay untouched")
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled',ended_at=? WHERE id=?`,
		time.Now().UTC().Add(-3*time.Second).Format(timestampLayout), delivery.TurnID); err != nil {
		t.Fatal(err)
	}
}
