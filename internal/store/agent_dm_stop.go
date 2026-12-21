package store

import (
	"context"
	"database/sql"
)

// agentChatStopReason marks, in the payload of a chat's room_closed event, a chat archived because one of its agents stopped. Only such a
// chat is reopened when the agent is resumed; a chat a person or an agent archived by hand stays archived.
const agentChatStopReason = "agent_stopped"

const agentChatStoppedLine = "This chat was archived because an agent in it stopped. The history stays; it reopens when that agent is resumed."
const agentChatDMReopenedLine = "This chat reopened because an agent in it wrote with dm_agent."
const agentChatResumedLine = "This chat reopened because the agent in it was resumed."

// archiveStoppedAgentChats archives every open chat between agents that the stopped agent is in (people's chats with an agent are left alone:
// they are not in the agent-chat project). Each chat gets a system line saying why; the messages stay and the agent stays a member, so a
// resume can reopen the chat as it was.
func (tx *Tx) archiveStoppedAgentChats(agentID string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
		WHERE r.project_id=`+agentDMProjectSQL+` AND r.kind='dm' AND r.lifecycle='open' ORDER BY r.id`, agentID)
	if err != nil {
		return err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if _, err := tx.InsertMessage(Message{RoomID: id, AuthorKind: "system", AuthorID: "system", Body: agentChatStoppedLine}); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE room SET lifecycle='closed',closed_at=?,lifecycle_rev=lifecycle_rev+1 WHERE id=?`, timestamp(), id); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "room_closed", ProjectID: AgentDMProjectID, RoomID: id,
			PayloadJSON: payloadJSON(map[string]string{"room_id": id, "reason": agentChatStopReason, "agent_id": agentID})}); err != nil {
			return err
		}
		if err := tx.withdrawArchivedChatWork(id, agentID); err != nil {
			return err
		}
	}
	return nil
}

// withdrawArchivedChatWork clears what waits in a chat that has just been archived, so nothing stays pending in a closed room: the turns of
// either agent that were created for the chat but not yet handed to a machine are cancelled (their notes go back to queued and are read again
// when the chat reopens), and the open questions, approvals and usage cards of the chat are withdrawn, as are its open recovery and failed
// delivery items. A running turn, and a turn already handed to a machine, are left to finish.
func (tx *Tx) withdrawArchivedChatWork(roomID, agentID string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT t.id,t.agent_id FROM turn t WHERE t.room_id=? AND t.exec='pending' AND t.mode='normal'
		AND NOT EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind IN ('turn_dispatch_requested','recovery_decision')) ORDER BY t.id`, roomID)
	if err != nil {
		return err
	}
	type pending struct{ id, agent string }
	var turns []pending
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.agent); err != nil {
			rows.Close()
			return err
		}
		turns = append(turns, p)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, p := range turns {
		if _, err := tx.Exec(`UPDATE turn SET exec='killed',outcome='cancelled',settle='settled',ended_at=? WHERE id=?`, timestamp(), p.id); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='dispatched'`, p.id); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "turn_dispatch_cancelled", ProjectID: AgentDMProjectID, RoomID: roomID, AgentID: p.agent, TurnID: p.id,
			PayloadJSON: payloadJSON(map[string]string{"reason": "chat_archived"})}); err != nil {
			return err
		}
	}
	items, err := tx.tx.QueryContext(tx.ctx, `SELECT id,COALESCE(agent_id,'') FROM inbox_item WHERE room_id=? AND state='open' AND kind IN ('question','approval','usage_info','usage_limit') ORDER BY id`, roomID)
	if err != nil {
		return err
	}
	type card struct{ id, agent string }
	var cards []card
	for items.Next() {
		var c card
		if err := items.Scan(&c.id, &c.agent); err != nil {
			items.Close()
			return err
		}
		cards = append(cards, c)
	}
	err = items.Err()
	items.Close()
	if err != nil {
		return err
	}
	for _, c := range cards {
		if _, err := tx.Exec(`UPDATE inbox_item SET state='withdrawn',rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state='open'`, "system (chat archived)", timestamp(), c.id); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE boundary_pending SET state='withdrawn' WHERE inbox_id=? AND state='open'`, c.id); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: AgentDMProjectID, RoomID: roomID, AgentID: c.agent,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": c.id, "resolution": "withdrawn", "reason": "chat archived"})}); err != nil {
			return err
		}
	}
	return tx.settleRoomInbox(roomID)
}

// reopenResumedAgentChats reopens the chats between agents that were archived because an agent stopped, once the resumed agent and every other
// agent in the chat are live again.
func (tx *Tx) reopenResumedAgentChats(agentID string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT r.id FROM room r JOIN room_member m ON m.room_id=r.id AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL
		WHERE r.project_id=`+agentDMProjectSQL+` AND r.kind='dm' AND r.lifecycle='closed'
		AND COALESCE((SELECT json_extract(e.payload_json,'$.reason') FROM event e WHERE e.room_id=r.id AND e.kind IN ('room_closed','room_reopened') ORDER BY e.seq DESC LIMIT 1),'')=?
		AND NOT EXISTS (SELECT 1 FROM room_member om JOIN agent oa ON oa.id=om.member_id
			WHERE om.room_id=r.id AND om.member_kind='agent' AND om.left_at IS NULL AND (oa.desired='stopped' OR oa.revoked_at IS NOT NULL))
		ORDER BY r.id`, agentID, agentChatStopReason)
	if err != nil {
		return err
	}
	ids, err := scanIDs(rows)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := tx.reopenAgentChat(id, "agent_resumed", agentID, agentChatResumedLine); err != nil {
			return err
		}
	}
	return nil
}

