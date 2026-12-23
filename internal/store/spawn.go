package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

var ErrRoleOccupied = errors.New("role_occupied")
var ErrSpawnLimit = errors.New("spawn_limit")
var ErrIdleAgentExists = errors.New("idle_agent_exists")

// SpawnLimitError says which spawn limit refused a spawn: the per-dispatcher worker quota (kind "dispatcher_quota", with the
// dispatcher, live worker count and quota), the max_live_agents cap (kind "max_live_agents", with the live count and the cap) or
// the per-minute spawn rate (kind "spawn_rate", with the rate and how long until the oldest spawn inside the minute window
// leaves it). The spawn routes answer it with 429 spawn_limit; the message says which limit was hit and what to do — the cap
// and quota are settings the project owner can raise, while the spawn rate is a fixed limit that only time clears — instead
// of a bare "a limit was hit", so a stuck team can tell a full machine from a burst rate.
type SpawnLimitError struct {
	Kind         string        // "dispatcher_quota", "max_live_agents" or "spawn_rate"
	LiveAgents   int           // max_live_agents: live agents counted when the spawn was refused
	MaxLive      int           // max_live_agents: the cap
	DispatcherID string        // dispatcher_quota: the dispatcher whose quota refused
	Dispatcher   string        // dispatcher_quota: its slug (the name in the message)
	Workers      int           // dispatcher_quota: live workers counted (or after a move for WouldExceed)
	Quota        int           // dispatcher_quota: the limit
	WouldExceed  bool          // dispatcher_quota: a track move would exceed the quota (not a spawn/resume)
	RatePerMin   int           // spawn_rate: the per-minute rate
	RetryAfter   time.Duration // spawn_rate: until the oldest counted spawn leaves the minute window
}

func (e *SpawnLimitError) Error() string {
	switch e.Kind {
	case "dispatcher_quota":
		return dispatcherQuotaMessage(e)
	case "max_live_agents":
		return fmt.Sprintf("the project's max_live_agents cap is reached (%d live agent%s, cap %d); the project owner can raise it in the project settings", e.LiveAgents, spawnPlural(e.LiveAgents), e.MaxLive)
	case "spawn_rate":
		return fmt.Sprintf("the project's spawn rate is reached (a fixed limit of %d agent%s per minute); wait about %s; this is a fixed limit the project owner cannot change", e.RatePerMin, spawnPlural(e.RatePerMin), e.RetryAfter.Round(time.Second))
	}
	return "agent or spawn rate limit reached"
}

func spawnPlural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

func (e *SpawnLimitError) Unwrap() error { return ErrSpawnLimit }

// UnknownRoleError is a spawn that names a role_key no live role has. It lists
// the role keys that do exist, so the caller can correct itself; the spawn
// routes answer it with 400 unknown_role.
type UnknownRoleError struct {
	RoleKey string
	Known   []string
}

func (e *UnknownRoleError) Error() string {
	if len(e.Known) == 0 {
		return fmt.Sprintf("unknown role %q; no role exists", e.RoleKey)
	}
	return fmt.Sprintf("unknown role %q; role keys that exist: %s", e.RoleKey, strings.Join(e.Known, ", "))
}

type IdleAgentExistsError struct {
	ID, Slug string
}

func (e *IdleAgentExistsError) Error() string {
	return fmt.Sprintf("active idle agent @%s (%s) already has this role in the room; provide a reason to spawn another", e.Slug, e.ID)
}

func (e *IdleAgentExistsError) Unwrap() error { return ErrIdleAgentExists }

type AgentCard struct {
	// EffortEnabled reports the server's effort switch (AIMEBU_EFFORT, off by
	// default in v2.0): a client that sees false hides every effort control and
	// display, while a stored preference may still ride in effort_preference.
	EffortEnabled    bool                `json:"effort_enabled"`
	EffortPreference *string             `json:"effort_preference"`
	DefaultUsed      bool                `json:"default_used,omitempty"`
	DefaultSelection *SpawnDefaultChoice `json:"default_selection,omitempty"`
	// Skipped lists the role-default pool entries this spawn passed over and why, when it was picked from the pool. Only a provider login
	// the usage snapshot already knows is rejected is recorded (reason "login_rejected"); the other availability skips stay unsaid.
	Skipped []SpawnSkip `json:"skipped,omitempty"`
	// AllUnhealthy says every configured pool entry was skipped and the pool fell back to the first skipped entry in rotation order.
	AllUnhealthy    bool   `json:"all_unhealthy,omitempty"`
	WorktreeWarning string `json:"worktree_warning,omitempty"`
	ID              string `json:"id"`
	Slug            string `json:"slug"`
	RoomID          string `json:"room_id"`
	ProjectID       string `json:"project_id"`
	// AssignerAgentID names the agent whose track owns this agent, and AssignerSlug names that owner for display;
	// both are read-only on the card and empty when no owner was backfilled.
	AssignerAgentID string `json:"assigner_agent_id,omitempty"`
	AssignerSlug    string `json:"assigner_slug,omitempty"`
	RoleKey         string `json:"role_key"`
	// RoutingRoomID and Track are set only by open_dispatcher_track: the new
	// routing room the dispatcher was seated in and its track key (routing or
	// routing-<name>).
	RoutingRoomID string `json:"routing_room_id,omitempty"`
	Track         string `json:"track,omitempty"`
	RoleEmoji     string `json:"role_emoji,omitempty"`
	RoleDeleted   bool   `json:"role_deleted,omitempty"`
	RoleUpdated   bool   `json:"role_updated,omitempty"`
	Tool          string `json:"tool"`
	Variant       string `json:"variant"`
	LauncherID    string `json:"launcher_id,omitempty"`
	Model         string `json:"model"`
	// ModelUnlisted says the agent's model is no longer on its harness's list: the agent keeps the model it has (it is never switched
	// silently), and the card says so because the harness may refuse the model on its next turn.
	ModelUnlisted bool   `json:"model_unlisted,omitempty"`
	Provider      string `json:"provider"`
	MachineID     string `json:"machine_id"`
	MachineIsHost bool   `json:"machine_is_host"`
	Desired       string `json:"desired"`
	DesiredRev    int64  `json:"desired_rev"`
	Observed      string `json:"observed"`
	Generation    int    `json:"generation"`
	RecoveryBlock bool   `json:"recovery_block"`
	// RecoveryState is manager, people or orphaned while recovery_block blocks the agent; RecoveryInboxID is the exact open
	// item a person can act on, while RecoveryManager* names the agent responsible for a manager-owned recovery.
	RecoveryState       string       `json:"recovery_state,omitempty"`
	RecoveryInboxID     string       `json:"recovery_inbox_id,omitempty"`
	RecoveryManagerID   string       `json:"recovery_manager_id,omitempty"`
	RecoveryManagerSlug string       `json:"recovery_manager_slug,omitempty"`
	LastExitEvidence    string       `json:"last_exit_evidence,omitempty"`
	SpawnRefusal        string       `json:"spawn_refusal,omitempty"`
	LastActivityAt      string       `json:"last_activity_at,omitempty"`
	MachineLastSeen     string       `json:"machine_last_seen,omitempty"`
	Switch              *AgentSwitch `json:"switch,omitempty"`
	BoundaryPending     string       `json:"boundary_pending,omitempty"`
	// ResumedFromLegacyID is the v1 agent this one continues; its imported messages that stay under the v1 author belong to this agent too.
	ResumedFromLegacyID string          `json:"resumed_from_legacy_id,omitempty"`
	BoundaryGrants      []BoundaryGrant `json:"boundary_grants,omitempty"`
	// WokenBy is why the turn in progress started, when that was an agent's reply to this one ("reply"); the card tags it so a person can
	// see an exchange between agents as it happens. Empty when idle or for any other reason.
	WokenBy string `json:"woken_by,omitempty"`
	// ApprovedBy is the message of a person that approved this agent's exact harness and model choice outside its role's default pool;
	// empty for every other spawn.
	ApprovedBy      string `json:"approved_by,omitempty"`
	ApprovedByScope string `json:"approved_by_scope,omitempty"`
	// FinishedUnseen is set on a room's agent list for the asking person while this agent is not in a turn and has written a message for them
	// (see messageForPersonSQL) after their read cursor in the room. It clears when that person's cursor reaches the message.
	FinishedUnseen bool `json:"finished_unseen,omitempty"`
	// RunningCommands lists this agent's long commands (run_command) with state running in this room, newest first (only the
	// room's agent list fills it). An agent with one is working even when the agent state says idle.
	RunningCommands []RunningCommand `json:"running_commands,omitempty"`
}

// wokenBy is the wake reason of the turn that is running (or about to) for agentID, only when it is a reply from another agent.
func (s *Store) wokenBy(ctx context.Context, agentID string) (string, error) {
	// The note that started the turn is its earliest one; notes that joined it later do not change why it began.
	var reason, authorKind string
	err := s.readDB.QueryRowContext(ctx, `SELECT n.wake_reason, m.author_kind FROM turn t JOIN turn_note tn ON tn.turn_id=t.id JOIN note n ON n.id=tn.note_id
		JOIN message m ON m.id=n.message_id
		WHERE t.agent_id=? AND t.exec IN ('pending','running')
		ORDER BY t.rowid DESC, n.created_at ASC, n.rowid ASC LIMIT 1`, agentID).Scan(&reason, &authorKind)
	if errors.Is(err, sql.ErrNoRows) || reason != "reply" || authorKind != "agent" {
		return "", nil
	}
	return reason, err
}

