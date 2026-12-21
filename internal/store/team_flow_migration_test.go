package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func flowMigrationFixture(t *testing.T, key string) (*membersFixture, TeamSetupResult) {
	t.Helper()
	f := newMembersFixture(t)
	target := TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamSetupInput{FlowKey: key, Leader: target}
	if flowHasCoreRole(key, "dispatcher") {
		in.Dispatcher = &target
	}
	if flowHasCoreRole(key, "advisor") {
		in.Advisor = &target
	}
	var result TeamSetupResult
	if err := f.s.Tx(t.Context(), func(tx *Tx) error {
		var err error
		result, err = tx.CreateTeamSetup(f.project.ID, f.alice, in)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return f, result
}

func TestFlowMigrationRejectsReviewerSettingBeforeDrain(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	bad := "sometimes"
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev, Settings: TeamSetupSettings{ReviewerAgents: &bad}}
	if _, err := f.s.PreviewTeamFlowMigration(t.Context(), f.project.ID, f.alice, in); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("preview: %v", err)
	}
	if err := f.s.Tx(t.Context(), func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("begin: %v", err)
	}
	var count int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("migration count=%d err=%v", count, err)
	}
}

func TestFlowMigrationAtoBKeepsLeaderAndWorkers(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	var generalID string
	if err := f.s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key='general'`, f.project.ID).Scan(&generalID); err != nil {
		t.Fatal(err)
	}
	var worker AgentCard
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		worker, err = tx.SpawnAgent(SpawnInput{RoomID: generalID, ActorKind: "user", ActorID: f.alice, MachineID: "mch_members", Path: f.project.Folder, Slug: "worker-one", RoleKey: "worker", Tool: "fake", Variant: "test", Model: "test", Provider: "fake"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev, Dispatcher: target}
	plan, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev})
	if err != nil || plan.CanApply || len(plan.Roles) != 4 || plan.Roles[1].Status != "new" {
		t.Fatalf("plan without target: %+v %v", plan, err)
	}
	preview, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in)
	if err != nil || !preview.CanApply || len(preview.Roles) != 4 || preview.Roles[0].Status != "kept" || preview.Roles[1].Status != "new" || preview.Roles[2].Status != "kept" {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	for _, role := range preview.Roles {
		if role.Agents == nil {
			t.Fatalf("preview role %s has nil agents", role.RoleKey)
		}
	}
	encoded, err := json.Marshal(preview)
	if err != nil || !strings.Contains(string(encoded), `"agents":[]`) {
		t.Fatalf("empty role agents must be JSON arrays: %s %v", encoded, err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	if err != nil || len(controls) != 1 {
		t.Fatalf("apply controls: %+v %v", controls, err)
	}
	state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
	if err != nil || state.Key != "leader-dispatcher" || state.Rev != setup.Flow.Rev+1 {
		t.Fatalf("state: %+v %v", state, err)
	}
	var role string
	if err := f.s.db.QueryRow(`SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, worker.ID).Scan(&role); err != nil || role != "worker" {
		t.Fatalf("worker: %q %v", role, err)
	}
	messages, err := f.s.ListMessagesAfter(ctx, generalID, 0)
	if err != nil {
		t.Fatal(err)
	}
	notices := 0
	for _, message := range messages {
		if strings.Contains(message.Body, "The team flow changed from") {
			notices++
		}
	}
	if notices == 0 {
		t.Fatalf("notices=%d", notices)
	}
	for _, message := range messages {
		if strings.Contains(message.Body, "You remain the project leader") || strings.Contains(message.Body, "Your role rules on the next turn") {
			t.Fatalf("leader's private rules leaked to general: %q", message.Body)
		}
	}
	homeMessages, err := f.s.ListMessagesAfter(ctx, f.home.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	leaderNotice := false
	for _, message := range homeMessages {
		leaderNotice = leaderNotice || strings.Contains(message.Body, "You remain the project leader") &&
			!strings.Contains(message.Body, "Report to the leader") && strings.Contains(message.Body, "Use home and routing")
	}
	if !leaderNotice {
		t.Fatal("leader's role-specific notice missing from home")
	}
}

func TestFlowMigrationReactivatesStoppedDispatcher(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	toA := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, toA); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET overall_deadline='2000-01-01T00:00:00.000000000Z' WHERE agent_id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := f.s.db.QueryRow(`SELECT team_flow_rev FROM project WHERE id=?`, f.project.ID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "other", Provider: "fake"}
	toB := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: rev, Dispatcher: target}
	changed := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: rev, Dispatchers: []TeamSetupDispatcher{{TeamSetupTarget: *target, Track: "routing-2"}}}
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, changed); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("stopped dispatcher moving track preview: %v", err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, changed); return err }); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("stopped dispatcher moving track begin: %v", err)
	}
	plan, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: rev})
	if err != nil || plan.CanApply || plan.Roles[1].Status != "new" {
		t.Fatalf("reactivation plan: %+v %v", plan, err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, toB); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var desired string
	if err := f.s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, dispatcherID).Scan(&desired); err != nil || desired != "active" {
		progress, _ := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
		t.Fatalf("dispatcher reactivated: %q %v progress=%+v", desired, err, progress)
	}
	var switchedModel string
	if err := f.s.db.QueryRow(`SELECT model FROM agent_switch WHERE agent_id=?`, dispatcherID).Scan(&switchedModel); err != nil || switchedModel != "other" {
		t.Fatalf("reactivated model switch: %q %v", switchedModel, err)
	}
	var handoffStatus string
	if err := f.s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&handoffStatus); err != nil || handoffStatus != "automatic" {
		t.Fatalf("stopped session must not be asked for another handoff: %q %v", handoffStatus, err)
	}
	var count int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND r.role_key='dispatcher'`, f.project.ID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dispatcher identity not reused: %d %v", count, err)
	}
}

func TestFlowMigrationReactivationPreparesNewSpawnAndToolsKey(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET overall_deadline='2000-01-01T00:00:00.000000000Z' WHERE agent_id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var generation int
	var rev int64
	if err := f.s.db.QueryRow(`SELECT generation,desired_rev FROM agent WHERE id=?`, dispatcherID).Scan(&generation, &rev); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AckAgentControl(ctx, dispatcherID, generation, fmt.Sprint(rev)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var flowRev int64
	if err := f.s.db.QueryRow(`SELECT team_flow_rev FROM project WHERE id=?`, f.project.ID).Scan(&flowRev); err != nil {
		t.Fatal(err)
	}
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: flowRev, Dispatcher: target})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	if err != nil || len(controls) != 1 || controls[0].ID != dispatcherID || controls[0].Generation != generation+1 {
		t.Fatalf("reactivation control: %+v %v", controls, err)
	}
	spawn, pending, err := f.s.PendingSpawnByID(ctx, dispatcherID)
	if err != nil || !pending || spawn.Generation != generation+1 || spawn.DesiredRev != controls[0].DesiredRev {
		t.Fatalf("reactivation must issue a new spawn with agent tools key: %+v pending=%v err=%v", spawn, pending, err)
	}
}

func TestFlowMigrationCreatesMissingLeaderFromCustom(t *testing.T) {
	f := newMembersFixture(t)
	ctx := t.Context()
	custom, err := f.s.ApplyTeamFlow(ctx, f.project.ID, f.alice, "custom", 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: custom.Rev, Leader: target}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	if err != nil || len(controls) != 1 || controls[0].RoleKey != "leader" {
		t.Fatalf("new leader controls: %+v %v", controls, err)
	}
	var key string
	if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&key); err != nil || key != "leader-workers" {
		t.Fatalf("flow after new leader: %q %v", key, err)
	}
}

func TestFlowMigrationUnexpectedHandoffFailsOnlyMigration(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	id := setup.Agents[1].AgentID
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		active, err := tx.AgentInActiveFlowMigration(id)
		if err != nil || !active {
			t.Fatalf("active switch guard: %v %v", active, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET status='started' WHERE agent_id=?`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatalf("dispatcher must continue: %v", err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "failed" || progress.Error == "" {
		t.Fatalf("failed progress: %+v %v", progress, err)
	}
}

