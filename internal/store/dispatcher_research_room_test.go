package store

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// spawnTrackDispatcher opens a fresh dispatcher track the way the lead's
// open_dispatcher_track tool does and returns the new dispatcher's card.
func spawnTrackDispatcher(t *testing.T, s *Store, f dispatcherTrackFixture, slug, track string) AgentCard {
	t.Helper()
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=100,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	var path string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.SpawnAgent(SpawnInput{RoomID: f.homeID, ActorKind: "agent", ActorID: f.lead,
			MachineID: "mch_d", Path: path, RoleKey: "dispatcher", Tool: "fake", Variant: "test", Model: "test",
			Provider: "fake", Slug: slug, KeyHash: "key_" + slug, Reason: "open track", NewRoutingTrack: &track})
		return err
	}); err != nil {
		t.Fatalf("open track: %v", err)
	}
	return card
}

// TestDispatcherTrackOwnsResearchRoomItCreated pins the rc.8 refusal: a
// freshly opened track's dispatcher could create a research task room but then
// got forbidden from spawning into it, adding an existing agent to it and
// closing it, because the research purpose kept the room unowned and every
// ownership check fell back to the project lead.
func TestDispatcherTrackOwnsResearchRoomItCreated(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	gunn := spawnTrackDispatcher(t, s, f, "gunn", "ux")

	var taskRoomID string
	if err := s.Tx(ctx, func(tx *Tx) error {
		room, err := tx.CreateTaskRoomAsTool(gunn.ID, f.projectID, "", "ux research", RoomPurposeResearch)
		if err != nil {
			return err
		}
		taskRoomID = room.ID
		return nil
	}); err != nil {
		t.Fatalf("create research task room: %v", err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, taskRoomID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != gunn.ID {
		t.Fatalf("research task room owner = %q; want the creating dispatcher %q", owner, gunn.ID)
	}

	var path string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	spawned, err := func() (card AgentCard, err error) {
		err = s.Tx(ctx, func(tx *Tx) error {
			card, err = tx.SpawnAgent(SpawnInput{RoomID: taskRoomID, ActorKind: "agent", ActorID: gunn.ID,
				MachineID: "mch_d", Path: path, RoleKey: "researcher", Tool: "fake", Variant: "test", Model: "test",
				Provider: "fake", KeyHash: "key_gunnres", Reason: "research the ux track"})
			return err
		})
		return card, err
	}()
	if err != nil {
		t.Fatalf("dispatcher spawn into its research room: %v (forbidden=%v)", err, errors.Is(err, ErrForbidden))
	}
	// The spawn answer card carries no ownership fields (it is built by hand
	// in SpawnAgent); the stored row is the contract.
	var spawnedOwner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, spawned.ID).Scan(&spawnedOwner); err != nil {
		t.Fatal(err)
	}
	if spawnedOwner != gunn.ID {
		t.Fatalf("spawned researcher owner = %q; want %q", spawnedOwner, gunn.ID)
	}

	// An existing researcher the track owns joins its own research room; a
	// researcher another coordinator owns stays refused by the own-both rule.
	roleID := mustRoleID(t, s, "researcher")
	own, err := s.CreateAgent(ctx, Agent{Slug: "gunnlex", ProjectID: f.projectID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "key_gunnlex", CreatedBy: gunn.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, own.ID); err != nil {
		t.Fatal(err)
	}
	if _, joined, err := s.AddExistingAgentToTaskRoom(ctx, gunn.ID, taskRoomID, own.ID); err != nil || !joined {
		t.Fatalf("add own researcher to research room: joined=%v err=%v (forbidden=%v)", joined, err, errors.Is(err, ErrForbidden))
	}
	foreign, err := s.CreateAgent(ctx, Agent{Slug: "leadlex", ProjectID: f.projectID, RoleID: roleID, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: "mch_d", CheckoutID: f.checkoutID, KeyHash: "key_leadlex", CreatedBy: f.lead})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle' WHERE id=?`, foreign.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddExistingAgentToTaskRoom(ctx, gunn.ID, taskRoomID, foreign.ID); err != nil {
		var foreignAgent *ForeignAgentError
		if !errors.As(err, &foreignAgent) || !errors.Is(err, ErrForbidden) {
			t.Fatalf("add lead-owned researcher to the track's room err = %v; want ForeignAgentError wrapping ErrForbidden", err)
		}
		if !strings.Contains(err.Error(), "leadlex") || !strings.Contains(err.Error(), "the project leader") {
			t.Fatalf("own-both refusal does not name the agent and its owner: %v", err)
		}
	} else {
		t.Fatalf("add lead-owned researcher to the track's room: want a refusal")
	}

	// roomRev reads s.db directly, so it must run before the Tx that will
	// hold the store's single connection.
	rev := roomRev(t, s, taskRoomID)
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(taskRoomID, gunn.ID, rev, false, "")
		return err
	}); err != nil {
		t.Fatalf("dispatcher close of its research room: %v (forbidden=%v)", err, errors.Is(err, ErrForbidden))
	}
}

