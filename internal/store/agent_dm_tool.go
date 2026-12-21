package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// AgentDMNewChatsPerHour is how many new chats one lead may open in an hour: the per-chat limit does not stop a fan-out to many agents.
	AgentDMNewChatsPerHour = 10
	// MaxAgentDMBody bounds one dm_agent message, in bytes.
	MaxAgentDMBody = 20000
)

var (
	// ErrAgentUnavailable is a chat with an agent that is revoked, stopped or not accepting work.
	ErrAgentUnavailable = errors.New("agent_unavailable")
	// ErrDMTurnCap is a chat that already used its hourly agent turns.
	ErrDMTurnCap = errors.New("dm_turn_cap")
	// ErrDMFanOutCap is a lead that already opened its hourly share of new chats.
	ErrDMFanOutCap = errors.New("dm_fanout_cap")
	// ErrCrossProjectLeadOnly is a lead's chat with an agent of another project that is not that project's lead.
	ErrCrossProjectLeadOnly = errors.New("across projects you may message only that project's lead")
	// ErrAdvisorConsultLeadOnly is any non-leader asking to message the project's advisor: only the leader consults the advisor.
	ErrAdvisorConsultLeadOnly = errors.New("only the project leader may consult the advisor; bring the question to the leader instead")
	// ErrDispatcherDMLeadOnly is one dispatcher asking to message another dispatcher: dispatchers coordinate through the lead.
	ErrDispatcherDMLeadOnly = errors.New("dispatchers coordinate through the lead, each in its own routing room")
)

// SharedRoom is an open non-DM room two agents of one project are both in.
type SharedRoom struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// SharedRoomExistsError is a dm_agent to an agent of the caller's own project with which the caller shares an open non-DM room: the message
// belongs in that room, where the person sees it. force:true bypasses it.
type SharedRoomExistsError struct{ Rooms []SharedRoom }

func (e *SharedRoomExistsError) Error() string {
	parts := make([]string, len(e.Rooms))
	for i, r := range e.Rooms {
		parts[i] = fmt.Sprintf("%s (%s)", r.ID, r.Title)
	}
	return "you share an open room with that agent: post there instead of dm_agent (" + strings.Join(parts, ", ") + "); pass force:true only when a private chat is really needed"
}

