package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
)

// TeamSetupTarget is a validated, fresh native session to start at the end
// of the wizard. Path and KeyHash are server preflight values, never request
// fields supplied by a browser.
type TeamSetupTarget struct {
	MachineID  string `json:"machine_id"`
	Name       string `json:"name,omitempty"`
	Tool       string `json:"tool"`
	Variant    string `json:"variant"`
	LauncherID string `json:"launcher_id,omitempty"`
	Model      string `json:"model"`
	Provider   string `json:"-"`
	Path       string `json:"-"`
	KeyHash    string `json:"-"`
	// ResumeLegacy starts the agent from an imported v1 agent, as the Spawn dialog does (the same parameters as `resume_legacy` and
	// `confirm_v1_idle` on a spawn). The next three are what the server's preflight resolved from it, never request fields.
	ResumeLegacy  string `json:"resume_legacy,omitempty"`
	ConfirmV1Idle bool   `json:"confirm_v1_idle,omitempty"`
	ResumeHandle  string `json:"-"`
	LaunchPath    string `json:"-"`
}

// spawnLegacy fills the legacy part of a spawn from the target: the agent keeps its v1 name (the preflight put it in Name) and continues
// the v1 session when the preflight found one.
func (t TeamSetupTarget) spawnLegacy(in SpawnInput) SpawnInput {
	in.LaunchPath = t.LaunchPath
	if t.ResumeLegacy != "" {
		in.ResumeLegacyID, in.ResumeHandle = t.ResumeLegacy, t.ResumeHandle
	}
	return in
}

type TeamSetupRoleDefault struct {
	DefaultAgents []SpawnDefaultChoice `json:"default_agents"`
	PickMode      string               `json:"pick_mode"`
}

type TeamSetupSettings struct {
	WorktreeMode          *string `json:"worktree_mode,omitempty"`
	MemoryEnabled         *bool   `json:"memory_enabled,omitempty"`
	MaxLiveAgents         *int    `json:"max_live_agents,omitempty"`
	DispatcherWorkerQuota *int    `json:"dispatcher_worker_quota,omitempty"`
	ReviewerAgents        *string `json:"reviewer_agents,omitempty"`
}

type TeamSetupInput struct {
	FlowKey           string                          `json:"flow_key"`
	FlowRev           int64                           `json:"flow_rev"`
	Leader            TeamSetupTarget                 `json:"leader"`
	Dispatcher        *TeamSetupTarget                `json:"dispatcher,omitempty"`
	Dispatchers       []TeamSetupDispatcher           `json:"dispatchers,omitempty"`
	Advisor           *TeamSetupTarget                `json:"advisor,omitempty"`
	RoleDefaults      map[string]TeamSetupRoleDefault `json:"role_defaults,omitempty"`
	Settings          TeamSetupSettings               `json:"settings,omitempty"`
	RemoveMemberships []FlowRemoval                   `json:"remove_memberships,omitempty"`
}

type TeamSetupAgent struct {
	Role    string           `json:"role"`
	AgentID string           `json:"agent_id,omitempty"`
	RoomID  string           `json:"room_id,omitempty"`
	RoomKey string           `json:"room_key,omitempty"`
	Target  *TeamSetupTarget `json:"target,omitempty"`
}

type TeamSetupResult struct {
	Flow          TeamFlowApplied  `json:"flow"`
	CreatedRooms  []Room           `json:"created_rooms"`
	Agents        []TeamSetupAgent `json:"agents"`
	DefaultsSaved []string         `json:"defaults_saved"`
	Settings      map[string]any   `json:"settings"`
}

var ErrTeamSetupInvalid = errors.New("invalid team setup")
var ErrTeamSetupName = errors.New("invalid team setup agent name")

// TeamSetupRequestResult lets a keyed retry return the committed result even
// if a machine went offline after the transaction completed.
func (s *Store) TeamSetupRequestResult(ctx context.Context, actorID, key, digest string) (string, bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", false, err
	}
	var savedDigest, result string
	err := s.db.QueryRowContext(ctx, `SELECT request_digest,result_json FROM request_key WHERE actor_kind='user' AND actor_id=? AND kind='team_spawn' AND key=?`, actorID, key).Scan(&savedDigest, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if savedDigest != digest {
		return "", false, ErrConflict
	}
	return result, true, nil
}

