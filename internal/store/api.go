package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

var ErrForbidden = errors.New("forbidden")
var ErrSharedNoteAuthorOnly = fmt.Errorf("%w: shared note author only", ErrForbidden)

// ErrMissingItem marks a lookup whose answer must not tell a caller the item exists: the routes answer it as their bare
// not-found, the same as a row that is not there at all, so existence is not probeable.
var ErrMissingItem = errors.New("missing_item")

// Project access is scoped by the existing membership table; grant management
// arrives with the later membership slice.
func (s *Store) UserByID(ctx context.Context, id string) (User, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return User{}, err
	}
	var u User
	err := s.db.QueryRowContext(ctx, `SELECT id,login FROM user WHERE id=?`, id).Scan(&u.ID, &u.Login)
	return u, err
}

func (s *Store) ProjectsForUser(ctx context.Context, userID string) ([]Project, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT p.id,p.name,p.folder,COALESCE(p.repo_url,''),m.role,COALESCE(p.archived_at,''),
		EXISTS(SELECT 1 FROM agent a WHERE a.project_id=p.id) OR
		EXISTS(SELECT 1 FROM room_worktree w JOIN room r ON r.id=w.room_id WHERE r.project_id=p.id AND w.state<>'removed') OR
		EXISTS(SELECT 1 FROM room_worktree_instance i JOIN room r ON r.id=i.room_id
			WHERE r.project_id=p.id AND (i.state IN ('ready','preserved') OR (i.state='failed' AND i.canonical_path<>'')))
		FROM project p JOIN membership m ON m.project_id=p.id WHERE m.user_id=? ORDER BY p.created_at,p.id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	projects := []Project{}
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.Folder, &p.RepoURL, &p.Role, &p.ArchivedAt, &p.FolderInUse); err != nil {
			return nil, err
		}
		projects = append(projects, p)
	}
	return projects, rows.Err()
}

func (s *Store) ProjectAccess(ctx context.Context, userID, projectID string) error {
	if err := s.checkTxReentry(ctx); err != nil {
		return err
	}
	var role string
	err := s.db.QueryRowContext(ctx, `SELECT role FROM membership WHERE user_id=? AND project_id=?`, userID, projectID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	}
	return err
}

// ProjectByID is one project's own fields (not the caller's role).
func (s *Store) ProjectByID(ctx context.Context, projectID string) (Project, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Project{}, err
	}
	var project Project
	err := s.db.QueryRowContext(ctx, `SELECT id, name, folder, COALESCE(repo_url,''), COALESCE(archived_at,'') FROM project WHERE id=?`, projectID).Scan(&project.ID, &project.Name, &project.Folder, &project.RepoURL, &project.ArchivedAt)
	return project, err
}

func (s *Store) ProjectFolder(ctx context.Context, projectID string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	var folder string
	err := s.db.QueryRowContext(ctx, `SELECT folder FROM project WHERE id=?`, projectID).Scan(&folder)
	return folder, err
}

func (tx *Tx) AddProjectOwner(projectID, userID string) error {
	_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, projectID, userID)
	if err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "project_member_joined", ProjectID: projectID, PayloadJSON: payloadJSON(map[string]string{"user_id": userID})})
	return err
}

func (s *Store) RoomByID(ctx context.Context, id string) (Room, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Room{}, err
	}
	var r Room
	var parent, dm, closed sql.NullString
	var memory sql.NullBool
	err := s.db.QueryRowContext(ctx, `SELECT id,project_id,parent_id,depth,kind,dm_key,title,created_by,lifecycle,gate,lifecycle_rev,closed_at,memory_enabled,team_flow_room_key,restricted,purpose,
		COALESCE(assigner_agent_id,''),COALESCE((SELECT owner.slug FROM agent owner WHERE owner.id=room.assigner_agent_id),'') FROM room WHERE id=?`, id).Scan(&r.ID, &r.ProjectID, &parent, &r.Depth, &r.Kind, &dm, &r.Title, &r.CreatedBy, &r.Lifecycle, &r.Gate, &r.LifecycleRev, &closed, &memory, &r.TeamFlowRoomKey, &r.Restricted, &r.Purpose, &r.AssignerAgentID, &r.AssignerSlug)
	r.ParentID = parent.String
	r.DMKey = dm.String
	r.ClosedAt = closed.String
	if memory.Valid {
		r.MemoryEnabled = &memory.Bool
	}
	return r, err
}