func TestFlowMigrationApplyingDeadline(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev, Dispatcher: target}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE team_flow_migration SET state='applying',applied_at=? WHERE project_id=?`, time.Now().UTC().Add(-16*time.Minute).Format(timestampLayout), f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE team_flow_migration_agent SET action='spawn',state='running' WHERE role_key='leader'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, setup.Agents[0].AgentID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "applying" {
		t.Fatalf("switch still inside its window: %+v %v", progress, err)
	}
	if _, err := f.s.db.Exec(`UPDATE team_flow_migration SET applied_at=? WHERE project_id=?`, time.Now().UTC().Add(-21*time.Minute).Format(timestampLayout), f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	progress, err = f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "failed" || progress.Error == "" {
		t.Fatalf("deadline progress: %+v %v", progress, err)
	}
}

func TestFlowMigrationPreviewSkipsStoppedDepartingRole(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	if _, err := f.s.db.Exec(`UPDATE agent SET desired='stopped',observed='stopped' WHERE id=?`, setup.Agents[1].AgentID); err != nil {
		t.Fatal(err)
	}
	preview, err := f.s.PreviewTeamFlowMigration(t.Context(), f.project.ID, f.alice,
		TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev})
	if err != nil {
		t.Fatal(err)
	}
	for _, role := range preview.Roles {
		if role.RoleKey == "dispatcher" {
			t.Fatalf("stopped departing role in preview: %+v", preview.Roles)
		}
	}
}

func TestFlowMigrationPreviewSkipsLeavingAgentConflicts(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	if err := f.s.AddMember(ctx, f.other.ID, "agent", dispatcherID); err != nil {
		t.Fatal(err)
	}
	flow, err := f.s.PreviewTeamFlow(ctx, f.project.ID, f.alice, "leader-advisor")
	if err != nil {
		t.Fatal(err)
	}
	preexisting := false
	for _, conflict := range flow.Conflicts {
		preexisting = preexisting || conflict.AgentID == dispatcherID
	}
	if !preexisting {
		t.Fatal("fixture lacks a departing-agent conflict")
	}
	preview, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice,
		TeamFlowMigrationInput{FlowKey: "leader-advisor", FlowRev: setup.Flow.Rev})
	if err != nil {
		t.Fatal(err)
	}
	for _, conflict := range preview.Conflicts {
		if conflict.AgentID == dispatcherID {
			t.Fatalf("departing dispatcher should not need a removal choice: %+v", conflict)
		}
	}
}

func TestFlowMigrationProgressShowsPlannedAdvisorDuringDrain(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	advisor := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", Name: "lena"}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice,
			TeamFlowMigrationInput{FlowKey: "leader-advisor", FlowRev: setup.Flow.Rev, Advisor: advisor})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "draining" {
		t.Fatalf("progress=%+v %v", progress, err)
	}
	found := false
	for _, agent := range progress.Agents {
		if agent.RoleKey == "advisor" {
			found = true
			if agent.Action != "spawn" || agent.State != "waiting" || agent.Slug != "lena" {
				t.Fatalf("planned advisor=%+v", agent)
			}
		}
	}
	if !found {
		t.Fatalf("planned advisor missing during drain: %+v", progress.Agents)
	}
}

func TestFlowMigrationRecoveryBlockedDepartureUsesAutomaticHandoffAndNotifiesReadyAgent(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	if _, err := f.s.db.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	var sessionID string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=? LIMIT 1`, dispatcherID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	lost, err := f.s.RecordTurn(ctx, Turn{AgentID: dispatcherID, SessionID: sessionID, RoomID: f.home.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='lost',settle='settled' WHERE id=?`, lost.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&status); err != nil || status != "automatic" {
		t.Fatalf("blocked agent handoff=%q %v", status, err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "draining" {
		t.Fatalf("blocked drain: %+v %v", progress, err)
	}
	var leaderState string
	if err := f.s.db.QueryRow(`SELECT state FROM team_flow_migration_agent WHERE migration_id=? AND agent_id=?`, progress.ID, setup.Agents[0].AgentID).Scan(&leaderState); err != nil || leaderState != "done" {
		t.Fatalf("ready leader state=%q %v", leaderState, err)
	}
	countReady := func() int {
		t.Helper()
		var count int
		if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE 'The team flow is changing from %'`, f.home.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	if countReady() != 1 {
		t.Fatalf("ready notice count=%d", countReady())
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil || countReady() != 1 {
		t.Fatalf("duplicate ready notice count=%d err=%v", countReady(), err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed' WHERE id=?`, lost.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped',recovery_block=0 WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	progress, err = f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "done" || countReady() != 1 {
		t.Fatalf("migration after recovery: %+v ready=%d %v", progress, countReady(), err)
	}
}

func TestFlowMigrationPendingHandoffFallsBackWhenAgentStops(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var status, turnID string
	if err := f.s.db.QueryRow(`SELECT status,turn_id FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&status, &turnID); err != nil || status != "pending" || turnID == "" {
		t.Fatalf("expected pending handoff: %q %q %v", status, turnID, err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped',recovery_block=1 WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var reason, exec string
	if err := f.s.db.QueryRow(`SELECT status,error FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&status, &reason); err != nil || status != "automatic" || !strings.Contains(reason, "unavailable") {
		t.Fatalf("stopped agent handoff=%q reason=%q err=%v", status, reason, err)
	}
	if err := f.s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, turnID).Scan(&exec); err != nil || exec != "killed" {
		t.Fatalf("pending handoff turn=%q %v", exec, err)
	}
}

func TestFlowMigrationStallIgnoresRecoveredLostTurn(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	var sessionID string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=? LIMIT 1`, leaderID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	lost, err := f.s.RecordTurn(ctx, Turn{AgentID: leaderID, SessionID: sessionID, RoomID: f.home.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='lost',settle='settled',started_at='2000-01-01T00:00:00.000000000Z' WHERE id=?`, lost.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.AppendEvent(Event{Kind: "recovery_override", ProjectID: f.project.ID, RoomID: f.home.ID, AgentID: leaderID, TurnID: lost.ID, PayloadJSON: "{}"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RecordTurn(ctx, Turn{AgentID: leaderID, SessionID: sessionID, RoomID: f.home.ID, Attempt: 1, Mode: "normal", Exec: "running"}); err != nil {
		t.Fatal(err)
	}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatcher: &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.StalledSince != "" {
		t.Fatalf("recovered turn must not mark a recent drain as stalled: %+v %v", progress, err)
	}
}

func TestFlowMigrationRetriesTransientDrainError(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	dispatcherID := setup.Agents[1].AgentID
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='idle',recovery_block=0 WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET status='waiting' WHERE agent_id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`CREATE TRIGGER fail_migration_drain BEFORE UPDATE ON team_flow_migration_agent WHEN NEW.state='draining' BEGIN SELECT RAISE(ABORT,'temporary drain failure'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var attempts int
	if err := f.s.db.QueryRow(`SELECT state,drain_errors FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&state, &attempts); err != nil || state != "draining" || attempts != 1 {
		t.Fatalf("transient error state=%q attempts=%d err=%v", state, attempts, err)
	}
	var handoffState string
	var handoffTurnCount int
	if err := f.s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&handoffState); err != nil || handoffState != "waiting" {
		t.Fatalf("handoff write escaped savepoint: status=%q err=%v", handoffState, err)
	}
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM switch_handoff_turn WHERE agent_id=?`, dispatcherID).Scan(&handoffTurnCount); err != nil || handoffTurnCount != 0 {
		t.Fatalf("handoff turn escaped savepoint: count=%d err=%v", handoffTurnCount, err)
	}
	if _, err := f.s.db.Exec(`DROP TRIGGER fail_migration_drain`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT state,drain_errors FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&state, &attempts); err != nil || state != "draining" || attempts != 0 {
		t.Fatalf("recovered drain state=%q attempts=%d err=%v", state, attempts, err)
	}
}

func TestFlowMigrationDrainErrorStopsAfterThreeAttempts(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`CREATE TRIGGER fail_migration_drain BEFORE UPDATE ON team_flow_migration_agent WHEN NEW.state='draining' BEGIN SELECT RAISE(ABORT,'temporary drain failure'); END`); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= flowMigrationDrainErrorLimit; attempt++ {
		if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
			t.Fatal(err)
		}
		var state string
		var count int
		if err := f.s.db.QueryRow(`SELECT state,drain_errors FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&state, &count); err != nil {
			t.Fatal(err)
		}
		want := "draining"
		if attempt == flowMigrationDrainErrorLimit {
			want = "failed"
		}
		if state != want || count != attempt {
			t.Fatalf("attempt %d state=%q count=%d want=%q", attempt, state, count, want)
		}
	}
}

func TestFlowMigrationFailedDrainCancelsPendingHandoff(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	var turnID string
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var roomID string
		if err := tx.tx.QueryRowContext(ctx, `SELECT room_id FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&roomID); err != nil {
			return err
		}
		return tx.beginSwitchHandoffTurn(dispatcherID, roomID, 0)
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT turn_id FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&turnID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET status='started' WHERE agent_id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var migrationState, handoffState, turnExec string
	if err := f.s.db.QueryRow(`SELECT state FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&migrationState); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, dispatcherID).Scan(&handoffState); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT exec FROM turn WHERE id=?`, turnID).Scan(&turnExec); err != nil {
		t.Fatal(err)
	}
	if migrationState != "failed" || handoffState != "cancelled" || turnExec != "killed" {
		t.Fatalf("failed drain left handoff active: migration=%q handoff=%q turn=%q", migrationState, handoffState, turnExec)
	}
}

func TestFlowMigrationCancelAndArchivedRefusal(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "custom", FlowRev: setup.Flow.Rev}); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("custom uses ordinary flow route: %v", err)
	}
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev, Dispatcher: target}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.CancelTeamFlowMigration(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "cancelled" {
		t.Fatalf("cancel: %+v %v", progress, err)
	}
	state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
	if err != nil || state.Key != "leader-workers" || state.Rev != setup.Flow.Rev {
		t.Fatalf("state after cancel: %+v %v", state, err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE project SET archived_at=? WHERE id=?`, timestamp(), f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in); !errors.Is(err, ErrProjectArchived) {
		t.Fatalf("archived preview: %v", err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); !errors.Is(err, ErrProjectArchived) {
		t.Fatalf("archived apply: %v", err)
	}
}

