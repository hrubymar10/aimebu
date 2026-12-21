package store

import (
	"database/sql"
	"errors"
)

// roomMeta is one room's metadata inside one transaction: the reads the
// multi-message commit paths repeat for every message today. The members and
// the room row are read on the transaction's own connection, so a cached
// value can never diverge from what the same transaction would re-read: the
// answer commit writes turn, outbox, message, note, event, attachment, inbox
// and receipt rows only, and none of the tables the metadata reads (room,
// room_member, agent, project, role).
type roomMeta struct {
	members                 []roomRecipient
	projectID, projectName  string
	roomKind, roomLifecycle string
}

// agentMeta is one agent's metadata inside one transaction: the author reads
// the per-message commit path repeats for every message of one author, plus
// the project the note writer checks per woken agent, plus the role's
// lead capability the silent-message check reads.
type agentMeta struct {
	found                bool // the agent row exists; its absence is an error for notes
	tool, model          string
	roleKey, teamFlowKey string
	projectID            string
	capIsLead            bool // the role's cap_is_lead; false when the agent or its role is missing, like the COALESCE the direct read used
}

// answerMeta caches roomMeta and agentMeta for one answer's commit, lazily
// per distinct room and agent, on the transaction's own connection. A nil
// *answerMeta caches nothing: every read runs its query, which is what the
// single-message paths and every caller outside the answer commit do.
// missingRooms holds the rooms whose row does not exist: a missing room is
// cached as a missing sentinel, never as an empty success, so a later read
// keeps reporting the room missing instead of inventing a room.
type answerMeta struct {
	rooms        map[string]*roomMeta
	agents       map[string]*agentMeta
	missingRooms map[string]bool
	leads        map[string]leadDirectory
	// responderRoles and roundTokens serve the dispatcher round commit path:
	// the responder's role key and the dispatcher's addressing tokens depend
	// only on agent, role, project and room ownership, none of which an answer
	// commit writes, so one answer sees one value per key.
	responderRoles map[string]string
	roundTokens    map[dispatcherTokenKey]map[string]bool
}

type dispatcherTokenKey struct{ dispatcherID, roomID string }

func newAnswerMeta() *answerMeta {
	return &answerMeta{rooms: map[string]*roomMeta{}, agents: map[string]*agentMeta{}, missingRooms: map[string]bool{}, leads: map[string]leadDirectory{},
		responderRoles: map[string]string{}, roundTokens: map[dispatcherTokenKey]map[string]bool{}}
}

// responderRoleKey is the responder's role key for the worker-completion rule:
// cached per answer, or read fresh for a nil cache or the sweep.
func (m *answerMeta) responderRoleKey(tx *Tx, agentID string) (string, error) {
	if m == nil {
		tx.store.dispatcherRoleLoads.Add(1)
		var roleKey string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE((SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?),'')`, agentID).Scan(&roleKey)
		return roleKey, err
	}
	if roleKey, ok := m.responderRoles[agentID]; ok {
		return roleKey, nil
	}
	tx.store.dispatcherRoleLoads.Add(1)
	var roleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE((SELECT r.role_key FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?),'')`, agentID).Scan(&roleKey); err != nil {
		return "", err
	}
	m.responderRoles[agentID] = roleKey
	return roleKey, nil
}

// roundTokensFor caches the dispatcher's round addressing tokens per
// (dispatcher, room), or reads them fresh for a nil cache or the sweep. The
// returned map is shared read-only.
func (m *answerMeta) roundTokensFor(tx *Tx, dispatcherID, roomID string) (map[string]bool, error) {
	if m == nil {
		return tx.loadDispatcherRoundTokens(dispatcherID, roomID)
	}
	key := dispatcherTokenKey{dispatcherID: dispatcherID, roomID: roomID}
	if tokens, ok := m.roundTokens[key]; ok {
		return tokens, nil
	}
	tokens, err := tx.loadDispatcherRoundTokens(dispatcherID, roomID)
	if err != nil {
		return nil, err
	}
	m.roundTokens[key] = tokens
	return tokens, nil
}

// room returns the room's cached metadata, loading it on the transaction's
// connection the first time the room is named. A nil cache loads every time.
// A room already known missing answers with the same not-found error the
// direct read produced, without touching the database again.
func (m *answerMeta) room(tx *Tx, roomID string) (*roomMeta, error) {
	if m == nil {
		return loadRoomMeta(tx, roomID)
	}
	if cached, ok := m.rooms[roomID]; ok {
		return cached, nil
	}
	if m.missingRooms[roomID] {
		return nil, sql.ErrNoRows
	}
	meta, err := loadRoomMeta(tx, roomID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			m.missingRooms[roomID] = true
		}
		return nil, err
	}
	m.rooms[roomID] = meta
	return meta, nil
}

