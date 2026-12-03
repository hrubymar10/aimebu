package store

// chatUse is what a person wants to do with a chat between agents (a room of the agent-chat project, AgentDMProjectID).
type chatUse int

const (
	chatRead   chatUse = iota // see it, be offered it, join it, receive its events
	chatWrite                 // post in it, archive or reopen it
	chatRemove                // delete it
	chatItems                 // be told of an Inbox item raised in it (user is then a column, the person's membership of the item's project decides the rest)
)

// agentChatPeopleSQL is THE rule for who has a footing in a chat between agents, for each use of it. Every reader and every room event of such a
// chat asks it, so a future reader cannot forget a part of the rule: the visibility checks (UserRoomAccess, the event feed's eventVisible, the
// offers and the join), the write and the removal checks, and the audience a removal event is addressed to (agentChatAudience) are all built from
// this one function, through agentDMEligibleSQL, agentDMWriterSQL, dmRemovalAllowed and RemoveRoom. Nothing else in the tree repeats the rule.
//
// user is an SQL expression for the person (a placeholder or a column) and the room is aliased r. The instance owner (the first account) has a
// footing in every chat. Anybody else has one when they belong to the project of at least one agent still in the chat: at any role to read, as
// owner or operator to write, as owner (or global administrator) to remove. A bug-report chat (a key that starts with bugChatKeyPrefix,
// whoever its recipient is) is the exception: no project membership gives a footing in it, so only the instance owner has one, and it is
// neither offered nor joinable nor readable by, nor addressed to, anybody else.
func agentChatPeopleSQL(user string, use chatUse) string {
	if use == chatItems {
		// An Inbox item reaches the people of the asking agent's project through their own roles; a bug-report chat is the exception again.
		// user is an SQL expression that may be NULL (the LEFT JOIN of inboxFromSQL leaves member NULL for the instance owner when it
		// belongs to none of the item's project), so the owner clause reads the caller's own user id, not the joined column: the chat of a
		// bug report admits the instance owner alone, whoever the join produced (F007).
		return `(COALESCE(r.dm_key,'') NOT LIKE '` + bugChatKeyPrefix + `%' OR COALESCE(` + user + `,` + firstUserSQL + `)=` + firstUserSQL + `)`
	}
	role := ""
	switch use {
	case chatWrite:
		role = ` AND mb.role IN ('owner','operator')`
	case chatRemove:
		role = ` AND (mb.role='owner' OR ux.admin=1)`
	}
	return `EXISTS (SELECT 1 FROM user ux WHERE ux.id=` + user + ` AND ux.disabled_at IS NULL AND (ux.id=` + firstUserSQL + `
	OR COALESCE(r.dm_key,'') NOT LIKE '` + bugChatKeyPrefix + `%' AND EXISTS (SELECT 1 FROM room_member am JOIN agent ag ON ag.id=am.member_id JOIN membership mb ON mb.project_id=ag.project_id AND mb.user_id=ux.id` + role + `
		WHERE am.room_id=r.id AND am.member_kind='agent' AND am.left_at IS NULL)))`
}

// agentChatAudience lists the people a room event of a chat between agents is addressed to: exactly those who have a footing in it
// (agentChatPeopleSQL, chatRead). The event of its removal carries this list, so nobody else learns that the chat existed, nor who else did.
func (tx *Tx) agentChatAudience(roomID string) ([]string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT u.id FROM user u JOIN room r ON r.id=? WHERE `+agentChatPeopleSQL("u.id", chatRead)+` ORDER BY u.id`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var audience []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		audience = append(audience, id)
	}
	return audience, rows.Err()
}
