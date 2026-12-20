package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAgentMayManageOwnershipMatrix(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	type testCase struct {
		name, actor, kind, target string
		allow                     bool
	}
	cases := []testCase{
		{"lead owns every agent", f.lead, "agent", f.workerB, true},
		{"lead owns every room", f.lead, "room", f.roomB, true},
		{"dispatcher A manages its own worker", f.dispA, "agent", f.workerA, true},
		{"dispatcher A manages its own room", f.dispA, "room", f.roomA, true},
		{"dispatcher A manages its routing room", f.dispA, "room", f.routeA, true},
		{"dispatcher A cannot manage dispatcher B worker", f.dispA, "agent", f.workerB, false},
		{"dispatcher A cannot manage dispatcher B room", f.dispA, "room", f.roomB, false},
		{"dispatcher A cannot manage dispatcher B routing room", f.dispA, "room", f.routeB, false},
		{"dispatcher A cannot manage a lead-owned worker", f.dispA, "agent", f.leadWorker, false},
		{"dispatcher A cannot manage a lead-owned room", f.dispA, "room", f.leadRoom, false},
		{"dispatcher B manages its own worker", f.dispB, "agent", f.workerB, true},
		{"dispatcher B cannot manage dispatcher A worker", f.dispB, "agent", f.workerA, false},
		{"dispatcher B cannot manage dispatcher A room", f.dispB, "room", f.roomA, false},
		{"worker cannot manage", f.workerA, "agent", f.workerB, false},
		{"worker cannot manage a room", f.workerA, "room", f.roomA, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := s.Tx(ctx, func(tx *Tx) error {
				return tx.agentMayManage(tc.actor, tc.kind, tc.target, "test action")
			})
			if tc.allow && err != nil {
				t.Fatalf("agentMayManage(%s,%s)=%v, want nil", tc.actor, tc.target, err)
			}
			if !tc.allow && !errors.Is(err, ErrForbidden) {
				t.Fatalf("agentMayManage(%s,%s)=%v, want forbidden", tc.actor, tc.target, err)
			}
		})
	}
	// Another project's lead is not project-wide outside its own project.
	otherFolder := filepath.Join(t.TempDir(), "other")
	if err := os.MkdirAll(otherFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateProject(ctx, Project{Name: "other", Folder: otherFolder})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_other',?,'mch_d',?)`, other.ID, otherFolder); err != nil {
		t.Fatal(err)
	}
	otherHome, err := s.CreateRoom(ctx, Room{ProjectID: other.ID, Kind: "home", Title: "Home", CreatedBy: "usr_other"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, other.ID); err != nil {
		t.Fatal(err)
	}
	otherLead, err := s.CreateAgent(ctx, Agent{Slug: "otherlead", ProjectID: other.ID, RoleID: mustRoleID(t, s, "leader"), Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: "chk_other", KeyHash: "other", CreatedBy: "usr_other"})
	if err != nil {
		t.Fatal(err)
	}
	otherWorker, err := s.CreateAgent(ctx, Agent{Slug: "otherworker", ProjectID: other.ID, RoleID: mustRoleID(t, s, "worker"), Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_d", CheckoutID: "chk_other", KeyHash: "other2", CreatedBy: otherLead.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='active',observed='idle',home_room_id=? WHERE id IN (?,?)`, otherHome.ID, otherLead.ID, otherWorker.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		return tx.agentMayManage(f.lead, "agent", otherWorker.ID, "test action")
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-project lead manage = %v, want forbidden", err)
	}
	// ownerOf* reads the stored assigner, never the project's oldest dispatcher or created_by.
	for _, tc := range []struct{ kind, target, want string }{
		{"agent", f.workerA, f.dispA},
		{"agent", f.workerB, f.dispB},
		{"room", f.roomA, f.dispA},
		{"room", f.roomB, f.dispB},
		{"room", f.routeA, f.dispA},
		{"room", f.routeB, f.dispB},
	} {
		var got string
		err := s.Tx(ctx, func(tx *Tx) error {
			if tc.kind == "agent" {
				got, err = ownerOfAgent(tx.ctx, tx.tx, tc.target)
			} else {
				got, err = ownerOfRoom(tx.ctx, tx.tx, tc.target)
			}
			return err
		})
		if err != nil || got != tc.want {
			t.Fatalf("ownerOf%s(%s)=%q,%v want %q", tc.kind, tc.target, got, err, tc.want)
		}
	}
}

func TestAgentMayManageWrappersForCommandsAndSchedules(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if err := s.AgentMayManageAgent(ctx, f.dispB, f.workerA, "list commands"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B listing A commands = %v, want forbidden", err)
	}
	if err := s.AgentMayManageAgent(ctx, f.dispA, f.workerA, "list commands"); err != nil {
		t.Fatalf("dispatcher A listing own worker commands = %v", err)
	}
	if err := s.AgentMayManageRoom(ctx, f.dispB, f.roomA, "schedules"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dispatcher B managing A schedules = %v, want forbidden", err)
	}
	if err := s.AgentMayManageRoom(ctx, f.dispA, f.roomA, "schedules"); err != nil {
		t.Fatalf("dispatcher A managing own schedules = %v", err)
	}
	if err := s.AgentMayManageRoom(ctx, f.lead, f.roomB, "schedules"); err != nil {
		t.Fatalf("lead managing B schedules = %v", err)
	}
}
