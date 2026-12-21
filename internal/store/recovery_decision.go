package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/recoverychoice"
)

type RecoveryDecision struct {
	ItemID string `json:"item_id"`
	Choice string `json:"choice"`
	TurnID string `json:"turn_id,omitempty"`
	Rev    int    `json:"rev"`
	// StoppedAgent is the agent an Abandon in an archived project stopped, for the caller to tell its machine. It is not part of the answer
	// and is not kept with a replayed decision, which has already told it.
	StoppedAgent *AgentCard `json:"-"`
}

func (s *Store) DecideRecovery(ctx context.Context, itemID, userID, key, choice string, rev int) (RecoveryDecision, bool, error) {
	return s.decideRecoveryActor(ctx, itemID, "user", userID, key, choice, "", rev)
}

func (s *Store) DecideRecoveryAsAgent(ctx context.Context, itemID, leadID, key, choice, note string, rev int) (RecoveryDecision, bool, error) {
	return s.decideRecoveryActor(ctx, itemID, "agent", leadID, key, choice, note, rev)
}

// AlreadySettledError says a recovery was decided already, by whom and how. A lead retrying a decision on an item that moved on while it was
// unassigned (the sweep handed it to people and someone resolved it) gets this instead of a bare refusal, so the retry can stop instead of
// hunting for a permission it does not lack. It unwraps to ErrAlreadyResolved or ErrAlreadyWithdrawn, which the callers already map.
type AlreadySettledError struct {
	State string // resolved or withdrawn
	By    string // the actor recorded on the item: a user or agent id, or "system (<reason>)" for an auto-settled one
	How   string // the choice recorded on the resolution event, when there is one
}

func (e *AlreadySettledError) Error() string {
	text := "already " + e.State + " by " + e.By
	if e.How != "" {
		text += " (choice " + e.How + ")"
	}
	return text
}

func (e *AlreadySettledError) Unwrap() error {
	if e.State == "withdrawn" {
		return ErrAlreadyWithdrawn
	}
	return ErrAlreadyResolved
}

// HandedToPeopleError says an open recovery no longer waits for a manager: the sweep handed it to the people's Inbox at At, and a person
// decides it there. Every active manager of the project gets it, because the item and its handoff are the project's own information.
type HandedToPeopleError struct {
	At string // when the handoff happened, from the lead_escalation inbox_item_created event
}

func (e *HandedToPeopleError) Error() string {
	return "handed to people at " + e.At
}

// AssignedToManagerError says an open recovery still within its lead deadline waits for the manager it is assigned to, so a different
// manager knows whom to ask instead of reading a bare refusal that sounds like it lacks the role.
type AssignedToManagerError struct {
	ManagerID string // the agent the item waits for
}

func (e *AssignedToManagerError) Error() string {
	return "recovery is assigned to " + e.ManagerID
}