func nativeSessionID(tool string) (string, error) {
	if tool != "claude" && tool != "pi" {
		return "", nil
	}
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = value[6]&0x0f | 0x40
	value[8] = value[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", value[0:4], value[4:6], value[6:8], value[8:10], value[10:]), nil
}

func nativeSessionResumable(tool string) bool {
	switch tool {
	case "claude", "codex", "pi", "opencode", "vibe":
		return true
	default:
		return false
	}
}

func nullableString(value string) sql.NullString {
	return sql.NullString{String: value, Valid: value != ""}
}

type SpawnInput struct {
	Effort                                                                             *string
	PoolEffort                                                                         *string
	SpawnNote                                                                          string
	Reason                                                                             string
	RoomID, ActorID, MachineID, Path, RoleKey, Tool, Variant, Model, Provider, KeyHash string
	LauncherID                                                                         string
	ActorKind                                                                          string
	// Slug asks for a particular name (the agent being continued keeps its own); empty picks one from the pool.
	Slug string
	// ResumeLegacyID is the imported v1 agent this one is started from; ResumeHandle is that agent's harness session to continue, empty
	// for a harness that cannot resume (the agent then starts fresh with the same name).
	ResumeLegacyID, ResumeHandle string
	// LaunchPath, when set, is the spelling of Path the agent's harness is started in (a link a Claude Code session was saved under); see
	// agent.launch_path. Only for a Claude agent started from a session, in the spelling that session was made under.
	LaunchPath string
	// ResumeSession is the Claude Code session this agent continues (ResumeHandle carries its id); NewRoomTitle, when set, starts the agent
	// in a new task room of that title under the project's home room instead of in RoomID.
	ResumeSession *ResumeSession
	NewRoomTitle  string
	// NewRoomID, when set with NewRoomTitle, is the ID the new room is created with (see NewRoomID).
	NewRoomID string
	// NewRoutingTrack, set only by open_dispatcher_track, names the track of a
	// new routing room created under home in this transaction; the new
	// dispatcher's seat claims it. Requires an agent lead actor and RoleKey
	// dispatcher.
	NewRoutingTrack *string
	// ApprovedBy is the message of a person that approved this exact harness and model choice outside the role's default pool. Only an
	// agent-initiated spawn carries one (the route validates it); a person's own spawn needs no approval and records none.
	ApprovedBy string
	// RoleApproved says a person's approve-role message opened a role the project has disabled (reviewer agents off); the route validated it.
	RoleApproved bool
	// PoolOrigin says where the harness and model came from when the caller knows: PoolOriginPool for a pick from the role's default pool,
	// PoolOriginExplicit for a person's own choice. Empty reads it from the pool in force (a choice it lists is "pool").
	PoolOrigin string
}

// ErrHomeLeadOnly is a spawn of a role without the lead capability into a home room whose project keeps it for the lead.
var ErrHomeLeadOnly = errors.New("home room is lead only")

// ErrSlugTaken is a requested agent name that a project already uses (an agent, a person or a role key).
var ErrSlugTaken = errors.New("agent name in use")

// ErrLegacyStarted is a v1 agent that another request started as a v2 agent first.
var ErrLegacyStarted = errors.New("v1 agent already started")

func (s *Store) SpawnRequestResult(ctx context.Context, actorKind, actorID, key, digest string, alternates ...string) (string, bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", false, err
	}
	var storedDigest, result string
	err := s.db.QueryRowContext(ctx, `SELECT request_digest,result_json FROM request_key WHERE actor_kind=? AND actor_id=? AND kind='spawn' AND key=?`, actorKind, actorID, key).Scan(&storedDigest, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if storedDigest != digest && !slices.Contains(alternates, storedDigest) {
		return "", false, ErrConflict
	}
	return result, true, nil
}

// SpawnRequestKeyKnown reports whether the actor already has a stored spawn result under the Idempotency-Key: a retry the spawn route replays
// (or refuses as a conflict) before it looks at the request's model.
func (s *Store) SpawnRequestKeyKnown(ctx context.Context, actorKind, actorID, key string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM request_key WHERE actor_kind=? AND actor_id=? AND kind='spawn' AND key=?`, actorKind, actorID, key).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (tx *Tx) SpawnAgent(in SpawnInput) (AgentCard, error) {
	if err := ValidateEffort(in.Effort); err != nil {
		return AgentCard{}, err
	}
	if err := ValidateEffort(in.PoolEffort); err != nil {
		return AgentCard{}, err
	}
	openedTrack, openedRoutingRoom := "", ""
	if in.NewRoutingTrack != nil {
		if in.ActorKind != "agent" {
			return AgentCard{}, ErrForbidden
		}
		if in.RoleKey != "dispatcher" || in.NewRoomTitle != "" || in.NewRoomID != "" {
			return AgentCard{}, ErrForbidden
		}
		room, track, err := tx.openRoutingTrackRoom(in.RoomID, in.ActorID, *in.NewRoutingTrack)
		if err != nil {
			return AgentCard{}, err
		}
		in.RoomID = room.ID
		openedTrack, openedRoutingRoom = track, room.ID
	}
	if in.NewRoomTitle != "" {
		actor := in.ActorID
		room, err := tx.roomForSession(in.RoomID, in.NewRoomTitle, actor, in.NewRoomID)
		if err != nil {
			return AgentCard{}, err
		}
		in.RoomID = room.ID
	}
	var projectID, lifecycle string
	var depth int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,lifecycle,depth FROM room WHERE id=?`, in.RoomID).Scan(&projectID, &lifecycle, &depth); err != nil {
		return AgentCard{}, err
	}
	// The route's guard looks before this transaction starts; an archive that commits in between is caught here, so no agent starts in an
	// archived project.
	if err := tx.refuseArchived(projectID); err != nil {
		return AgentCard{}, err
	}
	limit, err := tx.roomDepthLimit(in.RoomID)
	if err != nil {
		return AgentCard{}, err
	}
	if lifecycle != "open" || depth > limit {
		return AgentCard{}, ErrInvalidTransition
	}
	actorKind := in.ActorKind
	if actorKind == "" {
		actorKind = "user"
	}
	if err := tx.authorizeSpawnActor(projectID, actorKind, in.ActorID, true); err != nil {
		return AgentCard{}, err
	}
	if actorKind == "agent" {
		if err := tx.agentMayManage(in.ActorID, "room", in.RoomID, "spawn"); err != nil {
			return AgentCard{}, err
		}
		// A coordinator spawning into a task room under home or general it was never joined to (made before a flow switch) joins it, to brief
		// there. It happens here, in the spawn transaction, so a refused spawn leaves no membership.
		if _, err := tx.sharedTaskRoomAccess(projectID, in.RoomID, in.ActorID, true); err != nil {
			return AgentCard{}, err
		}
	}
	if disabled, err := tx.reviewerSpawnDisabled(projectID, in.RoleKey); err != nil {
		return AgentCard{}, err
	} else if disabled && !in.RoleApproved {
		return AgentCard{}, ErrReviewerAgentsDisabled
	}
	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return AgentCard{}, err
	}
	if flowKey != "" && flowKey != "custom" {
		if actorKind == "agent" {
			if err := tx.flowActorMayTarget(projectID, in.ActorID, in.RoleKey, "spawn"); err != nil {
				return AgentCard{}, err
			}
		}
		var kind, key, title, purpose string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind,team_flow_room_key,title,purpose FROM room WHERE id=?`, in.RoomID).Scan(&kind, &key, &title, &purpose); err != nil {
			return AgentCard{}, err
		}
		roomKind := flowRoomKind(kind, key, title, purpose)
		allowed, err := tx.flowJoinAllowed(projectID, roomKind, in.RoleKey)
		if err != nil {
			return AgentCard{}, err
		}
		if !allowed {
			return AgentCard{}, &TeamFlowRuleError{Detail: flowJoinRefusalDetail(flowKey, roomKind, in.RoleKey)}
		}
	}
	var roleID string
	var leadRole bool
	var cardinality string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,cap_is_lead,cardinality FROM role
		WHERE role_key=? AND deleted_at IS NULL LIMIT 1`, in.RoleKey).Scan(&roleID, &leadRole, &cardinality); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			if keys, keyErr := tx.roleKeys(); keyErr == nil {
				return AgentCard{}, &UnknownRoleError{RoleKey: in.RoleKey, Known: keys}
			}
		}
		return AgentCard{}, err
	}
	if actorKind == "agent" && (flowKey == "" || flowKey == "custom") && leadRole {
		return AgentCard{}, ErrForbidden
	}
	if actorKind == "agent" && strings.TrimSpace(in.Reason) == "" {
		var existingID, existingSlug string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id,a.slug FROM agent a
			JOIN room_member mb ON mb.member_kind='agent' AND mb.member_id=a.id
			JOIN role r ON r.id=a.role_id
			WHERE mb.room_id=? AND mb.left_at IS NULL AND a.revoked_at IS NULL
			AND a.desired='active' AND a.observed='idle' AND r.role_key=?
			ORDER BY a.slug,a.id LIMIT 1`, in.RoomID, in.RoleKey).Scan(&existingID, &existingSlug)
		if err == nil {
			return AgentCard{}, &IdleAgentExistsError{ID: existingID, Slug: existingSlug}
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return AgentCard{}, err
		}
	}
	if !leadRole {
		// "Home room: lead only" (on by default): the home room is the lead's; other roles are spawned into task rooms.
		var leadOnly bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.kind='home' AND COALESCE((SELECT home_lead_only FROM settings_project WHERE project_id=r.project_id),1)=1
			FROM room r WHERE r.id=?`, in.RoomID).Scan(&leadOnly); err != nil {
			return AgentCard{}, err
		}
		if leadOnly {
			return AgentCard{}, ErrHomeLeadOnly
		}
	}
	if in.RoleKey == "dispatcher" {
		if err := tx.dispatcherCreationAllowed(projectID); err != nil {
			return AgentCard{}, err
		}
	} else if cardinality == "singleton" {
		var occupied int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.project_id=? AND r.role_key=? AND a.revoked_at IS NULL
			AND (a.desired!='stopped' OR a.observed!='stopped')`, projectID, in.RoleKey).Scan(&occupied); err != nil {
			return AgentCard{}, err
		}
		if occupied > 0 {
			return AgentCard{}, ErrRoleOccupied
		}
	}
	// The per-dispatcher worker quota is checked first, in the same transaction as the project cap and with the same
	// live predicate; an agent the lead (or a person) spawns is not owned by a dispatcher and never counts.
	if !flowCoreRole(flowKey, in.RoleKey, leadRole, cardinality) {
		owner, err := tx.inferAgentOwner(projectID, in.ActorID, in.RoleKey, leadRole)
		if err != nil {
			return AgentCard{}, err
		}
		if err := tx.checkDispatcherWorkerQuota(projectID, owner, "", flowKey); err != nil {
			return AgentCard{}, err
		}
	}
	var maxLive, rate int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT max_live_agents,spawn_rate_per_min FROM settings_project WHERE project_id=?`, projectID).Scan(&maxLive, &rate); err != nil {
		return AgentCard{}, err
	}
	live, err := meteredLiveAgents(tx.ctx, tx.tx, projectID, "", flowKey)
	if err != nil {
		return AgentCard{}, err
	}
	if !flowCoreRole(flowKey, in.RoleKey, leadRole, cardinality) && live >= maxLive {
		return AgentCard{}, &SpawnLimitError{Kind: "max_live_agents", LiveAgents: live, MaxLive: maxLive}
	}
	var recent int
	var oldest string
	now := time.Now().UTC()
	cutoff := now.Add(-time.Minute).Format(timestampLayout)
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*),COALESCE(MIN(created_at),'') FROM event WHERE project_id=? AND kind='agent_created' AND created_at>=?`, projectID, cutoff).Scan(&recent, &oldest); err != nil {
		return AgentCard{}, err
	}
	if recent >= rate {
		wait := time.Minute
		if at, perr := time.Parse(timestampLayout, oldest); perr == nil {
			if d := at.Add(time.Minute).Sub(now); d > 0 {
				wait = d
			}
		}
		return AgentCard{}, &SpawnLimitError{Kind: "spawn_rate", RatePerMin: rate, RetryAfter: wait}
	}
	var checkoutID string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM checkout WHERE project_id=? AND machine_id=? AND canonical_path=?`, projectID, in.MachineID, in.Path).Scan(&checkoutID)
	if errors.Is(err, sql.ErrNoRows) {
		checkoutID, err = newID("chk")
		if err != nil {
			return AgentCard{}, err
		}
		_, err = tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES (?,?,?,?)`, checkoutID, projectID, in.MachineID, in.Path)
	}
	if err != nil {
		return AgentCard{}, err
	}
	// Before the name check: a second start of the same v1 agent finds its name taken by the first one's agent, and must say so as
	// "already started", not as a name clash. The claim further down stays the arbiter if two starts get past this together.
	if in.ResumeLegacyID != "" {
		var started sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT started_agent_id FROM legacy_agent_session WHERE agent_id=?`, in.ResumeLegacyID).Scan(&started); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return AgentCard{}, err
		}
		if started.Valid && started.String != "" {
			return AgentCard{}, ErrLegacyStarted
		}
	}
	var slug string
	if in.Slug != "" {
		if !ValidAgentSlug(in.Slug) {
			return AgentCard{}, ErrInvalidTransition
		}
		taken, err := tx.takenSlugs(projectID)
		if err != nil {
			return AgentCard{}, err
		}
		if taken[strings.ToLower(in.Slug)] {
			return AgentCard{}, slugInUse(tx.ctx, tx.tx, projectID, in.Slug)
		}
		slug = in.Slug
	} else if slug, err = tx.nextAgentSlug(projectID); err != nil {
		return AgentCard{}, err
	}
	provider := in.Provider
	if provider == "" {
		provider = in.Tool
	}
	poolOrigin, err := tx.poolOriginFor(projectID, in.RoleKey, in.PoolOrigin, in.ApprovedBy, in.LauncherID, in.Model)
	if err != nil {
		return AgentCard{}, err
	}
	effort := in.Effort
	if effort == nil {
		effort = in.PoolEffort
	} else if *effort == "" {
		// An explicit clear: the caller chose the harness default over the pool entry's effort, so no preference is stored at all —
		// neither the caller's empty string nor the pool's level. An omitted field (nil) instead leaves the pool default to apply.
		effort = nil
	}
	agent, err := tx.CreateAgent(Agent{Slug: slug, ProjectID: projectID, RoleID: roleID, Tool: in.Tool, Variant: in.Variant, LauncherID: in.LauncherID, Model: in.Model, Provider: provider, MachineID: in.MachineID, CheckoutID: checkoutID, KeyHash: in.KeyHash, CreatedBy: in.ActorID, ApprovedBy: in.ApprovedBy, PoolOrigin: poolOrigin, EffortPreference: effort})
	if err != nil {
		return AgentCard{}, err
	}
	if in.LaunchPath != "" {
		if _, err = tx.Exec(`UPDATE agent SET launch_path=? WHERE id=?`, in.LaunchPath, agent.ID); err != nil {
			return AgentCard{}, err
		}
	}
	// A spawned dispatcher is seated in the flow's routing room when the project has one (resolved by its stored key, never by the
	// title), so room bulk control selects it (home AND membership) however the flow would have joined it. The seat is an ordinary
	// membership, so a person's message in routing wakes the dispatcher, matching team setup. The membership layer owns the home:
	// seating sets it, and a project without the room yet leaves the home to the first seat. A lead's home follows the same rule from
	// its join into the project home room (joinLeadToProjectRooms, below); no own home logic here.
	if in.RoleKey == "dispatcher" {
		preferred := ""
		var inKey, inTitle, inPurpose, inKind string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind,COALESCE(team_flow_room_key,''),title,COALESCE(purpose,'') FROM room WHERE id=?`, in.RoomID).Scan(&inKind, &inKey, &inTitle, &inPurpose); err != nil {
			return AgentCard{}, err
		}
		if flowRoomKind(inKind, inKey, inTitle, inPurpose) == "routing" {
			preferred = in.RoomID
		}
		if _, err := tx.seatNewDispatcherForSpawn(projectID, agent.ID, preferred); err != nil {
			return AgentCard{}, err
		}
		if in.NewRoutingTrack != nil {
			if _, err := tx.AppendEvent(Event{Kind: "dispatcher_track_opened", ProjectID: projectID, RoomID: openedRoutingRoom, AgentID: agent.ID,
				PayloadJSON: payloadJSON(map[string]string{"dispatcher_id": agent.ID, "routing_room_id": openedRoutingRoom, "track": openedTrack, "actor": in.ActorID})}); err != nil {
				return AgentCard{}, err
			}
		}
	}
	allowed, err := tx.boundaryAllowed(projectID, agent.ID, in.MachineID, in.Path)
	if err != nil {
		return AgentCard{}, err
	}
	sessionID, err := newID("ses")
	if err != nil {
		return AgentCard{}, err
	}
	nativeSessionID, err := nativeSessionID(in.Tool)
	if err != nil {
		return AgentCard{}, err
	}
	if in.ResumeHandle != "" {
		// The session already exists in the harness: the first turn continues it (--resume and the like) instead of starting one.
		now := timestamp()
		if _, err = tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at,native_session_id,native_session_started_at) VALUES (?,?,0,'native_resume',?,?,?)`,
			sessionID, agent.ID, now, in.ResumeHandle, now); err != nil {
			return AgentCard{}, err
		}
	} else if _, err = tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at,native_session_id) VALUES (?,?,0,'fresh_with_history',?,?)`, sessionID, agent.ID, timestamp(), nullableString(nativeSessionID)); err != nil {
		return AgentCard{}, err
	}
	if in.ResumeSession != nil {
		if err = tx.attachClaudeSession(in, agent.ID); err != nil {
			return AgentCard{}, err
		}
		if in.ResumeSession.Fork {
			// The session row names the original until the first turn reports the copy's id (RecordNativeSessionStarted).
			if _, err = tx.Exec(`UPDATE session SET fork_of=? WHERE id=?`, in.ResumeSession.ID, sessionID); err != nil {
				return AgentCard{}, err
			}
		}
	}
	if in.ResumeLegacyID != "" {
		// A legacy agent is started once: its name is then the v2 agent's for good (names are unique in a project), and that agent is
		// restarted with the ordinary controls.
		result, err := tx.Exec(`UPDATE legacy_agent_session SET started_agent_id=? WHERE agent_id=? AND (started_agent_id IS NULL OR started_agent_id='')`, agent.ID, in.ResumeLegacyID)
		if err != nil {
			return AgentCard{}, err
		}
		if n, _ := result.RowsAffected(); n == 0 {
			return AgentCard{}, ErrLegacyStarted
		}
		if _, err = tx.Exec(`UPDATE agent SET resumed_from_legacy_id=? WHERE id=?`, in.ResumeLegacyID, agent.ID); err != nil {
			return AgentCard{}, err
		}
		// The imported history in this project now belongs to the agent that took over the v1 name.
		// Other projects and unscoped private chats keep their legacy author.
		if _, err = tx.Exec(`UPDATE message SET author_id=? WHERE author_kind='agent' AND author_id=?
			AND room_id IN (SELECT id FROM room WHERE project_id=?)`, agent.ID, in.ResumeLegacyID, projectID); err != nil {
			return AgentCard{}, err
		}
	}
	if err = tx.AddMember(in.RoomID, "agent", agent.ID); err != nil {
		return AgentCard{}, err
	}
	// The spawn notices name the agents they are about by their stored @agt_<id> tokens (names are reusable); the
	// human view translates them. A v1 legacy id keeps its raw text: it is an imported id, not a live mention.
	notice := fmt.Sprintf("@%s joined as %s", agent.ID, in.RoleKey)
	if in.ResumeLegacyID != "" {
		if in.ResumeHandle != "" {
			notice = fmt.Sprintf("@%s joined as %s, continuing the v1 session of %s in %s", agent.ID, in.RoleKey, in.ResumeLegacyID, in.Path)
		} else {
			notice = fmt.Sprintf("@%s joined as %s, started fresh from v1 agent %s (its harness cannot resume a session)", agent.ID, in.RoleKey, in.ResumeLegacyID)
		}
	}
	if in.ResumeSession != nil {
		notice = fmt.Sprintf("@%s joined as %s, continuing the Claude Code session %s in %s", agent.ID, in.RoleKey, describeSession(in.ResumeSession), in.Path)
		if in.ResumeSession.Fork {
			notice = fmt.Sprintf("@%s joined as %s, working on a copy of the Claude Code session %s in %s", agent.ID, in.RoleKey, describeSession(in.ResumeSession), in.Path)
			if in.ResumeLegacyID != "" {
				notice = fmt.Sprintf("@%s joined as %s, working on a copy of the v1 session of %s (%s) in %s", agent.ID, in.RoleKey, in.ResumeLegacyID, describeSession(in.ResumeSession), in.Path)
			}
		}
	}
	if actorKind == "agent" {
		notice = fmt.Sprintf("@%s spawned @%s (%s)", in.ActorID, agent.ID, in.RoleKey)
	}
	if !allowed {
		notice = fmt.Sprintf("@%s is awaiting owner approval to start as %s", agent.ID, in.RoleKey)
		if in.ResumeHandle != "" {
			kind := "a v1 session"
			if in.ResumeSession != nil {
				kind = "a Claude Code session"
			}
			notice += fmt.Sprintf("; it continues %s and works in %s, outside the project folder", kind, in.Path)
		}
	}
	if in.SpawnNote != "" {
		notice += "; " + in.SpawnNote
	}
	if _, err = tx.InsertMessage(Message{RoomID: in.RoomID, AuthorKind: "system", AuthorID: "system", Body: notice}); err != nil {
		return AgentCard{}, err
	}
	card := AgentCard{ID: agent.ID, Slug: slug, RoomID: in.RoomID, ProjectID: projectID, RoleKey: in.RoleKey, RoutingRoomID: openedRoutingRoom, Track: openedTrack, Tool: in.Tool, Variant: in.Variant, LauncherID: in.LauncherID, Model: in.Model, Provider: provider, MachineID: in.MachineID, Desired: "active", Observed: "idle", ApprovedBy: in.ApprovedBy, EffortPreference: effort}
	// The other card paths (AgentCardsForRoom, AgentCardByID) read
	// machine.is_host; the spawn card fills it the same way, so the answer and
	// the room's cards cannot disagree about the same agent.
	if card.MachineIsHost, err = tx.MachineIsHostByID(in.MachineID); err != nil {
		return AgentCard{}, err
	}
	card.EffortEnabled = EffortEnabled()
	if in.ApprovedBy != "" {
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT approval_scope FROM message WHERE id=?`, in.ApprovedBy).Scan(&card.ApprovedByScope); err != nil {
			return AgentCard{}, err
		}
	}
	if !allowed {
		if _, err := tx.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=?`, agent.ID); err != nil {
			return AgentCard{}, err
		}
		card.Desired, card.DesiredRev = "not_accepting", 1
		card.BoundaryPending, err = tx.createBoundaryPending(projectID, in.RoomID, agent.ID, in.MachineID, in.Path, "spawn", actorKind, in.ActorID)
		if err != nil {
			return AgentCard{}, err
		}
	} else if _, err = tx.AppendEvent(Event{Kind: "agent_spawn_requested", ProjectID: projectID, RoomID: in.RoomID, AgentID: agent.ID,
		PayloadJSON: spawnRequestedPayload(actorKind, in.ActorID, agent.ID, in.ApprovedBy, card.ApprovedByScope)}); err != nil {
		return AgentCard{}, err
	}
	return card, nil
}

// spawnRequestedPayload is the agent_spawn_requested event's payload; the
// approving message is on it when the spawn carried a person's approval.
func spawnRequestedPayload(actorKind, actorID, agentID, approvedBy, approvedByScope string) string {
	payload := map[string]string{"agent_id": agentID, "actor_kind": actorKind, "actor_id": actorID}
	if approvedBy != "" {
		payload["approved_by"] = approvedBy
		payload["approved_by_scope"] = approvedByScope
	}
	return payloadJSON(payload)
}

// roleKeys lists the keys of every live role, in key order, for an error that
// offers the keys a caller may use.
func (tx *Tx) roleKeys() ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT role_key FROM role WHERE deleted_at IS NULL ORDER BY role_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []string{}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func (tx *Tx) authorizeSpawnActor(projectID, actorKind, actorID string, spawning bool) error {
	if actorKind == "agent" {
		var roleKey, flowKey, desired string
		var lead, canSpawn bool
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,p.team_flow_key,a.desired,r.cap_is_lead,r.cap_can_spawn
			FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
			WHERE a.id=? AND a.project_id=? AND a.revoked_at IS NULL`, actorID, projectID).Scan(&roleKey, &flowKey, &desired, &lead, &canSpawn)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (desired != "active" || !flowManages(flowKey, roleKey, lead, canSpawn) || spawning && !canSpawn) {
			return ErrForbidden
		}
		return err
	}
	if actorKind != "user" {
		return ErrForbidden
	}
	var role string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT role FROM membership WHERE project_id=? AND user_id=?`, projectID, actorID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) || err == nil && role != "owner" && role != "operator" {
		return ErrForbidden
	}
	return err
}

var agentNamePool = []string{"alice", "bob", "carol", "dave", "eve", "frank", "grace", "hugo", "iris", "jack", "kate", "leo", "mia", "nate", "olive", "pete", "quinn", "ruth", "sam", "tina", "vera", "will", "xena", "yara", "zeke", "amy", "ben", "cora", "dan", "ella", "finn", "gina", "hal", "ivy", "jade", "kai", "lena", "max", "nora", "otto", "piper", "rhea", "seth", "theo", "una", "vince", "wren", "xavi", "yuki", "zoe", "arlo", "beth", "cleo", "drew", "elsa", "felix", "gus", "hana", "ian", "june", "kira", "luna", "milo", "nina", "owen", "penny", "rex", "sage", "tara", "uma", "vlad", "wade", "xio", "yann", "zane", "ada", "boris", "cass", "deon", "emma", "ford", "gwen", "hans", "ines", "jonas", "kyra", "lars", "mona", "nils", "opal", "pia", "quin", "remi", "sven", "tessa", "umar", "viv", "wes", "xan", "yael", "zeno", "abel", "adam", "alba", "alma", "amos", "anja", "anna", "ari", "asa", "ash", "aster", "axel", "basil", "bea", "bela", "bram", "bria", "bruno", "cai", "cal", "cara", "cato", "cece", "ciro", "clara", "cole", "dana", "dara", "della", "dex", "dina", "dion", "dora", "duke", "edda", "eli", "elio", "emil", "enzo", "erin", "esme", "ezra", "fay", "fern", "fido", "flo", "flynn", "fran", "freya", "gail", "gale", "gemma", "gil", "glen", "greta", "gunn", "hale", "hazel", "heidi", "hera", "hilda", "holt", "honor", "ida", "igor", "ilse", "imre", "inga", "isla", "ivan", "jana", "jett", "joan", "jodi", "joel", "jory", "jude", "jules", "juno", "kade", "kali", "karl", "kass", "keir", "kemp", "kit", "knut", "koda", "lana", "lark", "leif", "lexi", "lia", "lily", "lior", "liv", "lola", "lorn", "lou", "lyle", "lyra", "mabel", "mace", "mara", "mavis", "maya", "mel", "merle", "mika", "mira", "moss", "myra", "nadia", "nell", "neve", "nico", "nola", "noor", "nova", "nyla", "odin", "ola", "olaf", "omar", "orla", "oscar", "oswin", "pax", "paz", "perry", "petra", "phil", "pim", "polly", "posy", "priya", "rafe", "ralf", "ravi", "reed", "rena", "rhys", "rina", "rita", "roan", "rory", "rosa", "rune", "ryan", "sasha", "saul", "scout", "shay", "sid", "sigrid", "silas", "sky", "sol", "sora", "stan", "sue", "suki", "tad", "tal", "tam", "tate", "teo", "thea", "tilda", "tobi", "tor", "troy", "tycho", "ugo", "ula", "ulla", "uri", "ursa", "val", "vale", "vanya", "vesna", "vic", "vida", "vito", "wally", "wanda", "wilma", "wynn", "xander", "xia", "yago", "yana", "yuri", "yves", "zara", "zed", "zelda", "zia", "ziva", "zola", "alder", "aria", "bay", "birch", "briar", "cedar", "clay", "dale", "dune", "eden", "elm", "fable", "fen", "flint", "gray", "hart", "heath", "holly", "iona", "jasper", "juniper", "kestrel", "lake", "linden", "maple", "marsh", "moor", "oak", "pike", "reef", "ridge", "robin", "rook", "rowan", "rush", "sable", "sorrel", "teal", "thorn", "willow", "yarrow"}

// takenSlugs is every name a new agent in the project cannot have: the slug of a live agent (see liveAgentCondition: a
// name is free again once its agent is stopped, its home room is closed, and it has been stopped for at least 24 hours),
// any person's login (no name is shared by a login and an agent), or a role key that @name would clash with.
func (tx *Tx) takenSlugs(projectID string) (map[string]bool, error) {
	return takenSlugs(tx.ctx, tx.tx, projectID)
}

type rowQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func takenSlugs(ctx context.Context, q rowQuerier, projectID string) (map[string]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT slug FROM agent a WHERE a.project_id=? AND `+liveAgentCondition+
		` UNION SELECT login FROM user UNION SELECT role_key FROM role WHERE deleted_at IS NULL AND (project_id IS NULL OR project_id=?)`,
		projectID, nameFreeCutoff(), projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	taken := map[string]bool{}
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return nil, err
		}
		taken[strings.ToLower(slug)] = true
	}
	return taken, rows.Err()
}