func TestFlowMigrationBtoAHandsDispatcherToLeader(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	leaderID, dispatcherID := setup.Agents[0].AgentID, setup.Agents[1].AgentID
	if err := f.s.AddMember(ctx, f.other.ID, "agent", dispatcherID); err != nil {
		t.Fatal(err)
	}
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	preview, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in)
	if err != nil || len(preview.Roles) != 4 || preview.Roles[1].RoleKey != "dispatcher" || preview.Roles[1].Status != "leaving" {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET overall_deadline='2000-01-01T00:00:00.000000000Z' WHERE agent_id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var key, desired string
	if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, dispatcherID).Scan(&desired); err != nil {
		t.Fatal(err)
	}
	if key != "leader-workers" || desired != "stopped" {
		t.Fatalf("flow=%q dispatcher desired=%q", key, desired)
	}
	var member bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL)`, f.other.ID, leaderID).Scan(&member); err != nil || !member {
		t.Fatalf("leader task-room join=%v %v", member, err)
	}
	var generalID string
	if err := f.s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key='general'`, f.project.ID).Scan(&generalID); err != nil {
		t.Fatal(err)
	}
	messages, err := f.s.ListMessagesAfter(ctx, generalID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		found = found || strings.Contains(message.Body, "handed off to the leader")
		if strings.Contains(message.Body, "Current task:") {
			t.Fatal("handoff content leaked to general")
		}
	}
	if !found {
		t.Fatal("no leader handoff in general")
	}
	var routingID string
	if err := f.s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key='routing'`, f.project.ID).Scan(&routingID); err != nil {
		t.Fatal(err)
	}
	routingMessages, err := f.s.ListMessagesAfter(ctx, routingID, 0)
	if err != nil {
		t.Fatal(err)
	}
	privateHandoff := false
	for _, message := range routingMessages {
		privateHandoff = privateHandoff || strings.Contains(message.Body, "Current task: Review the recent room history") &&
			strings.Contains(message.Body, "Next steps: Verify the current task") && !strings.Contains(message.Body, `"current_task"`)
	}
	if !privateHandoff {
		t.Fatal("handoff content missing from routing")
	}
	var generation int
	var rev int64
	if err := f.s.db.QueryRow(`SELECT generation,desired_rev FROM agent WHERE id=?`, dispatcherID).Scan(&generation, &rev); err != nil {
		t.Fatal(err)
	}
	if err := f.s.AckAgentControl(ctx, dispatcherID, generation, fmt.Sprint(rev)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var observed, migrationState string
	if err := f.s.db.QueryRow(`SELECT observed FROM agent WHERE id=?`, dispatcherID).Scan(&observed); err != nil {
		t.Fatal(err)
	}
	if err := f.s.db.QueryRow(`SELECT state FROM team_flow_migration WHERE project_id=?`, f.project.ID).Scan(&migrationState); err != nil {
		t.Fatal(err)
	}
	if observed != "stopped" || migrationState != "done" {
		t.Fatalf("acknowledged idle stop did not settle migration: observed=%q migration=%q", observed, migrationState)
	}
}

func TestFlowMigrationHandoffDeliveryRequestsAnswer(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		_, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := f.s.PrepareDispatch(ctx, dispatcherID, "")
	if err != nil || !ready || len(delivery.Notes) != 1 || !strings.Contains(delivery.Notes[0].Body, "Hand off to the leader") || delivery.Notes[0].FYI {
		t.Fatalf("departing-role handoff task: ready=%v err=%v notes=%+v", ready, err, delivery.Notes)
	}
	if err := f.s.AdmitTurn(ctx, Admission{TurnID: delivery.TurnID, AgentID: dispatcherID, MachineID: "mch_members",
		Generation: delivery.Generation, DesiredRev: delivery.DesiredRev, NoteIDs: []string{delivery.Notes[0].NoteID}}); err != nil {
		t.Fatalf("synthetic handoff note must not block admission: %v", err)
	}
	admitted, err := f.s.TurnDispatchRequested(ctx, delivery.TurnID)
	if err != nil || !admitted {
		t.Fatalf("handoff delivery not admitted: %v %v", admitted, err)
	}
}

func TestFlowMigrationHandoffFallsBackToAgentDM(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	leaderID, dispatcherID := setup.Agents[0].AgentID, setup.Agents[1].AgentID
	var routingID string
	if err := f.s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key='routing'`, f.project.ID).Scan(&routingID); err != nil {
		t.Fatal(err)
	}
	if err := f.s.RemoveMember(ctx, routingID, "agent", dispatcherID); err != nil {
		t.Fatal(err)
	}
	in := TeamFlowMigrationInput{FlowKey: "leader-workers", FlowRev: setup.Flow.Rev}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET overall_deadline='2000-01-01T00:00:00.000000000Z' WHERE agent_id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var dmID string
	if err := f.s.db.QueryRow(`SELECT r.id FROM room r JOIN room_member a ON a.room_id=r.id AND a.member_id=? AND a.left_at IS NULL
		JOIN room_member b ON b.room_id=r.id AND b.member_id=? AND b.left_at IS NULL WHERE r.kind='dm' LIMIT 1`, leaderID, dispatcherID).Scan(&dmID); err != nil {
		t.Fatal(err)
	}
	messages, err := f.s.ListMessagesAfter(ctx, dmID, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, message := range messages {
		found = found || strings.Contains(message.Body, "Current task:") && !strings.Contains(message.Body, `"current_task"`)
	}
	if !found {
		t.Fatal("handoff details missing from private DM")
	}
}