func (s *Store) RoomLifecycle(ctx context.Context, id string) (string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", err
	}
	var state string
	err := s.db.QueryRowContext(ctx, `SELECT lifecycle FROM room WHERE id=?`, id).Scan(&state)
	return state, err
}

func (s *Store) ReactionsForMessage(ctx context.Context, id string) ([]map[string]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT r.member_kind,r.member_id,r.emoji,
		COALESCE(u.login,NULLIF(a.removed_slug,''),a.slug,r.member_id) FROM reaction r
		LEFT JOIN user u ON r.member_kind='user' AND u.id=r.member_id
		LEFT JOIN agent a ON r.member_kind='agent' AND a.id=r.member_id
		WHERE r.message_id=? ORDER BY r.emoji,r.member_id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []map[string]string{}
	for rows.Next() {
		var kind, member, emoji, name string
		if err := rows.Scan(&kind, &member, &emoji, &name); err != nil {
			return nil, err
		}
		out = append(out, map[string]string{"member_kind": kind, "member_id": member, "member_name": name, "emoji": emoji})
	}
	return out, rows.Err()
}

// roomMemberCountSQL counts a room's members for room lists: the two people of
// a private chat, or every active member of the project for an ordinary room
// (they can all read it and are addressable by login), plus the agents in the
// room. A disabled user is nobody's member. It expects the room as r.
const roomMemberCountSQL = `(CASE WHEN r.kind='dm' THEN (SELECT COUNT(*) FROM room_member um JOIN user uu ON uu.id=um.member_id
			WHERE um.room_id=r.id AND um.member_kind='user' AND um.left_at IS NULL AND uu.disabled_at IS NULL)
		ELSE (SELECT COUNT(*) FROM membership mb JOIN user mu ON mu.id=mb.user_id
			WHERE mb.project_id=r.project_id AND mu.disabled_at IS NULL) END) +
		(SELECT COUNT(*) FROM room_member rm WHERE rm.room_id=r.id AND rm.member_kind='agent' AND rm.left_at IS NULL)`

