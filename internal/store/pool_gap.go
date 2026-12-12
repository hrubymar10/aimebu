package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/goccy/go-json"
)

// PoolGap is one role whose effective pool for a project is empty while the project requires the role: the leader and worker roles
// always, and every other role an open room of the project uses — a live agent of the role in an open room of the project, or the
// project's active flow naming the role. Override says the emptiness comes from an explicit project override; without it the global
// (instance) pool is what is empty, and that is what Auto-decide would fill.
type PoolGap struct {
	RoleID    string `json:"-"`
	RoleKey   string `json:"role_key"`
	RoleLabel string `json:"role_label"`
	Override  bool   `json:"override"`
}

// requiredRoleKeys are the roles every project needs a pool for, whatever its flow does.
var requiredRoleKeys = []string{"leader", "worker"}

// usablePoolPairs names every model a launcher still lists (available=1), by "launcher_id<US>model". A pool entry whose pair is
// missing stays in the pool but cannot start a spawn, so the pool-gap checks count only the usable entries.
func (tx *Tx) usablePoolPairs() (map[string]bool, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT launcher_id,slug FROM harness_model WHERE available=1`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	usable := map[string]bool{}
	for rows.Next() {
		var launcherID, slug string
		if err := rows.Scan(&launcherID, &slug); err != nil {
			return nil, err
		}
		usable[launcherID+"\x00"+slug] = true
	}
	return usable, rows.Err()
}

// usablePoolEntries filters one pool's stored JSON to the entries whose model their launcher still lists (available=1). An entry
// whose model went unavailable stays in the pool: the spawn skips it, the empty-pool checks count only what is usable, and the
// entry becomes usable again when its model is listed again.
func usablePoolEntries(raw string, usable map[string]bool) []SpawnDefaultChoice {
	var items []SpawnDefaultChoice
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return nil
	}
	kept := make([]SpawnDefaultChoice, 0, len(items))
	for _, item := range items {
		if usable[item.LauncherID+"\x00"+item.Model] {
			kept = append(kept, item)
		}
	}
	return kept
}

// RequiredRoleKeys exposes the always-required role keys to the server package.
func RequiredRoleKeys() []string { return append([]string(nil), requiredRoleKeys...) }

// PoolGaps lists the project's empty required pools. A live agent of a role in an open room of the project makes that role required;
// so does the project's active flow naming the role (its core roles, plus the workers every flow has).
func (s *Store) PoolGaps(ctx context.Context, projectID string) ([]PoolGap, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	var gaps []PoolGap
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		gaps, err = tx.PoolGaps(projectID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return gaps, nil
}

func (tx *Tx) PoolGaps(projectID string) ([]PoolGap, error) {
	usable, err := tx.usablePoolPairs()
	if err != nil {
		return nil, err
	}
	used, err := tx.projectUsedRoleKeys(projectID)
	if err != nil {
		return nil, err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,role_key,label,spawn_defaults_json FROM role WHERE deleted_at IS NULL ORDER BY role_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var gaps []PoolGap
	for rows.Next() {
		var roleID, roleKey, label, globalJSON string
		if err := rows.Scan(&roleID, &roleKey, &label, &globalJSON); err != nil {
			return nil, err
		}
		if !used[roleKey] {
			continue
		}
		// The pool in force is the project's override when it has a row for the role, and the role's own otherwise: the spawn path
		// takes exactly that pool (RoleSpawnDefaults, nextRoleSpawnDefault), so a global pool of usable entries does not close a gap
		// an override leaves open.
		effectiveJSON, override := globalJSON, false
		var overrideJSON string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT items_json FROM project_role_spawn_default WHERE project_id=? AND role_id=?`, projectID, roleID).Scan(&overrideJSON)
		if err == nil {
			effectiveJSON, override = overrideJSON, true
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if len(usablePoolEntries(effectiveJSON, usable)) > 0 {
			continue
		}
		gaps = append(gaps, PoolGap{RoleID: roleID, RoleKey: roleKey, RoleLabel: label, Override: override})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return gaps, nil
}