func TestFlowMigrationKeptAgentModelSwitch(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	change := TeamFlowMigrationChange{AgentID: setup.Agents[0].AgentID,
		Target: TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "other", Provider: "fake"}}
	in := TeamFlowMigrationInput{FlowKey: "leader-advisor", FlowRev: setup.Flow.Rev,
		Advisor: &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}, Changes: []TeamFlowMigrationChange{change}}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	var state, model string
	if err := f.s.db.QueryRow(`SELECT state,model FROM agent_switch WHERE agent_id=?`, change.AgentID).Scan(&state, &model); err != nil {
		t.Fatal(err)
	}
	if state != "draining" || model != "other" {
		t.Fatalf("switch=%q model=%q", state, model)
	}
}

func TestFlowMigrationWaitsForCurrentTurnAndCancels(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	var sessionID string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=? LIMIT 1`, leaderID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RecordTurn(ctx, Turn{AgentID: leaderID, SessionID: sessionID, Generation: 0, RoomID: f.home.ID, Attempt: 1, Mode: "normal", Exec: "running"}); err != nil {
		t.Fatal(err)
	}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatcher: &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if controls, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("draining: %+v %v", controls, err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "draining" || !progress.CanCancel {
		t.Fatalf("progress: %+v %v", progress, err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET started_at='2000-01-01T00:00:00.000000000Z' WHERE agent_id=? AND exec='running'`, leaderID); err != nil {
		t.Fatal(err)
	}
	progress, err = f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.StalledSince == "" {
		t.Fatalf("stalled progress: %+v %v", progress, err)
	}
	if _, err := f.s.CancelTeamFlowMigration(ctx, f.project.ID, f.alice); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&key); err != nil || key != "leader-workers" {
		t.Fatalf("cancelled key=%q %v", key, err)
	}
}