// reopenAgentChat opens an archived chat between agents again, with a system line and a room_reopened event that names why.
func (tx *Tx) reopenAgentChat(roomID, reason, agentID, line string) error {
	if _, err := tx.Exec(`UPDATE room SET lifecycle='open',closed_at=NULL,lifecycle_rev=lifecycle_rev+1 WHERE id=?`, roomID); err != nil {
		return err
	}
	if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: line}); err != nil {
		return err
	}
	_, err := tx.AppendEvent(Event{Kind: "room_reopened", ProjectID: AgentDMProjectID, RoomID: roomID,
		PayloadJSON: payloadJSON(map[string]string{"room_id": roomID, "reason": reason, "agent_id": agentID})})
	if err != nil {
		return err
	}
	return tx.autoJoinChat(roomID)
}

func scanIDs(rows *sql.Rows) ([]string, error) {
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

// archiveStoppedAgentChatsMigration is the one-time cleanup of migration 153: it archives the open chats between agents in which an agent is
// already stopped, the way archiveStoppedAgentChats does for a stop made today (a system line, a room_closed event with the stop reason).
func archiveStoppedAgentChatsMigration(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,(SELECT a.id FROM room_member m JOIN agent a ON a.id=m.member_id WHERE m.room_id=r.id AND m.member_kind='agent'
			AND m.left_at IS NULL AND a.desired='stopped' ORDER BY a.id LIMIT 1) FROM room r
		WHERE r.project_id=`+agentDMProjectSQL+` AND r.kind='dm' AND r.lifecycle='open' AND EXISTS (SELECT 1 FROM room_member m JOIN agent a ON a.id=m.member_id
			WHERE m.room_id=r.id AND m.member_kind='agent' AND m.left_at IS NULL AND a.desired='stopped') ORDER BY r.id`)
	if err != nil {
		return err
	}
	type chat struct{ id, agent string }
	var chats []chat
	for rows.Next() {
		var c chat
		if err := rows.Scan(&c.id, &c.agent); err != nil {
			rows.Close()
			return err
		}
		chats = append(chats, c)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	seq := func() (int64, error) {
		var v int64
		err := tx.QueryRowContext(ctx, `UPDATE seq_counter SET value = value + 1 WHERE id = 1 RETURNING value`).Scan(&v)
		return v, err
	}
	for _, c := range chats {
		now := timestamp()
		messageSeq, err := seq()
		if err != nil {
			return err
		}
		messageID, err := newID("msg")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO message(id,seq,room_id,author_kind,author_id,body,targets_json,created_at,needs_attention,author_harness,author_model)
			VALUES (?,?,?,'system','system',?,'[]',?,0,'','')`, messageID, messageSeq, c.id, agentChatStoppedLine, now); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room SET lifecycle='closed',closed_at=?,lifecycle_rev=lifecycle_rev+1 WHERE id=?`, now, c.id); err != nil {
			return err
		}
		eventSeq, err := seq()
		if err != nil {
			return err
		}
		eventID, err := newID("evt")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO event(id,seq,kind,project_id,room_id,agent_id,payload_json,created_at) VALUES (?,?,'room_closed',?,?,?,?,?)`,
			eventID, eventSeq, AgentDMProjectID, c.id, c.agent, payloadJSON(map[string]string{"room_id": c.id, "reason": agentChatStopReason, "agent_id": c.agent}), now); err != nil {
			return err
		}
		compat := &Tx{tx: tx, ctx: ctx, omitRawHash: true}
		if err := compat.withdrawArchivedChatWork(c.id, c.agent); err != nil {
			return err
		}
	}
	return nil
}