// projectUsedRoleKeys collects the role keys the project requires beyond leader and worker: the keys of live agents seated in open
// rooms of the project, and the core roles of the project's active flow (a flow without one, or a custom one, adds nothing).
func (tx *Tx) projectUsedRoleKeys(projectID string) (map[string]bool, error) {
	used := map[string]bool{}
	for _, key := range requiredRoleKeys {
		used[key] = true
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT DISTINCT ro.role_key FROM agent a
		JOIN role ro ON ro.id=a.role_id AND ro.deleted_at IS NULL
		JOIN room_member m ON m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL
		JOIN room r ON r.id=m.room_id
		WHERE r.project_id=? AND r.closed_at IS NULL AND a.revoked_at IS NULL AND a.desired!='stopped'`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		used[key] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// A project with reviewer agents on uses the reviewer role: its pool must be non-empty, so the empty-pool popup asks for it.
	if enabled, err := tx.projectReviewerEnabled(projectID); err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	} else if enabled {
		used["reviewer"] = true
	}
	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return nil, err
	}
	if flowKey == "" {
		return used, nil
	}
	for _, flow := range TeamFlowTemplates() {
		if flow.Key != flowKey {
			continue
		}
		for _, key := range flow.CoreRoles {
			used[key] = true
		}
		break
	}
	return used, nil
}

// notifyPoolGap emits the project event the web client shows the pool popup on: an agent seat made an open room of the project use a
// role whose effective pool is empty, and no live agent of that role sat in an open room before. Quiet when the pool is set or the
// role was already in use (the login-time check shows the popup for those).
func (tx *Tx) notifyPoolGap(projectID, roomID, roleID string) error {
	usable, err := tx.usablePoolPairs()
	if err != nil {
		return err
	}
	var effectiveJSON string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT spawn_defaults_json FROM role WHERE id=? AND deleted_at IS NULL`, roleID).Scan(&effectiveJSON); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	// The pool in force is the project's override when it has a row for the role and the role's own otherwise, exactly as the spawn
	// reads it: a usable global pool does not fill a project whose override is empty or unavailable, and that spawn would fail.
	var overrideJSON string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT items_json FROM project_role_spawn_default WHERE project_id=? AND role_id=?`, projectID, roleID).Scan(&overrideJSON)
	if err == nil {
		effectiveJSON = overrideJSON
	} else if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if len(usablePoolEntries(effectiveJSON, usable)) > 0 {
		return nil
	}
	var prior int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent a
		JOIN room_member m ON m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL
		JOIN room r ON r.id=m.room_id
		WHERE a.role_id=? AND r.project_id=? AND r.closed_at IS NULL AND r.id<>? AND a.revoked_at IS NULL AND a.desired!='stopped'`, roleID, projectID, roomID).Scan(&prior); err != nil {
		return err
	}
	if prior > 0 {
		return nil
	}
	var roleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT role_key FROM role WHERE id=?`, roleID).Scan(&roleKey); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "pool_gap_detected", ProjectID: projectID, RoomID: roomID,
		PayloadJSON: payloadJSON(map[string]string{"role_key": roleKey})})
	return err
}

// RecommendedRoleModels is one group of the recommended-models list: the role keys it names and the name patterns to try, in order.
// A pattern matches a model when it appears in the model's slug or label, case-insensitively; the first pattern with a match wins,
// and within a pattern the first detected model in listing order wins.
type RecommendedRoleModels struct {
	Roles    []string `json:"roles"`
	Patterns []string `json:"patterns"`
}

// builtinRecommendedModels is the shipped list, drafted from the self-test report of 2026-12-08 (decision/review roles prefer the
// strongest first-attempt records; work roles prefer the cheapest reliable ones). The owner edits a copy under Settings → Harnesses
// & models; Reset to built-in drops the copy and this list stands again.
func builtinRecommendedModels() []RecommendedRoleModels {
	return []RecommendedRoleModels{
		{Roles: []string{"leader", "dispatcher", "reviewer", "ux-reviewer"}, Patterns: []string{"opus", "fable", "gpt-6-sol", "gpt-5.6-luna"}},
		{Roles: []string{"*"}, Patterns: []string{"sonnet", "glm", "gpt-6-astra", "gpt-5.6", "mimo"}},
	}
}

// RecommendedModelsKey is the global_setting key holding the owner's edited copy of the recommended-models list.
const RecommendedModelsKey = "recommended_models"

// RecommendedModels returns the list in force: the owner's copy when one is saved, the built-in one otherwise.
func (s *Store) RecommendedModels(ctx context.Context) ([]RecommendedRoleModels, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	var raw string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM global_setting WHERE key=?`, RecommendedModelsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return builtinRecommendedModels(), nil
	}
	if err != nil {
		return nil, err
	}
	var list []RecommendedRoleModels
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	if err := validateRecommendedModels(list); err != nil {
		// A saved list that no longer validates falls back to the built-in one rather than breaking the page.
		return builtinRecommendedModels(), nil
	}
	return list, nil
}