// roomExists says whether the room's row exists: from the cache when the
// room's metadata or its absence is already known, else one existence read on
// the transaction's connection. A missing answer is cached as the missing
// sentinel, so the insertOutbox room check never turns a malformed target
// into a room that exists, and the later authorization reads still decide
// what the message may do.
func (m *answerMeta) roomExists(tx *Tx, roomID string) (bool, error) {
	if m == nil {
		return roomRowExists(tx, roomID)
	}
	if _, ok := m.rooms[roomID]; ok {
		return true, nil
	}
	if m.missingRooms[roomID] {
		return false, nil
	}
	found, err := roomRowExists(tx, roomID)
	if err != nil {
		return false, err
	}
	if !found {
		m.missingRooms[roomID] = true
	}
	return found, nil
}

func roomRowExists(tx *Tx, roomID string) (bool, error) {
	var found int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT 1 FROM room WHERE id=?`, roomID).Scan(&found); errors.Is(err, sql.ErrNoRows) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return true, nil
}

// leadDirectoryFor returns the project's cached lead directory, loading it
// on the transaction's connection the first time the project is named. A nil
// cache loads every time. The directory holds the lead tokens one answer's
// messages are all checked against: every read inside one answer sees the
// same roles, so one load serves the whole answer, while the sweep, which
// re-checks rounds outside any answer, keeps reading it fresh.
func (m *answerMeta) leadDirectoryFor(tx *Tx, projectID string) (leadDirectory, error) {
	if m == nil {
		return tx.projectLeadDirectory(projectID)
	}
	if cached, ok := m.leads[projectID]; ok {
		return cached, nil
	}
	directory, err := tx.projectLeadDirectory(projectID)
	if err != nil {
		return directory, err
	}
	m.leads[projectID] = directory
	return directory, nil
}

// roomAgentMember says whether the agent holds a live room_member row in the
// room: from the room's cached members when the room's metadata is known,
// else one membership count on the transaction's connection. A nil cache
// loads every time. The cached answer reads the same left_at IS NULL filter
// the count does — roomRecipientsFrom only lists live members — so a member
// who left inside this transaction is never reported as still a member; the
// answer commit writes turn, outbox, message, note, event, attachment, inbox
// and receipt rows only, and never room_member.
func (m *answerMeta) roomAgentMember(tx *Tx, roomID, agentID string) (bool, error) {
	if m != nil {
		if cached, ok := m.rooms[roomID]; ok {
			for _, member := range cached.members {
				if member.kind == "agent" && member.id == agentID {
					return true, nil
				}
			}
			return false, nil
		}
	}
	var count int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL`, roomID, agentID).Scan(&count); err != nil {
		return false, err
	}
	return count == 1, nil
}

// loadRoomMeta reads one room's members, row and project name on the
// transaction's connection: the same three reads the per-message path runs,
// once instead of per message.
func loadRoomMeta(tx *Tx, roomID string) (*roomMeta, error) {
	members, err := roomRecipientsFrom(tx.tx.QueryContext, tx.ctx, roomID)
	if err != nil {
		return nil, err
	}
	meta := &roomMeta{members: members}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,kind,lifecycle FROM room WHERE id=?`, roomID).
		Scan(&meta.projectID, &meta.roomKind, &meta.roomLifecycle); err != nil {
		return nil, err
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT p.id,p.name FROM room r JOIN project p ON p.id=r.project_id WHERE r.id=?`, roomID).
		Scan(&meta.projectID, &meta.projectName); err != nil {
		return nil, err
	}
	return meta, nil
}

// agent returns the agent's cached metadata, loading it the first time the
// agent is named. A nil cache loads every time.
func (m *answerMeta) agent(tx *Tx, agentID string) (*agentMeta, error) {
	if m == nil {
		return loadAgentMeta(tx, agentID)
	}
	if cached, ok := m.agents[agentID]; ok {
		return cached, nil
	}
	meta, err := loadAgentMeta(tx, agentID)
	if err != nil {
		return nil, err
	}
	m.agents[agentID] = meta
	return meta, nil
}

// loadAgentMeta reads one agent's harness and model, its role and team-flow
// key with its project, on the transaction's connection. A missing agent row
// leaves found unset, exactly like the ErrNoRows the per-message reads
// swallow; the note writer, which must not swallow it, checks found. An agent
// row whose role or project join misses keeps found set and falls back to the
// agent's own project read, the one the note writer runs.
func loadAgentMeta(tx *Tx, agentID string) (*agentMeta, error) {
	meta := &agentMeta{}
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT tool,model FROM agent WHERE id=?`, agentID).Scan(&meta.tool, &meta.model)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	meta.found = err == nil
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT r.role_key,p.team_flow_key,p.id,r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id WHERE a.id=?`, agentID).
		Scan(&meta.roleKey, &meta.teamFlowKey, &meta.projectID, &meta.capIsLead)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if errors.Is(err, sql.ErrNoRows) {
		meta.roleKey, meta.teamFlowKey, meta.projectID = "", "", ""
		if !meta.found {
			return meta, nil
		}
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, agentID).Scan(&meta.projectID); err != nil {
			return nil, err
		}
	}
	return meta, nil
}
