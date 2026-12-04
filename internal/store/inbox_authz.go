package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// AuthorizeInboxDecision says whether the person may answer an Inbox item at all. It reads the item's kind, project,
// requester and lead hand-off and the person's standing, and nothing else: the item's state and revision stay unread
// until an authorized caller's decision reads them, so a refused caller learns neither whether the item is open nor at
// which revision, and no boundary item's worktree lock is taken on their behalf (the decide route takes that lock only
// after this check). A missing item is sql.ErrNoRows, which the decide route answers as its not-found; a refusal is
// ErrForbidden for a member of the item's project and ErrMissingItem (the bare not-found) for anyone else, so
// existence is not probeable from outside.
func (s *Store) AuthorizeInboxDecision(ctx context.Context, itemID, userID string) error {
	if err := s.checkTxReentry(ctx); err != nil {
		return err
	}
	var kind string
	var projectID, requesterKind, requester, leadDue sql.NullString
	err := s.db.QueryRowContext(ctx, `SELECT kind,project_id,requester_kind,requester_id,lead_due_at FROM inbox_item WHERE id=?`, itemID).
		Scan(&kind, &projectID, &requesterKind, &requester, &leadDue)
	if err != nil {
		return err
	}
	err = s.Tx(ctx, func(tx *Tx) error {
		switch {
		case kind == "approval" && requesterKind.Valid && requesterKind.String == "system" && strings.HasPrefix(requester.String, noteApprovalPrefix):
			// A note approval is decided by the installation owner or an admin, the rule its decision applies.
			level, err := tx.privilege(userID)
			if err != nil {
				return err
			}
			var owner bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM global_memory g WHERE g.id=? AND g.scope='user_profile' AND g.scope_key=?)`, strings.TrimPrefix(requester.String, noteApprovalPrefix), userID).Scan(&owner); err != nil {
				return err
			}
			if level < privAdmin && !owner {
				return tx.inboxDecisionRefusal(projectID.String, userID)
			}
		case kind == "approval":
			// The other approval kind is a boundary admission, decided by the project's owner; an approval that is
			// neither of the two is nobody's to decide.
			var boundary bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM boundary_pending WHERE inbox_id=?)`, itemID).Scan(&boundary); err != nil {
				return err
			}
			if !boundary {
				return tx.inboxDecisionRefusal(projectID.String, userID)
			}
			var role string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT role FROM membership WHERE project_id=? AND user_id=?`, projectID.String, userID).Scan(&role); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return tx.inboxDecisionRefusal(projectID.String, userID)
				}
				return err
			}
			if role != "owner" {
				return tx.inboxDecisionRefusal(projectID.String, userID)
			}
		case kind == "pool_change":
			if err := tx.poolChangeDecider(projectID.String, userID); err != nil {
				if errors.Is(err, ErrForbidden) {
					return tx.inboxDecisionRefusal(projectID.String, userID)
				}
				return err
			}
		case kind == "usage_limit" || kind == "usage_info":
			if err := tx.roomLifecyclePermission(projectID.String, userID); err != nil {
				if errors.Is(err, ErrForbidden) {
					return tx.inboxDecisionRefusal(projectID.String, userID)
				}
				return err
			}
		case kind == "recovery" || kind == "delivery_failed":
			// A person decides a recovery when they are an owner or operator of the item's project and the item is not
			// in a lead's hands (the rule decideRecoveryActor applies).
			var role sql.NullString
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT role FROM membership WHERE project_id=? AND user_id=?`, projectID.String, userID).Scan(&role); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return tx.inboxDecisionRefusal(projectID.String, userID)
				}
				return err
			}
			if !role.Valid || role.String != "owner" && role.String != "operator" || leadDue.Valid {
				return tx.inboxDecisionRefusal(projectID.String, userID)
			}
		default:
			return tx.inboxDecisionRefusal(projectID.String, userID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return nil
}

// inboxDecisionRefusal shapes the refusal of a caller who may not decide an Inbox item: a member of the item's project
// keeps the member's forbidden, anyone outside it gets the bare missing-item error, the same answer a missing item
// gets, so the item's existence is not probeable from outside.
func (tx *Tx) inboxDecisionRefusal(projectID, userID string) error {
	var member bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM membership WHERE project_id=? AND user_id=?)`, projectID, userID).Scan(&member); err != nil {
		return err
	}
	if member {
		return ErrForbidden
	}
	return ErrMissingItem
}
