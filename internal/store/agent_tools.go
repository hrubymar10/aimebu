package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

var ErrResumeRoomGone = errors.New("resume_room_gone")
var ErrResumeWorktreeGone = errors.New("resume_worktree_gone")
var ErrRoomClosingByPerson = errors.New("room_closing_by_person")
var ErrRoomClosingActorUnknown = errors.New("room_closing_actor_unknown")

// resumeWorktreeGone reports whether the agent's checkout is its home room's
// worktree and the worker machine's own instance of that worktree was
// removed. The machine's instance row decides, not the room's global row: the
// room's fleet can be removed on other machines while this machine's folder
// is live. A missing instance row is not gone. A detached agent worktree is
// not this case: detaching re-points the worker's checkout to its room's
// checkout.
func (tx *Tx) resumeWorktreeGone(agentID string) (bool, error) {
	var treeState, treePath, checkoutPath sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT c.canonical_path,
		(SELECT i.state FROM room_worktree_instance i WHERE i.room_id=a.home_room_id AND i.machine_id=a.machine_id),
		(SELECT i.canonical_path FROM room_worktree_instance i WHERE i.room_id=a.home_room_id AND i.machine_id=a.machine_id)
		FROM agent a JOIN checkout c ON c.id=a.checkout_id WHERE a.id=?`, agentID).
		Scan(&checkoutPath, &treeState, &treePath)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return treeState.Valid && treeState.String == "removed" && treePath.Valid && checkoutPath.Valid &&
		treePath.String != "" && treePath.String == checkoutPath.String, nil
}

// guardActiveWorktree refuses a transition that would make the agent active
// when the room worktree its checkout pointed at was removed: there is no
// folder for it to return to. It is checked in the same transaction as the
// desired-state write.
func (tx *Tx) guardActiveWorktree(agentID string) error {
	gone, err := tx.resumeWorktreeGone(agentID)
	if err != nil {
		return err
	}
	if gone {
		return ErrResumeWorktreeGone
	}
	return nil
}

// AgentResumeWorktreeGone reports whether resuming the agent would start it in
// a room worktree that was removed, so a person's resume can refuse before
// loading launchers or probing a machine.
func (s *Store) AgentResumeWorktreeGone(ctx context.Context, agentID string) (bool, error) {
	var gone bool
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		gone, err = tx.resumeWorktreeGone(agentID)
		return err
	})
	return gone, err
}

// ResumeAgentAsTool keeps the worker's checkout and native session. The room
// transition and agent reactivation commit together, so a refused resume
// cannot leave a closing room open.
func (tx *Tx) ResumeAgentAsTool(agentID, actorID, reason string) (AgentCard, []AgentCard, error) {
	var projectID, roomID, roleKey, desired, observed, lifecycle, kind, parentLifecycle string
	var homeRoom sql.NullString
	var rev int64
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.home_room_id,r.role_key,a.desired,a.observed,a.desired_rev,
		COALESCE(room.lifecycle,''),COALESCE(room.kind,''),COALESCE(parent.lifecycle,'open')
		FROM agent a JOIN role r ON r.id=a.role_id LEFT JOIN room ON room.id=a.home_room_id
		LEFT JOIN room parent ON parent.id=room.parent_id
		WHERE a.id=? AND a.revoked_at IS NULL`, agentID).
		Scan(&projectID, &homeRoom, &roleKey, &desired, &observed, &rev, &lifecycle, &kind, &parentLifecycle)
	if err != nil {
		return AgentCard{}, nil, err
	}
	var actorProject string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, actorID).Scan(&actorProject); err != nil {
		return AgentCard{}, nil, err
	}
	if actorProject != projectID {
		return AgentCard{}, nil, sql.ErrNoRows
	}
	// A worker with no home room cannot rejoin anything. A removal cleared
	// the pointer through the foreign-key cascade, so a marker event names
	// the real reason; without one the agent never had a home here.
	if !homeRoom.Valid || homeRoom.String == "" {
		var marked bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE agent_id=? AND kind='agent_home_room_removed')`, agentID).
			Scan(&marked); err != nil {
			return AgentCard{}, nil, err
		}
		if marked {
			return AgentCard{}, nil, ErrResumeRoomGone
		}
		return AgentCard{}, nil, ErrInvalidTransition
	}
	roomID = homeRoom.String
	if lifecycle == "" {
		return AgentCard{}, nil, ErrResumeRoomGone
	}
	if kind != "task" || roleKey == "leader" || roleKey == "dispatcher" {
		return AgentCard{}, nil, ErrInvalidTransition
	}
	if lifecycle != "open" && lifecycle != "closing" && lifecycle != "closed" || desired != "stopped" || observed != "stopped" {
		return AgentCard{}, nil, ErrInvalidTransition
	}
	if parentLifecycle != "open" {
		return AgentCard{}, nil, ErrInvalidTransition
	}
	if err := tx.authorizeSpawnActor(projectID, "agent", actorID, false); err != nil {
		return AgentCard{}, nil, err
	}
	if err := tx.agentMayManage(actorID, "agent", agentID, "resume"); err != nil {
		return AgentCard{}, nil, err
	}
	// A worker whose checkout is the room worktree that was removed has no
	// folder to return to. A detached agent worktree is not this case: the
	// detach re-points the worker to its room's checkout.
	if err := tx.guardActiveWorktree(agentID); err != nil {
		return AgentCard{}, nil, err
	}
	var restored []AgentCard
	if lifecycle == "closing" || lifecycle == "closed" {
		var closingActorKind sql.NullString
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.actor_kind') FROM event
			WHERE room_id=? AND kind='room_closing' ORDER BY seq DESC LIMIT 1`, roomID).Scan(&closingActorKind)
		if errors.Is(err, sql.ErrNoRows) || err == nil && (!closingActorKind.Valid || closingActorKind.String != "user" && closingActorKind.String != "agent") {
			return AgentCard{}, nil, ErrRoomClosingActorUnknown
		}
		if err != nil {
			return AgentCard{}, nil, err
		}
		if closingActorKind.String == "user" {
			return AgentCard{}, nil, ErrRoomClosingByPerson
		}
		if _, err := tx.Exec(`UPDATE room SET lifecycle='open',gate=CASE WHEN control_desired='active' THEN 'open' ELSE 'paused' END,
			lifecycle_rev=lifecycle_rev+1,closed_at=NULL WHERE id=?`, roomID); err != nil {
			return AgentCard{}, nil, err
		}
		restored, err = tx.restoreRoomClosePausedAgents(projectID, roomID, actorID)
		if err != nil {
			return AgentCard{}, nil, err
		}
		if lifecycle == "closing" {
			if _, err := tx.AppendEvent(Event{Kind: "room_close_cancelled", ProjectID: projectID, RoomID: roomID,
				PayloadJSON: payloadJSON(map[string]string{"room_id": roomID, "actor_id": actorID})}); err != nil {
				return AgentCard{}, nil, err
			}
		} else {
			// A closed room gets no automatic lead, so a lead that arrived or
			// was backfilled meanwhile is put in now, like a person's reopen.
			if err := tx.joinLeadsToRoom(roomID, projectID); err != nil {
				return AgentCard{}, nil, err
			}
			if _, err := tx.AppendEvent(Event{Kind: "room_reopened", ProjectID: projectID, RoomID: roomID,
				PayloadJSON: payloadJSON(map[string]string{"room_id": roomID, "actor_id": actorID, "reason": strings.TrimSpace(reason)})}); err != nil {
				return AgentCard{}, nil, err
			}
		}
	}
	if err := tx.AddMember(roomID, "agent", agentID); err != nil {
		return AgentCard{}, nil, err
	}
	if _, err := tx.SetAgentDesiredByAgent(agentID, actorID, "active", rev); err != nil {
		return AgentCard{}, nil, err
	}
	card, err := tx.agentCardByID(agentID)
	if err != nil {
		return AgentCard{}, nil, err
	}
	if card.BoundaryPending != "" {
		return card, restored, nil
	}
	if _, err := tx.AppendEvent(Event{Kind: "agent_resumed", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"agent_id": agentID, "actor_id": actorID, "reason": strings.TrimSpace(reason)})}); err != nil {
		return AgentCard{}, nil, err
	}
	return card, restored, nil
}

