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
	CreatedAt   string
}

const recoveryItemOrderSQL = `(i.lead_due_at IS NULL) DESC,i.created_at,i.id`

// recoveryItemOrderFor is recoveryItemOrderSQL for a query whose Inbox item alias is not i: people-actionable items (lead_due_at
// cleared) first, then the oldest item, then its ID, bytewise like SQLite's BINARY ordering.
func recoveryItemOrderFor(alias string) string {
	return `(` + alias + `.lead_due_at IS NULL) DESC,` + alias + `.created_at,` + alias + `.id`
}

// legitimateRecoveryHoldSQL is the single test for a block an active hold still needs: an open recovery or delivery_failed item,
// a pending or running turn (normal, diagnostic or continuation), an unresolved lost turn with no recovery decision or quiescence
// event, or a provider-limit hold.
func legitimateRecoveryHoldSQL(agentID string) string {
	return `(EXISTS(SELECT 1 FROM inbox_item hold_item WHERE hold_item.agent_id=` + agentID + ` AND hold_item.state='open' AND hold_item.kind IN ('recovery','delivery_failed'))
		OR EXISTS(SELECT 1 FROM turn hold_turn WHERE hold_turn.agent_id=` + agentID + ` AND hold_turn.exec IN ('pending','running'))
		OR EXISTS(SELECT 1 FROM turn lost_turn WHERE lost_turn.agent_id=` + agentID + ` AND lost_turn.exec='lost'
			AND NOT EXISTS(SELECT 1 FROM event lost_event WHERE lost_event.turn_id=lost_turn.id
				AND lost_event.kind IN ('recovery_override','recovery_quiescent','recovery_overlap_override')))
		OR EXISTS(SELECT 1 FROM provider_limit hold_limit WHERE hold_limit.agent_id=` + agentID + `))`
}

func recoveryCardStateQuery() string {
	return `SELECT COALESCE(item.id,''),COALESCE(item.lead_due_at IS NULL,0),COALESCE(item.recovery_lead_id,''),COALESCE(m.slug,''),` + legitimateRecoveryHoldSQL("a.id") + `
		FROM agent a
		LEFT JOIN inbox_item item ON item.id=(SELECT i.id FROM inbox_item i WHERE i.agent_id=a.id AND i.state='open' AND i.kind IN ('recovery','delivery_failed') ORDER BY ` + recoveryItemOrderSQL + ` LIMIT 1)
		LEFT JOIN agent m ON m.id=item.recovery_lead_id
		WHERE a.id=?`
}

func scanRecoveryCardState(scan func(dest ...any) error) (recoveryItemRef, bool, bool, error) {
	var ref recoveryItemRef
	var id, managerID, managerSlug string
	var people, held bool
	if err := scan(&id, &people, &managerID, &managerSlug, &held); err != nil {
		return recoveryItemRef{}, false, false, err
	}
	if id == "" {
		return recoveryItemRef{}, false, held, nil
	}
	ref = recoveryItemRef{ID: id, People: people, ManagerID: managerID, ManagerSlug: managerSlug}
	return ref, true, held, nil
}

func mergeRecoveryItemRefs(held, recovery recoveryItemRef) recoveryItemRef {
	if held.ID == "" {
		return recovery
	}
	if recovery.ID == "" {
		return held
	}
	if held.People != recovery.People {
		if held.People {
			return held
		}
		return recovery
	}
	if held.CreatedAt != recovery.CreatedAt {
		if held.CreatedAt < recovery.CreatedAt {
			return held
		}
		return recovery
	}
	if held.ID <= recovery.ID {
		return held
	}
	return recovery
}

func applyRecoveryRef(card *AgentCard, ref recoveryItemRef, found, held bool) {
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
	if card.RecoveryState == "" && card.RecoveryBlock && !held {
		card.RecoveryState = "orphaned"
	}
}

func (s *Store) attachRecovery(ctx context.Context, card *AgentCard) error {
	ref, found, held, err := s.recoveryItemRef(ctx, card.ID)
	if err != nil {
		return err
	}
	applyRecoveryRef(card, ref, found, held)
	return nil
}

func (s *Store) recoveryItemRef(ctx context.Context, agentID string) (recoveryItemRef, bool, bool, error) {
	ref, found, held, err := scanRecoveryCardState(s.readDB.QueryRowContext(ctx, recoveryCardStateQuery(), agentID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return recoveryItemRef{}, false, false, nil
	}
	if err != nil {
		return recoveryItemRef{}, false, false, err
	}
	return ref, found, held, nil
}

func (tx *Tx) attachRecovery(card *AgentCard) error {
	ref, found, held, err := scanRecoveryCardState(tx.tx.QueryRowContext(tx.ctx, recoveryCardStateQuery(), card.ID).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		applyRecoveryRef(card, recoveryItemRef{}, false, false)
		return nil
	}
	if err != nil {
		return err
	}
	applyRecoveryRef(card, ref, found, held)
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

func emptyOrphanFlag(blocked, held bool) []HealthFlag {
	if blocked && !held {
		return []HealthFlag{{Code: "recovery_orphaned"}}
	}
	return nil
}
