package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var ErrInvalidAskReason = errors.New("ask withdrawal reason must be 1–500 characters")
var ErrAlreadySuperseded = errors.New("ask is already superseded")
var ErrAmbiguousNo = errors.New("message number matches more than one open item")

// WithdrawAgentAsk closes an open question or approval written by the caller:
// an explicit ask, or the caller's own attention card (a needs_attention card
// with no ask object). The state, room notice and Inbox event commit together.
func (s *Store) WithdrawAgentAsk(ctx context.Context, itemID, agentID, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 500 {
		return ErrInvalidAskReason
	}
	return s.Tx(ctx, func(tx *Tx) error {
		return tx.withdrawAgentAsk(tx.ctx, itemID, agentID, reason)
	})
}

// WithdrawAgentAskByNo closes the caller's open question or approval item by
// its card message's number. The number is matched only against the caller's
// own open items, so no other agent's card can be reached by number.
func (s *Store) WithdrawAgentAskByNo(ctx context.Context, no int64, agentID, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 500 {
		return ErrInvalidAskReason
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var itemID string
		var count int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM inbox_item i JOIN message m ON m.id=i.message_id
			WHERE i.requester_kind='agent' AND i.requester_id=? AND i.kind IN ('question','approval')
			AND m.no=? AND m.author_kind='agent' AND m.author_id=?`, agentID, no, agentID).Scan(&count); err != nil {
			return err
		}
		if count > 1 {
			// Message numbers are unique per server and a card message has one item, so this cannot normally occur; it stays a defensive
			// refusal so a future shape cannot withdraw an unintended item.
			return ErrAmbiguousNo
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT i.id FROM inbox_item i JOIN message m ON m.id=i.message_id
			WHERE i.requester_kind='agent' AND i.requester_id=? AND i.kind IN ('question','approval')
			AND m.no=? AND m.author_kind='agent' AND m.author_id=?`, agentID, no, agentID).Scan(&itemID); err != nil {
			return err
		}
		return tx.withdrawAgentAsk(tx.ctx, itemID, agentID, reason)
	})
}

func (tx *Tx) withdrawAgentAsk(ctx context.Context, itemID, agentID, reason string) error {
	var projectID, roomID, requesterKind, requesterID, kind, state string
	var messageID sql.NullString
	var rev int
	err := tx.tx.QueryRowContext(ctx, `SELECT i.project_id,i.room_id,i.requester_kind,i.requester_id,i.kind,i.state,i.rev,i.message_id
		FROM inbox_item i WHERE i.id=?`, itemID).
		Scan(&projectID, &roomID, &requesterKind, &requesterID, &kind, &state, &rev, &messageID)
	if err != nil {
		return err
	}
	// Check authorship before the state so another agent cannot inspect the ask's lifecycle. A card without an ask object (an attention
	// card) belongs to its author as much as an explicit ask does.
	if requesterKind != "agent" || requesterID != agentID || kind != "question" && kind != "approval" || !messageID.Valid {
		return ErrForbidden
	}
	if state == "resolved" {
		return ErrAlreadyResolved
	}
	if state == "superseded" {
		return ErrAlreadySuperseded
	}
	if state != "open" {
		return ErrAlreadyWithdrawn
	}
	// The withdraw clears the manager deadline in the same close (supersedeAskItem in inbox_supersede.go does the same for a
	// supersession, the Inbox dismiss in inbox_dismiss.go for a dismissal): a routed ask its author withdrew waits for
	// nobody, and the manager's later answer_ask refuses it as withdrawn as before.
	result, err := tx.Exec(`UPDATE inbox_item SET state='withdrawn',lead_due_at=NULL,rev=rev+1,resolved_by=?,resolved_at=?,
		options_json=json_set(COALESCE(options_json,'{}'),'$.withdraw_reason',?)
		WHERE id=? AND state='open' AND rev=?`, agentID, timestamp(), reason, itemID, rev)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return ErrAlreadyWithdrawn
	}
	var slug string
	if err := tx.tx.QueryRowContext(ctx, `SELECT slug FROM agent WHERE id=?`, agentID).Scan(&slug); err != nil {
		return err
	}
	if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
		Body: fmt.Sprintf("@%s withdrew a question", slug), OnlyTargets: []string{}}); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "resolution": "withdrawn", "reason": reason})})
	return err
}