func validateTeamSetupShape(in TeamSetupInput) error {
	if _, ok := teamFlowTemplate(in.FlowKey); !ok || in.FlowKey == "custom" || in.Leader.Tool == "" || in.Leader.Model == "" {
		return ErrTeamSetupInvalid
	}
	specs, err := DispatcherTargets(in.Dispatcher, in.Dispatchers)
	if err != nil {
		return err
	}
	hasDispatcher, hasAdvisor := flowHasCoreRole(in.FlowKey, "dispatcher"), flowHasCoreRole(in.FlowKey, "advisor")
	dispatcherProvided := in.Dispatcher != nil || in.Dispatchers != nil
	if hasDispatcher {
		if len(specs) == 0 {
			return fmt.Errorf("%w: dispatcher required for this flow", ErrTeamSetupInvalid)
		}
	} else if dispatcherProvided {
		return fmt.Errorf("%w: dispatcher is not used in this flow", ErrTeamSetupInvalid)
	}
	if hasAdvisor != (in.Advisor != nil) {
		if hasAdvisor {
			return fmt.Errorf("%w: advisor required for this flow", ErrTeamSetupInvalid)
		}
		return fmt.Errorf("%w: advisor is not used in this flow", ErrTeamSetupInvalid)
	}
	targets := []*TeamSetupTarget{&in.Leader, in.Advisor}
	for i := range specs {
		targets = append(targets, &specs[i].TeamSetupTarget)
	}
	for _, target := range targets {
		if target != nil && target.Name != "" && !ValidAgentSlug(target.Name) {
			return ErrTeamSetupName
		}
	}
	if in.Settings.WorktreeMode != nil && *in.Settings.WorktreeMode != "auto" && *in.Settings.WorktreeMode != "off" {
		return fmt.Errorf("%w: worktree_mode", ErrTeamSetupInvalid)
	}
	if in.Settings.MaxLiveAgents != nil && (*in.Settings.MaxLiveAgents < 1 || *in.Settings.MaxLiveAgents > 100) {
		return fmt.Errorf("%w: max_live_agents must be 1..100", ErrTeamSetupInvalid)
	}
	if in.Settings.DispatcherWorkerQuota != nil && (*in.Settings.DispatcherWorkerQuota < 0 || *in.Settings.DispatcherWorkerQuota > 100) {
		return fmt.Errorf("%w: dispatcher_worker_quota must be 0..100", ErrTeamSetupInvalid)
	}
	if in.Settings.ReviewerAgents != nil && !validReviewerOverride(*in.Settings.ReviewerAgents) {
		return fmt.Errorf("%w: reviewer_agents", ErrTeamSetupInvalid)
	}
	for role := range in.RoleDefaults {
		if role != "worker" && role != "reviewer" && role != "leader" && role != "advisor" {
			return fmt.Errorf("%w: unknown role default %s", ErrTeamSetupInvalid, role)
		}
		if role == "advisor" && !flowHasCoreRole(in.FlowKey, "advisor") {
			return fmt.Errorf("%w: advisor default requires a flow with an advisor role", ErrTeamSetupInvalid)
		}
	}
	return nil
}

// ValidateTeamSetup checks the same database constraints used by commit. The
// caller separately preflights machine and launcher availability.
func (s *Store) ValidateTeamSetup(ctx context.Context, projectID, actorID string, in TeamSetupInput) error {
	if err := validateTeamSetupShape(in); err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *Tx) error { return tx.validateTeamSetup(projectID, actorID, in) })
}