func TestFlowMigrationFailedApplyLeavesFlowUnchanged(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatcher: &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE project SET team_flow_rev=team_flow_rev+1 WHERE id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if controls, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("failed apply controls=%+v err=%v", controls, err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil || progress.State != "failed" || progress.CanCancel {
		t.Fatalf("failed progress: %+v %v", progress, err)
	}
	var key string
	if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&key); err != nil || key != "leader-workers" {
		t.Fatalf("flow changed on failed apply: %q %v", key, err)
	}
}

func TestFlowModelRecommendationShape(t *testing.T) {
	rows := TeamFlowRecommendedModels()
	if len(rows) != 32 {
		t.Fatalf("recommendation rows: %d", len(rows))
	}
	for _, row := range rows {
		if row.FlowKey == "custom" || row.RoleKey == "" || row.Tool == "" || len(row.Models) == 0 {
			t.Fatalf("invalid row: %+v", row)
		}
		for _, model := range row.Models {
			if model.Model == "" || model.Why == "" {
				t.Fatalf("invalid model: %+v", model)
			}
		}
		if flowHasCoreRole(row.FlowKey, "advisor") && row.RoleKey == "advisor" && len(row.Models) != 2 {
			t.Fatalf("advisor should show both catalog models: %+v", row)
		}
	}
	for _, template := range TeamFlowTemplates() {
		if template.Recommendation == "" {
			t.Fatalf("missing recommendation for %s", template.Key)
		}
	}
}

func flowBodies(t *testing.T, f *membersFixture, roomID string) []string {
	t.Helper()
	messages, err := f.s.ListMessagesAfter(t.Context(), roomID, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, message := range messages {
		if message.AuthorKind == "system" && strings.HasPrefix(message.Body, "Team flow changed:") {
			out = append(out, message.Body)
		}
	}
	return out
}

// The dispatcher's name must not be one the fixture's leader can draw: leaders get a random name from the spawn pool, and "zeno" is in it, so
// about one run in a hundred the migration failed with "agent name in use" and posted no notice. The name here is outside the pool.
func TestFlowMigrationFinishPostsOneNoticeInHomeAndGeneral(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	var generalID string
	if err := f.s.db.QueryRow(`SELECT id FROM room WHERE project_id=? AND team_flow_room_key='general'`, f.project.ID).Scan(&generalID); err != nil {
		t.Fatal(err)
	}
	for _, name := range agentNamePool {
		if name == "dispatchbot" {
			t.Fatal("the dispatcher's name is in the spawn pool again: pick one outside it")
		}
	}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatcher: &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake", Name: "dispatchbot"}}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	// The spawned fake dispatcher is settled (idle) first, so the migration is done within the passes whatever the timing.
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='idle' WHERE id IN (SELECT agent_id FROM team_flow_migration_agent WHERE action='spawn')`); err != nil {
		t.Fatal(err)
	}
	for range 3 { // later passes find the migration done and must not announce it again
		if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
			t.Fatal(err)
		}
	}
	want := "Team flow changed: leader-workers → leader-dispatcher. Added: dispatchbot (dispatcher). Rooms created: routing."
	for _, room := range []string{f.home.ID, generalID} {
		if got := flowBodies(t, f, room); len(got) != 1 || got[0] != want {
			t.Fatalf("room %s notices = %q, want one %q", room, got, want)
		}
	}
}

func TestApplyTeamFlowPostsNoticeOnlyWhenTheFlowChanges(t *testing.T) {
	f := newMembersFixture(t)
	ctx := t.Context()
	state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	applied, err := f.s.ApplyTeamFlow(ctx, f.project.ID, f.alice, "leader-dispatcher", state.Rev, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := flowBodies(t, f, f.home.ID)
	if len(got) != 1 || !strings.HasPrefix(got[0], "Team flow changed: "+state.Key+" → leader-dispatcher.") || !strings.Contains(got[0], "Rooms created: ") {
		t.Fatalf("home notices = %q", got)
	}
	if _, err := f.s.ApplyTeamFlow(ctx, f.project.ID, f.alice, "leader-dispatcher", applied.Rev, nil); err != nil {
		t.Fatal(err)
	}
	if got := flowBodies(t, f, f.home.ID); len(got) != 1 {
		t.Fatalf("a re-apply of the same flow announced again: %q", got)
	}
}

func TestFlowRoutingRoomIsAGeneralPurposeRoomWithItsKey(t *testing.T) {
	f, _ := flowMigrationFixture(t, "leader-dispatcher")
	var purpose, key string
	if err := f.s.db.QueryRow(`SELECT purpose,team_flow_room_key FROM room WHERE project_id=? AND team_flow_room_key='routing'`, f.project.ID).Scan(&purpose, &key); err != nil {
		t.Fatal(err)
	}
	if purpose != RoomPurposeGeneral || key != "routing" {
		t.Fatalf("routing room purpose=%q key=%q", purpose, key)
	}
	rooms, err := f.s.RoomsForUserProject(t.Context(), f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, room := range rooms {
		if room.TeamFlowRoomKey == "routing" && room.Purpose == RoomPurposeGeneral {
			return
		}
	}
	t.Fatal("the room list does not carry the routing room's key and purpose, which the sidebar draws its icon from")
}

func TestInterruptFlowMigrationAgentStopsOnlyABlockingAgent(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatcher: &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}}
	var sessionID string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=? LIMIT 1`, leaderID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no migration: %v", err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("agent with no open turn: %v", err)
	}
	if _, err := f.s.RecordTurn(ctx, Turn{AgentID: leaderID, SessionID: sessionID, Generation: 0, RoomID: f.home.ID, Attempt: 1, Mode: "normal", Exec: "running"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.bob, leaderID); err == nil {
		t.Fatal("a member who may not control agents interrupted one")
	}
	card, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID)
	if err != nil || card.Desired != "stopped" {
		t.Fatalf("interrupt: %+v %v", card, err)
	}
}

