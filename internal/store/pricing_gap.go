package store

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/pricing"
)

// pricingModelTools are the harnesses whose turns rely on the price list:
// they report token counts without a dollar cost, so an unpriced model leaves
// their turns without a cost estimate. The other harnesses report their own
// cost and need no entry here.
var pricingModelTools = map[string]bool{"codex": true, "vibe": true}

// UnpricedPoolModel is one model a role pool names whose harness relies on the
// price list and which the list does not price.
type UnpricedPoolModel struct {
	RoleKey string
	Model   string
}

// DetectUnpricedPoolModels records one notable system event per project whose
// effective role pools (the project override where it has one, the global pool
// otherwise) name a codex or vibe model without a price. The event is visible
// in the system-events feed, which is the existing notice mechanism; it is
// skipped when the project's last pricing_missing event already carries the
// same set, so a restart does not repeat it.
func (s *Store) DetectUnpricedPoolModels(ctx context.Context) error {
	return s.Tx(ctx, func(tx *Tx) error {
		launcherTool, err := tx.launcherTools()
		if err != nil {
			return err
		}
		roles, err := tx.rolePools()
		if err != nil {
			return err
		}
		overrides, err := tx.projectPoolOverrides()
		if err != nil {
			return err
		}
		projects, err := tx.activeProjectIDs()
		if err != nil {
			return err
		}
		for _, projectID := range projects {
			warnings := unpricedPoolModels(roles, overrides[projectID], launcherTool)
			if len(warnings) == 0 {
				continue
			}
			payload, err := json.Marshal(map[string]string{
				"role": joinStrings(warningField(warnings, func(w UnpricedPoolModel) string { return w.RoleKey })),
				"name": joinStrings(warningField(warnings, func(w UnpricedPoolModel) string { return w.Model })),
			})
			if err != nil {
				return err
			}
			var last string
			err = tx.tx.QueryRowContext(ctx, `SELECT payload_json FROM event WHERE kind='pricing_missing' AND project_id=? ORDER BY seq DESC LIMIT 1`, projectID).Scan(&last)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil && last == string(payload) {
				continue
			}
			if _, err := tx.AppendEvent(Event{Kind: "pricing_missing", ProjectID: projectID, PayloadJSON: string(payload)}); err != nil {
				return err
			}
		}
		return nil
	})
}

type rolePool struct {
	id, key, global string
}

func (tx *Tx) launcherTools() (map[string]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,tool FROM machine_launcher`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	tools := map[string]string{}
	for rows.Next() {
		var id, tool string
		if err := rows.Scan(&id, &tool); err != nil {
			return nil, err
		}
		tools[id] = tool
	}
	return tools, rows.Err()
}

func (tx *Tx) rolePools() ([]rolePool, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,role_key,spawn_defaults_json FROM role WHERE deleted_at IS NULL ORDER BY role_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var roles []rolePool
	for rows.Next() {
		var role rolePool
		if err := rows.Scan(&role.id, &role.key, &role.global); err != nil {
			return nil, err
		}
		roles = append(roles, role)
	}
	return roles, rows.Err()
}

func (tx *Tx) projectPoolOverrides() (map[string]map[string]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT project_id,role_id,items_json FROM project_role_spawn_default`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	overrides := map[string]map[string]string{}
	for rows.Next() {
		var projectID, roleID, items string
		if err := rows.Scan(&projectID, &roleID, &items); err != nil {
			return nil, err
		}
		if overrides[projectID] == nil {
			overrides[projectID] = map[string]string{}
		}
		overrides[projectID][roleID] = items
	}
	return overrides, rows.Err()
}

func (tx *Tx) activeProjectIDs() ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM project WHERE archived_at IS NULL AND system=0 ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// unpricedPoolModels lists the codex/vibe models a set of pools names without a
// price, deduplicated and sorted by role then model.
func unpricedPoolModels(roles []rolePool, overrides map[string]string, launcherTool map[string]string) []UnpricedPoolModel {
	var found []UnpricedPoolModel
	seen := map[UnpricedPoolModel]bool{}
	for _, role := range roles {
		raw := role.global
		if items, ok := overrides[role.id]; ok {
			raw = items
		}
		var pool []SpawnDefaultChoice
		if json.Unmarshal([]byte(raw), &pool) != nil {
			continue
		}
		for _, item := range pool {
			if !pricingModelTools[launcherTool[item.LauncherID]] || pricing.Priced(item.Model) {
				continue
			}
			entry := UnpricedPoolModel{RoleKey: role.key, Model: item.Model}
			if !seen[entry] {
				seen[entry] = true
				found = append(found, entry)
			}
		}
	}
	sort.Slice(found, func(i, j int) bool {
		if found[i].RoleKey != found[j].RoleKey {
			return found[i].RoleKey < found[j].RoleKey
		}
		return found[i].Model < found[j].Model
	})
	return found
}

func warningField(items []UnpricedPoolModel, field func(UnpricedPoolModel) string) []string {
	values := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		value := field(item)
		if !seen[value] {
			seen[value] = true
			values = append(values, value)
		}
	}
	return values
}

func joinStrings(values []string) string { return strings.Join(values, ", ") }