func (tx *Tx) nextAgentSlug(projectID string) (string, error) {
	taken, err := tx.takenSlugs(projectID)
	if err != nil {
		return "", err
	}
	return pickAgentSlug(taken)
}

// pickAgentSlug is a random pool name that is not taken; once the pool is used up the names get a number ("alice2").
func pickAgentSlug(taken map[string]bool) (string, error) {
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	start := int(binary.LittleEndian.Uint64(raw[:]) % uint64(len(agentNamePool)))
	for suffix := 1; ; suffix++ {
		for i := 0; i < len(agentNamePool); i++ {
			base := agentNamePool[(start+i)%len(agentNamePool)]
			candidate := base
			if suffix > 1 {
				candidate = fmt.Sprintf("%s%d", base, suffix)
			}
			if !taken[candidate] {
				return candidate, nil
			}
		}
	}
}

// SuggestAgentSlug is a free name for the next agent of the project: one SpawnAgent would accept as it is (nothing is reserved, so a
// later spawn can still find it taken). The excludes are names never to suggest, such as the ones the asker is already showing or
// still waiting for; none excludes nothing.
func (s *Store) SuggestAgentSlug(ctx context.Context, projectID string, exclude ...string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	taken, err := takenSlugs(ctx, s.db, projectID)
	if err != nil {
		return "", err
	}
	for _, name := range exclude {
		if name != "" {
			taken[strings.ToLower(name)] = true
		}
	}
	return pickAgentSlug(taken)
}

