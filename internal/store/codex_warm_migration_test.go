package store

import (
	"context"
	"testing"
)

// Migration 158 deletes the stored Codex warm opt-in: warm mode is on for everyone now and the shared warm window is the only switch.
// The delete is idempotent, and it leaves every other setting alone.
func TestCodexWarmMigrationDropsTheOptIn(t *testing.T) {
	s, _ := testStore(t, Options{})
	var sql string
	for _, migration := range migrations {
		if migration.version == 158 {
			sql = migration.sql
		}
	}
	if sql == "" {
		t.Fatal("migration 158 is gone from the list")
	}
	if err := s.SetGlobalSettingValue(context.Background(), "codex_warm_enabled", "1"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetGlobalSettingValue(context.Background(), "agents_warm_idle_seconds", "600"); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 2; round++ {
		if _, err := s.db.Exec(sql); err != nil {
			t.Fatalf("migration replay (round %d): %v", round, err)
		}
		if value, ok, err := s.GlobalSettingValue(context.Background(), "codex_warm_enabled"); err != nil || ok {
			t.Fatalf("round %d: the opt-in survived: %q %t %v", round, value, ok, err)
		}
		if value, ok, err := s.GlobalSettingValue(context.Background(), "agents_warm_idle_seconds"); err != nil || !ok || value != "600" {
			t.Fatalf("round %d: another setting was touched: %q %t %v", round, value, ok, err)
		}
	}
}