func interruptFixture(t *testing.T, from, to string, withDispatcher bool) (*membersFixture, TeamSetupResult, string) {
	t.Helper()
	f, setup := flowMigrationFixture(t, from)
	target := &TeamSetupTarget{MachineID: "mch_members", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	in := TeamFlowMigrationInput{FlowKey: to, FlowRev: setup.Flow.Rev}
	if withDispatcher {
		in.Dispatcher = target
	}
	if err := f.s.Tx(t.Context(), func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	return f, setup, to
}

func openTurn(t *testing.T, f *membersFixture, agentID string) string {
	t.Helper()
	var sessionID string
	if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=? LIMIT 1`, agentID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	turn, err := f.s.RecordTurn(t.Context(), Turn{AgentID: agentID, SessionID: sessionID, Generation: 0, RoomID: f.home.ID, Attempt: 1, Mode: "normal", Exec: "running"})
	if err != nil {
		t.Fatal(err)
	}
	return turn.ID
}

// A kept agent that was interrupted is stopped to cut its turn, started again by the change once the turn is gone, and the change then waits for it to run.
func TestInterruptedKeptAgentRestartsBeforeTheChangeApplies(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	turnID := openTurn(t, f, leaderID)
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range progress.Agents {
		if agent.AgentID == leaderID && (!agent.Blocking || !agent.Keeps) {
			t.Fatalf("the leader is a kept agent the change waits for: %+v", agent)
		}
	}
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_flow_migration_interrupt WHERE agent_id=?)`, leaderID).Scan(&marked); err != nil || !marked {
		t.Fatalf("interrupted mark=%v %v", marked, err)
	}
	// The supervisor cut the turn and the agent is down: nothing restarts it while the turn is still open.
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	if controls, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("restarted before the turn was gone: %+v %v", controls, err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	restarted := false
	for _, card := range controls {
		restarted = restarted || card.ID == leaderID && card.Desired == "active"
	}
	if err != nil || !restarted {
		t.Fatalf("the interrupted leader was not started again: %+v %v", controls, err)
	}
	var key string
	// The change waits for the restarted agent's spawn to be confirmed, not just for the optimistic idle the restart writes.
	for range 2 {
		if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&key); err != nil || key != "leader-workers" {
		t.Fatalf("the change applied before the restarted agent's spawn was confirmed: %q %v", key, err)
	}
	var generation int
	if err := f.s.db.QueryRow(`SELECT generation FROM agent WHERE id=?`, leaderID).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ConfirmSpawn(ctx, leaderID, generation); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var desired string
	if err := f.s.db.QueryRow(`SELECT team_flow_key FROM project WHERE id=?`, f.project.ID).Scan(&key); err != nil || key != "leader-dispatcher" {
		t.Fatalf("the change did not apply once the agent ran: %q %v", key, err)
	}
	if err := f.s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, leaderID).Scan(&desired); err != nil || desired != "active" {
		t.Fatalf("the leader's desired state = %q %v", desired, err)
	}
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_flow_migration_interrupt WHERE agent_id=?)`, leaderID).Scan(&marked); err != nil || marked {
		t.Fatalf("the mark is not cleared: %v %v", marked, err)
	}
}

// An agent the new flow stops anyway is not restarted: it is stopped by the interrupt and stays so.
func TestInterruptedLeavingAgentStaysStopped(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-dispatcher", "leader-workers", false)
	ctx := t.Context()
	dispatcherID := setup.Agents[1].AgentID
	turnID := openTurn(t, f, dispatcherID)
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range progress.Agents {
		if agent.AgentID == dispatcherID && (!agent.Blocking || agent.Keeps) {
			t.Fatalf("the dispatcher leaves and is waited for: %+v", agent)
		}
	}
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, dispatcherID); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := f.s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM team_flow_migration_interrupt WHERE agent_id=?)`, dispatcherID).Scan(&marked); err != nil || marked {
		t.Fatalf("a leaving agent is not marked for a restart: %v %v", marked, err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, dispatcherID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, card := range controls {
			if card.ID == dispatcherID && card.Desired == "active" {
				t.Fatal("a leaving agent was started again")
			}
		}
	}
	var desired string
	if err := f.s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, dispatcherID).Scan(&desired); err != nil || desired != "stopped" {
		t.Fatalf("dispatcher desired=%q %v", desired, err)
	}
}

// A change that is cancelled after an interrupt does not leave the kept agent stopped.
func TestCancelledChangeRestartsAnInterruptedKeptAgent(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	turnID := openTurn(t, f, leaderID)
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CancelTeamFlowMigration(ctx, f.project.ID, f.alice); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	if err != nil || len(controls) != 1 || controls[0].ID != leaderID || controls[0].Desired != "active" {
		t.Fatalf("restart after cancel: %+v %v", controls, err)
	}
}

