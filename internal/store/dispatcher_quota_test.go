package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func dispatcherQuotaTestSpawnInput(t *testing.T, s *Store, f dispatcherTrackFixture, actorID, roomID, keyHash string) SpawnInput {
	t.Helper()
	var path string
	if err := s.db.QueryRow(`SELECT canonical_path FROM checkout WHERE id=?`, f.checkoutID).Scan(&path); err != nil {
		t.Fatal(err)
	}
	return SpawnInput{RoomID: roomID, ActorKind: "agent", ActorID: actorID, MachineID: "mch_d",
		Path: path, RoleKey: "worker", Tool: "fake", Variant: "test", Model: "m", Provider: "p", KeyHash: keyHash, Reason: "testing dispatcher quota"}
}

func TestMigration215DispatcherWorkerQuotaColumn(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "m215.sqlite"), 214)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('p215','p','/tmp/p','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO settings_project(project_id) VALUES ('p215')`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 215); err != nil {
		t.Fatal(err)
	}
	var quota int
	if err := db.QueryRow(`SELECT dispatcher_worker_quota FROM settings_project WHERE project_id='p215'`).Scan(&quota); err != nil || quota != 0 {
		t.Fatalf("migration 215 default quota=%d err=%v; want 0/unlimited", quota, err)
	}
	if _, err := db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=-1 WHERE project_id='p215'`); err == nil {
		t.Fatal("migration 215 accepted a negative dispatcher_worker_quota")
	}
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version=215`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 215); err != nil {
		t.Fatalf("migration 215 replay: %v", err)
	}
	if err := db.QueryRow(`SELECT dispatcher_worker_quota FROM settings_project WHERE project_id='p215'`).Scan(&quota); err != nil || quota != 0 {
		t.Fatalf("replayed quota=%d err=%v; want 0", quota, err)
	}
}

func TestDispatcherWorkerQuotaRefusesSpawnBeforeProjectCap(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=1,dispatcher_worker_quota=1,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	in := dispatcherQuotaTestSpawnInput(t, s, f, f.dispA, f.roomA, "key_over_quota")
	var err error
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err = tx.SpawnAgent(in)
		return err
	}); err == nil {
		t.Fatal("spawn over dispatcher quota succeeded")
	}
	var limit *SpawnLimitError
	if !errors.As(err, &limit) || limit.Kind != "dispatcher_quota" || limit.DispatcherID != f.dispA || limit.Workers != 2 || limit.Quota != 1 {
		t.Fatalf("spawn refusal = %#v; want SpawnLimitError{Kind: dispatcher_quota, dispatcher %s, 2, 1} (checked before max_live_agents)", err, f.dispA)
	}
	for _, want := range []string{"dispa", "2 live workers", "quota 1"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("quota refusal %q missing %q", err.Error(), want)
		}
	}
	// A zero quota is unlimited: the same spawn passes once the quota is cleared.
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=10,dispatcher_worker_quota=0,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	in.KeyHash = "key_unlimited"
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.SpawnAgent(in)
		return err
	}); err != nil {
		t.Fatalf("spawn with quota 0 = %v; want unlimited", err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, card.ID).Scan(&owner); err != nil || owner != f.dispA {
		t.Fatalf("spawned worker owner = %q, %v; want %s", owner, err, f.dispA)
	}
}

func TestDispatcherWorkerQuotaLeadSpawnNotCounted(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=1,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	// Dispatcher A already has two live owned workers and is over its quota of 1; a worker the lead spawns is
	// owned by the lead and does not count toward any dispatcher's quota.
	leadIn := dispatcherQuotaTestSpawnInput(t, s, f, f.lead, f.leadRoom, "key_lead_spawn")
	leadIn.RoleKey = "researcher"
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.SpawnAgent(leadIn)
		return err
	}); err != nil {
		t.Fatalf("lead spawn under full dispatcher quota = %v; want allowed", err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, card.ID).Scan(&owner); err != nil || owner != f.lead {
		t.Fatalf("lead-spawned researcher owner = %q, %v; want lead %s", owner, err, f.lead)
	}
	// The dispatcher's own spawn is still refused, so the lead's worker did not change its count.
	in := dispatcherQuotaTestSpawnInput(t, s, f, f.dispA, f.roomA, "key_disp_over_quota")
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SpawnAgent(in)
		return err
	}); !errors.As(err, new(*SpawnLimitError)) {
		t.Fatalf("dispatcher spawn over quota err = %v; want dispatcher_quota", err)
	}
}

func TestDispatcherWorkerQuotaResumeStoppedWorker(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=1,dispatcher_worker_quota=2,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	// Dispatcher A holds two live workers (workerA, workerAJoin) and workerAStop is stopped on its track; resuming
	// workerAStop would make three, over quota 2, and the quota is checked before the already-hit project cap.
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.workerAStop).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	var err error
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err = tx.SetAgentDesiredByAgent(f.workerAStop, f.dispA, "active", rev)
		return err
	}); err == nil {
		t.Fatal("resume over dispatcher quota succeeded")
	}
	var limit *SpawnLimitError
	if !errors.As(err, &limit) || limit.Kind != "dispatcher_quota" || limit.DispatcherID != f.dispA || limit.Workers != 2 || limit.Quota != 2 {
		t.Fatalf("resume refusal = %#v; want SpawnLimitError{Kind: dispatcher_quota, dispatcher %s, 2, 2} (checked before max_live_agents)", err, f.dispA)
	}
	// Raising the quota lets the same resume through.
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=10,dispatcher_worker_quota=3,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.workerAStop).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SetAgentDesiredByAgent(f.workerAStop, f.dispA, "active", rev)
		return err
	}); err != nil {
		t.Fatalf("resume under raised quota = %v; want allowed", err)
	}
}