func (s *Store) decideRecoveryActor(ctx context.Context, itemID, actorKind, actorID, key, choice, note string, rev int) (RecoveryDecision, bool, error) {
	digestInput := itemID + "\x00" + choice + "\x00" + strconv.Itoa(rev)
	if actorKind == "agent" {
		digestInput = itemID + "\x00" + choice + "\x00" + note
	}
	digest := sha256.Sum256([]byte(digestInput))
	var stoppedAgent *AgentCard
	result, reused, err := s.WithRequestKey(ctx, RequestKey{ActorKind: actorKind, ActorID: actorID, Kind: "recovery_decision",
		Key: key, Digest: hex.EncodeToString(digest[:])}, func(tx *Tx) (string, error) {
		// Abandon and stop is Abandon plus a stop of the agent in this same transaction: it runs as "abandon" below and stops at the end, so a
		// failure of either rolls back both. The stored choice (decision, resolution event, lead note) keeps the name it was asked with.
		recorded, stopAfter := choice, choice == "abandon_stop"
		choice := choice
		if stopAfter {
			choice = "abandon"
		}
		var projectID, roomID, agentID, kind, state, createdAt, options string
		var source, role sql.NullString
		var currentRev int
		var leadID sql.NullString
		var leadDue sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT i.project_id,i.room_id,i.agent_id,i.kind,i.state,i.turn_id,i.rev,i.created_at,COALESCE(i.options_json,''),m.role,i.recovery_lead_id,i.lead_due_at
			FROM inbox_item i LEFT JOIN membership m ON m.project_id=i.project_id AND m.user_id=? WHERE i.id=?`, actorID, itemID).
			Scan(&projectID, &roomID, &agentID, &kind, &state, &source, &currentRev, &createdAt, &options, &role, &leadID, &leadDue); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return "", ErrForbidden
			}
			return "", err
		}
		if actorKind == "agent" {
			// Whoever manages the worker may decide its recovery: a lead, or a role that can spawn (a flow's dispatcher). The item itself
			// names the manager it was handed to.
			var allowed bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=? AND a.project_id=? AND (r.cap_is_lead=1 OR r.cap_can_spawn=1) AND a.desired='active' AND a.recovery_block=0 AND a.revoked_at IS NULL)`, actorID, projectID).Scan(&allowed); err != nil {
				return "", err
			}
			if !allowed {
				return "", ErrForbidden
			}
			lead, err := tx.agentIsLead(actorID)
			if err != nil {
				return "", err
			}
			if !lead {
				owner, err := ownerOfAgent(tx.ctx, tx.tx, agentID)
				if err != nil {
					return "", err
				}
				if owner != actorID {
					return "", ErrForbidden
				}
			}
			// Only the lead the item was assigned to learns how it ended (a late retry after the sweep handed it to people); any other lead
			// gets the refusal it always got, so settled items leak no resolver or choice across leads. The handoff itself is the project's
			// own information: on an open item, every active manager reads where it stands, assigned or not.
			if kind != "recovery" && kind != "delivery_failed" {
				return "", ErrForbidden
			}
			if !leadID.Valid || leadID.String != actorID {
				if state != "open" {
					return "", ErrForbidden
				}
				if leadDue.Valid {
					// Still within its lead deadline: it waits for the manager it is assigned to, and another manager is told whom to ask.
					return "", &AssignedToManagerError{ManagerID: leadID.String}
				}
				// An open item the sweep handed to the people's Inbox may be taken back and decided by a manager, so it falls through to the
				// ordinary decision path — except a quiescence wait, whose overlap risk stays a person's call. A person deciding it first
				// leaves a settled item, which the refusal below covers.
				var handoffOptions string
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(options_json,'') FROM inbox_item WHERE id=?`, itemID).Scan(&handoffOptions); err != nil {
					return "", err
				}
				var handoffAsk inboxAsk
				if handoffOptions != "" {
					if err := json.Unmarshal([]byte(handoffOptions), &handoffAsk); err != nil {
						return "", err
					}
				}
				if handoffAsk.Phase == "quiescence_wait" {
					return "", ErrForbidden
				}
				if !leadID.Valid {
					// Never routed to a manager (routing off, a lead's own recovery, a worker with no manager, a home-room loop-budget
					// pause), so it has been with the people since creation; the sweep only handed out items that had a manager.
					at, err := tx.handoffTime(itemID)
					if err != nil {
						return "", err
					}
					return "", &HandedToPeopleError{At: at}
				}
			}
			if state == "resolved" || state == "withdrawn" {
				return "", tx.settledRecoveryError(itemID, agentID, state)
			}
		} else if !role.Valid || role.String != "owner" && role.String != "operator" || leadDue.Valid {
			return "", ErrForbidden
		}
		if kind != "recovery" && kind != "delivery_failed" {
			return "", ErrForbidden
		}
		if currentRev != rev {
			return "", ErrStaleInboxRev
		}
		// In an archived project the only decision is Abandon, and it ends with the agent stopped: anything else would start work again.
		archivedProject := false
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT archived_at IS NOT NULL FROM project WHERE id=?`, projectID).Scan(&archivedProject); err != nil {
			return "", err
		}
		if archivedProject && choice != "abandon" {
			return "", ErrProjectArchived
		}
		if state == "resolved" {
			return "", ErrAlreadyResolved
		}
		if state == "withdrawn" {
			return "", ErrAlreadyWithdrawn
		}
		var ask inboxAsk
		if options != "" {
			if err := json.Unmarshal([]byte(options), &ask); err != nil {
				return "", err
			}
		}
		if kind == "recovery" {
			// The one table of what each kind of recovery takes (see recoverychoice); the branches below only act on a choice it let through.
			rkind := recoveryKindOf(ask.Phase, source.Valid)
			if !recoverychoice.Allows(rkind, recorded) {
				return "", &ChoiceRefusedError{Kind: rkind, Choice: recorded, Offered: recoverychoice.Offered(rkind, ask.Options)}
			}
		}
		decision := RecoveryDecision{ItemID: itemID, Choice: recorded, Rev: rev + 1}
		waitForQuiescence := false
		if ask.Phase == answerHeldReason || ask.Phase == brokenSessionReason {
			if err := tx.decideAnswerRecovery(ask.Phase, source.String, projectID, roomID, agentID, choice); err != nil {
				return "", err
			}
		} else if kind != "recovery" {
			return "", ErrForbidden
		} else if !source.Valid {
			if choice != "continue" && choice != "abandon" {
				return "", ErrInvalidTransition
			}
			if choice == "continue" {
				if err := tx.guardActiveWorktree(agentID); err != nil {
					return "", err
				}
				updated, err := tx.Exec(`UPDATE agent SET desired='active',desired_rev=desired_rev+1,stopped_at=NULL WHERE id=? AND desired='not_accepting'`, agentID)
				if err != nil {
					return "", err
				}
				rows, err := updated.RowsAffected()
				if err != nil {
					return "", err
				}
				if rows != 1 {
					return "", ErrStaleInboxRev
				}
				if _, err := tx.AppendEvent(Event{Kind: "agent_control_requested", ProjectID: projectID, AgentID: agentID,
					PayloadJSON: payloadJSON(map[string]string{"desired": "active", "actor": actorID})}); err != nil {
					return "", err
				}
				if ask.Phase == compactionLoopReason {
					if _, err := tx.AppendEvent(Event{Kind: "agent_compaction_loop_reset", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
						PayloadJSON: payloadJSON(map[string]string{"reason": "continue", "actor": actorID})}); err != nil {
						return "", err
					}
				}
			} else {
				if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE agent_id=? AND room_id=? AND state='queued' AND created_at<=?`, agentID, roomID, createdAt); err != nil {
					return "", err
				}
			}
		} else if ask.Phase == "quiescence_wait" {
			childID, err := tx.decideQuiescenceWait(source.String, projectID, roomID, agentID, actorID, choice)
			if err != nil {
				return "", err
			}
			decision.TurnID = childID
		} else {
			if choice != "resume" && choice != "retry" && choice != "abandon" {
				return "", ErrInvalidTransition
			}
			// Only what the item offers: a turn that failed before it did anything is offered Retry and Abandon, and Resume has nothing to
			// continue, so the API refuses it too, not just the buttons. (An item stored without options, from before they were kept, offers all.)
			if !choiceOffered(ask.Options, choice) {
				return "", ErrChoiceNotOffered
			}
			// A disk-full recovery is resumed only once the volume has room again: an earlier Resume would fill it and kill the turn the
			// same way. A volume that cannot be read does not block the decision.
			if choice == "resume" && ask.Phase == diskFullReason {
				if err := diskFullRefusalTx(tx, source.String); err != nil {
					return "", err
				}
			}
			var newer int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, source.String).Scan(&newer); err != nil {
				return "", err
			}
			if newer > 0 {
				return "", ErrStaleInboxRev
			}
			var itemSeq int64
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT seq FROM event WHERE kind IN ('inbox_item_created','inbox_item_updated','recovery_handed_to_lead') AND json_extract(payload_json,'$.inbox_item_id')=? ORDER BY seq DESC LIMIT 1`, itemID).Scan(&itemSeq); err != nil {
				return "", err
			}
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM event WHERE turn_id=? AND seq>? AND kind IN ('turn_process_exit','turn_finished','turn_lost','turn_ack_accepted','answer_committed','answer_held','recovery_override')`, source.String, itemSeq).Scan(&newer); err != nil {
				return "", err
			}
			if newer > 0 {
				return "", ErrStaleInboxRev
			}
			if choice == "abandon" {
				if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='unknown'`, source.String); err != nil {
					return "", err
				}
				if err := tx.withdrawQueuedNotes(agentID); err != nil {
					return "", err
				}
				if _, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed=CASE WHEN desired='stopped' THEN 'stopped' ELSE 'idle' END WHERE id=?`, agentID); err != nil {
					return "", err
				}
				if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, source.String); err != nil {
					return "", err
				}
				if _, err := tx.AppendEvent(Event{Kind: "recovery_override", ProjectID: projectID, RoomID: roomID,
					AgentID: agentID, TurnID: source.String, PayloadJSON: payloadJSON(map[string]string{"choice": choice, "actor": actorID})}); err != nil {
					return "", err
				}
			} else {
				if err := tx.createRecoveryContinuation(source.String, choice, actorID, ""); err != nil {
					return "", err
				}
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal' ORDER BY id DESC LIMIT 1`, source.String).Scan(&decision.TurnID); err != nil {
					return "", err
				}
				var exec string
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT exec FROM turn WHERE id=?`, source.String).Scan(&exec); err != nil {
					return "", err
				}
				if exec == "lost" {
					var proven bool
					if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind IN ('recovery_quiescent','recovery_overlap_override'))`, source.String).Scan(&proven); err != nil {
						return "", err
					}
					waitForQuiescence = !proven
				}
			}
		}
		if archivedProject {
			// The agent was left running by the archive because its execution was unknown; now that it is decided, it is stopped.
			var desired string
			var desiredRev int64
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT desired,desired_rev FROM agent WHERE id=?`, agentID).Scan(&desired, &desiredRev); err != nil {
				return "", err
			}
			if desired != "stopped" {
				card, err := tx.setAgentDesiredTrusted(agentID, actorID, "stopped", desiredRev)
				if err != nil {
					return "", err
				}
				decision.StoppedAgent = &card
			}
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state='open' AND rev=?`, actorID, timestamp(), itemID, rev); err != nil {
			return "", err
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "choice": recorded, "actor": actorID, "actor_kind": actorKind})}); err != nil {
			return "", err
		}
		if stopAfter && !archivedProject {
			// After the item is resolved, so the stop's own settling of the agent's open items does not resolve this one as a system action.
			// A lead stops through the same check as stop_agent (StopAgentAsTool); a person through the trusted stop an archive uses, being
			// an owner or operator already. An agent that is stopped already has nothing to stop.
			var desired string
			var desiredRev int64
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT desired,desired_rev FROM agent WHERE id=?`, agentID).Scan(&desired, &desiredRev); err != nil {
				return "", err
			}
			if desired != "stopped" {
				var card AgentCard
				var err error
				if actorKind == "agent" {
					card, err = tx.StopAgentAsTool(agentID, actorID, desiredRev)
				} else {
					card, err = tx.setAgentDesiredTrusted(agentID, actorID, "stopped", desiredRev)
				}
				if err != nil {
					return "", err
				}
				decision.StoppedAgent = &card
			}
		}
		if actorKind == "agent" {
			body := "Recovery resolved by @" + actorID + ": " + recorded
			if note != "" {
				body += ". " + note
			}
			if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}}); err != nil {
				return "", err
			}
		}
		if waitForQuiescence {
			if err := tx.createQuiescenceWaitingItem(source.String, decision.TurnID); err != nil {
				return "", err
			}
		}
		stoppedAgent = decision.StoppedAgent
		data, err := json.Marshal(decision)
		return string(data), err
	})
	if err != nil {
		return RecoveryDecision{}, false, err
	}
	var decision RecoveryDecision
	if err := json.Unmarshal([]byte(result), &decision); err != nil {
		return RecoveryDecision{}, false, err
	}
	if !reused {
		decision.StoppedAgent = stoppedAgent
	}
	return decision, reused, nil
}

func (tx *Tx) decideQuiescenceWait(originID, projectID, roomID, agentID, actorID, choice string) (string, error) {
	var childID, exec string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id,exec FROM turn WHERE parent_turn_id=? AND mode='normal' ORDER BY id DESC LIMIT 1`, originID).Scan(&childID, &exec); err != nil {
		return "", err
	}
	if exec != "pending" {
		return "", ErrStaleInboxRev
	}
	switch choice {
	case "override":
		const risk = "The old process may still be running; continuing now can overlap it and repeat an action."
		if _, err := tx.AppendEvent(Event{Kind: "recovery_overlap_override", ProjectID: projectID, RoomID: roomID,
			AgentID: agentID, TurnID: originID, PayloadJSON: payloadJSON(map[string]string{
				"actor": actorID, "continuation_turn_id": childID, "risk": risk})}); err != nil {
			return "", err
		}
		return childID, nil
	case "abandon":
		if _, err := tx.Exec(`UPDATE turn SET exec='killed',outcome='cancelled',settle='settled',ended_at=? WHERE id=? AND exec='pending'`, timestamp(), childID); err != nil {
			return "", err
		}
		if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='queued'`, childID); err != nil {
			return "", err
		}
		if err := tx.withdrawQueuedNotes(agentID); err != nil {
			return "", err
		}
		if _, err := tx.AppendEvent(Event{Kind: "recovery_override", ProjectID: projectID, RoomID: roomID,
			AgentID: agentID, TurnID: originID, PayloadJSON: payloadJSON(map[string]string{"actor": actorID, "choice": "abandon_after_wait"})}); err != nil {
			return "", err
		}
		return "", nil
	default:
		return "", ErrInvalidTransition
	}
}

// ErrChoiceNotOffered is a recovery decision that is not among the options the item was stored with.
var ErrChoiceNotOffered = errors.New("choice_not_offered")

// handoffTime reads when the sweep handed a recovery to the people's Inbox, from its lead_escalation inbox_item_created event. An item with
// no recorded handoff (nothing should clear lead_due_at without one) still reports the refusal, with an empty time.
func (tx *Tx) handoffTime(itemID string) (string, error) {
	var at string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT created_at FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=? AND json_extract(payload_json,'$.reason')='lead_escalation' ORDER BY seq DESC LIMIT 1`, itemID).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return at, err
}

