package store

import (
	"context"
	"testing"
)

// The finished-unseen label and the ask routing must agree for an agent with
// no durable owner: a person-spawned worker's flagged message is the people's
// to see (workerAskManager leaves its ask with the people too), not something
// a project lead silently manages by fallback.
func TestFinishedUnseenOfAPersonSpawnedWorkerIsThePeoples(t *testing.T) {
	s, f := answerFixture(t, false)
	ctx := context.Background()
	lead, err := s.CreateAgent(ctx, Agent{Slug: "flaglead", ProjectID: f.project.ID, RoleID: mustRoleID(t, s, "leader"), Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test", CheckoutID: f.agent.CheckoutID, KeyHash: "flag-lead-key", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',outcome='completed',settle='settled' WHERE id=?`, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: f.agent.ID, Body: "the scratch server is still up, needs a decision", NeedsAttention: true}); err != nil {
		t.Fatal(err)
	}
	view, err := s.RoomForUserProject(ctx, f.project.ID, "usr_answers", f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !view.FinishedUnseen {
		t.Fatal("the room hides a person-spawned worker's flagged message behind the lead fallback, though its ask goes to the people")
	}
	var route managerRoute
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		route, err = tx.workerAskManager(f.project.ID, f.room.ID, f.agent.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if route.ID != "" || route.Room != "" {
		t.Fatalf("person-spawned worker ask route = %+v, want people (the label must match)", route)
	}
}
