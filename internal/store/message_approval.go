package store

import (
	"context"
	"database/sql"
	"errors"
)

// SetMessageApproval changes the grant on a person's existing message. A
// revoked grant cannot be restored: renewal needs a new person message.
func (s *Store) SetMessageApproval(ctx context.Context, messageID, actorID string, revoke bool) (Message, error) {
	var result Message
	err := s.Tx(ctx, func(tx *Tx) error {
		var authorKind, authorID, projectID, roomID, scope string
		var revoked sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT m.author_kind,m.author_id,r.project_id,r.id,m.approval_scope,m.approval_revoked_at
			FROM message m JOIN room r ON r.id=m.room_id WHERE m.id=?`, messageID).
			Scan(&authorKind, &authorID, &projectID, &roomID, &scope, &revoked); err != nil {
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
		result.ID, result.RoomID = messageID, roomID
		kind := "message_approval_standing"
		if revoke {
			kind = "message_approval_revoked"
		}
		_, err := tx.AppendEvent(Event{Kind: kind, ProjectID: projectID, RoomID: roomID,
			PayloadJSON: payloadJSON(map[string]string{"message_id": messageID, "actor_id": actorID})})
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, sql.ErrNoRows
	}
	return result, err
}