// restoreRoomClosePausedAgents reverses only the control transitions made by
// this room's latest close. The desired revision excludes later manual changes.
func (tx *Tx) restoreRoomClosePausedAgents(projectID, roomID, actorID string) ([]AgentCard, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT agent_id,CAST(json_extract(payload_json,'$.desired_rev') AS INTEGER)
		FROM event WHERE room_id=? AND kind='room_close_agent_paused'
		AND seq>(SELECT COALESCE(MAX(seq),0) FROM event WHERE room_id=? AND kind='room_closing')
		ORDER BY seq`, roomID, roomID)
	if err != nil {
		return nil, err
	}
	type pause struct {
		agentID string
		rev     int64
	}
	var pauses []pause
	for rows.Next() {
		var p pause
		if err := rows.Scan(&p.agentID, &p.rev); err != nil {
			rows.Close()
			return nil, err
		}
		pauses = append(pauses, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var restored []AgentCard
	var unauthorized []string
	for _, p := range pauses {
		var desired, homeRoomID, slug, roleKey string
		var rev int64
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired,a.desired_rev,COALESCE(a.home_room_id,''),a.slug,r.role_key
			FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND a.revoked_at IS NULL`, p.agentID, projectID).
			Scan(&desired, &rev, &homeRoomID, &slug, &roleKey)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if desired != "not_accepting" || rev != p.rev || homeRoomID != roomID {
			continue
		}
		if err := tx.flowActorMayTargetAgent(projectID, actorID, p.agentID, roleKey, "resume"); err != nil {
			if !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrTeamFlowRule) {
				return nil, err
			}
			unauthorized = append(unauthorized, slug)
			continue
		}
		if err := tx.agentMayManage(actorID, "agent", p.agentID, "resume"); err != nil {
			if !errors.Is(err, ErrForbidden) && !errors.Is(err, ErrTeamFlowRule) {
				return nil, err
			}
			unauthorized = append(unauthorized, slug)
			continue
		}
		card, err := tx.setAgentDesired(p.agentID, "agent", actorID, "active", rev, false, false)
		if err != nil {
			return nil, err
		}
		restored = append(restored, card)
	}
	if len(unauthorized) > 0 {
		body := "Agents " + strings.Join(unauthorized, ", ") + " remain paused after the room closure was cancelled because the resuming agent cannot manage them under this team flow. An authorized coordinator can reactivate them."
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body}); err != nil {
			return nil, err
		}
	}
	return restored, nil
}

type AgentToolIdentity struct {
	ID           string
	Slug         string
	ProjectID    string
	Tool         string
	Provider     string
	RoleKey      string
	IsDispatcher bool
	IsLead       bool
	CanSpawn     bool
	CanManage    bool
	Desired      string
	Running      bool
}

type ProjectAgent struct {
	ID         string `json:"id"`
	Slug       string `json:"slug"`
	RoleKey    string `json:"role_key"`
	Desired    string `json:"desired"`
	DesiredRev int64  `json:"desired_rev"`
	Observed   string `json:"observed"`
	RoomID     string `json:"room_id"`
	// AssignerAgentID and AssignerSlug name the agent whose track owns this agent; read-only in the project agent list.
	AssignerAgentID string `json:"assigner_agent_id,omitempty"`
	AssignerSlug    string `json:"assigner_slug,omitempty"`
	// The context the agent's latest complete usage report named (latestUsageJoin), so a lead or dispatcher sees how close the
	// agent is to compaction without opening its card. Null, never 0, means the report or the value is unknown: no complete
	// report in the agent's current generation, or a report that carried no context size. CompactionThreshold is the size that
	// report carried from the harness's own configuration, null when that configuration named none (the card's memory bar
	// then falls back to a learned compaction or the model window, which this field does not report).
	ContextUsed         *int64 `json:"context_used"`
	ContextWindow       *int64 `json:"context_window"`
	CompactionThreshold *int64 `json:"compaction_threshold"`
	// CanCompact reports whether this agent's harness variant implements
	// explicit compaction, not whether the caller may request it.
	CanCompact bool `json:"can_compact"`
}