// TestPersonAndLeadCreatedResearchRoomStayLeadOwned keeps the unchanged
// shapes: a research room a person or a project lead made keeps no agent
// owner and falls to the lead, whatever the project's dispatcher count (NULL
// follows whoever is lead later; a stored lead id would pin it to that
// agent).
func TestPersonAndLeadCreatedResearchRoomStayLeadOwned(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	room, err := s.CreateRoom(context.Background(), Room{ProjectID: f.projectID, Kind: "task", Title: "person research", Purpose: RoomPurposeResearch, CreatedBy: f.ownerUser})
	if err != nil {
		t.Fatal(err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, room.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		t.Fatalf("person-created research room owner = %q; want unowned (lead fallback)", owner)
	}
	leadRoom, err := s.CreateRoom(context.Background(), Room{ProjectID: f.projectID, Kind: "task", Title: "lead research", Purpose: RoomPurposeResearch, CreatedBy: f.lead})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM room WHERE id=?`, leadRoom.ID).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != "" {
		t.Fatalf("lead-created research room owner = %q; want unowned (lead fallback)", owner)
	}
}

// TestOtherTrackRefusedOnResearchRoom pins the typed refusal: a dispatcher
// acting on another track's research room keeps a forbidden that names the
// ownership gate, and every generic forbidden check still matches it.
func TestOtherTrackRefusedOnResearchRoom(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	gunn := spawnTrackDispatcher(t, s, f, "gunn", "ux")

	var taskRoomID string
	if err := s.Tx(ctx, func(tx *Tx) error {
		room, err := tx.CreateTaskRoomAsTool(gunn.ID, f.projectID, "", "ux research", RoomPurposeResearch)
		if err != nil {
			return err
		}
		taskRoomID = room.ID
		return nil
	}); err != nil {
		t.Fatalf("create research task room: %v", err)
	}

	var path string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SpawnAgent(SpawnInput{RoomID: taskRoomID, ActorKind: "agent", ActorID: f.dispA,
			MachineID: "mch_d", Path: path, RoleKey: "researcher", Tool: "fake", Variant: "test", Model: "test",
			Provider: "fake", KeyHash: "key_dispares", Reason: "spawn into another track's room"})
		return err
	})
	if !errors.Is(err, ErrRoomNotOwned) || !errors.Is(err, ErrForbidden) {
		t.Fatalf("other track spawn err = %v; want ErrRoomNotOwned wrapping ErrForbidden", err)
	}
	if _, _, err := s.AddExistingAgentToTaskRoom(ctx, f.dispA, taskRoomID, f.workerA); !errors.Is(err, ErrRoomNotOwned) {
		t.Fatalf("other track add err = %v; want ErrRoomNotOwned", err)
	}
	rev := roomRev(t, s, taskRoomID)
	err = s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(taskRoomID, f.dispA, rev, false, "")
		return err
	})
	if !errors.Is(err, ErrRoomNotOwned) {
		t.Fatalf("other track close err = %v; want ErrRoomNotOwned", err)
	}
	// The lead keeps project-wide reach: closing the track's room is allowed.
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, _, err := tx.CloseTaskRoomAsTool(taskRoomID, f.lead, rev, false, "")
		return err
	}); err != nil {
		t.Fatalf("lead close of the track's research room: %v", err)
	}
}