// sharedRooms lists the open non-DM rooms both agents are active members of, oldest first.
func (tx *Tx) sharedRooms(a, b string) ([]SharedRoom, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT r.id,r.title FROM room r
		JOIN room_member ma ON ma.room_id=r.id AND ma.member_kind='agent' AND ma.member_id=? AND ma.left_at IS NULL
		JOIN room_member mb ON mb.room_id=r.id AND mb.member_kind='agent' AND mb.member_id=? AND mb.left_at IS NULL
		WHERE r.kind<>'dm' AND r.lifecycle='open' ORDER BY r.created_at,r.id`, a, b)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SharedRoom
	for rows.Next() {
		var r SharedRoom
		if err := rows.Scan(&r.ID, &r.Title); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AgentNotFoundError is a slug@project target that names no live agent in a project the people behind the turn may reach. It is returned
// only when they reach the named project, so it tells them nothing they could not see; otherwise the answer is ErrForbidden.
type AgentNotFoundError struct{ Slug, Project string }

func (e *AgentNotFoundError) Error() string {
	return fmt.Sprintf("no agent %s in project %s", e.Slug, e.Project)
}

// AgentAmbiguousError is a slug@project target that names more than one live agent the people behind the turn may reach (two projects share
// the name). IDs lists only those agents.
type AgentAmbiguousError struct {
	Slug, Project string
	IDs           []string
}

func (e *AgentAmbiguousError) Error() string {
	return fmt.Sprintf("%s@%s names more than one agent: use the full agent ID: %s", e.Slug, e.Project, strings.Join(e.IDs, ", "))
}

// resolveDMTarget turns a dm_agent target into an agent ID. An agt_ ID passes through unchanged. slug@project (the project's name or ID,
// the slug case-insensitive) is resolved only among projects the people behind the turn may reach (see leadMayReach), so a name never
// confirms an agent or a project the lead's people cannot see: with no reachable project of that name the answer is ErrForbidden, with one
// but no such live agent it is AgentNotFoundError, and with several matches AgentAmbiguousError.
func (tx *Tx) resolveDMTarget(callerID, callerProject string, restrictToOwn, skipReach bool, target string) (string, error) {
	slug, project, ok := strings.Cut(target, "@")
	if !ok {
		return target, nil
	}
	slug, project = strings.ToLower(strings.TrimSpace(slug)), strings.TrimSpace(project)
	if slug == "" || project == "" {
		return "", ErrForbidden
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,name FROM project WHERE id=? OR LOWER(name)=LOWER(?) ORDER BY id`, project, project)
	if err != nil {
		return "", err
	}
	type named struct{ id, name string }
	var projects []named
	for rows.Next() {
		var p named
		if err := rows.Scan(&p.id, &p.name); err != nil {
			rows.Close()
			return "", err
		}
		projects = append(projects, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return "", err
	}
	var found []string
	reachable := ""
	for _, p := range projects {
		if restrictToOwn && p.id != callerProject {
			continue
		}
		// An agent that is neither lead nor coordinator reaches its own project by being in it, whoever woke it.
		allowed := skipReach
		if !allowed {
			var err error
			if allowed, err = tx.leadMayReach(callerID, callerProject, p.id); err != nil {
				return "", err
			}
		}
		if !allowed {
			continue
		}
		reachable = p.name
		// A slug can be shared with a long-stopped namesake: resolve it
		// live-first (the name-free rule), else keep the previous arbitrary
		// pick, so dm_agent never lands on a stopped row while a live agent
		// holds the same slug.
		var id string
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM agent a WHERE project_id=? AND lower(slug)=? AND a.revoked_at IS NULL
			ORDER BY CASE WHEN `+liveAgentCondition+` THEN 0 ELSE 1 END, a.created_at, a.id LIMIT 1`,
			p.id, slug, nameFreeCutoff()).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return "", err
		}
		found = append(found, id)
	}
	switch {
	case len(found) == 1:
		return found[0], nil
	case len(found) > 1:
		return "", &AgentAmbiguousError{Slug: slug, Project: project, IDs: found}
	case reachable != "":
		return "", &AgentNotFoundError{Slug: slug, Project: reachable}
	}
	return "", ErrForbidden
}

// AgentDMResult is what dm_agent returns: the chat and the message that went into it.
type AgentDMResult struct {
	RoomID    string `json:"room_id"`
	MessageID string `json:"message_id"`
	No        int64  `json:"no"`
	Created   bool   `json:"created"`
}

// dm_agent's own refusal texts, word for word what its tool error answers with. A final answer into a chat between agents that dm_agent's
// rules refuse is held carrying one of these.
const (
	dmForbiddenText        = "you may not message that agent: the people behind this turn must have access to its project, and it must exist"
	dmCrossProjectLeadText = "across projects you may message only that project's lead"
	dmUnavailableText      = "that agent is stopped, not accepting work, or removed"
	dmArchivedText         = "a project in this chat is archived"
	dmTurnCapText          = "this chat used its agent turns for the hour; try again later or ask a person to write in it"
	dmFanOutCapText        = "you opened as many new chats this hour as allowed"
	dmSelfText             = "you cannot message yourself, and a closed chat takes no messages"
	dmAdvisorConsultText   = "only the project leader may consult the advisor; bring the question to the leader instead"
	dmDispatcherDMText     = "dispatchers coordinate through the lead, each in its own routing room"
)

// AgentDMRefusalText is the refusal a dm_agent call answers with for err, which a held answer carries when dm_agent's rules refuse a final
// answer into a chat between agents. The server's tool error map names the same strings.
func AgentDMRefusalText(err error) string {
	var notFound *AgentNotFoundError
	var ambiguous *AgentAmbiguousError
	switch {
	case errors.As(err, &notFound):
		return notFound.Error()
	case errors.As(err, &ambiguous):
		return ambiguous.Error()
	case errors.Is(err, ErrForbidden):
		return dmForbiddenText
	case errors.Is(err, ErrCrossProjectLeadOnly):
		return dmCrossProjectLeadText
	case errors.Is(err, ErrAdvisorConsultLeadOnly):
		return dmAdvisorConsultText
	case errors.Is(err, ErrDispatcherDMLeadOnly):
		return dmDispatcherDMText
	case errors.Is(err, ErrAgentUnavailable):
		return dmUnavailableText
	case errors.Is(err, ErrProjectArchived):
		return dmArchivedText
	case errors.Is(err, ErrDMTurnCap):
		return dmTurnCapText
	case errors.Is(err, ErrDMFanOutCap):
		return dmFanOutCapText
	case errors.Is(err, ErrInvalidTransition):
		return dmSelfText
	}
	return err.Error()
}

// IsAgentDMRefusal says whether text is one of dm_agent's own refusal texts, which a held answer into a chat between agents carries.
func IsAgentDMRefusal(text string) bool {
	switch text {
	case dmForbiddenText, dmCrossProjectLeadText, dmAdvisorConsultText, dmDispatcherDMText, dmUnavailableText, dmArchivedText, dmTurnCapText, dmFanOutCapText, dmSelfText:
		return true
	}
	return false
}

// agentDMCaller is an agent asking to write into a chat with another agent, with the class that decides whom it may message.
type agentDMCaller struct {
	id, project, desired string
	lead, coordinator    bool
	member               bool
}

// agentDMCallerClass classifies the caller of a write into a chat between agents: a lead (its own project's agents, and another project's
// lead); a coordinator the flow lets manage agents (the dispatcher in a flow with a dispatcher role), which may message agents of its own
// project that it may manage; or any other agent, which may message only its own project's lead or dispatcher. dm_agent and a final answer
// into a chat between agents share it.
func (tx *Tx) agentDMCallerClass(callerID string) (agentDMCaller, error) {
	c := agentDMCaller{id: callerID}
	var lead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.desired,r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.revoked_at IS NULL`, callerID).
		Scan(&c.project, &c.desired, &lead); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return c, ErrForbidden
		}
		return c, err
	}
	if c.desired != "active" {
		return c, ErrForbidden
	}
	c.lead = lead
	if !lead {
		switch err := tx.authorizeSpawnActor(c.project, "agent", callerID, false); {
		case err == nil:
			c.coordinator = true
		case errors.Is(err, ErrForbidden):
		default:
			return c, err
		}
	}
	c.member = !c.lead && !c.coordinator
	return c, nil
}