// settledRecoveryError reads who settled an item and how, for the error a late lead decision gets (see AlreadySettledError). An item with no
// recorded resolver (nothing should settle one without) still says it is over.
func (tx *Tx) settledRecoveryError(itemID, agentID, state string) error {
	var by, how sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(resolved_by,''),
		(SELECT json_extract(payload_json,'$.choice') FROM event WHERE agent_id=? AND kind='inbox_item_resolved' AND json_extract(payload_json,'$.inbox_item_id')=?
			ORDER BY seq DESC LIMIT 1) FROM inbox_item WHERE id=?`, agentID, itemID, itemID).Scan(&by, &how)
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	e := &AlreadySettledError{State: state, By: by.String, How: how.String}
	if e.By == "" {
		e.By = "nobody recorded"
	}
	return e
}

// recoveryKindOf says which kind of recovery an item is, from the phase it stored and whether it has a turn.
func recoveryKindOf(phase string, hasTurn bool) string {
	switch {
	case phase == answerHeldReason:
		return recoverychoice.AnswerHeld
	case phase == brokenSessionReason:
		return recoverychoice.BrokenSession
	case phase == compactionLoopReason:
		return recoverychoice.CompactionLoop
	case !hasTurn:
		return recoverychoice.Paused
	case phase == "quiescence_wait":
		return recoverychoice.OverlapWait
	}
	return recoverychoice.Turn
}

// ChoiceRefusedError says a recovery item does not take a choice, and which choices it does take now. It is an ErrInvalidTransition.
type ChoiceRefusedError struct {
	Kind    string
	Choice  string
	Offered []string
}

func (e *ChoiceRefusedError) Error() string {
	return "recovery of kind " + e.Kind + " does not take " + e.Choice + "; it takes " + strings.Join(e.Offered, ", ")
}

func (e *ChoiceRefusedError) Unwrap() error { return ErrInvalidTransition }

// choiceOffered says whether a decision (the lowercase form of a button label) is among the stored options; an item without any offers all.
func choiceOffered(options []string, choice string) bool {
	if len(options) == 0 {
		return true
	}
	for _, option := range options {
		if strings.EqualFold(option, choice) {
			return true
		}
	}
	return false
}

// decideAnswerRecovery applies a decision on a recovery raised for a worker's undeliverable answer (answer_held) or for a session that answers
// with nothing (broken_session). Neither has a lost process to continue, so each has its own small set of choices.
func (tx *Tx) decideAnswerRecovery(phase, turnID, projectID, roomID, agentID, choice string) error {
	switch {
	case phase == answerHeldReason && choice == "retry":
		body := heldReplyNotePrefix + "your last final answer could not be delivered. Send your final answer again as exactly one JSON object with a messages array."
		// The correction note repeats the reason the answer was held, from the receipt the hold stored, so the resend fixes the cause.
		var raw string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT result_json FROM receipt WHERE turn_id=? OR turn_id IN
			(SELECT id FROM turn WHERE parent_turn_id=? AND mode='correction') ORDER BY created_at DESC,id DESC LIMIT 1`, turnID, turnID).Scan(&raw)
		if err == nil {
			var saved struct {
				AnswerReceipt
				CandidateRaw string `json:"candidate_raw"`
			}
			if json.Unmarshal([]byte(raw), &saved) == nil && saved.Error != "" {
				class := saved.ErrorClass
				if class == "" {
					class = answer.LegacyErrorClass(saved.Error)
				}
				body = heldReplyNotePrefix + "your last final answer could not be delivered: " + answer.CanonicalHeldReason(saved.Error, class) + ". Send your final answer again as exactly one JSON object with a messages array."
			}
		} else if err != sql.ErrNoRows {
			return err
		}
		_, err = tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{agentID},
			Body: body})
		return err
	case phase == brokenSessionReason && choice == "restart":
		overflow, workTree, err := tx.contextOverflow(turnID)
		if err != nil {
			return err
		}
		if overflow {
			// The failed turn left its agent blocked with its notes unknown: the restart releases both, so the notes run again below.
			if err := tx.releaseOverflowTurn(turnID, agentID); err != nil {
				return err
			}
		}
		// The next turn starts a fresh native session (with the room's history) instead of resuming the one that answers with nothing.
		var brokenSessionID string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT session_id FROM turn WHERE id=?`, turnID).Scan(&brokenSessionID); err != nil {
			return err
		}
		if err := tx.forgetNativeSession(brokenSessionID); err != nil {
			return err
		}
		// The interrupted task runs again on it: the turn's notes go back to the queue (as a vanished native session does it).
		if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN (SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('dispatched','in_turn','done','unknown')`, turnID); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "native_session_reset", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
			PayloadJSON: payloadJSON(map[string]string{"reason": brokenSessionReason})}); err != nil {
			return err
		}
		if !overflow {
			return nil
		}
		body, err := tx.contextOverflowHandoff(agentID, workTree)
		if err != nil {
			return err
		}
		_, err = tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{agentID}, Body: body})
		return err
	case choice == "abandon":
		if overflow, _, err := tx.contextOverflow(turnID); err != nil || !overflow {
			return err
		}
		if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state='unknown'`, turnID); err != nil {
			return err
		}
		if err := tx.withdrawQueuedNotes(agentID); err != nil {
			return err
		}
		return tx.releaseOverflowTurn(turnID, agentID)
	}
	return ErrInvalidTransition
}

// withdrawQueuedNotes is the rest of an Abandon: the decision is about the agent's work, not only the failed turn's notes, so every note
// still queued for the agent in any room (a mention that arrived while the killed turn ran or the agent was blocked, a finished command)
// is aborted. Left queued, the next dispatch pass would hand it to the released agent as new work nobody asked for. Notes created after the
// decision are not touched, so the agent is woken again by what is said to it afterwards. A plain stop does not do this (its queued notes run on restart), but abandoning a recovery withdraws a stopped agent's queued notes as well.
func (tx *Tx) withdrawQueuedNotes(agentID string) error {
	_, err := tx.Exec(`UPDATE note SET state='aborted' WHERE agent_id=? AND state='queued'`, agentID)
	return err
}

// releaseOverflowTurn ends the block a context-overflow exit raised: the turn is settled and the agent is idle again, as an Abandon of any
// other lost turn leaves it.
func (tx *Tx) releaseOverflowTurn(turnID, agentID string) error {
	if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, turnID); err != nil {
		return err
	}
	_, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed=CASE WHEN desired='stopped' THEN 'stopped' ELSE 'idle' END WHERE id=? AND recovery_block=1`, agentID)
	return err
}

