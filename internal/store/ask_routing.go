package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/goccy/go-json"
)

// workerAskWakeReason is the wake reason of the note that tells a manager an ask of its worker waits for it.
const workerAskWakeReason = "worker_ask"

// ErrAskWithManager says an open ask still waits for the manager it was routed to, so a person cannot answer it yet; it reaches
// the people's Inbox when the manager escalates it or the sweep does.
var ErrAskWithManager = errors.New("ask is with its manager")

// ErrAskNotFound and ErrNotAnAsk separate answer_ask's missing-item and wrong-kind refusals from an ineligible caller, so the
// server can answer 404 and 400 instead of telling an active lead that a project lead is required.
var ErrAskNotFound = errors.New("ask not found")
var ErrNotAnAsk = errors.New("item is not an ask")

// managerRoute is who takes an agent's ask or attention card: the manager agent, the room its handover note wakes it in, and the
// deadline after which the sweep hands the item to the people. ID is empty when the item stays with the people.
type managerRoute struct {
	ID   string
	Room string
	Due  string
}

// workerAskManager is the ask-side twin of workerRecoveryLead: the manager is
// the asker's durable owner (assigner_agent_id) while it is an active healthy
// manager able to lead or spawn, otherwise the project's healthy active lead
// fallback, through resolveDurableManagerOwner. An agent a person spawned has
// no durable owner and its ask stays with the people, as does a lead's own ask;
// worker_recovery_to_lead off leaves every ask with the people. An attention
// card of the same agent is handed over by the same test (messageForPersonSQL
// in read_cursor.go repeats these conditions so the person's label appears
// exactly when no manager takes the card).
func (tx *Tx) workerAskManager(projectID, roomID, askerID string) (managerRoute, error) {
	var askerIsLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, askerID).Scan(&askerIsLead); err != nil {
		return managerRoute{}, err
	}
	if askerIsLead {
		return managerRoute{}, nil
	}
	var enabled bool
	var minutes int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT worker_recovery_to_lead,worker_recovery_escalate_minutes FROM settings_project WHERE project_id=?`, projectID).Scan(&enabled, &minutes); err != nil {
		return managerRoute{}, err
	}
	if !enabled {
		return managerRoute{}, nil
	}
	managerID, err := tx.resolveDurableManagerOwner(projectID, askerID, false)
	if err != nil {
		return managerRoute{}, err
	}
	if managerID == "" {
		return managerRoute{}, nil
	}
	managerRoom, err := tx.leadRoomFor(projectID, roomID, managerID)
	if err != nil || managerRoom == "" {
		return managerRoute{}, err
	}
	return managerRoute{ID: managerID, Room: managerRoom, Due: time.Now().UTC().Add(time.Duration(minutes) * time.Minute).Format(timestampLayout)}, nil
}

// handCardToManager routes a just-inserted agent ask or attention card to whoever manages the asking agent, the ask-side twin of
// handRecoveryToLead: the same manager query (workerAskManager), the same shared room for the wake note, the same hiding from the
// people's Inbox while lead_due_at is set. label names the card in the notices ("Ask", "Attention card") and text is its text.
// It reports false when the card stays with the people: the asker is a lead, routing is off, or no active healthy manager exists.
func (tx *Tx) handCardToManager(itemID, projectID, roomID, agentID, turnID, messageID string, route managerRoute, label, text string) (bool, error) {
	if route.ID == "" {
		return false, nil
	}
	if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,lead_due_at=? WHERE id=?`, route.ID, route.Due, itemID); err != nil {
		return false, err
	}
	// Server-written notices name who they are about the same way agents do: `@agt_<id>` and `#room_<id>` tokens, so the
	// entities table covers them and only the human view translates.
	body := fmt.Sprintf("%s handed to the manager for agent @%s in room #%s: %s Item ID: %s. answer_ask with a body answers it; escalate:true hands it to the people's Inbox.", label, agentID, roomID, sentenceEnd(text), itemID)
	if route.Room != roomID {
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: label + " handed to the manager", OnlyTargets: []string{}}); err != nil {
			return false, err
		}
	}
	managerMessage, err := tx.InsertMessage(Message{RoomID: route.Room, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
	if err != nil {
		return false, err
	}
	if _, err := tx.InsertNote(Note{AgentID: route.ID, MessageID: managerMessage.ID, RoomID: route.Room, WakeReason: workerAskWakeReason}); err != nil {
		return false, err
	}
	_, err = tx.AppendEvent(Event{Kind: "ask_handed_to_manager", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "manager_id": route.ID, "message_id": messageID})})
	return err == nil, err
}