// AgentSlugTaken reports whether the project already has an agent, a person or a role by that name.
func (s *Store) AgentSlugTaken(ctx context.Context, projectID, slug string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	taken, err := takenSlugs(ctx, s.db, projectID)
	if err != nil {
		return false, err
	}
	return taken[strings.ToLower(slug)], nil
}

// agentOwnActivitySQL selects, among the events that name an agent, the ones that are its own doing: its process starting and stopping, its turns and
// answers, its supervisor's journal, the run_commands it starts and finishes. The rest name it too but are things done to it or about it: a message queued for it, a note dropped, a turn
// dispatch decided or cancelled, its role changed, its key rotated, a control asked of it, an inbox item opened on its behalf. An agent's last
// activity is the newest event of the first kind only, because anyone posting in a room it belongs to queues a note for it, and a stopped agent whose
// state age restarted at every message would look as if it had just done something. A kind not listed here is not its own doing until it is added.
const agentOwnActivitySQL = `(e.kind IN ('agent_created','agent_spawn_confirmed','agent_spawn_failed','agent_stopped','agent_control_applied','agent_worktree_recorded',
	'native_session_started','native_session_reset','provider_limit_detected','turn_recorded','turn_process_exit','turn_finished','turn_lost','turn_never_started','warm_process_ended',
	'command_started','command_finished')
	OR e.kind LIKE 'turn\_ack\_%' ESCAPE '\' OR e.kind LIKE 'answer\_%' ESCAPE '\' OR e.kind LIKE 'supervisor\_%' ESCAPE '\')`

