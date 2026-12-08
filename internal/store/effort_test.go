package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestEffortSpawnResolutionAndTurnSnapshot(t *testing.T) {
	s, _, room, worker, _ := wakeFixture(t)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_effort','effortowner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_effort','owner')`, worker.ProjectID); err != nil {
		t.Fatal(err)
	}
	high, low := "high", "low"
	spawn := func(explicit *string) AgentCard {
		t.Helper()
		var card AgentCard
		err := s.Tx(context.Background(), func(tx *Tx) error {
			var err error
			card, err = tx.SpawnAgent(SpawnInput{RoomID: room.ID, ActorKind: "user", ActorID: "usr_effort", RoleKey: "worker", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: worker.MachineID, Path: "/tmp/wake", KeyHash: "key", Effort: explicit, PoolEffort: &high})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return card
	}
	fromPool := spawn(nil)
	explicit := spawn(&low)
	for _, item := range []struct {
		card AgentCard
		want string
	}{{fromPool, high}, {explicit, low}} {
		got, err := s.AgentCardByID(t.Context(), item.card.ID)
		if err != nil || got.EffortPreference == nil || *got.EffortPreference != item.want {
			t.Fatalf("preference: %+v %v", got, err)
		}
	}
	// Later role edits cannot change an agent's stored preference.
	if _, err := s.db.Exec(`UPDATE role SET spawn_defaults_json='[]' WHERE role_key='worker'`); err != nil {
		t.Fatal(err)
	}
	var session string
	if err := s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, fromPool.ID).Scan(&session); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(t.Context(), Turn{AgentID: fromPool.ID, SessionID: session, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	var requested, effective *string
	var source string
	if err := s.db.QueryRow(`SELECT effort_requested,effort_effective,effort_source FROM turn WHERE id=?`, turn.ID).Scan(&requested, &effective, &source); err != nil {
		t.Fatal(err)
	}
	if requested == nil || *requested != high || effective != nil || source != "unknown" {
		t.Fatalf("snapshot = %v %v %q", requested, effective, source)
	}
	if err := s.SetTurnEffortSelection(t.Context(), turn.ID, &high, "launch_explicit", &high); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='running' WHERE id=?`, turn.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.SetTurnEffortSelection(t.Context(), turn.ID, &low, "launch_explicit", &low); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("late selection: %v", err)
	}
}

func TestEffortValidation(t *testing.T) {
	for _, value := range []string{"HIGH", "very-high", "some-unbounded-value"} {
		if ValidateEffort(&value) == nil {
			t.Fatalf("accepted %q", value)
		}
	}
	// The empty string is the explicit clear: "no preference", distinct from nil (no field sent, a pool default's effort stands).
	clear := ""
	if ValidateEffort(&clear) != nil {
		t.Fatal("the explicit clear was refused")
	}
	if ValidateEffort(nil) != nil {
		t.Fatal("nil preference was refused")
	}
}

func TestEffortPoolEntryValidation(t *testing.T) {
	s, project, _, _, _ := wakeFixture(t)
	roleReviewUsers(t, s, project.ID)
	for _, statement := range []string{
		`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lnch_effort','mch_wake','codex','native','codex',1)`,
		`INSERT INTO harness_model(launcher_id,slug,label,is_default,position) VALUES ('lnch_effort','gpt-effort','Effort',1,0)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	good, bad := "high", "too-high"
	choice := SpawnDefaultChoice{LauncherID: "lnch_effort", Model: "gpt-effort", Effort: &good}
	got, err := s.SetProjectRoleSpawnDefaults(t.Context(), project.ID, "usr_operator", "worker", false, []SpawnDefaultChoice{choice}, "in_turn")
	if err != nil || len(got.DefaultAgents) != 1 || got.DefaultAgents[0].Effort == nil || *got.DefaultAgents[0].Effort != good {
		t.Fatalf("pool entry: %+v %v", got, err)
	}
	choice.Effort = &bad
	if _, err := s.SetProjectRoleSpawnDefaults(t.Context(), project.ID, "usr_operator", "worker", false, []SpawnDefaultChoice{choice}, "in_turn"); !errors.Is(err, ErrInvalidSpawnDefaults) {
		t.Fatalf("invalid pool effort: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lnch_claude','mch_wake','claude','native','claude',1),('lnch_opencode','mch_wake','opencode','native','opencode',1)`,
		`INSERT INTO harness_model(launcher_id,slug,label,is_default,position) VALUES ('lnch_claude','haiku','Haiku',1,0),('lnch_opencode','model-o','Model O',1,0)`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, unsupported := range []struct{ launcher, model, effort string }{
		{"lnch_claude", "haiku", "max"}, {"lnch_opencode", "model-o", "low"},
	} {
		entry := SpawnDefaultChoice{LauncherID: unsupported.launcher, Model: unsupported.model, Effort: &unsupported.effort}
		if _, err := s.SetProjectRoleSpawnDefaults(t.Context(), project.ID, "usr_operator", "worker", false, []SpawnDefaultChoice{entry}, "in_turn"); !errors.Is(err, ErrInvalidSpawnDefaults) {
			t.Fatalf("unsupported %s pool effort: %v", unsupported.launcher, err)
		}
	}
}

func TestMessageUsageIncludesEffortSnapshot(t *testing.T) {
	s, f := answerFixture(t, false)
	requested, effective := "high", "medium"
	if _, err := s.db.Exec(`UPDATE turn SET effort_requested=?,effort_effective=?,effort_source='launch_explicit',effort_provider_value=? WHERE id=?`, requested, effective, effective, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	raw := fmt.Sprintf(`{"messages":[{"room":%q,"body":"answer"}]}`, f.room.ID)
	if _, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, raw); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(t.Context(), f.turn.ID, f.agent.ID, "effort-usage", "usage", "", usageFrame(map[string]any{"tokens_out": 2})); err != nil {
		t.Fatal(err)
	}
	messages, err := s.ListMessagesAfter(t.Context(), f.room.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	usage, err := s.UsageForMessages(t.Context(), messages)
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, item := range usage {
		if item.TurnID != f.turn.ID {
			continue
		}
		found = true
		if item.EffortRequested == nil || *item.EffortRequested != requested || item.EffortEffective == nil || *item.EffortEffective != effective || item.EffortSource != "launch_explicit" || item.EffortProviderValue == nil || *item.EffortProviderValue != effective {
			t.Fatalf("message effort: %+v", item)
		}
	}
	if !found {
		t.Fatal("turn usage absent")
	}
}

func TestEffortMigrationMarksOlderTurnsUnknown(t *testing.T) {
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	for _, statement := range []string{
		`ALTER TABLE agent DROP COLUMN effort_preference`,
		`ALTER TABLE turn DROP COLUMN effort_requested`,
		`ALTER TABLE turn DROP COLUMN effort_effective`,
		`ALTER TABLE turn DROP COLUMN effort_source`,
		`ALTER TABLE turn DROP COLUMN effort_provider_value`,
		`DELETE FROM schema_version WHERE version>=156`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrateUpTo(t.Context(), s.db, 0); err != nil {
		t.Fatal(err)
	}
	var requested, effective, provider *string
	var source string
	if err := s.db.QueryRow(`SELECT effort_requested,effort_effective,effort_source,effort_provider_value FROM turn WHERE id=?`, f.turn.ID).Scan(&requested, &effective, &source, &provider); err != nil {
		t.Fatal(err)
	}
	if requested != nil || effective != nil || provider != nil || source != "unknown" {
		t.Fatalf("older turn: %v %v %q %v", requested, effective, source, provider)
	}
}