// SweepWorkerAsks hands overdue or unowned worker asks to people, the ask-side twin of SweepWorkerRecoveries. The conditional
// update makes repeated ticks and concurrent answers harmless.
func (s *Store) SweepWorkerAsks(ctx context.Context) error {
	return s.Tx(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT i.id FROM inbox_item i LEFT JOIN agent lead ON lead.id=i.recovery_lead_id LEFT JOIN settings_project sp ON sp.project_id=i.project_id
			WHERE i.kind IN ('question','approval') AND i.state='open' AND i.lead_due_at IS NOT NULL
			AND (i.lead_due_at<=? OR lead.id IS NULL OR lead.desired!='active' OR lead.recovery_block=1 OR lead.revoked_at IS NOT NULL OR sp.worker_recovery_to_lead=0) LIMIT 100`, timestamp())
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
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			var projectID, roomID, agentID, turnID, kind string
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,room_id,agent_id,COALESCE(turn_id,''),kind FROM inbox_item WHERE id=? AND state='open' AND lead_due_at IS NOT NULL`, id).Scan(&projectID, &roomID, &agentID, &turnID, &kind)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			result, err := tx.Exec(`UPDATE inbox_item SET lead_due_at=NULL,rev=rev+1 WHERE id=? AND state='open' AND lead_due_at IS NOT NULL`, id)
			if err != nil {
				return err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			if _, err := tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID, PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "kind": kind, "reason": "ask_escalation"})}); err != nil {
				return err
			}
		}
		return nil
	})
}

// AskAnswer is the outcome of answer_ask, in ids only (the tool's result must not carry a room's content): the id and number
// of the answer message the manager sent, or the escalation it performed.
type AskAnswer struct {
	MessageID string `json:"message_id,omitempty"`
	MessageNo int64  `json:"message_no,omitempty"`
	RoomID    string `json:"room_id,omitempty"`
	Escalated bool   `json:"escalated"`
	Rev       int    `json:"rev"`
}