// contextOverflowHandoff is the note a fresh session gets after its predecessor outgrew the context window: where the checkout stood
// (the supervisor's description of its last commit, when it had one) and which of the agent's commands still run, since the fresh session
// remembers neither.
func (tx *Tx) contextOverflowHandoff(agentID, workTree string) (string, error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,label,cmd FROM command_job WHERE agent_id=? AND state IN ('queued','running') ORDER BY created_at,id`, agentID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var open []string
	for rows.Next() {
		var id, label, cmd string
		if err := rows.Scan(&id, &label, &cmd); err != nil {
			return "", err
		}
		if len(cmd) > 200 {
			cmd = strings.ToValidUTF8(cmd[:200], "") + "…"
		}
		entry := id + ": " + cmd
		if label != "" {
			entry = id + " (" + label + "): " + cmd
		}
		open = append(open, entry)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	body := "Handoff: your previous session ran out of context and was replaced by this fresh one in the same checkout. "
	if workTree != "" {
		body += "Last commit and checkout state when it ended: " + workTree + ". "
	} else {
		body += "Check the checkout's last commit with git log before continuing. "
	}
	if len(open) > 0 {
		body += "Commands still open: " + strings.Join(open, "; ") + ". Their completion will wake you."
	} else {
		body += "No commands are open."
	}
	return body, nil
}

// recoveryWithdrawCounts says how many queued notes, in how many rooms, an Abandon of this recovery item would withdraw now: the numbers the
// Inbox card and its confirmation show. They follow what each kind's Abandon really does in decideRecoveryActor. A turn recovery and a wait
// stage withdraw every queued note of the agent in any room (withdrawQueuedNotes); a loop-budget pause (no turn) only its room's notes older than
// the item; a held answer, and a broken session that was not a context overflow, withdraw nothing (the Abandon only resolves the item).
func (s *Store) recoveryWithdrawCounts(ctx context.Context, item InboxEntry) (int, int, error) {
	var query string
	var args []any
	switch {
	case item.RecoveryPhase == answerHeldReason:
		return 0, 0, nil
	case item.RecoveryPhase == brokenSessionReason:
		var flag sql.NullString
		err := s.readDB.QueryRowContext(ctx, `SELECT json_extract(payload_json,'$.context_overflow') FROM event
			WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, item.TurnID).Scan(&flag)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, err
		}
		if flag.String != "1" {
			return 0, 0, nil
		}
		fallthrough
	case item.TurnID != "":
		query, args = `SELECT COUNT(*),COUNT(DISTINCT room_id) FROM note WHERE agent_id=? AND state='queued'`, []any{item.AgentID}
	default:
		query, args = `SELECT COUNT(*),COUNT(DISTINCT room_id) FROM note WHERE agent_id=? AND room_id=? AND state='queued' AND created_at<=?`,
			[]any{item.AgentID, item.RoomID, item.CreatedAt}
	}
	var notes, rooms int
	err := s.readDB.QueryRowContext(ctx, query, args...).Scan(&notes, &rooms)
	return notes, rooms, err
}
