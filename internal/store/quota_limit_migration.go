package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/goccy/go-json"
)

// migrateQuotaLimits folds the former guard's effective soft bound into each
// saved switcher entry. Zero is unbounded, so it cannot win a minimum.
func migrateQuotaLimits(ctx context.Context, tx *sql.Tx) error {
	for _, tool := range []string{"claude", "codex"} {
		var guardDocument string
		guardFound := true
		if err := tx.QueryRowContext(ctx, `SELECT value FROM global_setting WHERE key=?`, "limit_guard."+tool).Scan(&guardDocument); err != nil {
			if err != sql.ErrNoRows {
				return err
			}
			guardFound = false
		}
		guard := struct {
			Enabled  bool    `json:"enabled"`
			Soft     float64 `json:"soft"`
			Profiles map[string]struct {
				Soft float64 `json:"soft"`
			} `json:"profiles"`
		}{Enabled: true, Soft: 95}
		if tool == "codex" {
			guard.Soft = 98
		}
		if guardFound {
			if err := json.Unmarshal([]byte(guardDocument), &guard); err != nil {
				return fmt.Errorf("decode old %s guard: %w", tool, err)
			}
		}
		var configDocument string
		configFound := true
		if err := tx.QueryRowContext(ctx, `SELECT config_json FROM quota_switcher_config WHERE tool=?`, tool).Scan(&configDocument); err != nil {
			if err != sql.ErrNoRows {
				return err
			}
			configFound = false
		}
		if !configFound && !guardFound {
			continue
		}
		config := map[string]json.RawMessage{}
		if configFound {
			if err := json.Unmarshal([]byte(configDocument), &config); err != nil {
				return fmt.Errorf("decode %s switcher config: %w", tool, err)
			}
		}
		defaultDocument, err := json.Marshal(guard.Soft)
		if err != nil {
			return err
		}
		config["new_profile_limit"] = defaultDocument
		clampList := func(raw json.RawMessage) (json.RawMessage, error) {
			var entries []struct {
				Name       string  `json:"name"`
				SessionMax float64 `json:"session_max"`
				WeeklyMax  float64 `json:"weekly_max"`
			}
			if err := json.Unmarshal(raw, &entries); err != nil {
				return nil, err
			}
			var documents []map[string]json.RawMessage
			if err := json.Unmarshal(raw, &documents); err != nil {
				return nil, err
			}
			for i, entry := range entries {
				soft := guard.Soft
				if own, ok := guard.Profiles[entry.Name]; ok {
					soft = own.Soft
				}
				if !guard.Enabled || soft <= 0 {
					continue
				}
				for _, field := range []struct {
					name  string
					value float64
				}{{"session_max", entry.SessionMax}, {"weekly_max", entry.WeeklyMax}} {
					if field.value <= 0 || soft < field.value {
						documents[i][field.name], err = json.Marshal(soft)
						if err != nil {
							return nil, err
						}
					}
				}
			}
			return json.Marshal(documents)
		}
		if raw, ok := config["profiles"]; ok {
			config["profiles"], err = clampList(raw)
			if err != nil {
				return fmt.Errorf("migrate %s profiles: %w", tool, err)
			}
		}
		if raw, ok := config["after_reset"]; ok && string(raw) != "null" {
			after := map[string]json.RawMessage{}
			if err := json.Unmarshal(raw, &after); err != nil {
				return err
			}
			if list, has := after["profiles"]; has {
				after["profiles"], err = clampList(list)
				if err != nil {
					return fmt.Errorf("migrate %s after-reset profiles: %w", tool, err)
				}
				// The main order owns each account's pair. Old after-reset
				// entries may have a lower bound: fold it into that pair
				// before discarding the duplicate editor.
				var mainRows, afterRows []map[string]json.RawMessage
				if mainRaw, hasMain := config["profiles"]; hasMain {
					if err := json.Unmarshal(mainRaw, &mainRows); err != nil {
						return err
					}
				}
				if err := json.Unmarshal(after["profiles"], &afterRows); err != nil {
					return err
				}
				for i, row := range afterRows {
					var name string
					if err := json.Unmarshal(row["name"], &name); err != nil {
						return err
					}
					for j, main := range mainRows {
						var mainName string
						if err := json.Unmarshal(main["name"], &mainName); err != nil {
							return err
						}
						if name != mainName {
							continue
						}
						for _, field := range []string{"session_max", "weekly_max"} {
							var a, b float64
							if err := json.Unmarshal(main[field], &a); err != nil {
								return err
							}
							if err := json.Unmarshal(row[field], &b); err != nil {
								return err
							}
							if a <= 0 || (b > 0 && b < a) {
								a = b
							}
							value, err := json.Marshal(a)
							if err != nil {
								return err
							}
							mainRows[j][field], afterRows[i][field] = value, value
						}
						break
					}
				}
				if len(mainRows) > 0 {
					config["profiles"], err = json.Marshal(mainRows)
					if err != nil {
						return err
					}
				}
				after["profiles"], err = json.Marshal(afterRows)
				if err != nil {
					return err
				}
			}
			config["after_reset"], err = json.Marshal(after)
			if err != nil {
				return err
			}
		}
		merged, err := json.Marshal(config)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO quota_switcher_config(tool,config_json,updated_at) VALUES (?,?,?) ON CONFLICT(tool) DO UPDATE SET config_json=excluded.config_json,updated_at=excluded.updated_at`, tool, string(merged), timestamp()); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM global_setting WHERE key IN ('limit_guard.claude','limit_guard.codex')`)
	return err
}
