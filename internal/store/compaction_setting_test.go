package store

import (
	"context"
	"path/filepath"
	"testing"
)

// Every layer replaces the one above it; an exact provider/model key beats a
// bare model key before the role and agent layers are considered.
func TestCompactionSettingPrecedence(t *testing.T) {
	s, _ := testStore(t, Options{})
	f := seedExecution(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET model='model-a',provider='acme' WHERE id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	check := func(source string, percent int, tokens int64) {
		t.Helper()
		got, err := s.ResolvedCompactionSetting(ctx, f.agent.ID)
		if err != nil || got.Source != source || got.Percent != percent || got.Tokens != tokens || got.CapTokens != 730000 {
			t.Fatalf("got=%+v err=%v", got, err)
		}
	}
	check("global", 80, 0)
	put := func(scope, key string, percent int, tokens int64) {
		t.Helper()
		if err := s.SetCompactionSetting(ctx, CompactionSettingRow{Scope: scope, Key: key, Percent: percent, Tokens: tokens}, false); err != nil {
			t.Fatal(err)
		}
	}
	put("model", "model-a", 50, 0)
	check("model", 50, 0)
	put("model", "acme/model-a", 0, 220000)
	check("model", 0, 220000)
	var roleID string
	if err := s.db.QueryRow(`SELECT role_id FROM agent WHERE id=?`, f.agent.ID).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	put("role", roleID, 40, 0)
	check("role", 40, 0)
	put("agent", f.agent.ID, 0, 180000)
	check("agent", 0, 180000)
	if err := s.SetCompactionSetting(ctx, CompactionSettingRow{Scope: "agent", Key: f.agent.ID}, true); err != nil {
		t.Fatal(err)
	}
	check("role", 40, 0)
}

func TestCompactionSettingValidation(t *testing.T) {
	s, _ := testStore(t, Options{})
	for _, v := range []CompactionSettingRow{
		{Scope: "model", Key: "x", Percent: -1}, {Scope: "model", Key: "x", Percent: 101},
		{Scope: "agent", Key: "x", Tokens: -2}, {Scope: "role", Key: "x", Percent: 20, Tokens: 4},
		{Scope: "global", Percent: 80, CapTokens: 0},
	} {
		if err := s.SetCompactionSetting(context.Background(), v, false); err == nil {
			t.Fatalf("accepted %+v", v)
		}
	}
}

func TestMigration231CompactionSettings(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "before.sqlite"), 230)
	defer db.Close()
	if err := migrateUpTo(context.Background(), db, 231); err != nil {
		t.Fatal(err)
	}
	var percent, cap int
	if err := db.QueryRow(`SELECT percent,cap_tokens FROM compaction_setting WHERE scope='global'`).Scan(&percent, &cap); err != nil || percent != 80 || cap != 730000 {
		t.Fatalf("default=%d,%d err=%v", percent, cap, err)
	}
	var column int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('usage_record') WHERE name='compaction_threshold_source'`).Scan(&column); err != nil || column != 1 {
		t.Fatalf("source column=%d err=%v", column, err)
	}
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version=231`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 231); err != nil {
		t.Fatalf("replay migration: %v", err)
	}
}