// RoomsForProject lists a project's rooms. `last_activity_at` is the newest message authored by a person or agent
// (`author_kind!='system'`), else the room's creation: a system notice (a routine one or any other server-written
// line, such as an operational alert) must not move the room in the sidebar. Unread counts keep their own,
// `counts_unread`-driven rule.
func (s *Store) RoomsForProject(ctx context.Context, projectID string) ([]Room, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT r.id,r.project_id,r.parent_id,r.depth,r.kind,r.dm_key,r.title,r.created_by,
		r.lifecycle,r.gate,r.lifecycle_rev,r.closed_at,r.memory_enabled,r.team_flow_room_key,r.restricted,r.purpose,
		`+roomMemberCountSQL+`,
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id),
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system'),
		COALESCE((SELECT substr(m.body,1,160) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system' ORDER BY m.seq DESC LIMIT 1),''),
		COALESCE((SELECT m.created_at FROM message m WHERE m.room_id=r.id AND m.author_kind!='system' ORDER BY m.seq DESC LIMIT 1),r.created_at)
		FROM room r WHERE r.project_id=? ORDER BY r.depth,r.created_at,r.id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Room{}
	for rows.Next() {
		var r Room
		var parent, dm, closed sql.NullString
		var memory sql.NullBool
		if err := rows.Scan(&r.ID, &r.ProjectID, &parent, &r.Depth, &r.Kind, &dm, &r.Title, &r.CreatedBy,
			&r.Lifecycle, &r.Gate, &r.LifecycleRev, &closed, &memory, &r.TeamFlowRoomKey, &r.Restricted, &r.Purpose, &r.MemberCount, &r.MessageCount, &r.UserMessageCount, &r.LastMessageBody, &r.LastActivityAt); err != nil {
			return nil, err
		}
		r.ParentID = parent.String
		r.DMKey = dm.String
		r.ClosedAt = closed.String
		if memory.Valid {
			r.MemoryEnabled = &memory.Bool
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close() // before the preview rewrite: it queries this database too
	if err := s.displayRoomPreviews(ctx, "", out); err != nil {
		return nil, err
	}
	if err := fillRoomOwners(ctx, s.readDB, projectID, out); err != nil {
		return nil, err
	}
	return out, nil
}

// fillRoomOwners adds each room's durable owner dispatcher (id and slug) for
// room lists: the room panel's Dispatcher select shows the current track owner.
func fillRoomOwners(ctx context.Context, q rowQuerier, projectID string, rooms []Room) error {
	if len(rooms) == 0 {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT r.id,COALESCE(r.assigner_agent_id,''),COALESCE(a.slug,'') FROM room r
		LEFT JOIN agent a ON a.id=r.assigner_agent_id WHERE r.project_id=?`, projectID)
	if err != nil {
		return err
	}
	defer rows.Close()
	owners := map[string][2]string{}
	for rows.Next() {
		var id, agentID, slug string
		if err := rows.Scan(&id, &agentID, &slug); err != nil {
			return err
		}
		owners[id] = [2]string{agentID, slug}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range rooms {
		if owner, ok := owners[rooms[i].ID]; ok {
			rooms[i].AssignerAgentID, rooms[i].AssignerSlug = owner[0], owner[1]
		}
	}
	return nil
}

// displayRoomPreviews rewrites the stored agent-ID mentions of the room list's
// last-message previews to display names. For a person's list (userID set) the
// previews' room references are rewritten too, to the text the chat's room-ref
// rules render; a list without a reader keeps the ids.
func (s *Store) displayRoomPreviews(ctx context.Context, userID string, rooms []Room) error {
	var previews []Message
	at := map[string]int{}
	for i, room := range rooms {
		if room.LastMessageBody == "" {
			continue
		}
		at[room.ID] = i
		previews = append(previews, Message{RoomID: room.ID, Body: room.LastMessageBody})
	}
	if len(previews) == 0 {
		return nil
	}
	if err := displayMentions(ctx, s.readDB, previews); err != nil {
		return err
	}
	if userID != "" {
		if err := s.RoomRefsForUser(ctx, userID, previews); err != nil {
			return err
		}
		for i, preview := range previews {
			previews[i].Body = roomRefPreviewText(preview.Body, preview.Entities)
		}
	}
	for _, preview := range previews {
		rooms[at[preview.RoomID]].LastMessageBody = preview.Body
	}
	return nil
}

// RoomsForUserProject keeps private rooms out of another member's sidebar.
func (s *Store) RoomsForUserProject(ctx context.Context, projectID, userID string) ([]Room, error) {
	return s.roomsForUserProject(ctx, projectID, userID, "")
}

// RoomForUserProject uses the same counts and view preferences as the room list.
func (s *Store) RoomForUserProject(ctx context.Context, projectID, userID, roomID string) (Room, error) {
	rooms, err := s.roomsForUserProject(ctx, projectID, userID, roomID)
	if err != nil {
		return Room{}, err
	}
	if len(rooms) == 0 {
		return Room{}, sql.ErrNoRows
	}
	return rooms[0], nil
}

// roomsForUserProject keeps private rooms out of another member's sidebar, and keeps any system notice out of the room's
// activity (`author_kind='system'`), so a notice — a routine one a compaction posted in every open room, or an
// operational alert the server wrote — does not reorder the sidebar. Unread counts keep their own `counts_unread` rule and count only agent-authored messages.
func (s *Store) roomsForUserProject(ctx context.Context, projectID, userID, roomID string) ([]Room, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT r.id,r.project_id,r.parent_id,r.depth,r.kind,r.dm_key,r.title,r.created_by,
		r.lifecycle,r.gate,r.lifecycle_rev,r.closed_at,r.memory_enabled,r.team_flow_room_key,r.restricted,r.purpose,
		`+roomMemberCountSQL+`,
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id),
		(SELECT COUNT(*) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system'),
		COALESCE((SELECT substr(m.body,1,160) FROM message m WHERE m.room_id=r.id AND m.author_kind!='system' ORDER BY m.seq DESC LIMIT 1),''),
		COALESCE((SELECT m.created_at FROM message m WHERE m.room_id=r.id AND m.author_kind!='system' ORDER BY m.seq DESC LIMIT 1),r.created_at),
		COALESCE(v.hidden,0),COALESCE(v.notify,'default'),COALESCE(v.muted_until,''),COALESCE(c.last_read_seq,0),
		(SELECT COUNT(*) FROM message um WHERE um.room_id=r.id AND um.seq>COALESCE(c.last_read_seq,0) AND um.counts_unread=1 AND um.author_kind='agent'
			AND (COALESCE(v.notify,'default')<>'mentions' OR EXISTS (SELECT 1 FROM json_each(um.targets_json) WHERE value=?))),
		(SELECT COUNT(*) FROM message am WHERE am.room_id=r.id AND am.seq>COALESCE(c.last_read_seq,0) AND am.counts_unread=1
			AND EXISTS (SELECT 1 FROM json_each(am.targets_json) WHERE value=?)),
		(SELECT COUNT(DISTINCT w.agent_id) FROM (SELECT t.agent_id FROM turn t WHERE t.room_id=r.id AND t.exec IN ('pending','running')
			UNION SELECT c.agent_id FROM command_job c WHERE c.room_id=r.id AND c.state='running') w),
		EXISTS (SELECT 1 FROM message fm WHERE fm.room_id=r.id AND fm.author_kind='agent' AND fm.seq>COALESCE(c.last_read_seq,0)
			AND `+messageForPersonSQL+`
			AND NOT EXISTS (SELECT 1 FROM turn ft WHERE ft.agent_id=fm.author_id AND ft.exec IN ('pending','running'))
			AND NOT EXISTS (SELECT 1 FROM command_job fc WHERE fc.agent_id=fm.author_id AND fc.room_id=r.id AND fc.state='running'))
		FROM room r LEFT JOIN room_view_preference v ON v.room_id=r.id AND v.user_id=?
		LEFT JOIN room_read_cursor c ON c.room_id=r.id AND c.user_id=?
		WHERE r.project_id=? AND (?='' OR r.id=?) AND (
			(r.kind!='dm' AND (r.restricted=0 OR EXISTS (
				SELECT 1 FROM membership oversight WHERE oversight.project_id=r.project_id
				AND oversight.user_id=? AND oversight.role IN ('owner','operator'))))
			OR EXISTS (
			SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user'
			AND own.member_id=? AND own.left_at IS NULL)) ORDER BY r.depth,r.created_at,r.id`, userID, userID, userID, userID, userID, projectID, roomID, roomID, userID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Room{}
	for rows.Next() {
		var r Room
		var parent, dm, closed sql.NullString
		var memory sql.NullBool
		if err := rows.Scan(&r.ID, &r.ProjectID, &parent, &r.Depth, &r.Kind, &dm, &r.Title, &r.CreatedBy,
			&r.Lifecycle, &r.Gate, &r.LifecycleRev, &closed, &memory, &r.TeamFlowRoomKey, &r.Restricted, &r.Purpose, &r.MemberCount, &r.MessageCount, &r.UserMessageCount, &r.LastMessageBody, &r.LastActivityAt, &r.Hidden, &r.Notify, &r.MutedUntil, &r.ReadCursor, &r.UnreadCount, &r.UnreadAddressed, &r.WorkingAgents, &r.FinishedUnseen); err != nil {
			return nil, err
		}
		r.Working = r.WorkingAgents > 0
		r.ParentID, r.DMKey, r.ClosedAt = parent.String, dm.String, closed.String
		if memory.Valid {
			r.MemoryEnabled = &memory.Bool
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := s.displayRoomPreviews(ctx, userID, out); err != nil {
		return nil, err
	}
	if err := fillRoomOwners(ctx, s.readDB, projectID, out); err != nil {
		return nil, err
	}
	attention, err := s.attentionByRoom(ctx, userID)
	if err != nil {
		return nil, err
	}
	open, err := s.openAttentionByRoom(ctx, userID)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].AttentionCount = attention[out[i].ID]
		out[i].AttentionOpen = open[out[i].ID]
	}
	// A running long command is work: the room list carries each room's running commands so the badge can name one while it runs
	// (the server reads the log tails and sets the queue positions on a host machine).
	ids := make([]string, 0, len(out))
	for i := range out {
		ids = append(ids, out[i].ID)
	}
	commands, err := s.RunningCommandsByRoom(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].RunningCommands = commands[out[i].ID]
	}
	if err := s.showPeerTitles(ctx, out, userID); err != nil {
		return nil, err
	}
	for i := range out {
		if out[i].Kind == "dm" {
			allowed, err := s.DMRemovalAllowed(ctx, out[i].ID, userID)
			if err != nil {
				return nil, err
			}
			out[i].CanDelete = allowed
		}
		if IsAgentDM(out[i]) {
			writable, err := s.AgentDMWriteAllowed(ctx, userID, out[i].ID)
			if err != nil {
				return nil, err
			}
			out[i].CanWrite = &writable
		}
	}
	return out, nil
}

// showPeerTitles gives each conversation between two people the other person's name for this viewer. The stored title lists both logins
// (it is the same row for both people), so each viewer would otherwise see their own name next to the peer's. One query covers every such
// conversation in the list.
func (s *Store) showPeerTitles(ctx context.Context, rooms []Room, userID string) error {
	wanted := map[string]int{}
	for i, room := range rooms {
		if room.Kind == "dm" && strings.HasPrefix(room.DMKey, "users:") {
			wanted[room.ID] = i
		}
	}
	if len(wanted) == 0 {
		return nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(wanted)), ",")
	args := []any{userID}
	for id := range wanted {
		args = append(args, id)
	}
	// A peer who has left sorts after one who is still in the room.
	rows, err := s.readDB.QueryContext(ctx, `SELECT m.room_id, u.login FROM room_member m JOIN user u ON u.id=m.member_id
		WHERE m.member_kind='user' AND m.member_id<>? AND m.room_id IN (`+marks+`) ORDER BY m.left_at IS NOT NULL DESC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var roomID, login string
		if err := rows.Scan(&roomID, &login); err != nil {
			return err
		}
		rooms[wanted[roomID]].Title = login
	}
	return rows.Err()
}

// RoomForViewer is the room as one person sees it: a conversation between two people is titled with the other person.
func (s *Store) RoomForViewer(ctx context.Context, room Room, userID string) (Room, error) {
	rooms := []Room{room}
	err := s.showPeerTitles(ctx, rooms, userID)
	if err == nil && room.Kind == "dm" {
		rooms[0].CanDelete, err = s.DMRemovalAllowed(ctx, room.ID, userID)
	}
	return rooms[0], err
}

func (s *Store) MessageByID(ctx context.Context, id string) (Message, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Message{}, err
	}
	var m Message
	var threadRoot sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT id,room_id,thread_root FROM message WHERE id=?`, id).Scan(&m.ID, &m.RoomID, &threadRoot)
	m.ThreadRoot = threadRoot.String
	return m, err
}

// MessageAuthorProject says who wrote a message and in which project's room it
// sits. The spawn route judges an approved_by reference with it: the message
// must be one a person wrote in a room of the spawning project. sql.ErrNoRows
// when no message carries the id.
func (s *Store) MessageAuthorProject(ctx context.Context, id string) (authorKind, projectID string, err error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return "", "", err
	}
	err = s.db.QueryRowContext(ctx, `SELECT m.author_kind,COALESCE(r.project_id,'') FROM message m JOIN room r ON r.id=m.room_id WHERE m.id=?`, id).Scan(&authorKind, &projectID)
	return authorKind, projectID, err
}

// SpawnApprovalMessage reads the fields the agent spawn gate needs together,
// including the same room boundary used by agent room_history.
func (s *Store) SpawnApprovalMessage(ctx context.Context, id, agentID, projectID string) (Message, string, bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return Message{}, "", false, err
	}
	var message Message
	var roomProject string
	var readable bool
	err := s.db.QueryRowContext(ctx, `SELECT m.id,m.author_kind,m.body,m.created_at,m.approval_scope,COALESCE(m.approval_revoked_at,''),r.project_id,
		(r.project_id IN (?,`+agentDMProjectSQL+`) AND
		 (r.kind<>'dm' AND r.restricted=0 OR EXISTS (SELECT 1 FROM room_member own
		 WHERE own.room_id=r.id AND own.member_kind='agent' AND own.member_id=? AND own.left_at IS NULL)))
		FROM message m JOIN room r ON r.id=m.room_id WHERE m.id=?`, projectID, agentID, id).
		Scan(&message.ID, &message.AuthorKind, &message.Body, &message.CreatedAt, &message.ApprovalScope, &message.ApprovalRevokedAt, &roomProject, &readable)
	return message, roomProject, readable, err
}