// A refused restart (here: the project was archived after a cancel) neither fails the pass nor repeats: other work still advances and the
// permanent refusal drops the mark.
func TestRefusedRestartOfAnInterruptedAgentDoesNotFailThePass(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	turnID := openTurn(t, f, leaderID)
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CancelTeamFlowMigration(ctx, f.project.ID, f.alice); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE project SET archived_at=? WHERE id=?`, timestamp(), f.project.ID); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
			t.Fatalf("a refused restart failed the pass: %v", err)
		}
	}
	var marks int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM team_flow_migration_interrupt WHERE agent_id=?`, leaderID).Scan(&marks); err != nil || marks != 0 {
		t.Fatalf("a permanently refused restart keeps its mark: %d %v", marks, err)
	}
	var desired string
	if err := f.s.db.QueryRow(`SELECT desired FROM agent WHERE id=?`, leaderID).Scan(&desired); err != nil || desired != "stopped" {
		t.Fatalf("the refused agent's desired state = %q %v", desired, err)
	}
}

// A passing refusal (an open boundary or a pending clear shows as an invalid transition) keeps the mark, and the pass still succeeds; the
// restart happens once it clears.
func TestTransientRefusalKeepsTheMarkAndRetries(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	turnID := openTurn(t, f, leaderID)
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.CancelTeamFlowMigration(ctx, f.project.ID, f.alice); err != nil {
		t.Fatal(err)
	}
	// A pending context clear refuses the restart for now (an invalid transition).
	if _, err := f.s.db.Exec(`INSERT INTO agent_context_clear(agent_id,generation,requested_by,requested_at) VALUES (?,0,?,?)`, leaderID, f.alice, timestamp()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if controls, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil || len(controls) != 0 {
			t.Fatalf("a passing refusal: %+v %v", controls, err)
		}
	}
	var marks int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM team_flow_migration_interrupt WHERE agent_id=?`, leaderID).Scan(&marks); err != nil || marks != 1 {
		t.Fatalf("a passing refusal keeps the mark: %d %v", marks, err)
	}
	if _, err := f.s.db.Exec(`DELETE FROM agent_context_clear WHERE agent_id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	if err != nil || len(controls) != 1 || controls[0].ID != leaderID {
		t.Fatalf("restart once the refusal cleared: %+v %v", controls, err)
	}
}

// A second interrupt of an agent that is already stopping is a success, and progress no longer calls it blocking.
func TestInterruptIsIdempotentAndStopsBlocking(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	openTurn(t, f, leaderID)
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	card, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID)
	if err != nil || card.Desired != "stopped" {
		t.Fatalf("second interrupt: %+v %v", card, err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, agent := range progress.Agents {
		if agent.AgentID == leaderID && agent.Blocking {
			t.Fatal("an agent that is already stopping is reported as blocking")
		}
	}
}

// Progress says which kept agent the change is waiting to see restart, and the restart cards carry their machine so the spawn goes out at once.
func TestInterruptedAgentIsRestartingAndItsRestartCardNamesItsMachine(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	turnID := openTurn(t, f, leaderID)
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	restarting := false
	for _, agent := range progress.Agents {
		restarting = restarting || agent.AgentID == leaderID && agent.Restarting
	}
	if !restarting {
		t.Fatalf("an interrupted kept agent is not reported as restarting: %+v", progress.Agents)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	controls, err := f.s.AdvanceTeamFlowMigrations(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, card := range controls {
		if card.ID == leaderID {
			if card.MachineID == "" {
				t.Fatalf("the restart card has no machine, so its spawn waits for the next tick: %+v", card)
			}
			return
		}
	}
	t.Fatalf("no restart card for the leader: %+v", controls)
}

// An agent that is already stopped, with no turn left, has nothing to interrupt: 400, not a second success.
func TestInterruptOfAnAlreadyStoppedAgentIsRefused(t *testing.T) {
	f, setup, _ := interruptFixture(t, "leader-workers", "leader-dispatcher", true)
	ctx := t.Context()
	leaderID := setup.Agents[0].AgentID
	turnID := openTurn(t, f, leaderID)
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatal(err)
	}
	// While the turn is open or the agent is interrupting, a repeat is the idempotent success.
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); err != nil {
		t.Fatalf("repeat while the turn is open: %v", err)
	}
	if _, err := f.s.db.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=?`, timestamp(), turnID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, leaderID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InterruptFlowMigrationAgent(ctx, f.project.ID, f.alice, leaderID); !errors.Is(err, ErrTeamFlowMigration) {
		t.Fatalf("an already stopped agent with no open turn: %v", err)
	}
}

func TestFlowMigrationAddsDispatcherTracks(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-workers")
	ctx := t.Context()
	target := func(name string) TeamSetupTarget {
		return TeamSetupTarget{MachineID: "mch_members", Name: name, Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	}
	in := TeamFlowMigrationInput{FlowKey: "leader-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatchers: []TeamSetupDispatcher{{TeamSetupTarget: target("dispatch-one"), Track: "routing"}, {TeamSetupTarget: target("dispatch-two"), Track: "routing-2"}}}
	both := in
	both.Dispatcher = &in.Dispatchers[0].TeamSetupTarget
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, both); !errors.Is(err, ErrTeamSetupInvalid) {
		t.Fatalf("both dispatcher shapes: %v", err)
	}
	duplicate := in
	duplicate.Dispatchers = []TeamSetupDispatcher{{TeamSetupTarget: target("dispatch-one"), Track: "routing-2"}, {TeamSetupTarget: target("dispatch-two"), Track: "routing-2"}}
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, duplicate); !errors.Is(err, ErrRoutingRoomExists) {
		t.Fatalf("duplicate track: %v", err)
	}
	secondRouting := in
	secondRouting.Dispatchers = []TeamSetupDispatcher{{TeamSetupTarget: target("dispatch-one"), Track: "routing-2"}, {TeamSetupTarget: target("dispatch-two"), Track: "routing"}}
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, secondRouting); !errors.Is(err, ErrTeamSetupInvalid) {
		t.Fatalf("second dispatcher on the routing track: %v", err)
	}
	preview, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in)
	if err != nil || !preview.CanApply || preview.Roles[1].Status != "new" {
		t.Fatalf("preview: %+v %v", preview, err)
	}
	keys := map[string]bool{}
	for _, room := range preview.CreatedRooms {
		keys[room.Key] = true
	}
	for _, key := range []string{"routing", "routing-2"} {
		if !keys[key] {
			t.Fatalf("planned rooms %+v missing %q", preview.CreatedRooms, key)
		}
	}
	if len(keys) != 2 {
		t.Fatalf("planned rooms %+v; want only the two new tracks", preview.CreatedRooms)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	progress, err := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
	if err != nil {
		t.Fatal(err)
	}
	planned := map[string]string{}
	for _, item := range progress.Agents {
		planned[item.AgentID] = item.Slug
	}
	if planned["planned:dispatcher:routing"] != "dispatch-one" || planned["planned:dispatcher:routing-2"] != "dispatch-two" {
		t.Fatalf("planned dispatcher rows: %+v", progress.Agents)
	}
	if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
		t.Fatal(err)
	}
	state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
	if err != nil || state.Key != "leader-dispatcher" {
		t.Fatalf("flow state: %+v %v", state, err)
	}
	for _, track := range []string{"routing", "routing-2"} {
		var roomID, roomKey, purpose, title, ownerID, ownerSlug string
		var restricted bool
		if err := f.s.db.QueryRow(`SELECT id,team_flow_room_key,purpose,title,restricted,assigner_agent_id FROM room WHERE project_id=? AND team_flow_room_key=? AND lifecycle='open'`, f.project.ID, track).Scan(&roomID, &roomKey, &purpose, &title, &restricted, &ownerID); err != nil {
			t.Fatalf("track room %q: %v", track, err)
		}
		if roomKey != track || title != track || purpose != RoomPurposeGeneral || !restricted {
			t.Fatalf("track room %q: key=%q title=%q purpose=%q restricted=%v", track, roomKey, title, purpose, restricted)
		}
		if err := f.s.db.QueryRow(`SELECT slug FROM agent WHERE id=?`, ownerID).Scan(&ownerSlug); err != nil {
			t.Fatal(err)
		}
		var homeKey string
		if err := f.s.db.QueryRow(`SELECT COALESCE((SELECT team_flow_room_key FROM room WHERE id=a.home_room_id),'') FROM agent a WHERE a.id=?`, ownerID).Scan(&homeKey); err != nil {
			t.Fatal(err)
		}
		if ownerSlug == "" || homeKey != track {
			t.Fatalf("track %q owner=%q/%q home=%q", track, ownerID, ownerSlug, homeKey)
		}
	}
	var count int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND r.role_key='dispatcher'`, f.project.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("dispatcher count: %d %v", count, err)
	}
}