// agentDMGate authorizes a classified caller's write into a chat with targetID: the caller class decides whom it may message, for a lead or
// coordinator the people who caused the turn must reach the target's project (see leadMayReach), and the target must be live and its project
// not archived. dm_agent and a final answer into a chat between agents share it. It returns the target's project.
func (tx *Tx) agentDMGate(c agentDMCaller, targetID string) (string, error) {
	return tx.agentDMGateForTurn(c, targetID, "")
}

func (tx *Tx) agentDMGateForTurn(c agentDMCaller, targetID, answeringTurnID string) (string, error) {
	var targetProject, targetDesired, targetRole string
	var targetRevoked, targetArchived, targetLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.desired,a.revoked_at IS NOT NULL,p.archived_at IS NOT NULL,r.role_key,r.cap_is_lead
		FROM agent a JOIN project p ON p.id=a.project_id JOIN role r ON r.id=a.role_id WHERE a.id=?`, targetID).
		Scan(&targetProject, &targetDesired, &targetRevoked, &targetArchived, &targetRole, &targetLead); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// An agent that does not exist answers like one the lead may not reach, so an ID cannot be probed.
			return "", ErrForbidden
		}
		return "", err
	}
	// Only the project leader consults its advisor; every other caller
	// (a worker, a dispatcher or any other coordinator) is refused clearly
	// before the generic membership and management rules.
	if !c.lead && targetProject == c.project && targetRole == "advisor" {
		return "", ErrAdvisorConsultLeadOnly
	}
	// Dispatchers coordinate through the lead, each in its own routing room; a
	// dispatcher-to-dispatcher write is refused with its own reason.
	if c.coordinator && targetProject == c.project && targetRole == "dispatcher" && targetID != c.id {
		return "", ErrDispatcherDMLeadOnly
	}
	if c.member {
		if targetProject != c.project || !targetLead && targetRole != "dispatcher" {
			return "", ErrForbidden
		}
		if !targetLead {
			owner, err := ownerOfAgent(tx.ctx, tx.tx, c.id)
			if err != nil {
				return "", err
			}
			if owner != targetID {
				sole, err := tx.soleHealthyDispatcher(c.project)
				if err != nil {
					return "", err
				}
				if sole != targetID {
					return "", ErrForbidden
				}
			}
		}
	}
	if c.coordinator {
		if targetProject != c.project {
			return "", ErrForbidden
		}
		if err := tx.agentMayManage(c.id, "agent", targetID, "message"); err != nil {
			if errors.Is(err, ErrForbidden) || errors.Is(err, sql.ErrNoRows) {
				return "", ErrForbidden
			}
			return "", err
		}
	}
	if !c.member {
		allowed, err := tx.leadMayReachForTurn(c.id, c.project, targetProject, answeringTurnID)
		if err != nil {
			return "", err
		}
		if !allowed {
			return "", ErrForbidden
		}
	}
	// Checked after the reach, so the refusal says nothing about an agent in a project the people cannot reach.
	if c.lead && targetProject != c.project && !targetLead {
		return "", ErrCrossProjectLeadOnly
	}
	if err := tx.refuseArchived(c.project); err != nil {
		return "", err
	}
	if targetArchived {
		return "", ErrProjectArchived
	}
	if targetRevoked || targetDesired != "active" {
		return "", ErrAgentUnavailable
	}
	return targetProject, nil
}

// agentChatTurnCap refuses a write into a chat that used its agent turns for the hour, the check dm_agent and a final answer into a chat
// between agents share.
func (tx *Tx) agentChatTurnCap(roomID string) error {
	turns, err := tx.agentChatTurns(roomID)
	if err != nil {
		return err
	}
	if turns >= AgentDMTurnsPerHour {
		return ErrDMTurnCap
	}
	return nil
}

// agentChatReady opens (or finds) the chat between two agents for a write and applies its caps: the fan-out cap when the chat does not exist
// yet, the reopen of a closed chat, and the per-chat turn cap. dm_agent delivers through it. created says whether this call made the chat.
func (tx *Tx) agentChatReady(callerID, targetID string) (room Room, created bool, err error) {
	var existing string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM room WHERE dm_key=?`, agentDMKey(callerID, targetID)).Scan(&existing)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		var opened int
		cutoff := time.Now().UTC().Add(-time.Hour).Format(timestampLayout)
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room WHERE project_id=`+agentDMProjectSQL+` AND created_by=? AND created_at>=?`, callerID, cutoff).Scan(&opened); err != nil {
			return Room{}, false, err
		}
		if opened >= AgentDMNewChatsPerHour {
			return Room{}, false, ErrDMFanOutCap
		}
	case err != nil:
		return Room{}, false, err
	}
	room, created, err = tx.OpenAgentDM(callerID, targetID, callerID)
	if err != nil {
		return Room{}, false, err
	}
	if room.Lifecycle == "closed" {
		// A write into an archived chat reopens it (both agents are live: the gate checked), with both agents members again.
		if err := tx.reopenAgentChat(room.ID, "dm_agent", callerID, agentChatDMReopenedLine); err != nil {
			return Room{}, false, err
		}
		for _, id := range []string{callerID, targetID} {
			if err := tx.addMemberOnly(room.ID, "agent", id, false); err != nil {
				return Room{}, false, err
			}
		}
	} else if room.Lifecycle != "open" {
		return Room{}, false, ErrInvalidTransition
	}
	if err := tx.agentChatTurnCap(room.ID); err != nil {
		return Room{}, false, err
	}
	return room, created, nil
}

// DMAgentAsTool is an agent's dm_agent call: it opens (or finds) the chat with the target agent and posts the message into it, which wakes the
// target. A lead may message any agent of its own project, and in another project only that project's lead; a flow coordinator that is not a
// lead (the dispatcher) only agents of its own project that it may manage; any other agent only its own project's lead or dispatcher.
// Everything is decided here, never by the model: for a lead or coordinator the people who caused the turn must reach the target's project
// (see leadMayReach); the target must be live and its project not archived; and a caller opens only so many new chats an hour and a chat takes
// only so many turns.
//
// A caller that shares an open non-DM room with a target of its own project is refused with SharedRoomExistsError unless force is set: the
// message belongs in that room. A target of another project is never refused for this.
func (tx *Tx) DMAgentAsTool(callerID, targetID, body string, force bool) (AgentDMResult, error) {
	c, err := tx.agentDMCallerClass(callerID)
	if err != nil {
		return AgentDMResult{}, err
	}
	targetID, err = tx.resolveDMTarget(callerID, c.project, !c.lead, c.member, targetID)
	if err != nil {
		return AgentDMResult{}, err
	}
	if targetID == callerID {
		return AgentDMResult{}, ErrInvalidTransition
	}
	targetProject, err := tx.agentDMGate(c, targetID)
	if err != nil {
		return AgentDMResult{}, err
	}
	// After the gate, so the rooms named are only those of an agent the caller may reach.
	if !force && targetProject == c.project {
		rooms, err := tx.sharedRooms(callerID, targetID)
		if err != nil {
			return AgentDMResult{}, err
		}
		if len(rooms) > 0 {
			return AgentDMResult{}, &SharedRoomExistsError{Rooms: rooms}
		}
	}
	room, created, err := tx.agentChatReady(callerID, targetID)
	if err != nil {
		return AgentDMResult{}, err
	}
	message, err := tx.InsertMessage(Message{RoomID: room.ID, AuthorKind: "agent", AuthorID: callerID, Body: body})
	if err != nil {
		return AgentDMResult{}, err
	}
	return AgentDMResult{RoomID: room.ID, MessageID: message.ID, No: message.No, Created: created}, nil
}

// agentChatAnswerRefusal runs a final answer to a cross-project agent chat through dm_agent's own delivery rules — the same gate
// (agentDMGate) and the same per-chat turn cap — and returns dm_agent's refusal text when it would refuse the write, "" when it would
// deliver it. The message itself commits through the answer's own path, whose insert wakes the peer exactly as dm_agent's does.
func (tx *Tx) agentChatAnswerRefusal(agentID, chatRoomID, answeringTurnID string) (string, error) {
	var peer string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT rm.member_id FROM room_member rm JOIN agent a ON a.id=rm.member_id
		WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id<>? AND rm.left_at IS NULL AND a.project_id<>(SELECT project_id FROM agent WHERE id=?)
		ORDER BY rm.member_id LIMIT 1`, chatRoomID, agentID, agentID).Scan(&peer)
	if errors.Is(err, sql.ErrNoRows) {
		// No agent of another project in the chat: the ordinary target rules apply.
		return "", nil
	}
	if err != nil {
		return "", err
	}
	c, err := tx.agentDMCallerClass(agentID)
	if err != nil {
		if errors.Is(err, ErrForbidden) {
			return AgentDMRefusalText(err), nil
		}
		return "", err
	}
	if _, err := tx.agentDMGateForTurn(c, peer, answeringTurnID); err != nil {
		return AgentDMRefusalText(err), nil
	}
	if err := tx.agentChatTurnCap(chatRoomID); err != nil {
		return AgentDMRefusalText(err), nil
	}
	return "", nil
}

