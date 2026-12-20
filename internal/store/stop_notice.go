package store

import (
	"database/sql"
	"errors"
	"fmt"
)

// workerStoppedEvent is the event kind that records a stop notice handed to a lead; the notice's output source and the prefetch read it.
const workerStoppedEvent = "agent_stopped_to_lead"
const workerStoppedDispatcherEvent = "agent_stopped_to_dispatcher"

// NoteLeadOfStop tells the project's active lead that a worker was stopped, with the end of what the worker was last doing: a note
// (reason worker_stopped) that the aimebu-server gives the worker's last output tail, like a recovery's, under the same room-read rule.
// Agent-initiated stops use NoteLeadOfStopUnlessActor. The notice is skipped when there is nothing new to hand over:
// the worker is a lead, there is no other active lead, the worker has had no turn since its last message, or the room the lead would be
// told in is closed. The system line the stop already posts is untouched.
func (tx *Tx) NoteLeadOfStop(workerID string) error {
	return tx.noteLeadOfStop(workerID, "", "")
}

// NoteLeadOfStopByPerson identifies the person who stopped the worker in the notice.
func (tx *Tx) NoteLeadOfStopByPerson(workerID, userID string) error {
	return tx.noteLeadOfStop(workerID, "person", userID)
}

// NoteLeadOfStopUnlessActor is NoteLeadOfStop for a stop an agent made: skipped when the actor is the lead the notice would go to, since
// the lead stopping its own worker needs no note about it. Any other agent's stop of a worker (stop_agent, an abandon-and-stop recovery)
// tells the lead, like a person's stop does.
func (tx *Tx) NoteLeadOfStopUnlessActor(workerID, actorID string) error {
	return tx.noteLeadOfStop(workerID, "agent", actorID)
}

func (tx *Tx) noteLeadOfStop(workerID, actorKind, actorID string) error {
	var projectID, slug string
	var isLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,COALESCE(NULLIF(a.removed_slug,''),a.slug),r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, workerID).Scan(&projectID, &slug, &isLead); err != nil {
		return err
	}
	if isLead {
		return nil
	}
	var turnID, roomID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.id,t.room_id FROM turn t WHERE t.agent_id=? AND t.mode='normal' AND t.started_at IS NOT NULL
		AND t.started_at>COALESCE((SELECT MAX(m.created_at) FROM message m WHERE m.author_kind='agent' AND m.author_id=?),'')
		ORDER BY t.started_at DESC,t.id DESC LIMIT 1`, workerID, workerID).Scan(&turnID, &roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	owner, err := ownerOfAgent(tx.ctx, tx.tx, workerID)
	if err != nil {
		return err
	}
	var leadID string
	if owner != "" && owner != workerID {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND r.cap_is_lead=1 AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL`, owner, projectID).Scan(&leadID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
	}
	if leadID == "" {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN role r ON r.id=a.role_id WHERE a.project_id=? AND a.id<>? AND r.cap_is_lead=1 AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL ORDER BY a.id LIMIT 1`, projectID, workerID).Scan(&leadID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if errors.Is(err, sql.ErrNoRows) {
			leadID = ""
		}
	}
	actor := "A person"
	switch actorKind {
	case "person":
		var login string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT login FROM user WHERE id=?`, actorID).Scan(&login); err != nil {
			return err
		}
		actor = fmt.Sprintf("A person (%s)", login)
	case "agent":
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(NULLIF(removed_slug,''),slug) FROM agent WHERE id=?`, actorID).Scan(&actor); err != nil {
			return err
		}
	}
	if leadID != "" && (actorID == "" || leadID != actorID) {
		leadRoom, err := tx.leadRoomFor(projectID, roomID, leadID)
		if err != nil {
			return err
		}
		if leadRoom != "" {
			var open bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, leadRoom).Scan(&open); err != nil {
				return err
			}
			if open {
				message, err := tx.InsertMessage(Message{RoomID: leadRoom, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{},
					Summary: fmt.Sprintf("%s stopped %s", actor, slug), SummaryLink: fmt.Sprintf("/api/rooms/%s/agents/%s/output", leadRoom, workerID),
					Body: fmt.Sprintf("%s stopped %s (agent %s). Its last turn was %s in room %s. [Worker output](/api/rooms/%s/agents/%s/output).", actor, slug, workerID, turnID, roomID, leadRoom, workerID)})
				if err != nil {
					return err
				}
				if _, err := tx.InsertNote(Note{AgentID: leadID, MessageID: message.ID, RoomID: leadRoom, WakeReason: "worker_stopped"}); err != nil {
					return err
				}
				if _, err := tx.AppendEvent(Event{Kind: workerStoppedEvent, ProjectID: projectID, RoomID: roomID, AgentID: workerID, TurnID: turnID,
					PayloadJSON: payloadJSON(map[string]string{"lead_id": leadID, "message_id": message.ID})}); err != nil {
					return err
				}
			}
		}
	}
	var dispatcherID string
	if owner != "" && owner != workerID && owner != leadID {
		var ownerDispatcher bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id
			WHERE a.id=? AND a.project_id=? AND r.role_key='dispatcher' AND a.desired='active'
			AND a.recovery_block=0 AND a.revoked_at IS NULL AND a.observed NOT IN ('stopped','lost'))`, owner, projectID).Scan(&ownerDispatcher); err != nil {
			return err
		}
		if ownerDispatcher {
			dispatcherID = owner
		}
	}
	if dispatcherID == "" {
		dispatcherID, err = tx.soleHealthyDispatcher(projectID)
		if err != nil {
			return err
		}
	}
	if dispatcherID == "" || dispatcherID == actorID {
		return nil
	}
	dispatcherRoom, err := tx.idleNoticeRoom(projectID, roomID, dispatcherID)
	if err != nil || dispatcherRoom == "" {
		return err
	}
	var open bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, dispatcherRoom).Scan(&open); err != nil {
		return err
	}
	if !open {
		return nil
	}
	copy, err := tx.InsertMessage(Message{RoomID: dispatcherRoom, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{},
		Summary: fmt.Sprintf("%s stopped %s", actor, slug), SummaryLink: fmt.Sprintf("/api/rooms/%s/agents/%s/output", dispatcherRoom, workerID),
		Body: fmt.Sprintf("%s stopped %s (agent %s). Its last turn was %s in room %s. [Worker output](/api/rooms/%s/agents/%s/output).", actor, slug, workerID, turnID, roomID, dispatcherRoom, workerID)})
	if err != nil {
		return err
	}
	if _, err := tx.InsertNote(Note{AgentID: dispatcherID, MessageID: copy.ID, RoomID: dispatcherRoom, WakeReason: "worker_stopped"}); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: workerStoppedDispatcherEvent, ProjectID: projectID, RoomID: roomID, AgentID: workerID, TurnID: turnID,
		PayloadJSON: payloadJSON(map[string]string{"dispatcher_id": dispatcherID, "message_id": copy.ID})})
	return err
}