// projectAgentsSQL lists one project's agents with the context each one's latest complete usage report named (latestUsageJoin).
// One statement for the whole project: the usage join is per agent, so a page costs the same however many agents the project
// has, and usage_record_agent_time (migrations.go, migration 75) serves the per-agent latest-record lookup. The filters and the
// page position are added by projectAgentsQuery. The creation time comes last, after the context the tool reports, so the row's
// reported fields stay in one run and the paging position can never be mistaken for one of them.
const projectAgentsSQL = `SELECT a.id,a.slug,r.role_key,a.desired,a.desired_rev,a.observed,COALESCE(a.home_room_id,''),a.tool,a.variant,
	COALESCE(a.assigner_agent_id,''),COALESCE((SELECT owner.slug FROM agent owner WHERE owner.id=a.assigner_agent_id),''),u.context_used,u.context_window,u.compaction_threshold,a.created_at
	FROM agent a JOIN role r ON r.id=a.role_id ` + latestUsageJoin + `
	WHERE a.project_id=? AND a.revoked_at IS NULL`

// A project's agent list is a page, not the whole project: list_agents once answered with every agent the project had (983
// agents, ~174k characters, a body the client truncated into a file), so the tool hands back one page and a cursor walks the rest.
const (
	agentListDefaultLimit = 50
	agentListMaxLimit     = 200
)

// ErrInvalidAgentCursor refuses a list_agents cursor that did not come from a page of this tool: a caller that mints its own position
// is told so instead of being walked from an arbitrary place.
var ErrInvalidAgentCursor = errors.New("invalid_agent_cursor")

// AgentListOptions narrows and pages the list_agents answer. A stopped agent is left out unless IncludeStopped is set; the default
// hides only desired='stopped', because a paused (not-accepting) agent still holds a slot against the project's live-agents limit and
// a lead must see it. A zero or negative Limit means agentListDefaultLimit, anything above agentListMaxLimit is cut to it, and Cursor
// is the NextCursor of the page before (empty for the first page).
type AgentListOptions struct {
	IncludeStopped bool
	Limit          int
	Cursor         string
}

// AgentListPage is one page of a project's agents and the cursor that walks to the next one; NextCursor is empty on the last page.
type AgentListPage struct {
	Agents     []ProjectAgent `json:"agents"`
	HasMore    bool           `json:"has_more"`
	NextCursor string         `json:"next_cursor,omitempty"`
}

// agentCursorSeparator splits a cursor's creation time from its agent id; a creation timestamp never carries it, so a cursor cannot
// be read as any other position than the one it was minted for.
const agentCursorSeparator = "\x1f"

func encodeAgentCursor(createdAt, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(createdAt + agentCursorSeparator + id))
}

func decodeAgentCursor(cursor string) (string, string, error) {
	if len(cursor) > 200 {
		return "", "", ErrInvalidAgentCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return "", "", ErrInvalidAgentCursor
	}
	createdAt, id, ok := strings.Cut(string(raw), agentCursorSeparator)
	if !ok || createdAt == "" || !strings.HasPrefix(id, "agt_") || len(id) > 100 {
		return "", "", ErrInvalidAgentCursor
	}
	return createdAt, id, nil
}

// projectAgentsQuery is projectAgentsSQL with the page's filters, the position a cursor names, and the creation order that cursor
// walks: (a.created_at,a.id) never changes for an agent, so consecutive pages neither repeat nor skip one, and a new agent created
// while a caller pages appears after the pages it already read instead of shifting them. One row is read beyond the page to tell
// whether another page exists.
func projectAgentsQuery(projectID string, includeStopped bool, afterCreatedAt, afterID string, limit int) (string, []any) {
	query := projectAgentsSQL
	args := []any{projectID}
	if !includeStopped {
		query += ` AND a.desired<>'stopped'`
	}
	if afterID != "" {
		query += ` AND (a.created_at>? OR (a.created_at=? AND a.id>?))`
		args = append(args, afterCreatedAt, afterCreatedAt, afterID)
	}
	query += ` ORDER BY a.created_at,a.id LIMIT ?`
	args = append(args, limit+1)
	return query, args
}

// ProjectAgentsForTool lists one page of a project's agents. The page and its cursor are computed here, from the same creation order
// the query reads, so the tool's answer never depends on what changed between two calls.
func (s *Store) ProjectAgentsForTool(ctx context.Context, projectID string, opts AgentListOptions) (AgentListPage, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AgentListPage{}, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = agentListDefaultLimit
	}
	if limit > agentListMaxLimit {
		limit = agentListMaxLimit
	}
	afterCreatedAt, afterID := "", ""
	if opts.Cursor != "" {
		createdAt, id, err := decodeAgentCursor(opts.Cursor)
		if err != nil {
			return AgentListPage{}, err
		}
		afterCreatedAt, afterID = createdAt, id
	}
	query, args := projectAgentsQuery(projectID, opts.IncludeStopped, afterCreatedAt, afterID, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return AgentListPage{}, err
	}
	defer rows.Close()
	page := AgentListPage{Agents: []ProjectAgent{}}
	next := ""
	for rows.Next() {
		var a ProjectAgent
		var used, window, threshold sql.NullInt64
		var tool, variant, createdAt string
		if err := rows.Scan(&a.ID, &a.Slug, &a.RoleKey, &a.Desired, &a.DesiredRev, &a.Observed, &a.RoomID, &tool, &variant, &a.AssignerAgentID, &a.AssignerSlug, &used, &window, &threshold, &createdAt); err != nil {
			return AgentListPage{}, err
		}
		a.CanCompact = adapter.SupportsExplicitCompaction(tool, variant)
		if used.Valid {
			a.ContextUsed = &used.Int64
		}
		if window.Valid {
			a.ContextWindow = &window.Int64
		}
		if threshold.Valid {
			a.CompactionThreshold = &threshold.Int64
		}
		if len(page.Agents) == limit {
			// The extra row only says that another page exists; the cursor names the last row this page returned.
			page.HasMore = true
			break
		}
		page.Agents = append(page.Agents, a)
		next = encodeAgentCursor(createdAt, a.ID)
	}
	if err := rows.Err(); err != nil {
		return AgentListPage{}, err
	}
	if page.HasMore {
		page.NextCursor = next
	}
	return page, nil
}