// HasDetectedModels says whether any harness has listed models at all (the models Auto-decide fills pools from).
func (s *Store) HasDetectedModels(ctx context.Context) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM harness_model WHERE available=1)`).Scan(&one)
	return one == 1, err
}

// EmptyStartupRoles names the always-required roles (leader, worker) whose global pool is empty: a project cannot be created while one
// of these is empty, because its home room needs them at once and there is no default model to fall back on.
func (s *Store) EmptyStartupRoles(ctx context.Context) ([]PoolGap, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	var gaps []PoolGap
	err := s.Tx(ctx, func(tx *Tx) error {
		usable, err := tx.usablePoolPairs()
		if err != nil {
			return err
		}
		for _, key := range requiredRoleKeys {
			var roleID, label, globalJSON string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,label,spawn_defaults_json FROM role WHERE role_key=? AND deleted_at IS NULL`, key).Scan(&roleID, &label, &globalJSON); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if len(usablePoolEntries(globalJSON, usable)) == 0 {
				gaps = append(gaps, PoolGap{RoleID: roleID, RoleKey: key, RoleLabel: label})
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return gaps, nil
}

// AutoDecideStartupPools fills the always-required roles' (leader, worker) empty global pools from the recommended-models list, for the
// first project's creation: there is no project yet whose override could hold the choice, and the first-run setup preselects the
// recommended one so Next just works. Answers the roles it filled; a role with no matching model stays empty and the caller refuses.
func (s *Store) AutoDecideStartupPools(ctx context.Context, actorID string) ([]string, error) {
	var filled []string
	err := s.Tx(ctx, func(tx *Tx) error {
		level, err := tx.privilege(actorID)
		if err != nil {
			return err
		}
		if level < privAdmin {
			return ErrForbidden
		}
		list, err := tx.recommendedModelsInTx()
		if err != nil {
			return err
		}
		models, err := tx.detectedModelsAny()
		if err != nil {
			return err
		}
		usable, err := tx.usablePoolPairs()
		if err != nil {
			return err
		}
		for _, key := range requiredRoleKeys {
			var roleID, globalJSON string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,spawn_defaults_json FROM role WHERE role_key=? AND deleted_at IS NULL`, key).Scan(&roleID, &globalJSON); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if len(usablePoolEntries(globalJSON, usable)) > 0 {
				continue
			}
			choice, ok := matchRecommendedModel(recommendedPatterns(list, key), models)
			if !ok {
				continue
			}
			choice.Recommended = true
			if err := tx.setGlobalPoolEntries(roleID, []SpawnDefaultChoice{choice}); err != nil {
				return err
			}
			filled = append(filled, key)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return filled, nil
}

// RecommendedModelsAreBuiltIn says whether no owner copy of the list is saved, so what RecommendedModels answers is the built-in one.
func (s *Store) RecommendedModelsAreBuiltIn(ctx context.Context) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM global_setting WHERE key=?)`, RecommendedModelsKey).Scan(&one)
	return one == 0, err
}

// SetRecommendedModels stores the owner's copy of the list, replacing what is saved; nil or an empty list removes the copy so the
// built-in list stands again (the Reset to built-in button).
func (s *Store) SetRecommendedModels(ctx context.Context, actorID string, list []RecommendedRoleModels) error {
	return s.Tx(ctx, func(tx *Tx) error {
		level, err := tx.privilege(actorID)
		if err != nil {
			return err
		}
		if level < privAdmin {
			return ErrForbidden
		}
		if len(list) == 0 {
			_, err := tx.Exec(`DELETE FROM global_setting WHERE key=?`, RecommendedModelsKey)
			return err
		}
		if err := validateRecommendedModels(list); err != nil {
			return err
		}
		encoded, err := json.Marshal(list)
		if err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO global_setting(key,value,updated_at) VALUES (?,?,?)
			ON CONFLICT(key) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at`, RecommendedModelsKey, string(encoded), timestamp())
		return err
	})
}

func validateRecommendedModels(list []RecommendedRoleModels) error {
	if len(list) > 32 {
		return fmt.Errorf("at most 32 recommended-model groups")
	}
	seen := map[string]bool{}
	for _, group := range list {
		if len(group.Roles) == 0 {
			return fmt.Errorf("every group names at least one role")
		}
		if len(group.Patterns) == 0 || len(group.Patterns) > 32 {
			return fmt.Errorf("every group carries at least one and at most 32 patterns")
		}
		for _, role := range group.Roles {
			if role != "*" && !ValidHarnessModelSlug(role) {
				return fmt.Errorf("invalid role key %q", role)
			}
			if role == "*" && len(group.Roles) > 1 {
				return fmt.Errorf("the any-role group names no other role")
			}
			if seen["*"] && role != "*" {
				return fmt.Errorf("no group may follow the any-role group")
			}
			seen[role] = true
		}
		for _, pattern := range group.Patterns {
			if strings.TrimSpace(pattern) == "" {
				return fmt.Errorf("patterns are non-empty")
			}
		}
	}
	return nil
}

// AutoDecide fills the project's empty required pools from the recommended-models list, matched by name against the models the
// harness detection found (the listed models of enabled launchers on approved machines, host first). It answers one line per role:
// what it picked, or that nothing matched. Pools whose emptiness comes from a project override are filled as project overrides;
// the others as the global pool, which needs the actor to hold the instance owner's or an admin's rights.
func (s *Store) AutoDecidePools(ctx context.Context, projectID, actorID string) ([]string, error) {
	var report []string
	err := s.Tx(ctx, func(tx *Tx) error {
		gaps, err := tx.PoolGaps(projectID)
		if err != nil {
			return err
		}
		if len(gaps) == 0 {
			return nil
		}
		list, err := tx.recommendedModelsInTx()
		if err != nil {
			return err
		}
		models, err := tx.detectedModelsAny()
		if err != nil {
			return err
		}
		for _, gap := range gaps {
			patterns := recommendedPatterns(list, gap.RoleKey)
			choice, ok := matchRecommendedModel(patterns, models)
			if !ok {
				report = append(report, fmt.Sprintf("%s: no detected model matches the recommended list", gap.RoleLabel))
				continue
			}
			choice.Recommended = true
			if gap.Override {
				if err := tx.authorizeDefinitionActor(projectID, actorID, false); err != nil {
					return err
				}
				if err := tx.setProjectPoolEntries(projectID, gap.RoleID, []SpawnDefaultChoice{choice}); err != nil {
					return err
				}
			} else {
				level, err := tx.privilege(actorID)
				if err != nil {
					return err
				}
				if level < privAdmin {
					return ErrForbidden
				}
				if err := tx.setGlobalPoolEntries(gap.RoleID, []SpawnDefaultChoice{choice}); err != nil {
					return err
				}
			}
			report = append(report, fmt.Sprintf("%s: picked %s on %s", gap.RoleLabel, choice.Model, choice.LauncherID))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return report, nil
}

// recommendedModelsInTx reads the list in force inside a transaction.
func (tx *Tx) recommendedModelsInTx() ([]RecommendedRoleModels, error) {
	var raw string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT value FROM global_setting WHERE key=?`, RecommendedModelsKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return builtinRecommendedModels(), nil
	}
	if err != nil {
		return nil, err
	}
	var list []RecommendedRoleModels
	if err := json.Unmarshal([]byte(raw), &list); err != nil {
		return nil, err
	}
	if err := validateRecommendedModels(list); err != nil {
		return builtinRecommendedModels(), nil
	}
	return list, nil
}

// recommendedPatterns is the first group's patterns whose roles name the role; the any-role group stands for every role left.
func recommendedPatterns(list []RecommendedRoleModels, roleKey string) []string {
	for _, group := range list {
		for _, role := range group.Roles {
			if role == roleKey {
				return group.Patterns
			}
		}
	}
	for _, group := range list {
		for _, role := range group.Roles {
			if role == "*" {
				return group.Patterns
			}
		}
	}
	return nil
}

// detectedModel is one model the harness detection found, in the order the lists carry.
type detectedModel struct {
	LauncherID string
	Model      string
	Label      string
	Host       bool
}

// detectedModelsAny lists every listed model on an approved, unrevoked machine, host machines first, then in machine, launcher and
// position order — the models the harness detection found. A launcher's enabled switch is not required: a pool entry on a switched-off
// launcher is skipped at spawn time until it is turned on, and the first-project fill runs before any harness is necessarily in use.
func (tx *Tx) detectedModelsAny() ([]detectedModel, error) {
	return tx.detectedModelsQuery(false)
}

func (tx *Tx) detectedModelsQuery(enabledOnly bool) ([]detectedModel, error) {
	query := `SELECT l.id,m.slug,m.label,ma.is_host FROM harness_model m
		JOIN machine_launcher l ON l.id=m.launcher_id
		JOIN machine ma ON ma.id=l.machine_id
		WHERE m.available=1 AND ma.approved=1 AND ma.revoked_at IS NULL`
	if enabledOnly {
		query += ` AND l.enabled=1`
	}
	rows, err := tx.tx.QueryContext(tx.ctx, query+`
		ORDER BY ma.is_host DESC,ma.id,l.id,m.position`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	models := []detectedModel{}
	for rows.Next() {
		var model detectedModel
		if err := rows.Scan(&model.LauncherID, &model.Model, &model.Label, &model.Host); err != nil {
			return nil, err
		}
		models = append(models, model)
	}
	return models, rows.Err()
}

// matchRecommendedModel walks the patterns in order and takes the first detected model whose slug or label carries the pattern,
// case-insensitively.
func matchRecommendedModel(patterns []string, models []detectedModel) (SpawnDefaultChoice, bool) {
	for _, pattern := range patterns {
		wanted := strings.ToLower(pattern)
		for _, model := range models {
			if strings.Contains(strings.ToLower(model.Model), wanted) || strings.Contains(strings.ToLower(model.Label), wanted) {
				return SpawnDefaultChoice{LauncherID: model.LauncherID, Model: model.Model}, true
			}
		}
	}
	return SpawnDefaultChoice{}, false
}

// setGlobalPoolEntries replaces a role's global pool with entries, the way the role editor saves them (validation included).
func (tx *Tx) setGlobalPoolEntries(roleID string, items []SpawnDefaultChoice) error {
	if err := tx.validateSpawnDefaults(items, "in_turn"); err != nil {
		return err
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return err
	}
	var rev int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT rev FROM role WHERE id=? AND deleted_at IS NULL`, roleID).Scan(&rev); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE role SET spawn_defaults_json=?,rev=rev+1 WHERE id=? AND deleted_at IS NULL AND rev=?`, string(encoded), roleID, rev)
	return err
}

// setProjectPoolEntries replaces a project's pool override for a role, the way the project settings save them.
func (tx *Tx) setProjectPoolEntries(projectID, roleID string, items []SpawnDefaultChoice) error {
	if err := tx.validateSpawnDefaults(items, "in_turn"); err != nil {
		return err
	}
	encoded, err := json.Marshal(items)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO project_role_spawn_default(project_id,role_id,items_json,pick_mode)
		VALUES(?,?,?,'in_turn') ON CONFLICT(project_id,role_id) DO UPDATE SET items_json=excluded.items_json,pick_mode=excluded.pick_mode`,
		projectID, roleID, string(encoded)); err != nil {
		return err
	}
	return tx.syncPoolChange(projectID)
}
