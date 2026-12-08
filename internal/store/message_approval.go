package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
)

// SetMessageApproval changes the grant on a person's existing message. A
// revoked grant cannot be restored: renewal needs a new person message. A
// successful change also posts one system confirmation in the message's room,
// in the same transaction, which wakes the agents the message mentions or
// replies to — the room's lead when it names neither — so a waiting agent
// learns the grant is saved. A repeated grant is a no-op that posts nothing.
func (s *Store) SetMessageApproval(ctx context.Context, messageID, actorID string, revoke bool) (Message, error) {
	var result Message
	err := s.Tx(ctx, func(tx *Tx) error {
		var authorKind, authorID, projectID, roomID, scope, body, replyTo string
		var revoked sql.NullString
		var no int64
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT m.author_kind,m.author_id,r.project_id,r.id,m.approval_scope,m.approval_revoked_at,m.body,COALESCE(m.reply_to,''),m.no
			FROM message m JOIN room r ON r.id=m.room_id WHERE m.id=?`, messageID).
			Scan(&authorKind, &authorID, &projectID, &roomID, &scope, &revoked, &body, &replyTo, &no); err != nil {
			return err
		}
		if authorKind != "user" {
			return ErrForbidden
		}
		if actorID != authorID {
			// Only the author may widen an approval. A project owner may stop
			// another author's standing approval, but cannot create one.
			if !revoke {
				return ErrForbidden
			}
			var owner bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM membership WHERE project_id=? AND user_id=? AND role='owner')`, projectID, actorID).Scan(&owner); err != nil {
				return err
			}
			if !owner {
				return ErrForbidden
			}
		}
		if revoked.Valid || revoke && scope != "standing" {
			return ErrInvalidTransition
		}
		result.ID, result.RoomID = messageID, roomID
		if !revoke && scope == "standing" {
			// Already standing: the grant changes nothing, so it posts
			// neither the event nor the confirmation again.
			result.ApprovalScope = "standing"
			return nil
		}
		if revoke {
			result.ApprovalScope = "standing"
			result.ApprovalRevokedAt = timestamp()
			if _, err := tx.Exec(`UPDATE message SET approval_revoked_at=? WHERE id=?`, result.ApprovalRevokedAt, messageID); err != nil {
				return err
			}
		} else {
			result.ApprovalScope = "standing"
			if _, err := tx.Exec(`UPDATE message SET approval_scope='standing' WHERE id=?`, messageID); err != nil {
				return err
			}
		}
		kind := "message_approval_standing"
		if revoke {
			kind = "message_approval_revoked"
		}
		if _, err := tx.AppendEvent(Event{Kind: kind, ProjectID: projectID, RoomID: roomID,
			PayloadJSON: payloadJSON(map[string]string{"message_id": messageID, "actor_id": actorID})}); err != nil {
			return err
		}
		return tx.postApprovalConfirmation(roomID, projectID, actorID, no, body, replyTo, revoke)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, sql.ErrNoRows
	}
	return result, err
}

// postApprovalConfirmation posts the system message that tells the room a
// grant was saved or revoked, and queues its wakes, both inside the grant's
// own transaction.
func (tx *Tx) postApprovalConfirmation(roomID, projectID, actorID string, no int64, body, replyTo string, revoke bool) error {
	var login string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT login FROM user WHERE id=?`, actorID).Scan(&login); err != nil {
		return err
	}
	text := fmt.Sprintf("%s made #%d a standing approval", login, no)
	if revoke {
		text = fmt.Sprintf("%s revoked the standing approval on #%d", login, no)
	}
	targets, err := tx.approvalWakeTargets(roomID, projectID, body, replyTo)
	if err != nil {
		return err
	}
	_, err = tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: text, OnlyTargets: targets})
	return err
}

// approvalWakeTargets names the agents the confirmation wakes: the live
// agents the approval message mentions or replies to, or the room's lead
// when the message names neither.
func (tx *Tx) approvalWakeTargets(roomID, projectID, body, replyTo string) ([]string, error) {
	members, err := tx.roomRecipients(roomID)
	if err != nil {
		return nil, err
	}
	var projectName string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT name FROM project WHERE id=?`, projectID).Scan(&projectName); err != nil {
		return nil, err
	}
	live := map[string]bool{}
	leads := []string{}
	for _, member := range members {
		if member.kind != "agent" || member.revoked {
			continue
		}
		live[member.id] = true
		if member.lead {
			leads = append(leads, member.id)
		}
	}
	targets := map[string]bool{}
	for id := range resolveMentions(body, "system", members, projectID, projectName, nil) {
		if live[id] {
			targets[id] = true
		}
	}
	if replyTo != "" {
		var kind, author string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT author_kind,author_id FROM message WHERE id=? AND room_id=?`, replyTo, roomID).Scan(&kind, &author)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		if err == nil && kind == "agent" && live[author] {
			targets[author] = true
		}
	}
	if len(targets) == 0 {
		for _, id := range leads {
			targets[id] = true
		}
	}
	ids := make([]string, 0, len(targets))
	for id := range targets {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids, nil
}