type AgentHistoryPage struct {
	Messages   []AgentMessage `json:"messages"`
	NextBefore int64          `json:"next_before,omitempty"`
	HasMore    bool           `json:"has_more"`
}

// AgentRoomHistory uses the same project and private-chat boundary as message_get.
// The bounded excerpt/page keeps every returned cursor safe for the MCP client.
func (s *Store) AgentRoomHistory(ctx context.Context, agentID, projectID, roomID string, beforeNo int64, limit int) (AgentHistoryPage, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AgentHistoryPage{}, err
	}
	var allowed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM room r WHERE r.id=? AND r.project_id IN (?,`+agentDMProjectSQL+`)
		AND (r.kind<>'dm' AND r.restricted=0 OR EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL)))`, roomID, projectID, agentID).Scan(&allowed); err != nil {
		return AgentHistoryPage{}, err
	}
	if !allowed {
		return AgentHistoryPage{}, ErrForbidden
	}
	if beforeNo == 0 {
		beforeNo = 1<<63 - 1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT m.no,r.title,COALESCE(u.login,NULLIF(a.removed_slug,''),a.slug,m.author_id),
		CASE WHEN length(m.body)>2000 THEN substr(m.body,1,2000)||'…' ELSE m.body END,m.created_at,COALESCE(m.appendix_pages_json,''),COALESCE(m.outcome,'')
		FROM message m JOIN room r ON r.id=m.room_id
		LEFT JOIN user u ON m.author_kind='user' AND u.id=m.author_id
		LEFT JOIN agent a ON m.author_kind='agent' AND a.id=m.author_id
		WHERE m.room_id=? AND m.no>0 AND m.no<? AND r.project_id IN (?,`+agentDMProjectSQL+`) AND
		(r.kind<>'dm' AND r.restricted=0 OR EXISTS(SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='agent' AND own.member_id=? AND own.left_at IS NULL))
		ORDER BY m.no DESC LIMIT ?`, roomID, beforeNo, projectID, agentID, limit+1)
	if err != nil {
		return AgentHistoryPage{}, err
	}
	defer rows.Close()
	all := make([]AgentMessage, 0, limit+1)
	type raw struct {
		m    AgentMessage
		body string
	}
	var raws []raw
	for rows.Next() {
		r := raw{m: AgentMessage{Available: true, RoomID: roomID}}
		var pages string
		if err := rows.Scan(&r.m.No, &r.m.Room, &r.m.From, &r.body, &r.m.CreatedAt, &pages, &r.m.Outcome); err != nil {
			return AgentHistoryPage{}, err
		}
		r.m.Body = r.body
		r.m.AppendixPageCount = appendixPageCount(pages)
		raws = append(raws, r)
	}
	if err := rows.Err(); err != nil {
		return AgentHistoryPage{}, err
	}
	rows.Close()
	// The entities table is computed after the scan: the entity queries share
	// this database, and an open cursor here would deadlock a single connection.
	for _, r := range raws {
		entities, err := mentionEntities(ctx, s.db, agentID, projectID, roomID, r.body)
		if err != nil {
			return AgentHistoryPage{}, err
		}
		r.m.Entities = make([]protocol.Entity, 0, len(entities))
		for _, entity := range entities {
			r.m.Entities = append(r.m.Entities, protocol.Entity{ID: entity.ID, Name: entity.Name, Kind: entity.Kind, TimeZone: entity.TimeZone})
		}
		all = append(all, r.m)
	}
	page := AgentHistoryPage{Messages: make([]AgentMessage, 0, limit)}
	size := 32 // JSON wrapper and cursor
	for _, m := range all {
		if len(page.Messages) == limit {
			break
		}
		encoded, err := json.Marshal(m)
		if err != nil {
			return AgentHistoryPage{}, err
		}
		if size+len(encoded)+1 > 240<<10 {
			break
		}
		page.Messages = append(page.Messages, m)
		size += len(encoded) + 1
	}
	page.HasMore = len(all) > len(page.Messages)
	if len(page.Messages) > 0 {
		page.NextBefore = page.Messages[len(page.Messages)-1].No
	}
	slices.Reverse(page.Messages)
	return page, nil
}