// leadMayReach is the authorization of a chat across projects. The people whose messages caused the lead's current turn (and the turns it
// continues, for a correction or a retry) must every one reach the target's project; if no person caused it (an agent or a schedule woke
// the lead), an owner of the lead's own project must. Reach is owner or operator of the target project, and the instance owner reaches
// everything. A viewer does not: a chat makes the target work and spend.
func (tx *Tx) leadMayReach(leadID, leadProject, targetProject string) (bool, error) {
	return tx.leadMayReachForTurn(leadID, leadProject, targetProject, "")
}

// leadMayReachForTurn uses the answer's journaled turn when supplied. A replay
// may arrive after another turn begins, so querying the current turn would
// authorize the old answer against unrelated people.
func (tx *Tx) leadMayReachForTurn(leadID, leadProject, targetProject, answeringTurnID string) (bool, error) {
	turn := answeringTurnID
	if turn == "" {
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM turn WHERE agent_id=? AND exec IN ('pending','running') ORDER BY id DESC LIMIT 1`, leadID).Scan(&turn); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
	} else {
		var owner string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT agent_id FROM turn WHERE id=?`, turn).Scan(&owner); err != nil {
			return false, err
		}
		if owner != leadID {
			return false, ErrForbidden
		}
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `WITH RECURSIVE chain(id) AS (
			SELECT ? UNION SELECT t.parent_turn_id FROM turn t JOIN chain c ON t.id=c.id WHERE t.parent_turn_id IS NOT NULL)
		SELECT DISTINCT m.author_id FROM chain JOIN turn_note tn ON tn.turn_id=chain.id JOIN note n ON n.id=tn.note_id
		JOIN message m ON m.id=n.message_id WHERE m.author_kind='user' ORDER BY 1`, turn)
	if err != nil {
		return false, err
	}
	var people []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return false, err
		}
		people = append(people, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return false, err
	}
	if len(people) == 0 {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT user_id FROM membership WHERE project_id=? AND role='owner' ORDER BY user_id`, leadProject)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return false, err
			}
			people = append(people, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return false, err
		}
		for _, id := range people {
			if ok, err := userReaches(tx.ctx, tx.tx, id, targetProject); err != nil || ok {
				return ok, err
			}
		}
		return false, nil
	}
	for _, id := range people {
		if ok, err := userReaches(tx.ctx, tx.tx, id, targetProject); err != nil || !ok {
			return false, err
		}
	}
	return true, nil
}

// ValidAgentDMBody checks what a lead sends: some text, within the limit.
func ValidAgentDMBody(body string) error {
	if strings.TrimSpace(body) == "" {
		return fmt.Errorf("body is required")
	}
	if len(body) > MaxAgentDMBody {
		return fmt.Errorf("body is at most %d bytes", MaxAgentDMBody)
	}
	return nil
}

// OtherLeader is an active lead of another project, as list_agents shows it to a lead that may message it.
type OtherLeader struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	ProjectSlug string `json:"project_slug"`
	Observed    string `json:"observed"`
}

// OtherLeadersForTool lists the active leads of other, unarchived projects, limited to the projects dm_agent would let the caller reach (the
// people behind its turn: see leadMayReach), so the list names nothing a dm_agent could not already address.
func (s *Store) OtherLeadersForTool(ctx context.Context, callerID, callerProject string) ([]OtherLeader, error) {
	out := []OtherLeader{}
	err := s.Tx(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,a.slug,p.id,p.name,a.observed FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
			WHERE r.cap_is_lead=1 AND a.desired='active' AND a.revoked_at IS NULL AND p.archived_at IS NULL AND a.project_id<>? ORDER BY p.name,a.slug,a.id`, callerProject)
		if err != nil {
			return err
		}
		type candidate struct {
			OtherLeader
			project string
		}
		var candidates []candidate
		for rows.Next() {
			var c candidate
			if err := rows.Scan(&c.ID, &c.Slug, &c.project, &c.ProjectSlug, &c.Observed); err != nil {
				rows.Close()
				return err
			}
			candidates = append(candidates, c)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		reach := map[string]bool{}
		for _, c := range candidates {
			allowed, seen := reach[c.project]
			if !seen {
				if allowed, err = tx.leadMayReach(callerID, callerProject, c.project); err != nil {
					return err
				}
				reach[c.project] = allowed
			}
			if allowed {
				out = append(out, c.OtherLeader)
			}
		}
		return nil
	})
	return out, err
}
