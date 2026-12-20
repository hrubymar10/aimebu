package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// NotePersonAgentChange records a person's successful switch or resume in
// the agent's room and tells the active coordinators. A one-minute dispatch
// delay lets rapid changes to the same agent share one coordinator note.
func (tx *Tx) NotePersonAgentChange(agentID, actorID, action, before, after, roomID string) error {
	var projectID, login string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, agentID).Scan(&projectID); err != nil {
		return err
	}
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT login FROM user WHERE id=?`, actorID).Scan(&login); err != nil {
		return err
	}
	line := fmt.Sprintf("%s %s @%s from %s to %s", login, action, agentID, before, after)
	if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: line, OnlyTargets: []string{}}); err != nil {
		return err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id
		WHERE a.project_id=? AND a.id<>? AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL
		AND r.cap_is_lead=1 ORDER BY a.id`, projectID, agentID)
	if err != nil {
		return err
	}
	var recipients []string
	seen := map[string]bool{}
	for rows.Next() {
		var recipient string
		if err := rows.Scan(&recipient); err != nil {
			rows.Close()
			return err
		}
		recipients = append(recipients, recipient)
		seen[recipient] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	owner, err := ownerOfAgent(tx.ctx, tx.tx, agentID)
	if err != nil {
		return err
	}
	var ownerDispatcher bool
	if owner != "" && owner != agentID && !seen[owner] {
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.id=? AND a.project_id=? AND r.role_key='dispatcher' AND a.desired='active'
			AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost'))`, owner, projectID).Scan(&ownerDispatcher); err != nil {
			return err
		}
	}
	if ownerDispatcher {
		recipients = append(recipients, owner)
		seen[owner] = true
	} else {
		sole, err := tx.soleHealthyDispatcher(projectID)
		if err != nil {
			return err
		}
		if sole != "" && sole != agentID && !seen[sole] {
			recipients = append(recipients, sole)
		}
	}
	for _, recipient := range recipients {
		noticeRoom, err := tx.idleNoticeRoom(projectID, roomID, recipient)
		if err != nil || noticeRoom == "" {
			if err != nil {
				return err
			}
			continue
		}
		var open bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, noticeRoom).Scan(&open); err != nil {
			return err
		}
		if !open {
			continue
		}
		var messageID, oldBody string
		cutoff := time.Now().UTC().Add(-time.Minute).Format(timestampLayout)
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT m.id,m.body FROM note n JOIN message m ON m.id=n.message_id
			WHERE n.agent_id=? AND n.wake_reason='agent_changed' AND m.created_at>=? AND instr(m.body,?)>0
			ORDER BY m.created_at DESC,m.id DESC LIMIT 1`, recipient, cutoff, "Changes to agent @"+agentID+":").Scan(&messageID, &oldBody)
		if errors.Is(err, sql.ErrNoRows) {
			message, err := tx.InsertMessage(Message{RoomID: noticeRoom, AuthorKind: "system", AuthorID: "system",
				Body: "Changes to agent @" + agentID + ":\n" + line, OnlyTargets: []string{}})
			if err != nil {
				return err
			}
			if _, err := tx.InsertNote(Note{AgentID: recipient, MessageID: message.ID, RoomID: noticeRoom, WakeReason: "agent_changed"}); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			if _, err := tx.Exec(`UPDATE message SET body=? WHERE id=?`, oldBody+"\n"+line, messageID); err != nil {
				return err
			}
		}
	}
	return nil
}