// SetAgentRoleAsTool changes the role used for the target's next turn. A live
// turn keeps its original instructions, so role changes wait for an idle agent.
func (tx *Tx) SetAgentRoleAsTool(agentID, actorID, roleKey string, rev int64) (AgentCard, error) {
	var projectID, observed, desired, oldRoleID, oldRoleKey string
	var oldRev int64
	var oldLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.observed,a.desired,a.desired_rev,a.role_id,r.role_key,r.cap_is_lead
		FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.revoked_at IS NULL`, agentID).
		Scan(&projectID, &observed, &desired, &oldRev, &oldRoleID, &oldRoleKey, &oldLead); err != nil {
		return AgentCard{}, err
	}
	if err := tx.authorizeSpawnActor(projectID, "agent", actorID, false); err != nil {
		return AgentCard{}, err
	}
	if err := tx.agentMayManage(actorID, "agent", agentID, "set the role of"); err != nil {
		return AgentCard{}, err
	}
	if oldLead {
		return AgentCard{}, ErrForbidden
	}
	if rev != oldRev {
		return AgentCard{}, ErrStaleRev
	}
	if observed != "idle" && observed != "stopped" {
		return AgentCard{}, ErrInvalidTransition
	}
	var newRoleID, cardinality string
	var newLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,cardinality,cap_is_lead FROM role WHERE role_key=? AND deleted_at IS NULL`, roleKey).
		Scan(&newRoleID, &cardinality, &newLead); err != nil {
		return AgentCard{}, err
	}
	if newLead {
		return AgentCard{}, ErrForbidden
	}
	if newRoleID == oldRoleID {
		return tx.agentCardByID(agentID)
	}
	if disabled, err := tx.reviewerSpawnDisabled(projectID, roleKey); err != nil {
		return AgentCard{}, err
	} else if disabled {
		return AgentCard{}, ErrReviewerAgentsDisabled
	}
	var flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT team_flow_key FROM project WHERE id=?`, projectID).Scan(&flowKey); err != nil {
		return AgentCard{}, err
	}
	if flowKey != "" && flowKey != "custom" {
		flow, _ := teamFlowTemplate(flowKey)
		if actorID != agentID {
			if err := tx.flowActorMayTarget(projectID, actorID, oldRoleKey, "set the role of"); err != nil {
				return AgentCard{}, err
			}
		}
		if err := tx.flowActorMayTarget(projectID, actorID, roleKey, "set the role of"); err != nil {
			return AgentCard{}, err
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT r.kind,r.team_flow_room_key,r.title,r.purpose FROM room_member m JOIN room r ON r.id=m.room_id WHERE m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL AND r.kind<>'dm'`, agentID)
		if err != nil {
			return AgentCard{}, err
		}
		for rows.Next() {
			var kind, key, title, purpose string
			if err := rows.Scan(&kind, &key, &title, &purpose); err != nil {
				rows.Close()
				return AgentCard{}, err
			}
			selector := flowRoomKind(kind, key, title, purpose)
			allowed := false
			if rule, ok := flowJoinRule(flow, selector); ok {
				allowed = flowAllows(rule.AllowedRoles, roleKey)
			}
			if !allowed {
				rows.Close()
				return AgentCard{}, &TeamFlowRuleError{Detail: flowJoinRefusalDetail(flowKey, selector, roleKey)}
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return AgentCard{}, err
		}
	}
	var roomID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT room_id FROM event WHERE agent_id=? AND kind='agent_spawn_requested' ORDER BY seq LIMIT 1`, agentID).Scan(&roomID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT room_id FROM room_member WHERE member_kind='agent' AND member_id=? AND left_at IS NULL ORDER BY joined_at LIMIT 1`, agentID).Scan(&roomID)
	}
	if err != nil {
		return AgentCard{}, err
	}
	if roleKey == "dispatcher" && roleKey != oldRoleKey {
		if err := tx.dispatcherCreationAllowed(projectID); err != nil {
			return AgentCard{}, err
		}
	} else if cardinality == "singleton" && desired != "stopped" {
		var occupied int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM agent WHERE project_id=? AND role_id=? AND id<>? AND revoked_at IS NULL AND (desired!='stopped' OR observed!='stopped')`, projectID, newRoleID, agentID).Scan(&occupied); err != nil {
			return AgentCard{}, err
		}
		if occupied > 0 {
			return AgentCard{}, ErrRoleOccupied
		}
	}
	if _, err := tx.Exec(`UPDATE agent SET role_id=?,desired_rev=desired_rev+1 WHERE id=?`, newRoleID, agentID); err != nil {
		return AgentCard{}, err
	}
	// The role change only replaces the role. The membership layer owns the home: a worker promoted to dispatcher that already holds an
	// active seat in the flow's keyed routing room applies the seat rule through Tx.setFlowRoomHome and takes that room as home (never
	// overriding another flow room); without a seat the agent keeps its current home until one exists (a flow apply or an explicit seat
	// through AddMember), and until then the lead_home_room guard in close_room keeps a coordinator's task-room home from being closed
	// under it.
	if roleKey == "dispatcher" {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.room_id FROM room_member m JOIN room r ON r.id=m.room_id
			WHERE m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
				AND r.project_id=? AND `+routingRoomKeySQL("r.team_flow_room_key")+` AND r.lifecycle='open'
			ORDER BY r.id`, agentID, projectID)
		if err != nil {
			return AgentCard{}, err
		}
		var routingIDs []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return AgentCard{}, err
			}
			routingIDs = append(routingIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return AgentCard{}, err
		}
		rows.Close()
		if len(routingIDs) == 1 {
			if _, err := tx.claimUnownedRoutingRoom(routingIDs[0], projectID, agentID); err != nil {
				return AgentCard{}, err
			}
			if err := tx.setFlowRoomHome(routingIDs[0], agentID); err != nil {
				return AgentCard{}, err
			}
		}
	}
	if _, err := tx.AppendEvent(Event{Kind: "agent_role_changed", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"actor_id": actorID, "old_role": oldRoleKey, "role": roleKey})}); err != nil {
		return AgentCard{}, err
	}
	// The role-change notice names both agents by their stored tokens; the human view translates them.
	if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
		Body: fmt.Sprintf("@%s changed @%s's role to %s", actorID, agentID, roleKey)}); err != nil {
		return AgentCard{}, err
	}
	return tx.agentCardByID(agentID)
}

func (s *Store) AgentToolIdentityByKeyHash(ctx context.Context, hash string) (AgentToolIdentity, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return AgentToolIdentity{}, err
	}
	var identity AgentToolIdentity
	var roleKey, flowKey string
	// A key issued since migration 172 carries the machine and generation it
	// was issued for (key_machine_id, key_generation); the lookup refuses one
	// whose binding no longer matches the agent row, so a stale-generation or
	// moved key cannot act. Keys issued before the migration have no recorded
	// binding (both columns NULL) and keep authenticating, so running agents
	// survive the upgrade without a rotation; the next issuance or generation
	// change gives them a bound replacement.
	err := s.db.QueryRowContext(ctx, `SELECT a.id,a.slug,a.project_id,a.tool,a.provider,r.cap_is_lead,r.cap_can_spawn,a.desired,
		(a.observed IN ('in_turn','interrupting') OR EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=a.id AND t.exec IN ('pending','running'))),
		r.role_key,p.team_flow_key
		FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		JOIN machine m ON m.id=a.machine_id AND m.approved=1 AND m.revoked_at IS NULL
		WHERE a.key_hash=? AND a.revoked_at IS NULL AND p.archived_at IS NULL
		AND (a.key_machine_id IS NULL OR (a.key_machine_id=a.machine_id AND a.key_generation=a.generation))`, hash).
		Scan(&identity.ID, &identity.Slug, &identity.ProjectID, &identity.Tool, &identity.Provider, &identity.IsLead, &identity.CanSpawn, &identity.Desired, &identity.Running, &roleKey, &flowKey)
	identity.RoleKey = roleKey
	identity.IsDispatcher = answer.IsDispatcherRole(roleKey)
	identity.CanManage = flowManages(flowKey, roleKey, identity.IsLead, identity.CanSpawn)
	return identity, err
}

