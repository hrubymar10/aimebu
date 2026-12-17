package store

import (
	"context"
	"database/sql"
	"errors"
)

// recoveryItemRef is the open recovery item that determines an agent's recovery state: a people-actionable item (lead_due_at
// cleared) wins over manager-owned items, then the oldest item wins.
type recoveryItemRef struct {
	ID          string
	People      bool
	ManagerID   string
	ManagerSlug string
}

const recoveryItemOrderSQL = `(i.lead_due_at IS NULL) DESC,i.created_at,i.id`

func scanRecoveryItemRef(scan func(dest ...any) error) (recoveryItemRef, error) {
	var ref recoveryItemRef
	var people bool
	var managerID, managerSlug sql.NullString
	if err := scan(&ref.ID, &people, &managerID, &managerSlug); err != nil {
		return recoveryItemRef{}, err
	}
	ref.People = people
	ref.ManagerID = managerID.String
	ref.ManagerSlug = managerSlug.String
	return ref, nil
}

func applyRecoveryRef(card *AgentCard, ref recoveryItemRef, found bool) {
	card.RecoveryState = ""
	card.RecoveryInboxID = ""
	card.RecoveryManagerID = ""
	card.RecoveryManagerSlug = ""
	if found {
		if ref.People {
			card.RecoveryState = "people"
			card.RecoveryInboxID = ref.ID
		} else if ref.ManagerID != "" {
			card.RecoveryState = "manager"
			card.RecoveryManagerID = ref.ManagerID
			card.RecoveryManagerSlug = ref.ManagerSlug
		}
	}
	if card.RecoveryState == "" && card.RecoveryBlock {
		card.RecoveryState = "orphaned"
	}
}

func (s *Store) attachRecovery(ctx context.Context, card *AgentCard) error {
	ref, found, err := s.recoveryItemRef(ctx, card.ID)
	if err != nil {
		return err
	}
	applyRecoveryRef(card, ref, found)
	return nil
}

func (s *Store) recoveryItemRef(ctx context.Context, agentID string) (recoveryItemRef, bool, error) {
	ref, err := scanRecoveryItemRef(s.readDB.QueryRowContext(ctx, `SELECT i.id,i.lead_due_at IS NULL,COALESCE(i.recovery_lead_id,''),COALESCE(m.slug,'')
		FROM inbox_item i LEFT JOIN agent m ON m.id=i.recovery_lead_id
		WHERE i.agent_id=? AND i.kind='recovery' AND i.state='open' ORDER BY `+recoveryItemOrderSQL+` LIMIT 1`, agentID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return recoveryItemRef{}, false, nil
	}
	if err != nil {
		return recoveryItemRef{}, false, err
	}
	return ref, true, nil
}

func (tx *Tx) attachRecovery(card *AgentCard) error {
	ref, err := scanRecoveryItemRef(tx.tx.QueryRowContext(tx.ctx, `SELECT i.id,i.lead_due_at IS NULL,COALESCE(i.recovery_lead_id,''),COALESCE(m.slug,'')
		FROM inbox_item i LEFT JOIN agent m ON m.id=i.recovery_lead_id
		WHERE i.agent_id=? AND i.kind='recovery' AND i.state='open' ORDER BY `+recoveryItemOrderSQL+` LIMIT 1`, card.ID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		applyRecoveryRef(card, recoveryItemRef{}, false)
		return nil
	}
	if err != nil {
		return err
	}
	applyRecoveryRef(card, ref, true)
	return nil
}

func healthFlagForInbox(code, itemID string, people bool, managerID, managerSlug string) HealthFlag {
	flag := HealthFlag{Code: code}
	if people {
		flag.Owner = "people"
		flag.InboxID = itemID
	} else {
		flag.Owner = "manager"
		flag.ManagerID = managerID
		flag.ManagerSlug = managerSlug
	}
	return flag
}

func emptyOrphanFlag(blocked, hasRecovery bool) []HealthFlag {
	if blocked && !hasRecovery {
		return []HealthFlag{{Code: "recovery_orphaned"}}
	}
	return nil
}