func (tx *Tx) validateTeamSetup(projectID, actorID string, in TeamSetupInput) error {
	if err := tx.authorizeDefinitionActor(projectID, actorID, false); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		return err
	}
	if err := tx.refuseArchived(projectID); err != nil {
		return err
	}
	var rev int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_rev FROM project WHERE id=? AND system=0`, projectID).Scan(&rev); err != nil {
		return err
	}
	if rev != in.FlowRev {
		return ErrTeamFlowRev
	}
	var occupied int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND a.revoked_at IS NULL AND r.role_key IN ('leader','dispatcher','advisor') AND (a.desired!='stopped' OR a.observed!='stopped')`, projectID).Scan(&occupied); err != nil {
		return err
	}
	if occupied != 0 {
		return fmt.Errorf("%w: project already has a core agent", ErrTeamSetupInvalid)
	}
	specs, err := DispatcherTargets(in.Dispatcher, in.Dispatchers)
	if err != nil {
		return err
	}
	if err := tx.dispatcherTrackRoomCollision(projectID, specs); err != nil {
		return err
	}
	if len(specs) > 0 {
		existing, err := dispatcherCountQ(tx.ctx, tx.tx, projectID, "")
		if err != nil {
			return err
		}
		if existing+len(specs) > DispatcherLimit {
			return &DispatcherLimitError{Count: existing + len(specs), Limit: DispatcherLimit}
		}
	}
	taken, err := tx.takenSlugs(projectID)
	if err != nil {
		return err
	}
	targets := []*TeamSetupTarget{&in.Leader, in.Advisor}
	for i := range specs {
		targets = append(targets, &specs[i].TeamSetupTarget)
	}
	for _, target := range targets {
		if target == nil || target.Name == "" {
			continue
		}
		if taken[strings.ToLower(target.Name)] {
			return slugInUse(tx.ctx, tx.tx, projectID, target.Name)
		}
		taken[strings.ToLower(target.Name)] = true
	}
	for role, config := range in.RoleDefaults {
		mode := config.PickMode
		if mode == "" {
			mode = "in_turn"
		}
		if err := tx.validateSpawnDefaults(config.DefaultAgents, mode); err != nil {
			return fmt.Errorf("%s: %w", role, err)
		}
	}
	return nil
}