// RoomsForAgent lists only active memberships and omits message previews.
// Agent toolbox credentials must not expose other rooms' conversation text.
// A non-empty roomID narrows the list to that one room (still only when the
// agent is a member of it), so a caller can read one room's lifecycle_rev
// without pulling the whole list.
func (s *Store) RoomsForAgent(ctx context.Context, agentID, projectID, roomID string) ([]Room, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.id,r.project_id,r.parent_id,r.depth,r.kind,r.dm_key,r.title,r.created_by,
		r.lifecycle,r.gate,r.lifecycle_rev,r.closed_at,r.purpose,
		`+roomMemberCountSQL+`,
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id),
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system')
		FROM room r JOIN room_member own ON own.room_id=r.id AND own.member_kind='agent'
			AND own.member_id=? AND own.left_at IS NULL
		WHERE r.project_id IN (?,`+agentDMProjectSQL+`) AND (?='' OR r.id=?)
		ORDER BY r.depth,r.created_at,r.id`, agentID, projectID, roomID, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Room{}
	for rows.Next() {
		var room Room
		var parent, dm, closed sql.NullString
		if err := rows.Scan(&room.ID, &room.ProjectID, &parent, &room.Depth, &room.Kind, &dm,
			&room.Title, &room.CreatedBy, &room.Lifecycle, &room.Gate, &room.LifecycleRev,
			&closed, &room.Purpose, &room.MemberCount, &room.MessageCount, &room.UserMessageCount); err != nil {
			return nil, err
		}
		room.ParentID, room.DMKey, room.ClosedAt = parent.String, dm.String, closed.String
		out = append(out, room)
	}
	return out, rows.Err()
}

// CreateTaskRoomAsTool makes the coordinating agent a member before any turn can address the
// new room. The parent notice and room creation share the request transaction.
func (tx *Tx) CreateTaskRoomAsTool(agentID, projectID, parentID, title, purpose string) (Room, error) {
	if err := tx.authorizeSpawnActor(projectID, "agent", agentID, false); err != nil {
		return Room{}, err
	}
	// Every task room is a child of the project's home room: the caller's parent_id (kept in the request for older callers) is ignored.
	// (A legacy project without a home room keeps the named parent, and has none to name by default.)
	var homeID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE project_id=? AND kind='home' ORDER BY created_at,id LIMIT 1`, projectID).Scan(&homeID); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Room{}, err
	}
	if homeID != "" {
		parentID = homeID
	} else if parentID == "" {
		return Room{}, sql.ErrNoRows
	}
	var parentProject, parentKind, parentLifecycle string
	var joined bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,lifecycle,EXISTS(SELECT 1 FROM room_member
		WHERE room_id=room.id AND member_kind='agent' AND member_id=? AND left_at IS NULL)
		FROM room WHERE id=?`, agentID, parentID).Scan(&parentProject, &parentKind, &parentLifecycle, &joined); err != nil {
		return Room{}, err
	}
	if parentProject != projectID || parentKind == "dm" {
		return Room{}, ErrForbidden
	}
	if !joined {
		// In the dispatcher flow the dispatcher does not join home;
		// creating a task beneath it does not add it to that room.
		var mayCreate bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role ro ON ro.id=a.role_id
			WHERE a.id=? AND a.project_id=?
			AND (ro.cap_is_lead=1 OR ro.role_key='dispatcher') AND ?='home')`,
			agentID, projectID, parentKind).Scan(&mayCreate); err != nil {
			return Room{}, err
		}
		if !mayCreate {
			return Room{}, ErrForbidden
		}
	}
	if parentLifecycle != "open" {
		return Room{}, ErrInvalidTransition
	}
	room, err := tx.CreateRoom(Room{ProjectID: projectID, ParentID: parentID, Kind: "task", Title: title, CreatedBy: agentID, Purpose: purpose})
	if err != nil {
		return Room{}, err
	}
	// CreateRoom joined the leads quietly; the one that made the room is a member on purpose.
	if err := tx.AddMember(room.ID, "agent", agentID); err != nil {
		return Room{}, err
	}
	// The notice names the creator and the new room by their stored tokens (an agent name or a title is reusable);
	// the human view translates both. The room is named by the purpose it was created with, the one CreateRoom
	// stored (an empty ask is the default, task — see ValidRoomPurpose); an unknown ask stays just a room.
	if _, err := tx.InsertMessage(Message{RoomID: parentID, AuthorKind: "system", AuthorID: "system",
		Body: fmt.Sprintf("@%s created %s #%s", agentID, roomNoticeNoun(room.Purpose), room.ID), OnlyTargets: []string{}, Routine: true}); err != nil {
		return Room{}, err
	}
	// The response carries the real member count, so the creator can see it
	// was joined and may brief the room from its final answer.
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT `+roomMemberCountSQL+` FROM room r WHERE r.id=?`, room.ID).Scan(&room.MemberCount); err != nil {
		return Room{}, err
	}
	return room, nil
}

type ProjectToolHeadroom struct {
	MaxLiveAgents    int    `json:"max_live_agents"`
	LiveAgents       int    `json:"live_agents"`
	LiveSlotsLeft    int    `json:"live_slots_left"`
	SpawnRateLimit   int    `json:"spawn_rate_limit"`
	SpawnsInWindow   int    `json:"spawns_in_window"`
	SpawnSlotsLeft   int    `json:"spawn_slots_left"`
	SpawnRateResetAt string `json:"spawn_rate_reset_at,omitempty"`
}

func (s *Store) ProjectToolHeadroom(ctx context.Context, projectID string) (ProjectToolHeadroom, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return ProjectToolHeadroom{}, err
	}
	var result ProjectToolHeadroom
	var flowKey string
	if err := s.db.QueryRowContext(ctx, `SELECT sp.max_live_agents,sp.spawn_rate_per_min,p.team_flow_key FROM settings_project sp JOIN project p ON p.id=sp.project_id WHERE sp.project_id=?`, projectID).
		Scan(&result.MaxLiveAgents, &result.SpawnRateLimit, &flowKey); err != nil {
		return ProjectToolHeadroom{}, err
	}
	live, err := meteredLiveAgents(ctx, s.db, projectID, "", flowKey)
	if err != nil {
		return ProjectToolHeadroom{}, err
	}
	result.LiveAgents = live
	cutoff := time.Now().UTC().Add(-time.Minute).Format(timestampLayout)
	var oldest sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*),MIN(created_at) FROM event WHERE project_id=? AND kind='agent_created' AND created_at>=?`, projectID, cutoff).
		Scan(&result.SpawnsInWindow, &oldest); err != nil {
		return ProjectToolHeadroom{}, err
	}
	result.LiveSlotsLeft = max(0, result.MaxLiveAgents-result.LiveAgents)
	result.SpawnSlotsLeft = max(0, result.SpawnRateLimit-result.SpawnsInWindow)
	if oldest.Valid {
		when, err := time.Parse(timestampLayout, oldest.String)
		if err != nil {
			return ProjectToolHeadroom{}, err
		}
		result.SpawnRateResetAt = when.Add(time.Minute).Format(timestampLayout)
	}
	return result, nil
}

