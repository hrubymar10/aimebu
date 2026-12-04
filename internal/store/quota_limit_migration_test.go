package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/goccy/go-json"
)

func TestMigration168UnifiesProfileLimits(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "from167.sqlite"), 167)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO quota_switcher_config(tool,config_json,updated_at) VALUES ('claude','{"enabled":true,"profiles":[{"name":"a","session_max":80,"weekly_max":90},{"name":"b","session_max":0,"weekly_max":0},{"name":"c","session_max":70,"weekly_max":80}],"protected":[],"after_reset":{"profile":"a","drop_points":20,"profiles":[{"name":"c","session_max":70,"weekly_max":80},{"name":"a","session_max":80,"weekly_max":60}]},"warmup_seconds":0,"min_dwell_minutes":0}','2026-01-01T00:00:00Z')`,
		`INSERT INTO quota_switcher_config(tool,config_json,updated_at) VALUES ('codex','{"enabled":false,"profiles":[{"name":"free","session_max":0,"weekly_max":0}],"protected":[],"after_reset":null,"warmup_seconds":0,"min_dwell_minutes":0}','2026-01-01T00:00:00Z')`,
		`INSERT INTO global_setting(key,value,updated_at) VALUES ('limit_guard.claude','{"enabled":true,"soft":95,"hard":99,"profiles":{"b":{"soft":85,"hard":99},"c":{"soft":75,"hard":99}}}','2026-01-01T00:00:00Z'),('limit_guard.codex','{"enabled":false,"soft":98,"hard":99,"profiles":{}}','2026-01-01T00:00:00Z'),('unrelated','kept','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	before := reportMigrationTableCounts(t, db)
	if err := migrateUpTo(context.Background(), db, 168); err != nil {
		t.Fatal(err)
	}
	after := reportMigrationTableCounts(t, db)
	for table, old := range before {
		want := old
		switch table {
		case "schema_version":
			want++
		case "global_setting":
			want -= 2
		}
		if after[table] != want {
			t.Errorf("%s rows = %d, want %d", table, after[table], want)
		}
	}
	if len(after) != len(before)+1 || after["quota_limit_notice"] != 0 {
		t.Fatalf("table set changed: before %d after %d, notices %d", len(before), len(after), after["quota_limit_notice"])
	}
	for tool, want := range map[string]struct {
		limits       [][2]float64
		defaultLimit float64
	}{
		"claude": {[][2]float64{{80, 60}, {85, 85}, {70, 75}}, 95},
		"codex":  {[][2]float64{{0, 0}}, 98},
	} {
		var document string
		if err := db.QueryRow(`SELECT config_json FROM quota_switcher_config WHERE tool=?`, tool).Scan(&document); err != nil {
			t.Fatal(err)
		}
		var config struct {
			Profiles []struct {
				SessionMax float64 `json:"session_max"`
				WeeklyMax  float64 `json:"weekly_max"`
			} `json:"profiles"`
			AfterReset *struct {
				Profiles []struct {
					SessionMax float64 `json:"session_max"`
					WeeklyMax  float64 `json:"weekly_max"`
				} `json:"profiles"`
			} `json:"after_reset"`
			NewProfileLimit float64 `json:"new_profile_limit"`
		}
		if err := json.Unmarshal([]byte(document), &config); err != nil {
			t.Fatal(err)
		}
		got := make([][2]float64, 0, len(config.Profiles))
		for _, p := range config.Profiles {
			got = append(got, [2]float64{p.SessionMax, p.WeeklyMax})
		}
		if !reflect.DeepEqual(got, want.limits) || config.NewProfileLimit != want.defaultLimit {
			t.Errorf("%s limits=%v default=%v", tool, got, config.NewProfileLimit)
		}
		if tool == "claude" && (config.AfterReset == nil || config.AfterReset.Profiles[0].WeeklyMax != 75 || config.AfterReset.Profiles[1].WeeklyMax != 60) {
			t.Errorf("after-reset limits were not migrated: %+v", config.AfterReset)
		}
	}
	var oldRows, unrelated int
	if err := db.QueryRow(`SELECT count(*) FROM global_setting WHERE key LIKE 'limit_guard.%'`).Scan(&oldRows); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM global_setting WHERE key='unrelated'`).Scan(&unrelated); err != nil {
		t.Fatal(err)
	}
	if oldRows != 0 || unrelated != 1 {
		t.Fatalf("old rows=%d unrelated=%d", oldRows, unrelated)
	}
}

func TestMigration168KeepsDefaultWithoutSavedSwitcherOrder(t *testing.T) {
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "from167-no-order.sqlite"), 167)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES ('limit_guard.claude','{"enabled":true,"soft":77,"hard":99,"profiles":{}}','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	before := reportMigrationTableCounts(t, db)
	if err := migrateUpTo(context.Background(), db, 168); err != nil {
		t.Fatal(err)
	}
	after := reportMigrationTableCounts(t, db)
	for name, count := range before {
		want := count
		switch name {
		case "global_setting":
			want--
		case "quota_switcher_config", "schema_version":
			want++
		}
		if after[name] != want {
			t.Errorf("%s rows=%d want %d", name, after[name], want)
		}
	}
	var document string
	if err := db.QueryRow(`SELECT config_json FROM quota_switcher_config WHERE tool='claude'`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(document), &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["new_profile_limit"]) != "77" || fields["profiles"] != nil {
		t.Fatalf("template=%s", document)
	}
}
