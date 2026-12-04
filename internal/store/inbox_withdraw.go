package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

var ErrInvalidAskReason = errors.New("ask withdrawal reason must be 1–500 characters")
var ErrAlreadySuperseded = errors.New("ask is already superseded")

// WithdrawAgentAsk closes only an explicit, open ask written by the caller.
// The state, room notice and Inbox event commit together.
func (s *Store) WithdrawAgentAsk(ctx context.Context, itemID, agentID, reason string) error {
	reason = strings.TrimSpace(reason)
	if reason == "" || utf8.RuneCountInString(reason) > 500 {
		return ErrInvalidAskReason
	}
	return s.Tx(ctx, func(tx *Tx) error {
		var projectID, roomID, requesterKind, requesterID, kind, state, askJSON string
		var rev int
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT i.project_id,i.room_id,i.requester_kind,i.requester_id,i.kind,i.state,i.rev,COALESCE(m.ask_json,'')
			FROM inbox_item i LEFT JOIN message m ON m.id=i.message_id WHERE i.id=?`, itemID).
			Scan(&projectID, &roomID, &requesterKind, &requesterID, &kind, &state, &rev, &askJSON)
		if err != nil {
			return err
		}
		// Check authorship before the state so another agent cannot inspect the ask's lifecycle.
		if requesterKind != "agent" || requesterID != agentID || askJSON == "" || kind != "question" && kind != "approval" {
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
		result, err := tx.Exec(`UPDATE inbox_item SET state='withdrawn',rev=rev+1,resolved_by=?,resolved_at=?,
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
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT slug FROM agent WHERE id=?`, agentID).Scan(&slug); err != nil {
			return err
		}
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system",
			Body: fmt.Sprintf("@%s withdrew their Inbox ask %s: %s", slug, itemID, reason), OnlyTargets: []string{}}); err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "resolution": "withdrawn", "reason": reason})})
		return err
	})
}