// spawnRefusalClass turns the stored failure reason of the newest failed spawn
// of an agent's generation into the path-free class a card exposes. The stored
// reason may carry a supervisor-local folder path for an unclassified refusal,
// so the card never echoes it.
func spawnRefusalClass(reason string) string {
	switch reason {
	case "":
		return ""
	case protocol.SpawnRefusedWorktreeGone:
		return "worktree_gone"
	case protocol.SpawnRefusedUnconfirmed:
		return "previous_process_unconfirmed"
	default:
		return "spawn_refused"
	}
}

func (s *Store) AgentCardsForRoom(ctx context.Context, roomID string) ([]AgentCard, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT a.id,a.slug,a.project_id,r.role_key,r.emoji,r.deleted_at IS NOT NULL,
		EXISTS(SELECT 1 FROM role current WHERE current.project_id IS NULL AND current.role_key=r.role_key AND current.id<>r.id AND current.deleted_at IS NULL AND (current.body<>r.body OR current.extends<>r.extends OR current.label<>r.label OR current.emoji<>r.emoji OR current.cardinality<>r.cardinality OR current.cap_is_lead<>r.cap_is_lead OR current.cap_can_spawn<>r.cap_can_spawn OR current.cap_singleton_writer<>r.cap_singleton_writer)),
		a.tool,a.variant,COALESCE(a.launcher_id,''),a.model,a.provider,a.machine_id,a.desired,a.desired_rev,a.observed,a.generation,a.recovery_block,
		COALESCE(a.assigner_agent_id,''),COALESCE((SELECT owner.slug FROM agent owner WHERE owner.id=a.assigner_agent_id),''),
		COALESCE((SELECT MAX(e.created_at) FROM event e WHERE e.agent_id=a.id AND `+agentOwnActivitySQL+`),''),COALESCE(machine.last_seen,''),machine.is_host,
		COALESCE((SELECT json_extract(e.payload_json,'$.evidence') FROM event e WHERE e.turn_id=(SELECT t.id FROM turn t WHERE t.agent_id=a.id AND t.outcome='unknown' ORDER BY t.id DESC LIMIT 1) AND e.kind='turn_process_exit' LIMIT 1),''),
		COALESCE((SELECT b.inbox_id FROM boundary_pending b WHERE b.agent_id=a.id AND b.state='open'),''),COALESCE(a.resumed_from_legacy_id,''),COALESCE(a.approved_by,''),
		COALESCE((SELECT approval_scope FROM message WHERE id=a.approved_by),''),a.effort_preference,
		COALESCE(a.launcher_id,'')!='' AND NOT EXISTS(SELECT 1 FROM harness_model hm WHERE hm.launcher_id=a.launcher_id AND hm.slug=a.model AND hm.available=1),
		COALESCE((SELECT json_extract(e.payload_json,'$.reason') FROM event e WHERE e.agent_id=a.id AND e.kind='agent_spawn_failed' AND json_extract(e.payload_json,'$.generation')=a.generation ORDER BY e.seq DESC LIMIT 1),'')
		FROM agent a JOIN role r ON r.id=a.role_id JOIN room_member m ON m.member_id=a.id AND m.member_kind='agent' AND m.left_at IS NULL
		LEFT JOIN machine ON machine.id=a.machine_id WHERE m.room_id=? ORDER BY a.created_at,a.id`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cards := []AgentCard{}
	for rows.Next() {
		var c AgentCard
		var spawnRefusal string
		c.RoomID = roomID
		if err := rows.Scan(&c.ID, &c.Slug, &c.ProjectID, &c.RoleKey, &c.RoleEmoji, &c.RoleDeleted, &c.RoleUpdated, &c.Tool, &c.Variant, &c.LauncherID, &c.Model, &c.Provider, &c.MachineID, &c.Desired, &c.DesiredRev, &c.Observed, &c.Generation, &c.RecoveryBlock, &c.AssignerAgentID, &c.AssignerSlug, &c.LastActivityAt, &c.MachineLastSeen, &c.MachineIsHost, &c.LastExitEvidence, &c.BoundaryPending, &c.ResumedFromLegacyID, &c.ApprovedBy, &c.ApprovedByScope, &c.EffortPreference, &c.ModelUnlisted, &spawnRefusal); err != nil {
			return nil, err
		}
		c.EffortEnabled = EffortEnabled()
		c.SpawnRefusal = spawnRefusalClass(spawnRefusal)
		cards = append(cards, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	for i := range cards {
		cards[i].Switch, err = s.agentSwitch(ctx, cards[i].ID)
		if err != nil {
			return nil, err
		}
		cards[i].BoundaryGrants, err = s.BoundaryGrants(ctx, cards[i].ID)
		if err != nil {
			return nil, err
		}
		if cards[i].Observed == "in_turn" {
			if cards[i].WokenBy, err = s.wokenBy(ctx, cards[i].ID); err != nil {
				return nil, err
			}
		}
		if err = s.attachRecovery(ctx, &cards[i]); err != nil {
			return nil, err
		}
	}
	return cards, nil
}

// AgentMachineID returns the machine an agent runs on without requiring an
// active room membership, so a control card for a stopped agent whose rooms
// were all released still reaches its machine.
func (s *Store) AgentMachineID(ctx context.Context, id string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	var machineID string
	err := s.readDB.QueryRowContext(ctx, `SELECT machine_id FROM agent WHERE id=?`, id).Scan(&machineID)
	return machineID, err
}

func (s *Store) AgentCardByID(ctx context.Context, id string) (AgentCard, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AgentCard{}, err
	}
	var c AgentCard
	var spawnRefusal string
	err := s.readDB.QueryRowContext(ctx, `SELECT a.id,a.slug,a.project_id,r.role_key,r.emoji,r.deleted_at IS NOT NULL,
		EXISTS(SELECT 1 FROM role current WHERE current.project_id IS NULL AND current.role_key=r.role_key AND current.id<>r.id AND current.deleted_at IS NULL AND (current.body<>r.body OR current.extends<>r.extends OR current.label<>r.label OR current.emoji<>r.emoji OR current.cardinality<>r.cardinality OR current.cap_is_lead<>r.cap_is_lead OR current.cap_can_spawn<>r.cap_can_spawn OR current.cap_singleton_writer<>r.cap_singleton_writer)),
		a.tool,a.variant,COALESCE(a.launcher_id,''),a.model,a.provider,a.machine_id,COALESCE(machine.is_host,0),a.desired,a.desired_rev,a.observed,a.generation,a.recovery_block, m.room_id,
		COALESCE(a.assigner_agent_id,''),COALESCE((SELECT owner.slug FROM agent owner WHERE owner.id=a.assigner_agent_id),''),
		COALESCE((SELECT json_extract(e.payload_json,'$.evidence') FROM event e WHERE e.turn_id=(SELECT t.id FROM turn t WHERE t.agent_id=a.id AND t.outcome='unknown' ORDER BY t.id DESC LIMIT 1) AND e.kind='turn_process_exit' LIMIT 1),''),
		COALESCE((SELECT b.inbox_id FROM boundary_pending b WHERE b.agent_id=a.id AND b.state='open'),''),COALESCE(a.resumed_from_legacy_id,''),COALESCE(a.approved_by,''),
		COALESCE((SELECT approval_scope FROM message WHERE id=a.approved_by),''),a.effort_preference,
		COALESCE(a.launcher_id,'')!='' AND NOT EXISTS(SELECT 1 FROM harness_model hm WHERE hm.launcher_id=a.launcher_id AND hm.slug=a.model AND hm.available=1),
		COALESCE((SELECT json_extract(e.payload_json,'$.reason') FROM event e WHERE e.agent_id=a.id AND e.kind='agent_spawn_failed' AND json_extract(e.payload_json,'$.generation')=a.generation ORDER BY e.seq DESC LIMIT 1),'')
		FROM agent a JOIN role r ON r.id=a.role_id LEFT JOIN machine ON machine.id=a.machine_id JOIN room_member m ON m.member_id=a.id AND m.member_kind='agent' AND m.left_at IS NULL WHERE a.id=? ORDER BY m.joined_at LIMIT 1`, id).Scan(&c.ID, &c.Slug, &c.ProjectID, &c.RoleKey, &c.RoleEmoji, &c.RoleDeleted, &c.RoleUpdated, &c.Tool, &c.Variant, &c.LauncherID, &c.Model, &c.Provider, &c.MachineID, &c.MachineIsHost, &c.Desired, &c.DesiredRev, &c.Observed, &c.Generation, &c.RecoveryBlock, &c.RoomID, &c.AssignerAgentID, &c.AssignerSlug, &c.LastExitEvidence, &c.BoundaryPending, &c.ResumedFromLegacyID, &c.ApprovedBy, &c.ApprovedByScope, &c.EffortPreference, &c.ModelUnlisted, &spawnRefusal)
	if err == nil {
		c.SpawnRefusal = spawnRefusalClass(spawnRefusal)
		c.Switch, err = s.agentSwitch(ctx, id)
		if err == nil {
			c.BoundaryGrants, err = s.BoundaryGrants(ctx, id)
		}
		if err == nil && c.Observed == "in_turn" {
			c.WokenBy, err = s.wokenBy(ctx, id)
		}
		if err == nil {
			err = s.attachRecovery(ctx, &c)
		}
	}
	return c, err
}

// AuthorizeAgentControl says whether a person may start, pause or stop an agent, with the same rule SetAgentDesired applies in its
// transaction: an owner or operator of the agent's project. It exists so a request is refused before any work is done for it (loading the
// launcher, probing a remote folder). An agent that does not exist gives the same ErrForbidden as one the person may not control, so the
// answer does not tell a stranger which agent ids exist.
func (s *Store) AuthorizeAgentControl(ctx context.Context, id, actorID string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, id).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		return tx.authorizeSpawnActor(projectID, "user", actorID, false)
	})
}

func (tx *Tx) SetAgentDesired(id, actorID, desired string, rev int64) (AgentCard, error) {
	return tx.setAgentDesired(id, "user", actorID, desired, rev, true, false)
}

// StartAgentFresh explicitly discards the previous native session on a stopped agent.
func (tx *Tx) StartAgentFresh(id, actorID string, rev int64) (AgentCard, error) {
	return tx.setAgentDesired(id, "user", actorID, "active", rev, true, true)
}

// setAgentDesiredTrusted is SetAgentDesired for a caller that has already decided the actor may do this to every agent of the project
// (archiving a project is the owner's or an admin's, who need not be an operator member): the per-agent membership check is skipped.
func (tx *Tx) setAgentDesiredTrusted(id, actorID, desired string, rev int64) (AgentCard, error) {
	return tx.setAgentDesired(id, "user", actorID, desired, rev, false, false)
}

func (tx *Tx) SetAgentDesiredByAgent(id, actorID, desired string, rev int64) (AgentCard, error) {
	return tx.setAgentDesired(id, "agent", actorID, desired, rev, true, false)
}

// dropStoppedAgentNotes drops the queued notes of an agent that has just been stopped: the dispatcher refuses a stopped agent, so no
// new turn starts for them, and a deliberate stop ends them as "undelivered: agent stopped" instead of leaving them waiting for a
// reactivation that may never come. The messages themselves are untouched and stay visible in their rooms; each room with dropped
// notes gets one notes_dropped event. Notes already handed to an admitted turn whose delivery may be in flight keep their state (a
// later process report still walks them through the note transitions), an agent a switch was moving (of any state: draining, starting
// or failed — the switch, its retry or the reactivate that follows intends to run the agent again) keeps all of its notes, and so does
// an agent a team-flow change is draining to start again; a revoked agent's removal path settles its own state.
func (tx *Tx) dropStoppedAgentNotes(agentID, switchState string) error {
	if switchState != "" {
		return nil
	}
	var draining bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM team_flow_migration_agent ma JOIN team_flow_migration m ON m.id=ma.migration_id WHERE ma.agent_id=? AND m.state='draining')`, agentID).Scan(&draining); err != nil {
		return err
	}
	if draining {
		return nil
	}
	var revoked bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT revoked_at IS NOT NULL FROM agent WHERE id=?`, agentID).Scan(&revoked); err != nil {
		return err
	}
	if revoked {
		return nil
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.room_id,COALESCE(r.project_id,''),COUNT(*) FROM note n JOIN room r ON r.id=n.room_id
		WHERE n.agent_id=? AND n.state='queued'
		AND n.id NOT IN(SELECT tn.note_id FROM turn_note tn JOIN turn t ON t.id=tn.turn_id
			WHERE t.agent_id=? AND t.exec='pending'
			AND EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind='turn_dispatch_requested'))
		GROUP BY n.room_id`, agentID, agentID)
	if err != nil {
		return err
	}
	type queued struct {
		roomID    string
		projectID string
		count     int
	}
	rooms := []queued{}
	for rows.Next() {
		var item queued
		if err := rows.Scan(&item.roomID, &item.projectID, &item.count); err != nil {
			rows.Close()
			return err
		}
		rooms = append(rooms, item)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, item := range rooms {
		result, err := tx.Exec(`UPDATE note SET state='dropped' WHERE agent_id=? AND room_id=? AND state='queued'
			AND id NOT IN(SELECT tn.note_id FROM turn_note tn JOIN turn t ON t.id=tn.turn_id
				WHERE t.agent_id=? AND t.exec='pending'
				AND EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind='turn_dispatch_requested'))`, agentID, item.roomID, agentID)
		if err != nil {
			return err
		}
		dropped, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if dropped == 0 {
			continue
		}
		if _, err := tx.AppendEvent(Event{Kind: "notes_dropped", ProjectID: item.projectID, RoomID: item.roomID, AgentID: agentID,
			PayloadJSON: payloadJSON(map[string]string{"reason": "agent stopped", "count": fmt.Sprint(dropped)})}); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) setAgentDesired(id, actorKind, actorID, desired string, rev int64, authorize, fresh bool) (AgentCard, error) {
	var projectID, current, observed, checkoutID, tool, roleKey, roleCardinality string
	var roleDeleted, leadRole bool
	var oldRev int64
	var generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.desired,a.desired_rev,a.observed,a.generation,a.checkout_id,a.tool,r.role_key,r.cardinality,r.deleted_at IS NOT NULL,r.cap_is_lead
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, id).Scan(&projectID, &current, &oldRev, &observed, &generation, &checkoutID, &tool, &roleKey, &roleCardinality, &roleDeleted, &leadRole); err != nil {
		return AgentCard{}, err
	}
	if authorize {
		if err := tx.authorizeSpawnActor(projectID, actorKind, actorID, false); err != nil {
			return AgentCard{}, err
		}
		if actorKind == "agent" && actorID != id {
			action := "manage"
			switch desired {
			case "stopped":
				action = "stop"
			case "active":
				action = "resume"
			case "not_accepting":
				action = "pause"
			}
			if err := tx.flowActorMayTargetAgent(projectID, actorID, id, roleKey, action); err != nil {
				return AgentCard{}, err
			}
			if err := tx.agentMayManage(actorID, "agent", id, action); err != nil {
				return AgentCard{}, err
			}
		}
	}
	if rev != oldRev {
		return AgentCard{}, ErrStaleRev
	}
	if desired == "active" {
		var clearPending bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent_context_clear WHERE agent_id=?)`, id).Scan(&clearPending); err != nil {
			return AgentCard{}, err
		}
		if clearPending && current != "not_accepting" {
			return AgentCard{}, ErrInvalidTransition
		}
	}
	if fresh && (current != "stopped" || desired != "active") {
		return AgentCard{}, ErrInvalidTransition
	}
	if desired == "active" {
		// Stopping and pausing an agent of an archived project stay possible (they are how it is freed); starting one is not.
		if err := tx.refuseArchived(projectID); err != nil {
			return AgentCard{}, err
		}
		if err := tx.guardActiveWorktree(id); err != nil {
			return AgentCard{}, err
		}
	}
	if desired != "stopped" {
		var pending bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM boundary_pending WHERE agent_id=? AND state='open')`, id).Scan(&pending); err != nil {
			return AgentCard{}, err
		}
		if pending {
			return AgentCard{}, ErrInvalidTransition
		}
	}
	if desired == "stopped" {
		if err := tx.withdrawBoundaryPending(id); err != nil {
			return AgentCard{}, err
		}
	}
	if current == "stopped" && desired == "active" {
		var machineID, path, roomID string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.machine_id,c.canonical_path,
			COALESCE(a.home_room_id,(SELECT m.room_id FROM room_member m WHERE m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL ORDER BY m.joined_at LIMIT 1),
				(SELECT r.id FROM room r WHERE r.project_id=a.project_id AND r.kind='home' LIMIT 1),'')
			FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.id=?`, id).Scan(&machineID, &path, &roomID); err != nil {
			return AgentCard{}, err
		}
		allowed, err := tx.boundaryAllowed(projectID, id, machineID, path)
		if err != nil {
			return AgentCard{}, err
		}
		if !allowed {
			if _, err := tx.createBoundaryPending(projectID, roomID, id, machineID, path, "reactivate", actorKind, actorID); err != nil {
				return AgentCard{}, err
			}
			if fresh {
				if _, err := tx.Exec(`UPDATE boundary_pending SET start_fresh=1 WHERE agent_id=? AND state='open'`, id); err != nil {
					return AgentCard{}, err
				}
			}
			return tx.agentCardByID(id)
		}
	}
	var switchState string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT state FROM agent_switch WHERE agent_id=?`, id).Scan(&switchState)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AgentCard{}, err
	}
	if (switchState == "draining" || switchState == "starting") && desired != "stopped" {
		return AgentCard{}, ErrInvalidTransition
	}
	if switchState != "" && (desired == "stopped" || switchState == "failed" && desired == "active") {
		if err := tx.cleanupSwitchHandoff(id); err != nil {
			return AgentCard{}, err
		}
		if _, err := tx.Exec(`DELETE FROM agent_switch WHERE agent_id=?`, id); err != nil {
			return AgentCard{}, err
		}
	}
	if desired != "active" && desired != "not_accepting" && desired != "stopped" {
		return AgentCard{}, ErrInvalidTransition
	}
	if current == desired {
		if desired == "active" {
			var limited bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM provider_limit WHERE agent_id=?)`, id).Scan(&limited); err != nil {
				return AgentCard{}, err
			}
			if limited {
				if err := tx.clearProviderLimit(id); err != nil {
					return AgentCard{}, err
				}
				if _, err := tx.Exec(`UPDATE agent SET desired_rev=desired_rev+1 WHERE id=?`, id); err != nil {
					return AgentCard{}, err
				}
				if _, err := tx.AppendEvent(Event{Kind: "agent_control_requested", ProjectID: projectID, AgentID: id,
					PayloadJSON: payloadJSON(map[string]string{"desired": desired, "actor_kind": actorKind, "actor_id": actorID, "reason": "provider_limit_retry"})}); err != nil {
					return AgentCard{}, err
				}
				return AgentCard{ID: id, ProjectID: projectID, Desired: desired, DesiredRev: oldRev + 1, Observed: observed, Generation: generation}, nil
			}
		}
		return AgentCard{}, ErrInvalidTransition
	}
	if current == "stopped" && desired == "not_accepting" {
		return AgentCard{}, ErrInvalidTransition
	}
	if current == "stopped" && observed != "stopped" {
		return AgentCard{}, ErrInvalidTransition
	}
	if current == "stopped" && desired == "active" {
		if roleDeleted {
			return AgentCard{}, ErrInvalidTransition
		}
		if roleKey == "dispatcher" {
			if err := tx.resumeDispatcherTrackOpen(id); err != nil {
				return AgentCard{}, err
			}
			count, err := dispatcherCountQ(tx.ctx, tx.tx, projectID, id)
			if err != nil {
				return AgentCard{}, err
			}
			if count >= DispatcherLimit {
				return AgentCard{}, &DispatcherLimitError{Count: count, Limit: DispatcherLimit}
			}
		} else if roleCardinality == "singleton" {
			var occupied int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent other JOIN role r ON r.id=other.role_id
				WHERE other.project_id=? AND other.id<>? AND r.role_key=? AND other.revoked_at IS NULL
				AND (other.desired!='stopped' OR other.observed!='stopped')`, projectID, id, roleKey).Scan(&occupied); err != nil {
				return AgentCard{}, err
			}
			if occupied > 0 {
				return AgentCard{}, ErrRoleOccupied
			}
		}
		var flowKey string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
			return AgentCard{}, err
		}
		if !flowCoreRole(flowKey, roleKey, leadRole, roleCardinality) {
			var owner string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(assigner_agent_id,'') FROM agent WHERE id=?`, id).Scan(&owner); err != nil {
				return AgentCard{}, err
			}
			if err := tx.checkDispatcherWorkerQuota(projectID, owner, id, flowKey); err != nil {
				return AgentCard{}, err
			}
		}
		var maxLive int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT max_live_agents FROM settings_project WHERE project_id=?`, projectID).Scan(&maxLive); err != nil {
			return AgentCard{}, err
		}
		live, err := meteredLiveAgents(tx.ctx, tx.tx, projectID, id, flowKey)
		if err != nil {
			return AgentCard{}, err
		}
		if !flowCoreRole(flowKey, roleKey, leadRole, roleCardinality) && live >= maxLive {
			return AgentCard{}, &SpawnLimitError{Kind: "max_live_agents", LiveAgents: live, MaxLive: maxLive}
		}
		generation++
		observed = "idle"
		sessionID, err := newID("ses")
		if err != nil {
			return AgentCard{}, err
		}
		nativeSessionID, err := nativeSessionID(tool)
		if err != nil {
			return AgentCard{}, err
		}
		mode := "fresh_with_history"
		var priorHandle, priorStarted, priorFork sql.NullString
		if !fresh && nativeSessionResumable(tool) {
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT native_session_id,native_session_started_at,fork_of FROM session WHERE agent_id=? ORDER BY generation DESC LIMIT 1`, id).Scan(&priorHandle, &priorStarted, &priorFork); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return AgentCard{}, err
			}
			if priorHandle.Valid && priorStarted.Valid {
				mode, nativeSessionID = "native_resume", priorHandle.String
			}
		}
		if mode != "native_resume" || !priorFork.Valid || priorFork.String != nativeSessionID {
			priorFork = sql.NullString{} // the copy has its own native id, or this starts a new session
		}
		if _, err = tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at,native_session_id,native_session_started_at,fork_of) VALUES (?,?,?,?,?,?,?,?)`, sessionID, id, generation, mode, timestamp(), nullableString(nativeSessionID), priorStarted, priorFork); err != nil {
			return AgentCard{}, err
		}
	}
	if desired == "stopped" {
		if observed == "lost" {
			return AgentCard{}, ErrInvalidTransition
		}
		var lost int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn t WHERE t.agent_id=? AND t.exec='lost' AND NOT EXISTS(SELECT 1 FROM event e WHERE e.kind='recovery_override' AND (e.turn_id=t.id OR e.turn_id=t.parent_turn_id))`, id).Scan(&lost); err != nil {
			return AgentCard{}, err
		}
		if lost > 0 {
			return AgentCard{}, ErrInvalidTransition
		}
		observed, err = tx.stopAgentLifecycle(id, actorID, switchState, false)
		if err != nil {
			return AgentCard{}, err
		}
	} else {
		// A key is cleared only when the generation actually changes (the
		// stopped→active reactivation above is the only path here that raises
		// it): pause and resume take this branch with the generation
		// unchanged, and a paused agent's key must keep working — the toolbox
		// still serves reads and a running turn keeps its access.
		if current == "stopped" && desired == "active" {
			if _, err := tx.Exec(`UPDATE agent SET desired=?,desired_rev=desired_rev+1,observed=?,generation=?,stopped_at=NULL,key_hash='',key_machine_id=NULL,key_generation=NULL WHERE id=?`, desired, observed, generation, id); err != nil {
				return AgentCard{}, err
			}
			if err := tx.failPendingAgentCompact(id, "agent reactivated before compaction ran"); err != nil {
				return AgentCard{}, err
			}
		} else {
			if _, err := tx.Exec(`UPDATE agent SET desired=?,desired_rev=desired_rev+1,observed=?,generation=?,stopped_at=NULL WHERE id=?`, desired, observed, generation, id); err != nil {
				return AgentCard{}, err
			}
		}
	}
	if current == "stopped" && desired == "active" {
		if err := tx.clearProviderLimit(id); err != nil {
			return AgentCard{}, err
		}
	}
	if current == "stopped" && desired == "active" {
		if err := tx.reopenResumedAgentChats(id); err != nil {
			return AgentCard{}, err
		}
	}
	if _, err := tx.AppendEvent(Event{Kind: "agent_control_requested", ProjectID: projectID, AgentID: id,
		PayloadJSON: payloadJSON(map[string]string{"desired": desired, "actor_kind": actorKind, "actor_id": actorID})}); err != nil {
		return AgentCard{}, err
	}
	return AgentCard{ID: id, ProjectID: projectID, Desired: desired, DesiredRev: oldRev + 1, Observed: observed, Generation: generation}, nil
}

// stopAgentLifecycle runs, inside the caller's transaction, the cleanup stopping one agent does: it cancels the agent's undispatched
// pending turns and settles their notes, drops its queued notes, releases the writer of its checkout, writes the agent's stopped row
// (desired 'stopped', a bumped desired_rev, stopped_at when it was not already stopped), settles what the Inbox waited on it for,
// withdraws the project's pool card if the agent was the last one it listed and archives its chats. It returns the observed value the
// row carries afterwards: computed from the turns still running or pending (a supervisor still has to confirm the stop), or forced to
// 'stopped' when confirmStopped is set, for a caller that stops an agent no supervisor will ever confirm again, such as a machine
// revocation. The checks around the stop stay with the caller: a deliberate stop refuses a lost execution and an open boundary first.
func (tx *Tx) stopAgentLifecycle(id, actorID, switchState string, confirmStopped bool) (string, error) {
	var projectID, checkoutID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,COALESCE(checkout_id,'') FROM agent WHERE id=?`, id).Scan(&projectID, &checkoutID); err != nil {
		return "", err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT t.id,t.mode,EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind='turn_dispatch_requested') FROM turn t WHERE t.agent_id=? AND t.exec='pending'`, id)
	if err != nil {
		return "", err
	}
	type pendingTurn struct {
		id, mode   string
		dispatched bool
	}
	pending := []pendingTurn{}
	for rows.Next() {
		var x pendingTurn
		if err := rows.Scan(&x.id, &x.mode, &x.dispatched); err != nil {
			rows.Close()
			return "", err
		}
		pending = append(pending, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	for _, x := range pending {
		if x.dispatched {
			continue
		}
		if x.mode == "correction" || x.mode == "diagnostic" {
			if err := tx.abandonSpecialTurn(x.id, "stop_before_dispatch"); err != nil {
				return "", err
			}
			continue
		}
		var origin sql.NullString
		var continuation bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT parent_turn_id,EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='recovery_decision') FROM turn WHERE id=?`, x.id, x.id).
			Scan(&origin, &continuation); err != nil {
			return "", err
		}
		if continuation {
			if _, err := tx.Exec(`UPDATE turn SET exec='killed',outcome='cancelled',settle='settled',ended_at=? WHERE id=?`, timestamp(), x.id); err != nil {
				return "", err
			}
			if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='queued'`, x.id); err != nil {
				return "", err
			}
			if _, err := tx.AppendEvent(Event{Kind: "recovery_continuation_cancelled", ProjectID: projectID, AgentID: id, TurnID: x.id,
				PayloadJSON: payloadJSON(map[string]string{"reason": "stop_before_dispatch"})}); err != nil {
				return "", err
			}
			if origin.Valid {
				if err := tx.resolveQuiescenceWaitingItems(origin.String, actorID, "stop", "stop_before_dispatch"); err != nil {
					return "", err
				}
			}
			continue
		}
		if _, err := tx.Exec(`UPDATE turn SET exec='killed',outcome='cancelled',settle='settled',ended_at=? WHERE id=?`, timestamp(), x.id); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='dispatched'`, x.id); err != nil {
			return "", err
		}
		if _, err := tx.AppendEvent(Event{Kind: "turn_dispatch_cancelled", ProjectID: projectID, AgentID: id, TurnID: x.id, PayloadJSON: payloadJSON(map[string]string{"reason": "stop_before_dispatch"})}); err != nil {
			return "", err
		}
	}
	if err := tx.dropStoppedAgentNotes(id, switchState); err != nil {
		return "", err
	}
	var running, pendingUncertain int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE agent_id=? AND exec='running'`, id).Scan(&running); err != nil {
		return "", err
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE agent_id=? AND exec='pending'`, id).Scan(&pendingUncertain); err != nil {
		return "", err
	}
	observed := "idle"
	if running > 0 {
		observed = "interrupting"
	} else if pendingUncertain == 0 {
		observed = "stopped"
	}
	if confirmStopped {
		observed = "stopped"
	}
	if _, err := tx.Exec(`UPDATE checkout SET writer_state='releasing' WHERE id=? AND writer_agent_id=?`, checkoutID, id); err != nil {
		return "", err
	}
	if observed == "stopped" {
		if _, err := tx.Exec(`UPDATE checkout SET writer_state='none',writer_agent_id=NULL WHERE id=? AND writer_agent_id=?`, checkoutID, id); err != nil {
			return "", err
		}
	}
	if _, err := tx.Exec(`UPDATE agent SET desired='stopped',desired_rev=desired_rev+1,observed=?,stopped_at=COALESCE(stopped_at,?) WHERE id=?`, observed, timestamp(), id); err != nil {
		return "", err
	}
	// What waited on this agent in the Inbox cannot be acted on any more; settling it may be what confirms the stop, so the row is read back.
	if err := tx.settleAgentInbox(id); err != nil {
		return "", err
	}
	// Settling the Inbox can remove the last hold behind a recovery block; clear it now that the agent is stopped so the block does not
	// outlive its hold.
	if _, err := tx.Exec(`UPDATE agent SET recovery_block=0 WHERE id=? AND recovery_block=1 AND NOT `+legitimateRecoveryHoldSQL("agent.id"), id); err != nil {
		return "", err
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT observed FROM agent WHERE id=?`, id).Scan(&observed); err != nil {
		return "", err
	}
	// The stopped agent can no longer be switched by the pool: if it was the last one the project's pool card listed, the card is withdrawn.
	if err := tx.syncPoolChange(projectID); err != nil {
		return "", err
	}
	// Its chats with other agents are archived with it.
	if err := tx.archiveStoppedAgentChats(id); err != nil {
		return "", err
	}
	// A stopped dispatcher fails over its track in the same transaction as the
	// stop transition so no worker or open item is left owned by a dead agent.
	var stoppedRole string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, id).Scan(&stoppedRole); err != nil {
		return "", err
	}
	if stoppedRole == "dispatcher" {
		if _, err := tx.failoverDispatcherLocked(id, "stop", ""); err != nil {
			return "", err
		}
	}
	return observed, nil
}

func (s *Store) ConfirmAgentProcessExit(ctx context.Context, id string) error {
	return s.Tx(ctx, func(tx *Tx) error { return tx.confirmStoppedIfQuiescent(id) })
}

func (tx *Tx) confirmStoppedIfQuiescent(id string) error {
	var checkoutID, desired, observed, projectID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT checkout_id,desired,observed,project_id FROM agent WHERE id=?`, id).Scan(&checkoutID, &desired, &observed, &projectID); err != nil {
		return err
	}
	if desired != "stopped" || observed == "stopped" {
		return nil
	}
	var open int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn t WHERE t.agent_id=? AND (t.exec IN ('pending','running') OR (t.exec='lost' AND NOT EXISTS(SELECT 1 FROM event e WHERE e.kind='recovery_override' AND (e.turn_id=t.id OR e.turn_id=t.parent_turn_id))))`, id).Scan(&open); err != nil {
		return err
	}
	if open > 0 {
		return nil
	}
	if _, err := tx.Exec(`UPDATE agent SET observed='stopped' WHERE id=?`, id); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE checkout SET writer_state='none',writer_agent_id=NULL WHERE id=? AND writer_agent_id=?`, checkoutID, id); err != nil {
		return err
	}
	_, err := tx.AppendEvent(Event{Kind: "agent_stopped", ProjectID: projectID, AgentID: id, PayloadJSON: "{}"})
	return err
}