// AuthorizeAgentStopAsTool runs, read-only, the refusals a stop_agent stop answers before anything about its target's commands is
// read: the target's lead cap, the actor's standing in the target's project (authorizeSpawnActor) and the team-flow rule. The
// server's stop route runs it before the open-commands guard, so a caller who may not stop the agent at all gets the same refusal
// it got before the guard existed, and never an answer naming another project's jobs.
func (tx *Tx) AuthorizeAgentStopAsTool(agentID, actorID string) error {
	var targetLead bool
	var targetProjectID, targetRoleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead,a.project_id,r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&targetLead, &targetProjectID, &targetRoleKey); err != nil {
		return err
	}
	if targetLead && agentID != actorID {
		return ErrForbidden
	}
	if err := tx.authorizeSpawnActor(targetProjectID, "agent", actorID, false); err != nil {
		return err
	}
	if actorID != agentID {
		if err := tx.flowActorMayTargetAgent(targetProjectID, actorID, agentID, targetRoleKey, "stop"); err != nil {
			return err
		}
		if err := tx.agentMayManage(actorID, "agent", agentID, "stop"); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) StopAgentAsTool(agentID, actorID string, rev int64) (AgentCard, error) {
	if err := tx.AuthorizeAgentStopAsTool(agentID, actorID); err != nil {
		return AgentCard{}, err
	}
	var targetLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&targetLead); err != nil {
		return AgentCard{}, err
	}
	if targetLead && agentID != actorID {
		return AgentCard{}, ErrForbidden
	}
	var actorRole, targetRole string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, actorID).Scan(&actorRole); err != nil {
		return AgentCard{}, err
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&targetRole); err != nil {
		return AgentCard{}, err
	}
	if _, err := tx.SetAgentDesiredByAgent(agentID, actorID, "stopped", rev); err != nil {
		return AgentCard{}, err
	}
	var roomID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT room_id FROM event WHERE agent_id=? AND kind='agent_spawn_requested' ORDER BY seq LIMIT 1`, agentID).Scan(&roomID)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT room_id FROM room_member WHERE member_kind='agent' AND member_id=? ORDER BY joined_at LIMIT 1`, agentID).Scan(&roomID)
	}
	if err != nil {
		return AgentCard{}, err
	}
	// The stop notice names both agents by their stored tokens, with their roles as plain text; the human view translates the tokens.
	if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
		Body: fmt.Sprintf("@%s (%s) stopped @%s (%s)", actorID, actorRole, agentID, targetRole)}); err != nil {
		return AgentCard{}, err
	}
	// An agent other than the active lead that stops a worker hands the lead the end of the worker's last turn, like a person's stop does;
	// the lead stopping its own worker stays silent (it did the stopping).
	if err := tx.NoteLeadOfStopUnlessActor(agentID, actorID); err != nil {
		return AgentCard{}, err
	}
	return tx.agentCardByID(agentID)
}