// CreateTeamSetup is called from WithRequestKey. Every persistent change is
// in that one transaction; the server sends spawn frames after it commits.
func (tx *Tx) CreateTeamSetup(projectID, actorID string, in TeamSetupInput) (TeamSetupResult, error) {
	out := TeamSetupResult{Agents: []TeamSetupAgent{}, DefaultsSaved: []string{}, CreatedRooms: []Room{}}
	if err := validateTeamSetupShape(in); err != nil {
		return out, err
	}
	if err := tx.validateTeamSetup(projectID, actorID, in); err != nil {
		return out, err
	}
	specs, err := DispatcherTargets(in.Dispatcher, in.Dispatchers)
	if err != nil {
		return out, err
	}
	flow, err := tx.applyTeamFlowTracks(projectID, actorID, in.FlowKey, in.FlowRev, in.RemoveMemberships, dispatcherTrackNames(specs), false)
	if err != nil {
		return out, err
	}
	out.Flow, out.CreatedRooms = flow, flow.CreatedRooms
	if err := tx.applyTeamSetupSettings(projectID, actorID, in.Settings); err != nil {
		return out, err
	}
	roles := make([]string, 0, len(in.RoleDefaults))
	for role := range in.RoleDefaults {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		config := in.RoleDefaults[role]
		mode := config.PickMode
		if mode == "" {
			mode = "in_turn"
		}
		var roleID string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM role WHERE role_key=? AND deleted_at IS NULL`, role).Scan(&roleID); err != nil {
			return out, err
		}
		encoded, err := json.Marshal(config.DefaultAgents)
		if err != nil {
			return out, err
		}
		if _, err := tx.Exec(`INSERT INTO project_role_spawn_default(project_id,role_id,items_json,pick_mode) VALUES (?,?,?,?) ON CONFLICT(project_id,role_id) DO UPDATE SET items_json=excluded.items_json,pick_mode=excluded.pick_mode`, projectID, roleID, string(encoded), mode); err != nil {
			return out, err
		}
		if err := tx.syncPoolChange(projectID); err != nil {
			return out, err
		}
		out.DefaultsSaved = append(out.DefaultsSaved, role)
	}
	spawnRole := func(role, roomKey string, target *TeamSetupTarget) error {
		var roomID string
		if role == "dispatcher" {
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND team_flow_room_key=? AND lifecycle='open' ORDER BY created_at LIMIT 1`, projectID, roomKey).Scan(&roomID); err != nil {
				return err
			}
		} else if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND team_flow_room_key=? AND lifecycle='open' ORDER BY created_at LIMIT 1`, projectID, roomKey).Scan(&roomID); err != nil {
			if !errors.Is(err, sql.ErrNoRows) || roomKey != "home" {
				return err
			}
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' AND lifecycle='open' ORDER BY created_at LIMIT 1`, projectID).Scan(&roomID); err != nil {
				return err
			}
		}
		card, err := tx.SpawnAgent(target.spawnLegacy(SpawnInput{RoomID: roomID, ActorKind: "user", ActorID: actorID, MachineID: target.MachineID, Path: target.Path, Slug: target.Name, RoleKey: role, Tool: target.Tool, Variant: target.Variant, LauncherID: target.LauncherID, Model: target.Model, Provider: target.Provider, KeyHash: target.KeyHash}))
		if err != nil {
			return err
		}
		out.Agents = append(out.Agents, TeamSetupAgent{Role: role, AgentID: card.ID, RoomID: card.RoomID, RoomKey: roomKey})
		return nil
	}
	if err := spawnRole("leader", "home", &in.Leader); err != nil {
		return out, err
	}
	for i := range specs {
		if err := spawnRole("dispatcher", specs[i].Track, &specs[i].TeamSetupTarget); err != nil {
			return out, err
		}
	}
	if in.Advisor != nil {
		if err := spawnRole("advisor", "advice", in.Advisor); err != nil {
			return out, err
		}
	}
	var worktreeMode string
	var memoryEnabled bool
	var maxLiveAgents, dispatcherWorkerQuota int
	var reviewerAgents string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT worktree_mode,memory_enabled,max_live_agents,dispatcher_worker_quota,reviewer_agents FROM settings_project WHERE project_id=?`, projectID).Scan(&worktreeMode, &memoryEnabled, &maxLiveAgents, &dispatcherWorkerQuota, &reviewerAgents); err != nil {
		return out, err
	}
	out.Settings = map[string]any{"worktree_mode": worktreeMode, "memory_enabled": memoryEnabled, "max_live_agents": maxLiveAgents, "dispatcher_worker_quota": dispatcherWorkerQuota, "reviewer_agents": reviewerAgents}
	return out, nil
}

func (tx *Tx) applyTeamSetupSettings(projectID, actorID string, update TeamSetupSettings) error {
	if update.WorktreeMode != nil {
		var current string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT worktree_mode FROM settings_project WHERE project_id=?`, projectID).Scan(&current); err != nil {
			return err
		}
		if current != *update.WorktreeMode {
			if _, err := tx.Exec(`UPDATE settings_project SET worktree_mode=?,worktree_auto_since=? WHERE project_id=?`, *update.WorktreeMode, timestamp(), projectID); err != nil {
				return err
			}
		}
	}
	if update.MemoryEnabled != nil {
		if _, err := tx.Exec(`UPDATE settings_project SET memory_enabled=? WHERE project_id=?`, *update.MemoryEnabled, projectID); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "project_memory_setting_changed", ProjectID: projectID, PayloadJSON: payloadJSON(map[string]string{"enabled": strconv.FormatBool(*update.MemoryEnabled), "actor_id": actorID})}); err != nil {
			return err
		}
	}
	if update.MaxLiveAgents != nil {
		if _, err := tx.Exec(`UPDATE settings_project SET max_live_agents=? WHERE project_id=?`, *update.MaxLiveAgents, projectID); err != nil {
			return err
		}
	}
	if update.DispatcherWorkerQuota != nil {
		if _, err := tx.Exec(`UPDATE settings_project SET dispatcher_worker_quota=? WHERE project_id=?`, *update.DispatcherWorkerQuota, projectID); err != nil {
			return err
		}
	}
	if update.ReviewerAgents != nil {
		if _, err := tx.Exec(`UPDATE settings_project SET reviewer_agents=? WHERE project_id=?`, *update.ReviewerAgents, projectID); err != nil {
			return err
		}
	}
	if update.WorktreeMode != nil || update.MaxLiveAgents != nil || update.DispatcherWorkerQuota != nil || update.ReviewerAgents != nil {
		_, err := tx.AppendEvent(Event{Kind: "project_settings_updated", ProjectID: projectID, PayloadJSON: payloadJSON(map[string]string{"actor_id": actorID})})
		return err
	}
	return nil
}