func (tx *Tx) SetReaction(messageID, kind, memberID, emoji string, active bool) error {
	var projectID, roomID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.project_id,r.id FROM message m JOIN room r ON r.id=m.room_id WHERE m.id=?`, messageID).Scan(&projectID, &roomID); err != nil {
		return err
	}
	if active {
		result, err := tx.Exec(`INSERT OR IGNORE INTO reaction(message_id,member_kind,member_id,emoji,created_at) VALUES (?,?,?,?,?)`, messageID, kind, memberID, emoji, timestamp())
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			return nil
		}
		// A reaction a person adds counts toward their frequently used emoji; removing it does not take the use back.
		if kind == "user" {
			if _, err := tx.Exec(`INSERT INTO user_emoji_usage(user_id,emoji,uses,last_used_at) VALUES (?,?,1,?)
				ON CONFLICT(user_id,emoji) DO UPDATE SET uses=uses+1, last_used_at=excluded.last_used_at`, memberID, emoji, timestamp()); err != nil {
				return err
			}
		}
	} else {
		result, err := tx.Exec(`DELETE FROM reaction WHERE message_id=? AND member_kind=? AND member_id=? AND emoji=?`, messageID, kind, memberID, emoji)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted == 0 {
			return nil
		}
	}
	_, err := tx.AppendEvent(Event{Kind: "reaction_changed", ProjectID: projectID, RoomID: roomID, PayloadJSON: payloadJSON(map[string]string{"message_id": messageID, "emoji": emoji, "member_id": memberID})})
	return err
}

// eventBoundsSQL uses two scalar subqueries: MIN and MAX in one SELECT make
// SQLite skip its min/max optimisation and scan the whole event index.
const eventBoundsSQL = `SELECT COALESCE((SELECT MIN(seq) FROM event),0),COALESCE((SELECT MAX(seq) FROM event),0)`

func (s *Store) EventBounds(ctx context.Context) (min, max int64, err error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, 0, err
	}
	err = s.readDB.QueryRowContext(ctx, eventBoundsSQL).Scan(&min, &max)
	return
}

// eventVisible is the one rule for who may see an event, shared by the live
// stream and the system-events history. It takes eventVisibleUsers user-ID arguments (eventVisibleArgs builds them) after
// the membership join's own: the private-chat membership check, the owner
// check, the removed-project and removed-chat checks (their removal events name
// the people they are for after their rows are gone), then for a
// chat between agents: its members who still have a footing in it see its events,
// except that a question's inbox changes stay with the asking project's owners
// and operators among them (a person's private chat keeps its questions private,
// dm_test), and anyone with a footing sees that one was created (so the list of
// chats to join updates). A project event is visible to project members, with private
// chats limited to their members (owners and operators also see recovery
// inbox changes). An event with no project (user, machine, session, and agent
// key changes) is visible only to the instance owner, the first user, except
// that the update-status notice is also visible to every active admin, and except
// the per-login session and password bookkeeping (the per-login session events, the bulk revocation behind a password change and the
// password change itself), which nobody streams.
//
// A person-scoped event (read_cursor_moved: that person's own read cursor
// moved) is also limited to the person its payload names, whoever else could
// see the room; the seventh user-ID argument is for that. The last one is for the gate on every event of a chat between agents (the final AND):
// an event that carries the room of such a chat is for the people who have a footing in that chat (the one rule, agentChatPeopleSQL), whatever its
// kind and whatever the clauses above say about its project, so a new kind is covered the day it is written. The final deny keeps
// question and approval inbox changes visible only to their eligible people.
const eventVisibleUsers = 18

// eventVisibleArgs is the user-ID arguments eventVisible takes, so no caller counts them by hand.
func eventVisibleArgs(userID string) []any {
	args := make([]any, eventVisibleUsers)
	for i := range args {
		args[i] = userID
	}
	return args
}

var eventVisible = `(((m.user_id IS NOT NULL AND (r.kind IS NULL OR (r.kind!='dm' AND (r.restricted=0 OR m.role IN ('owner','operator'))) OR EXISTS (SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL) OR (m.role IN ('owner','operator') AND e.kind IN ('inbox_item_created','inbox_item_updated','inbox_item_resolved') AND EXISTS (SELECT 1 FROM inbox_item i WHERE i.id=json_extract(e.payload_json,'$.inbox_item_id') AND (i.kind='recovery' OR (i.kind='approval' AND EXISTS (SELECT 1 FROM boundary_pending b WHERE b.inbox_id=i.id) AND m.role='owner'))))) OR (COALESCE(e.project_id,'')='' AND e.kind NOT IN ('auth_session_created','auth_session_revoked','user_password_rehashed','auth_sessions_revoked','user_password_changed') AND EXISTS (SELECT 1 FROM user viewer WHERE viewer.id=? AND (viewer.id=(SELECT id FROM user ORDER BY created_at,id LIMIT 1) OR (e.kind='update_status' AND viewer.admin=1 AND viewer.disabled_at IS NULL))))
	OR (e.kind='project_removed' AND e.project_id IS NULL AND EXISTS (SELECT 1 FROM json_each(e.payload_json,'$.user_ids') WHERE value=?))
	OR (e.kind='room_removed' AND e.project_id=` + agentDMProjectSQL + ` AND EXISTS (SELECT 1 FROM json_each(e.payload_json,'$.user_ids') WHERE value=?))
	OR (r.project_id=` + agentDMProjectSQL + ` AND e.kind IN ('inbox_item_created','inbox_item_updated','inbox_item_resolved') AND ` + agentDMEligibleSQL + ` AND ((EXISTS (SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL) AND NOT (EXISTS (SELECT 1 FROM inbox_item i WHERE i.id=json_extract(e.payload_json,'$.inbox_item_id') AND i.kind='question' AND NOT EXISTS (SELECT 1 FROM inbox_item i2 JOIN membership im ON im.project_id=i2.project_id AND im.user_id=? AND im.role IN ('owner','operator') WHERE i2.id=json_extract(e.payload_json,'$.inbox_item_id') AND i2.kind='question'))) AND NOT (EXISTS (SELECT 1 FROM inbox_item i4 WHERE i4.id=json_extract(e.payload_json,'$.inbox_item_id') AND i4.kind='approval' AND NOT EXISTS (SELECT 1 FROM inbox_item i5 JOIN membership im3 ON im3.project_id=i5.project_id AND im3.user_id=? AND im3.role='owner' WHERE i5.id=json_extract(e.payload_json,'$.inbox_item_id') AND i5.kind='approval')) OR (EXISTS (SELECT 1 FROM inbox_item i3 WHERE i3.id=json_extract(e.payload_json,'$.inbox_item_id') AND i3.kind='approval' AND EXISTS (SELECT 1 FROM boundary_pending b WHERE b.inbox_id=i3.id) AND EXISTS (SELECT 1 FROM membership im2 WHERE im2.project_id=i3.project_id AND im2.user_id=? AND im2.role='owner')))))))
	OR (r.project_id=` + agentDMProjectSQL + ` AND e.kind NOT IN ('inbox_item_created','inbox_item_updated','inbox_item_resolved') AND EXISTS (SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL))
	OR (r.project_id=` + agentDMProjectSQL + ` AND e.kind='room_created' AND ` + agentDMEligibleSQL + `)) AND (e.kind<>'read_cursor_moved' OR json_extract(e.payload_json,'$.user_id')=?)
	AND (r.id IS NULL OR r.project_id<>` + agentDMProjectSQL + ` OR ` + agentDMEligibleSQL + `)
	AND NOT (r.project_id=` + agentDMProjectSQL + ` AND e.kind IN ('inbox_item_created','inbox_item_updated','inbox_item_resolved') AND EXISTS (SELECT 1 FROM inbox_item i WHERE i.id=json_extract(e.payload_json,'$.inbox_item_id') AND i.kind IN ('question','approval')) AND NOT (
		(EXISTS (SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL) AND EXISTS (SELECT 1 FROM inbox_item i2 JOIN membership im ON im.project_id=i2.project_id AND im.user_id=? AND im.role IN ('owner','operator') WHERE i2.id=json_extract(e.payload_json,'$.inbox_item_id') AND i2.kind='question'))
		OR (EXISTS (SELECT 1 FROM room_member own WHERE own.room_id=r.id AND own.member_kind='user' AND own.member_id=? AND own.left_at IS NULL) AND EXISTS (SELECT 1 FROM inbox_item i3 JOIN membership im2 ON im2.project_id=i3.project_id AND im2.user_id=? AND im2.role='owner' WHERE i3.id=json_extract(e.payload_json,'$.inbox_item_id') AND i3.kind='approval'))
		OR (EXISTS (SELECT 1 FROM inbox_item i4 JOIN membership im3 ON im3.project_id=i4.project_id AND im3.user_id=? AND im3.role='owner' WHERE i4.id=json_extract(e.payload_json,'$.inbox_item_id') AND i4.kind='approval') AND EXISTS (SELECT 1 FROM inbox_item i6 WHERE i6.id=json_extract(e.payload_json,'$.inbox_item_id') AND EXISTS (SELECT 1 FROM boundary_pending b WHERE b.inbox_id=i6.id)))
	))))`

func (s *Store) EventsAfter(ctx context.Context, userID string, after, through int64) ([]Event, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.id,e.seq,e.kind,COALESCE(e.project_id,''),COALESCE(e.room_id,''),COALESCE(e.agent_id,''),COALESCE(e.turn_id,''),e.payload_json,e.created_at FROM event e LEFT JOIN membership m ON m.project_id=e.project_id AND m.user_id=? LEFT JOIN room r ON r.id=e.room_id WHERE e.seq>? AND e.seq<=? AND `+eventVisible+` ORDER BY e.seq`, append([]any{userID, after, through}, eventVisibleArgs(userID)...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.Seq, &e.Kind, &e.ProjectID, &e.RoomID, &e.AgentID, &e.TurnID, &e.PayloadJSON, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Store) EventsBatchAfter(ctx context.Context, userID string, after, through int64, limit int) ([]Event, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 5000 {
		return nil, errors.New("invalid event batch limit")
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT e.id,e.seq,e.kind,COALESCE(e.project_id,''),COALESCE(e.room_id,''),COALESCE(e.agent_id,''),COALESCE(e.turn_id,''),e.payload_json,e.created_at FROM event e LEFT JOIN membership m ON m.project_id=e.project_id AND m.user_id=? LEFT JOIN room r ON r.id=e.room_id WHERE e.seq>? AND e.seq<=? AND `+eventVisible+` ORDER BY e.seq LIMIT ?`, append(append([]any{userID, after, through}, eventVisibleArgs(userID)...), limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Event{}
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.Seq, &e.Kind, &e.ProjectID, &e.RoomID, &e.AgentID, &e.TurnID, &e.PayloadJSON, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// RoomUserLogins lists the human logins addressed by `@login` mentions in a
// room: its explicit user members plus, outside private chats, the rest of the
// project's humans. It is the same set server addressing resolves against.
func (s *Store) RoomUserLogins(ctx context.Context, roomID string) ([]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	users, err := roomUserRows(s.db.QueryContext, ctx, roomID)
	if err != nil {
		return nil, err
	}
	logins := make([]string, 0, len(users))
	for _, user := range users {
		logins = append(logins, user.login)
	}
	return logins, nil
}