func (s *Store) ConfirmSpawn(ctx context.Context, id string, generation int) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID string
		var current int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,generation FROM agent WHERE id=?`, id).Scan(&projectID, &current); err != nil {
			return err
		}
		if current != generation {
			return ErrStaleGeneration
		}
		var count int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM event WHERE agent_id=? AND kind='agent_spawn_confirmed' AND json_extract(payload_json,'$.generation')=?`, id, generation).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			return nil
		}
		_, err := tx.AppendEvent(Event{Kind: "agent_spawn_confirmed", ProjectID: projectID, AgentID: id, PayloadJSON: fmt.Sprintf(`{"generation":%d}`, generation)})
		return err
	})
}

// FailSpawn records a supervisor rejection as terminal for this generation.
// The agent's desired state is left intact for owner inspection or control.
func (s *Store) FailSpawn(ctx context.Context, id string, generation int, reason string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID string
		var current int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,generation FROM agent WHERE id=?`, id).Scan(&projectID, &current); err != nil {
			return err
		}
		if current != generation {
			return ErrStaleGeneration
		}
		var already bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE agent_id=? AND kind='agent_spawn_failed' AND json_extract(payload_json,'$.generation')=?)`, id, generation).Scan(&already); err != nil {
			return err
		}
		if already {
			return nil
		}
		payload, err := json.Marshal(map[string]any{"generation": generation, "reason": reason})
		if err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "agent_spawn_failed", ProjectID: projectID, AgentID: id,
			PayloadJSON: string(payload)})
		return err
	})
}