// AnswerAskAsAgent lets the manager an ask was routed to answer it (a reply the asking agent receives the way it receives a
// person's answer) or escalate it to the people's Inbox. The same gate as the recovery decisions decides who may call it: the
// item itself names the manager it was handed to.
func (s *Store) AnswerAskAsAgent(ctx context.Context, itemID, managerID, key, body string, escalate bool, rev int) (AskAnswer, bool, error) {
	// The digest excludes the revision the way the recovery decisions' agent digest does: a replay after a rev bump must replay,
	// while the revision check inside still refuses a stale first attempt.
	digestInput := itemID + "\x00" + body + "\x00" + fmt.Sprint(escalate)
	digest := sha256.Sum256([]byte(digestInput))
	result, reused, err := s.WithRequestKey(ctx, RequestKey{ActorKind: "agent", ActorID: managerID, Kind: "inbox_answer",
		Key: key, Digest: hex.EncodeToString(digest[:])}, func(tx *Tx) (string, error) {
		var projectID, roomID, kind, state, requesterID string
		var askMessage sql.NullString
		var currentRev int
		var leadID, leadDue sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,room_id,kind,state,requester_id,message_id,rev,recovery_lead_id,lead_due_at FROM inbox_item WHERE id=?`, itemID).
			Scan(&projectID, &roomID, &kind, &state, &requesterID, &askMessage, &currentRev, &leadID, &leadDue); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", ErrAskNotFound
			}
			return "", err
		}
		// Whoever manages the worker may answer its ask: a lead, or a role that can spawn (a flow's dispatcher), while active and healthy.
		// The item's state is reported before who it is assigned to, so a manager learns a closed ask is already resolved or withdrawn
		// instead of being told the caller lacks a permission it holds.
		var allowed bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND (r.cap_is_lead=1 OR r.cap_can_spawn=1) AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL)`, managerID, projectID).Scan(&allowed); err != nil {
			return "", err
		}
		if !allowed {
			return "", ErrForbidden
		}
		lead, err := tx.agentIsLead(managerID)
		if err != nil {
			return "", err
		}
		if !lead {
			owner, err := ownerOfAgent(tx.ctx, tx.tx, requesterID)
			if err != nil {
				return "", err
			}
			if owner != managerID {
				return "", ErrForbidden
			}
		}
		if kind != "question" && kind != "approval" {
			return "", ErrNotAnAsk
		}
		if state == "resolved" {
			return "", ErrAlreadyResolved
		}
		if state == "withdrawn" {
			return "", ErrAlreadyWithdrawn
		}
		if !leadID.Valid || leadID.String != managerID {
			if state != "open" {
				if leadID.Valid {
					return "", &AssignedToManagerError{ManagerID: leadID.String}
				}
				at, err := tx.handoffTime(itemID)
				if err != nil {
					return "", err
				}
				return "", &HandedToPeopleError{At: at}
			}
			if !leadDue.Valid {
				at, err := tx.handoffTime(itemID)
				if err != nil {
					return "", err
				}
				return "", &HandedToPeopleError{At: at}
			}
			return "", &AssignedToManagerError{ManagerID: leadID.String}
		}
		// A superseded ask waits for nobody: its supersession cleared the manager deadline, so the ask is with the people
		// and the manager's answer below still resolves it (the closing UPDATE admits 'superseded'). escalate stays
		// open-only and refuses a superseded ask.
		if !leadDue.Valid && state != "superseded" {
			at, err := tx.handoffTime(itemID)
			if err != nil {
				return "", err
			}
			return "", &HandedToPeopleError{At: at}
		}
		if currentRev != rev {
			return "", ErrStaleInboxRev
		}
		if escalate {
			if state != "open" {
				return "", ErrAlreadySuperseded
			}
			result, err := tx.Exec(`UPDATE inbox_item SET lead_due_at=NULL,rev=rev+1 WHERE id=? AND state='open' AND lead_due_at IS NOT NULL AND rev=?`, itemID, rev)
			if err != nil {
				return "", err
			}
			n, err := result.RowsAffected()
			if err != nil {
				return "", err
			}
			if n != 1 {
				return "", ErrStaleInboxRev
			}
			if _, err := tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID, AgentID: managerID,
				PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "kind": kind, "reason": "manager_escalation", "actor": managerID})}); err != nil {
				return "", err
			}
			data, err := json.Marshal(AskAnswer{Escalated: true, Rev: rev + 1})
			return string(data), err
		}
		var boundary bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM boundary_pending WHERE inbox_id=?)`, itemID).Scan(&boundary); err != nil {
			return "", err
		}
		if boundary {
			return "", ErrForbidden
		}
		var lifecycle string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, roomID).Scan(&lifecycle); err != nil {
			return "", err
		}
		if lifecycle != "open" {
			return "", ErrInvalidTransition
		}
		// Close the item before writing the answer so that the answer itself cannot supersede its ask.
		if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state IN ('open','superseded','withdrawn') AND rev=?`, managerID, timestamp(), itemID, rev); err != nil {
			return "", err
		}
		// The answer replies to the ask, so it joins the ask's conversation, and it targets the asking agent, so the addressing
		// machinery wakes it with a note exactly as a person's answer does.
		message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "agent", AuthorID: managerID, Body: body, ReplyTo: askMessage.String, OnlyTargets: []string{requesterID}})
		if err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET answer_message_id=? WHERE id=?`, message.ID, itemID); err != nil {
			return "", err
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "message_id": message.ID, "actor": managerID})}); err != nil {
			return "", err
		}
		data, err := json.Marshal(AskAnswer{MessageID: message.ID, MessageNo: message.No, RoomID: message.RoomID, Rev: rev + 1})
		return string(data), err
	})
	if err != nil {
		return AskAnswer{}, false, err
	}
	var answer AskAnswer
	if err := json.Unmarshal([]byte(result), &answer); err != nil {
		return AskAnswer{}, false, err
	}
	return answer, reused, nil
}
