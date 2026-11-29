package store

import (
	"context"
	"testing"
)

// Migration 158 deletes the stored Codex warm opt-in: warm mode is on for everyone now and the shared warm window is the only switch.
// The delete is idempotent, and it leaves every other setting alone.
func TestCodexWarmMigrationDropsTheOptIn(t *testing.T) {
	s, _ := testStore(t, Options{})
	if migrations[len(migrations)-2].version != 158 {
		t.Fatal("the Codex warm migration is no longer second to the tip")
	}
	sql := migrations[len(migrations)-2].sql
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