type PendingSpawn struct {
	AgentID                                                             string
	Generation                                                          int
	DesiredRev                                                          int64
	MachineID, CheckoutPath, Tool, Variant, LauncherID, Model, Provider string
}

func (s *Store) AgentOpenTurnCount(ctx context.Context, id string) (int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM turn WHERE agent_id=? AND exec IN ('pending','running','lost')`, id).Scan(&count)
	return count, err
}

func (s *Store) CheckoutWriterState(ctx context.Context, id string) (string, string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", "", err
	}
	var state string
	var owner sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT writer_state,writer_agent_id FROM checkout WHERE id=?`, id).Scan(&state, &owner)
	return state, owner.String, err
}

func (s *Store) PendingSpawnByID(ctx context.Context, id string) (PendingSpawn, bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return PendingSpawn{}, false, err
	}
	var p PendingSpawn
	err := s.db.QueryRowContext(ctx, `SELECT a.id,a.generation,a.desired_rev,a.machine_id,c.canonical_path,a.tool,a.variant,COALESCE(a.launcher_id,''),a.model,a.provider FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.id=? AND a.revoked_at IS NULL AND a.desired!='stopped' AND EXISTS(SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind='agent_spawn_requested') AND NOT EXISTS(SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind IN ('agent_spawn_confirmed','agent_spawn_failed') AND json_extract(e.payload_json,'$.generation')=a.generation)`, id).Scan(&p.AgentID, &p.Generation, &p.DesiredRev, &p.MachineID, &p.CheckoutPath, &p.Tool, &p.Variant, &p.LauncherID, &p.Model, &p.Provider)
	if errors.Is(err, sql.ErrNoRows) {
		return PendingSpawn{}, false, nil
	}
	if err != nil {
		return p, false, err
	}
	return p, true, nil
}

