package store

import "context"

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
			WHERE recovery_block=1
			AND EXISTS(SELECT 1 FROM event e JOIN turn t ON t.id=e.turn_id
				WHERE t.agent_id=agent.id AND e.kind IN ('recovery_override','recovery_quiescent','recovery_overlap_override'))
			AND NOT EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=agent.id AND t.exec IN ('pending','running'))
			AND NOT EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=agent.id AND t.exec='lost'
				AND NOT EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind IN ('recovery_override','recovery_quiescent','recovery_overlap_override')))
			AND NOT EXISTS(SELECT 1 FROM provider_limit p WHERE p.agent_id=agent.id)
			AND NOT EXISTS(SELECT 1 FROM inbox_item i WHERE i.agent_id=agent.id AND i.kind='recovery' AND i.state='open'
				AND NOT (COALESCE(json_extract(i.options_json,'$.phase'),'')='quiescence_wait' AND i.turn_id IS NOT NULL
					AND EXISTS(SELECT 1 FROM event e WHERE e.turn_id=i.turn_id AND e.kind IN ('recovery_override','recovery_overlap_override'))))`)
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