func (tx *Tx) agentCardByID(id string) (AgentCard, error) {
	var card AgentCard
	var spawnRefusal string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id,a.slug,a.project_id,r.role_key,r.emoji,r.deleted_at IS NOT NULL,
		EXISTS(SELECT 1 FROM role current WHERE current.project_id IS NULL AND current.role_key=r.role_key AND current.id<>r.id AND current.deleted_at IS NULL AND (current.body<>r.body OR current.extends<>r.extends OR current.label<>r.label OR current.emoji<>r.emoji OR current.cardinality<>r.cardinality OR current.cap_is_lead<>r.cap_is_lead OR current.cap_can_spawn<>r.cap_can_spawn OR current.cap_singleton_writer<>r.cap_singleton_writer)),
		a.tool,a.variant,a.model,a.provider,a.effort_preference,
		a.machine_id,COALESCE(machine.is_host,0),a.desired,a.desired_rev,a.observed,a.generation,a.recovery_block,m.room_id,
		COALESCE(a.assigner_agent_id,''),COALESCE((SELECT owner.slug FROM agent owner WHERE owner.id=a.assigner_agent_id),''),
		COALESCE((SELECT b.inbox_id FROM boundary_pending b WHERE b.agent_id=a.id AND b.state='open'),''),COALESCE(a.approved_by,''),
		COALESCE((SELECT approval_scope FROM message WHERE id=a.approved_by),''),
		COALESCE((SELECT json_extract(e.payload_json,'$.reason') FROM event e WHERE e.agent_id=a.id AND e.kind='agent_spawn_failed' AND json_extract(e.payload_json,'$.generation')=a.generation ORDER BY e.seq DESC LIMIT 1),'')
		FROM agent a JOIN role r ON r.id=a.role_id LEFT JOIN machine ON machine.id=a.machine_id JOIN room_member m ON m.member_id=a.id
			AND m.member_kind='agent' AND m.left_at IS NULL WHERE a.id=? ORDER BY m.joined_at LIMIT 1`, id).
		Scan(&card.ID, &card.Slug, &card.ProjectID, &card.RoleKey, &card.RoleEmoji, &card.RoleDeleted, &card.RoleUpdated, &card.Tool, &card.Variant,
			&card.Model, &card.Provider, &card.EffortPreference, &card.MachineID, &card.MachineIsHost, &card.Desired, &card.DesiredRev,
			&card.Observed, &card.Generation, &card.RecoveryBlock, &card.RoomID, &card.AssignerAgentID, &card.AssignerSlug, &card.BoundaryPending, &card.ApprovedBy, &card.ApprovedByScope, &spawnRefusal)
	card.EffortEnabled = EffortEnabled()
	if err == nil {
		card.SpawnRefusal = spawnRefusalClass(spawnRefusal)
	}
	if err == nil {
		var item AgentSwitch
		switchErr := tx.tx.QueryRowContext(tx.ctx, `SELECT state,tool,variant,model,COALESCE(machine_id,''),error,force_handoff FROM agent_switch WHERE agent_id=?`, id).
			Scan(&item.State, &item.Tool, &item.Variant, &item.Model, &item.MachineID, &item.Error, &item.ForceHandoff)
		if switchErr == nil {
			card.Switch = &item
		} else if !errors.Is(switchErr, sql.ErrNoRows) {
			return AgentCard{}, switchErr
		}
		var status, source, raw, deadline, overall, completed string
		var turnOpen bool
		handoffErr := tx.tx.QueryRowContext(tx.ctx, `SELECT status,source,body_json,COALESCE(handoff_deadline,''),overall_deadline,COALESCE(completed_at,''),
			CASE WHEN turn_id IS NULL THEN 0 ELSE EXISTS(SELECT 1 FROM turn WHERE id=switch_handoff.turn_id AND (exec IN ('pending','running') OR settle='pending')) END
			FROM switch_handoff WHERE agent_id=?`, id).
			Scan(&status, &source, &raw, &deadline, &overall, &completed, &turnOpen)
		if handoffErr == nil {
			if card.Switch == nil && switchStartedLineShows(status) && switchStartedVisible(completed, time.Now()) {
				card.Switch = &AgentSwitch{State: "started", Tool: card.Tool, Variant: card.Variant, Model: card.Model, MachineID: card.MachineID, CompletedAt: completed}
			}
			if card.Switch != nil {
				card.Switch.HandoffStatus = status
				card.Switch.HandoffSource = source
				card.Switch.HandoffDeadline = deadline
				card.Switch.OverallDeadline = overall
				if raw != "" {
					card.Switch.Handoff = json.RawMessage(raw)
				}
				card.Switch.setContinuityActions(turnOpen)
			}
		} else if !errors.Is(handoffErr, sql.ErrNoRows) {
			return AgentCard{}, handoffErr
		}
		card.BoundaryGrants, err = tx.boundaryGrants(id)
		if err == nil {
			err = tx.attachRecovery(&card)
		}
	}
	return card, err
}

func (tx *Tx) agentDisplay(agentID string) (string, error) {
	var slug, role string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.slug,r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, agentID).Scan(&slug, &role)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s (%s)", slug, role), nil
}

// AgentMachineIsHostByID says whether the agent's machine is the host machine, for the server's
// remote-machines guard inside a managed transaction.
func (tx *Tx) AgentMachineIsHostByID(agentID string) (bool, error) {
	var isHost bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(machine.is_host,0) FROM agent a LEFT JOIN machine ON machine.id=a.machine_id WHERE a.id=?`, agentID).Scan(&isHost)
	return isHost, err
}

// SetAgentDesiredSystemStopped is the system's own stop of an agent whose
// pending spawn the server refuses (the remote-machines guard): the switch, if
// any, fails with the reason, the agent ends stopped with a clear exit, and no
// spawn is sent. The system message in the room says why.
func (tx *Tx) SetAgentDesiredSystemStopped(agentID, reason string) (AgentCard, error) {
	var projectID, roomID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,
		COALESCE(a.home_room_id,(SELECT m.room_id FROM room_member m WHERE m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL ORDER BY m.joined_at LIMIT 1),
			(SELECT r.id FROM room r WHERE r.project_id=a.project_id AND r.kind='home' LIMIT 1),'')
		FROM agent a WHERE a.id=?`, agentID).Scan(&projectID, &roomID); err != nil {
		return AgentCard{}, err
	}
	if err := tx.cleanupSwitchHandoff(agentID); err != nil {
		return AgentCard{}, err
	}
	if _, err := tx.Exec(`UPDATE agent_switch SET state='failed',error=?,force_handoff=0 WHERE agent_id=? AND state IN ('draining','starting')`, reason, agentID); err != nil {
		return AgentCard{}, err
	}
	if _, err := tx.Exec(`UPDATE agent SET desired='stopped',desired_rev=desired_rev+1 WHERE id=?`, agentID); err != nil {
		return AgentCard{}, err
	}
	if _, err := tx.AppendEvent(Event{Kind: "agent_control_requested", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"desired": "stopped", "actor_kind": "system", "actor_id": "remote_machines_guard", "reason": reason})}); err != nil {
		return AgentCard{}, err
	}
	if roomID != "" {
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
			Body: "The agent was not started: " + reason + "."}); err != nil {
			return AgentCard{}, err
		}
	}
	return tx.agentCardByID(agentID)
}

// SetAgentDesiredSystemStopped is the store-level form of Tx.SetAgentDesiredSystemStopped.
func (s *Store) SetAgentDesiredSystemStopped(ctx context.Context, agentID, reason string) (AgentCard, error) {
	var card AgentCard
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.SetAgentDesiredSystemStopped(agentID, reason)
		return err
	})
	return card, err
}