func TestDispatcherQuotaFailedOverWorkersNotCounted(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET max_live_agents=10,dispatcher_worker_quota=1,spawn_rate_per_min=100 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispA).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	// Stopping dispatcher A fails its track over to the lead: its live workers move to the lead's ownership.
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "stopped", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var owner string
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, f.workerA).Scan(&owner); err != nil || owner != f.lead {
		t.Fatalf("workerA owner after failover = %q, %v; want lead %s", owner, err, f.lead)
	}
	// Reactivating dispatcher A does not bring the moved workers back to its track: with quota 1 it can spawn one
	// new worker (the failed-over workers no longer count against it) and a second is refused.
	if err := s.db.QueryRow(`SELECT desired_rev FROM agent WHERE id=?`, f.dispA).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.setAgentDesired(f.dispA, "user", f.ownerUser, "active", rev, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: f.projectID, Kind: "task", Title: "fresh-track", Purpose: RoomPurposeTask, CreatedBy: f.dispA})
	if err != nil {
		t.Fatal(err)
	}
	in := dispatcherQuotaTestSpawnInput(t, s, f, f.dispA, room.ID, "key_after_failover")
	var freshID string
	if err := s.Tx(ctx, func(tx *Tx) error {
		var card AgentCard
		var err error
		card, err = tx.SpawnAgent(in)
		freshID = card.ID
		return err
	}); err != nil {
		t.Fatalf("spawn under quota after failover = %v; want allowed (failed-over workers must not count)", err)
	}
	if err := s.db.QueryRow(`SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, freshID).Scan(&owner); err != nil || owner != f.dispA {
		t.Fatalf("fresh worker owner = %q, %v; want %s", owner, err, f.dispA)
	}
	in.KeyHash = "key_after_failover_second"
	if err := s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.SpawnAgent(in)
		return err
	}); err == nil {
		t.Fatal("second spawn over dispatcher quota succeeded")
	} else {
		var limit *SpawnLimitError
		if !errors.As(err, &limit) || limit.Kind != "dispatcher_quota" || limit.DispatcherID != f.dispA || limit.Workers != 1 || limit.Quota != 1 {
			t.Fatalf("second spawn refusal = %#v; want dispatcher_quota {1,1} for %s", err, f.dispA)
		}
	}
}

func TestDispatcherQuotaLivePredicateCountsSameAsProjectCap(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	if _, err := s.db.Exec(`UPDATE settings_project SET dispatcher_worker_quota=1 WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	// Stopped workers do not count and a stopped non-core agent is still moved with the track, while a stopped
	// worker on the same track is excluded from the live count.
	var workers int
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		var flowKey string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, f.projectID).Scan(&flowKey); err != nil {
			return err
		}
		var err error
		workers, err = tx.liveMeteredAgentsForOwner(f.projectID, f.dispA, flowKey, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if workers != 2 {
		t.Fatalf("live workers owned by dispA = %d; want 2 (workerA + workerAJoin, not stopped workerAStop)", workers)
	}
}

func TestTeamFlowMigrationRejectsDispatcherWorkerQuotaOutsideRange(t *testing.T) {
	t.Parallel()
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	for _, bad := range []int{-1, 101} {
		quota := bad
		in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev, Dispatcher: target,
			Settings: TeamSetupSettings{DispatcherWorkerQuota: &quota}}
		if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in); !errors.Is(err, ErrTeamFlowMigration) || !strings.Contains(err.Error(), "dispatcher_worker_quota") {
			t.Fatalf("preview quota %d: %v; want dispatcher_worker_quota validation error", bad, err)
		}
		if err := f.s.Tx(ctx, func(tx *Tx) error {
			_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in)
			return err
		}); !errors.Is(err, ErrTeamFlowMigration) || !strings.Contains(err.Error(), "dispatcher_worker_quota") {
			t.Fatalf("begin quota %d: %v; want dispatcher_worker_quota validation error", bad, err)
		}
		var migrations, storedQuota int
		var flowKey string
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&migrations); err != nil {
			t.Fatal(err)
		}
		if err := f.s.db.QueryRow(`SELECT dispatcher_worker_quota FROM settings_project WHERE project_id=?`, f.project.ID).Scan(&storedQuota); err != nil {
			t.Fatal(err)
		}
		if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&flowKey); err != nil {
			t.Fatal(err)
		}
		if migrations != 0 || storedQuota != 0 || flowKey != "leader-workers" {
			t.Fatalf("quota %d changed state: migrations=%d quota=%d flow=%q", bad, migrations, storedQuota, flowKey)
		}
	}
	allowed := 100
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev, Dispatcher: target,
		Settings: TeamSetupSettings{DispatcherWorkerQuota: &allowed}}
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in); err != nil {
		t.Fatalf("preview quota 100: %v", err)
	}
}
