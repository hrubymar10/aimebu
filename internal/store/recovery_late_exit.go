package store

import (
	"context"
	"database/sql"
	"errors"
)

// turnRecoveryResolved says this turn's own recovery was already decided or its
// old process positively confirmed gone. A later process report for it is
// evidence only (see RecordProcessInfo and recordRecoveryQuiescence).
func (tx *Tx) turnRecoveryResolved(turnID string) (bool, error) {
	var resolved bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind IN ('recovery_override','recovery_quiescent','recovery_overlap_override'))`, turnID).Scan(&resolved)
	return resolved, err
}

// RepairOrphanedRecoveryBlocks clears recovery blocks that no hold needs: a
// resolved recovery origin left a block from a late exit after its continuation
// finished or was abandoned, with no pending/running turn, unresolved lost
// turn, open recovery item, or provider-limit hold behind it. It is idempotent
// and touches only recovery_block, never desired or observed.
func (s *Store) RepairOrphanedRecoveryBlocks(ctx context.Context) (int, error) {
	var repaired int
	err := s.Tx(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id FROM agent
			WHERE recovery_block=1 AND NOT `+legitimateRecoveryHoldSQL("agent.id"))
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		for _, id := range ids {
			result, err := tx.Exec(`UPDATE agent SET recovery_block=0 WHERE id=? AND recovery_block=1`, id)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			repaired += int(n)
		}
		return nil
	})
	return repaired, err
}

// ClearOrphanedRecoveryBlock lets a person clear a recovery block that no hold needs. The access check comes before any recovery
// state is read, and an unknown agent id answers the same refusal as one the caller may not manage. Clearing an unblocked agent is
// a no-op. A block an active hold still needs is refused with ErrInvalidTransition, and only recovery_block is ever changed.
func (s *Store) ClearOrphanedRecoveryBlock(ctx context.Context, agentID, actorID string) error {
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, agentID).Scan(&projectID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		}
		if err != nil {
			return err
		}
		allowed, err := userReaches(tx.ctx, tx.tx, actorID, projectID)
		if err != nil {
			return err
		}
		if !allowed {
			return ErrForbidden
		}
		var blocked, held bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT recovery_block,`+legitimateRecoveryHoldSQL("agent.id")+` FROM agent WHERE id=?`, agentID).Scan(&blocked, &held); err != nil {
			return err
		}
		if !blocked {
			return nil
		}
		if held {
			return ErrInvalidTransition
		}
		_, err = tx.Exec(`UPDATE agent SET recovery_block=0 WHERE id=? AND recovery_block=1`, agentID)
		return err
	})
}