func (s *Store) PendingSpawnsForMachine(ctx context.Context, machineID string) ([]PendingSpawn, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.generation,a.desired_rev,a.machine_id,c.canonical_path,a.tool,a.variant,COALESCE(a.launcher_id,''),a.model,a.provider FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.machine_id=? AND a.revoked_at IS NULL AND a.desired!='stopped' AND EXISTS(SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind='agent_spawn_requested') AND NOT EXISTS(SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind IN ('agent_spawn_confirmed','agent_spawn_failed') AND json_extract(e.payload_json,'$.generation')=a.generation) ORDER BY a.id LIMIT 16`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PendingSpawn{}
	for rows.Next() {
		var p PendingSpawn
		if err := rows.Scan(&p.AgentID, &p.Generation, &p.DesiredRev, &p.MachineID, &p.CheckoutPath, &p.Tool, &p.Variant, &p.LauncherID, &p.Model, &p.Provider); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	return out, nil
}

// KeyedAgent is an agent on a machine that should be running, by id and generation.
type KeyedAgent struct {
	AgentID    string
	Generation int
}

// AgentsToKey lists the agents of a machine that a supervisor should be running and has a spawn settled for: not revoked, not stopped, and with no
// spawn in flight (a pending spawn carries its own key). A supervisor that holds no key for one of these needs a new one.
func (s *Store) AgentsToKey(ctx context.Context, machineID string) ([]KeyedAgent, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT a.id,a.generation FROM agent a WHERE a.machine_id=? AND a.revoked_at IS NULL AND a.desired!='stopped'
		AND NOT (EXISTS(SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind='agent_spawn_requested') AND NOT EXISTS(SELECT 1 FROM event e WHERE e.agent_id=a.id AND e.kind IN ('agent_spawn_confirmed','agent_spawn_failed') AND json_extract(e.payload_json,'$.generation')=a.generation)) ORDER BY a.id`, machineID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []KeyedAgent
	for rows.Next() {
		var item KeyedAgent
		if err := rows.Scan(&item.AgentID, &item.Generation); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) AckAgentControl(ctx context.Context, id string, generation int, ref string) error {
	rev, err := strconv.ParseInt(ref, 10, 64)
	if err != nil {
		return err
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID, desired string
		var currentGeneration int
		var currentRev int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,generation,desired_rev,desired FROM agent WHERE id=?`, id).Scan(&projectID, &currentGeneration, &currentRev, &desired); err != nil {
			return err
		}
		if generation != currentGeneration || rev != currentRev {
			return ErrStaleRev
		}
		if _, err := tx.AppendEvent(Event{Kind: "agent_control_applied", ProjectID: projectID, AgentID: id, PayloadJSON: payloadJSON(map[string]string{"desired_rev": ref})}); err != nil {
			return err
		}
		if desired == "stopped" {
			return tx.confirmStoppedIfQuiescent(id)
		}
		return nil
	})
}

// describeSession is how a continued session is named in the room: its title in quotes when it has one, and the start of its id.
func describeSession(session *ResumeSession) string {
	short := session.ID
	if len(short) > 8 {
		short = short[:8]
	}
	if session.Title == "" {
		return short
	}
	return fmt.Sprintf("%q (%s)", session.Title, short)
}