// Adding a track to a project whose dispatcher is already seated must not hand
// the new track's routing room to the existing dispatcher: the room stays
// unowned until its own dispatcher takes the seat, so the spawn's seat claims
// it instead of dying on the owner check in the routing-room join.
func TestFlowMigrationAddsTrackWithLiveDispatcherLeavesNewRoutingRoomUnowned(t *testing.T) {
	f, setup := flowMigrationFixture(t, "leader-dispatcher")
	ctx := t.Context()
	existingDispatcher := setup.Agents[1].AgentID
	target := TeamSetupTarget{MachineID: "mch_members", Name: "dispatch-two", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	advisor := target
	advisor.Name = "advice-one"
	in := TeamFlowMigrationInput{FlowKey: "leader-advisor-dispatcher", FlowRev: setup.Flow.Rev,
		Dispatchers: []TeamSetupDispatcher{{TeamSetupTarget: target, Track: "routing-2"}}, Advisor: &advisor}
	if _, err := f.s.PreviewTeamFlowMigration(ctx, f.project.ID, f.alice, in); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) error { _, err := tx.BeginTeamFlowMigration(f.project.ID, f.alice, in); return err }); err != nil {
		t.Fatal(err)
	}
	// The seated dispatcher's handoff (its track list changes) runs out its
	// deadline instead of waiting for a fake-tool session to answer.
	if _, err := f.s.db.Exec(`UPDATE switch_handoff SET overall_deadline='2000-01-01T00:00:00.000000000Z'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 6; i++ {
		if _, err := f.s.AdvanceTeamFlowMigrations(ctx); err != nil {
			t.Fatalf("advance %d: %v", i, err)
		}
		state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
		if err != nil {
			t.Fatal(err)
		}
		if state.Key == "leader-advisor-dispatcher" {
			break
		}
	}
	state, err := f.s.TeamFlowState(ctx, f.project.ID, f.alice)
	if err != nil || state.Key != "leader-advisor-dispatcher" {
		progress, perr := f.s.TeamFlowMigrationProgress(ctx, f.project.ID, f.alice)
		var migState string
		_ = f.s.db.QueryRow(`SELECT state FROM team_flow_migration WHERE project_id=? ORDER BY created_at DESC LIMIT 1`, f.project.ID).Scan(&migState)
		t.Fatalf("flow state: %+v %v (migration=%q progress=%+v perr=%v)", state, err, migState, progress, perr)
	}
	var status string
	if err := f.s.db.QueryRow(`SELECT state FROM team_flow_migration WHERE project_id=? ORDER BY created_at DESC LIMIT 1`, f.project.ID).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status != "applied" && status != "done" {
		t.Fatalf("migration state = %q, want it to complete", status)
	}
	var ownerID, ownerSlug, homeKey string
	if err := f.s.db.QueryRow(`SELECT r.assigner_agent_id,
		COALESCE((SELECT a.slug FROM agent a WHERE a.id=r.assigner_agent_id),''),
		COALESCE((SELECT tr.team_flow_room_key FROM agent ha JOIN room tr ON tr.id=ha.home_room_id WHERE ha.id=r.assigner_agent_id),'')
		FROM room r WHERE r.project_id=? AND r.team_flow_room_key='routing-2' AND r.lifecycle='open'`, f.project.ID).Scan(&ownerID, &ownerSlug, &homeKey); err != nil {
		t.Fatalf("added track room: %v", err)
	}
	if ownerID == "" || ownerID == existingDispatcher || ownerSlug == "" || homeKey != "routing-2" {
		t.Fatalf("added track owner=%q/%q home=%q; want the new dispatcher seated in its own track", ownerID, ownerSlug, homeKey)
	}
	var count int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND r.role_key='dispatcher' AND a.revoked_at IS NULL`, f.project.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("dispatcher count: %d %v", count, err)
	}
}
