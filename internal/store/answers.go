package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

type AnswerInput struct {
	TurnID, AgentID, Digest string
	Generation              int
	AnswerRev               int
	Candidate               []byte
	Parsed                  *answer.Candidate
	ParseError              string
	ParseErrorClass         string
	// AnswerTool, when set, is the supervisor's report on the answer frame of whether this turn was offered the submit_answer tool
	// (the same test its adapter applied). nil is an answer an older supervisor sent: the turn's column stays NULL and the held-reply
	// repair note falls back to the machine's last probed harness version.
	AnswerTool *bool
	// Phases, when set, collects the wall time of the commit's sub-phases for the server's slow-frame phase log. nil times nothing.
	Phases *AnswerPhases
}

type AnswerReceipt struct {
	TurnID     string   `json:"turn_id"`
	Digest     string   `json:"digest"`
	Result     string   `json:"result"`
	HeldReason string   `json:"held_reason,omitempty"`
	HeldKind   string   `json:"held_kind,omitempty"`
	ErrorClass string   `json:"error_class,omitempty"`
	Error      string   `json:"error,omitempty"`
	AnswerRev  int      `json:"answer_rev"`
	MessageIDs []string `json:"message_ids,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// HeldMessages lists the messages of a committed reply that were held while the rest was delivered, because their target was refused (see
	// droppedMessage). Empty for a reply delivered whole and for a reply held whole.
	HeldMessages []HeldMessage   `json:"held_messages,omitempty"`
	Additional   []AnswerReceipt `json:"-"`
}

// HeldMessage is one message of a reply that was held alone: its position in the reply, why, and the room it named.
type HeldMessage struct {
	Index      int    `json:"index"`
	Reason     string `json:"reason"`
	ErrorClass string `json:"error_class,omitempty"`
	Error      string `json:"error"`
	Room       string `json:"room,omitempty"`
	Body       string `json:"body,omitempty"`
}

// droppedMessage is a message refused for its target (outside the project, closed room, not a member, a foreign private chat) rather than for
// its shape. Such a message is held alone: the others of the same reply are delivered, so one bad target never costs the author's whole answer.
type droppedMessage struct {
	index          int
	reason, detail string
	personDMGate   personDMGate
}

// personDMGate marks the private-chat redirect refusal a dropped message met. Every other dropped target leaves it empty.
type personDMGate string

const (
	personDMNoReference     personDMGate = "no_reference"
	personDMPersonNotMember personDMGate = "person_not_member"
)

type answerTurn struct {
	id, parentID, agentID, sessionID, roomID, mode, exec, policyJSON string
	generation, attempt                                              int
	terminal, blocked                                                bool
	// handoffOutcomeRequired makes a handoff without an outcome invalid: the supervisor the turn was dispatched to reported
	// supports_handoff_outcome (Admission), so only then did the agent's prompt and response schema offer the field.
	handoffOutcomeRequired bool
	// answerTool is what the turn's supervisor reported about the submit_answer tool on the answer frame; NULL before the first
	// answer, or when the answer came from a supervisor that does not report the fact.
	answerTool sql.NullInt64
}

// ApplyAnswer owns the answer's commit and receipt in one server transaction.
// Parsing is pure and happens before this call; mutable authorisation is
// checked again inside the transaction immediately before message insertion.
func (s *Store) ApplyAnswer(ctx context.Context, input AnswerInput) (AnswerReceipt, error) {
	var receipt AnswerReceipt
	err := s.Tx(withTxTiming(ctx, input.Phases), func(tx *Tx) error {
		turn, err := tx.answerTurn(input.TurnID)
		if err != nil {
			return err
		}
		if turn.agentID != input.AgentID {
			return ErrForbidden
		}
		if turn.generation != input.Generation {
			return ErrStaleGeneration
		}
		var oldDigest, oldJSON string
		lookup := tx.tx.QueryRowContext(tx.ctx, `SELECT digest,result_json FROM receipt WHERE turn_id=? AND answer_rev=?`, input.TurnID, input.AnswerRev).Scan(&oldDigest, &oldJSON)
		if lookup == nil {
			if oldDigest != input.Digest {
				return ErrConflict
			}
			input.Phases.Mark(PhaseCallbackHead)
			input.Phases.Mark(PhaseCallbackTail)
			return json.Unmarshal([]byte(oldJSON), &receipt)
		}
		if !errors.Is(lookup, sql.ErrNoRows) {
			return lookup
		}
		if turn.mode == "correction" && (turn.parentID == "" || input.AnswerRev != 1) || turn.mode != "correction" && input.AnswerRev != 0 {
			return ErrInvalidTransition
		}
		// The supervisor reports, on the answer frame, whether this turn was offered the submit_answer tool — the same test its
		// adapter applied before it marked the turn's bus endpoint with answer_tool=1. The turn keeps the fact, so the held-reply
		// repair note follows what the turn actually had; a frame without the report (an older supervisor's) leaves the column NULL
		// and the note falls back to the machine's last probed harness version.
		if input.AnswerTool != nil {
			value := 0
			if *input.AnswerTool {
				value = 1
			}
			if _, err := tx.Exec(`UPDATE turn SET answer_tool=? WHERE id=?`, value, turn.id); err != nil {
				return err
			}
			turn.answerTool = sql.NullInt64{Int64: int64(value), Valid: true}
		}
		parent := turn
		if turn.mode == "correction" {
			parent, err = tx.answerTurn(turn.parentID)
			if err != nil {
				return err
			}
			if parent.agentID != turn.agentID || parent.generation != turn.generation || parent.mode != "normal" {
				return ErrScopeMismatch
			}
		}
		receipt = AnswerReceipt{TurnID: input.TurnID, AnswerRev: input.AnswerRev, Digest: input.Digest, MessageIDs: []string{}}
		if input.Parsed != nil {
			receipt.Warnings = input.Parsed.Warnings
		}
		if handled, err := tx.applySwitchHandoffAnswer(turn, input, &receipt); err != nil {
			return err
		} else if handled {
			input.Phases.Mark(PhaseCallbackHead)
			if err := tx.settleAnswerTurn(turn); err != nil {
				return err
			}
			insertErr := tx.insertAnswerReceipt(receipt, input.Candidate)
			input.Phases.Mark(PhaseCallbackTail)
			return insertErr
		}
		input.Phases.Mark(PhaseCallbackHead)
		missedMentionHeld, invalidHeld := false, false
		var dropped []droppedMessage
		if turn.mode == "diagnostic" {
			if input.ParseError != "" || input.Parsed == nil {
				detail := input.ParseError
				if detail == "" {
					detail = "missing parsed diagnostic answer"
				}
				receipt.Result, receipt.HeldReason, receipt.HeldKind, receipt.Error = "held", "correction_unavailable", "invalid_answer", detail
				receipt.ErrorClass = input.ParseErrorClass
				if receipt.ErrorClass == "" {
					receipt.ErrorClass = answer.LegacyErrorClass(detail)
				}
			} else {
				report, err := json.Marshal(input.Parsed)
				if err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE turn SET report_json=? WHERE id=?`, string(report), turn.id); err != nil {
					return err
				}
				receipt.Result = "committed"
			}
		} else {
			if input.Parsed != nil {
				if err := tx.resolveMessageRefs(input.Parsed.Messages); err != nil {
					return err
				}
			}
			// The turn that answers decides whether a handoff needs an outcome: a correction runs under the supervisor it was
			// dispatched to, which may not be its parent's.
			meta := newAnswerMeta()
			reason, detail, err := tx.validateAnswer(meta, parent, input, turn.handoffOutcomeRequired, &receipt.Warnings, &dropped)
			if err != nil {
				return err
			}
			if reason == "" && len(dropped) > 0 && len(dropped) == len(input.Parsed.Messages) {
				// Nothing of the reply can be delivered: hold it whole, as a reply with a single bad target always was.
				reason, detail = dropped[0].reason, dropped[0].detail
			}
			if reason == "" {
				receipt.Result = "committed"
				input.Phases.Mark(PhaseCallbackValidate)
				if err := tx.commitAnswerMessages(meta, parent, input, &receipt, dropped); err != nil {
					return err
				}
				input.Phases.Mark(PhaseCommitMessages)
			} else if reason == "room_closed" || reason == "not_member" {
				receipt.Result, receipt.HeldReason, receipt.HeldKind, receipt.ErrorClass, receipt.Error = "held", reason, reason, "semantic", detail
			} else if reason == "missed_mention" && turn.mode == "normal" && !tx.noActionMode(parent.policyJSON) {
				receipt.Result, receipt.HeldReason, receipt.HeldKind, receipt.ErrorClass, receipt.Error = "held", "correction_unavailable", "missed_mention", "semantic", detail
				missedMentionHeld = true
			} else if turn.mode == "normal" && tx.noActionMode(parent.policyJSON) {
				class := "semantic"
				if input.ParseError != "" || input.Parsed == nil {
					class = input.ParseErrorClass
					if class == "" {
						class = answer.LegacyErrorClass(detail)
					}
				}
				receipt.Result, receipt.HeldReason, receipt.HeldKind, receipt.ErrorClass, receipt.Error = "correction_requested", "", reason, class, detail
			} else {
				class := "semantic"
				if input.ParseError != "" || input.Parsed == nil {
					class = input.ParseErrorClass
					if class == "" {
						class = answer.LegacyErrorClass(detail)
					}
				}
				receipt.Result, receipt.HeldKind, receipt.ErrorClass, receipt.Error = "held", reason, class, detail
				if turn.mode == "correction" {
					receipt.HeldReason = "invalid_after_correction"
				} else {
					receipt.HeldReason = "correction_unavailable"
					// Nobody asks this agent to repair the reply, so tell it
					// why the reply was held on its next turn.
					invalidHeld = turn.mode == "normal"
				}
			}
			if receipt.Result != "committed" {
				if err := tx.recordNonCommittedOutbox(parent, input, receipt); err != nil {
					return err
				}
				input.Phases.Mark(PhaseCallbackValidate)
			}
		}
		if receipt.Result != "correction_requested" {
			if err := tx.settleAnswerTurn(turn); err != nil {
				return err
			}
			if turn.mode == "correction" {
				if err := tx.settleAnswerTurn(parent); err != nil {
					return err
				}
				if err := tx.supersedeParentReceipt(parent.id, &receipt); err != nil {
					return err
				}
			}
		}
		if receipt.Error != "" {
			if receipt.ErrorClass == "" {
				receipt.ErrorClass = answer.LegacyErrorClass(receipt.Error)
			}
			receipt.Error = answer.CanonicalHeldReason(receipt.Error, receipt.ErrorClass)
		}
		for i := range receipt.HeldMessages {
			if receipt.HeldMessages[i].ErrorClass == "" {
				receipt.HeldMessages[i].ErrorClass = answer.LegacyErrorClass(receipt.HeldMessages[i].Error)
			}
			receipt.HeldMessages[i].Error = answer.CanonicalHeldReason(receipt.HeldMessages[i].Error, receipt.HeldMessages[i].ErrorClass)
		}
		if err := tx.insertAnswerReceipt(receipt, input.Candidate); err != nil {
			return err
		}
		if receipt.Result == "committed" {
			if err := tx.resolveDeliveryFailures(turn.agentID, parent.id, committedRooms(input, receipt.HeldMessages)...); err != nil {
				return err
			}
			if len(receipt.HeldMessages) > 0 {
				if err := tx.partialHeldRow(parent, input, receipt); err != nil {
					return err
				}
				sent, err := tx.partialHeldNote(parent, receipt)
				if err != nil {
					return err
				}
				if !sent {
					return tx.deliveryFailedInbox(parent, false, false)
				}
			}
		}
		if receipt.Result == "committed" && turn.mode == "normal" && len(receipt.MessageIDs) == 0 {
			if err := tx.silentTurnNotice(turn); err != nil {
				return err
			}
		}
		if receipt.Result == "correction_requested" && turn.exec != "pending" && turn.exec != "running" {
			if err := tx.ensureCorrectionTurn(turn); err != nil {
				return err
			}
		}
		if receipt.Result == "held" && turn.mode != "diagnostic" {
			var err error
			if missedMentionHeld {
				err = tx.routeMissedMention(parent, input, receipt.Error)
			} else if invalidHeld {
				err = tx.routeInvalidReply(parent, input, receipt.Error)
			} else {
				err = tx.routeUndeliverable(parent, input, receipt, dropped)
			}
			if err != nil {
				return err
			}
		}
		if turn.mode == "diagnostic" && turn.exec != "pending" && turn.exec != "running" {
			if err := tx.completeDiagnostic(turn.id); err != nil {
				return err
			}
		}
		input.Phases.Mark(PhaseCallbackTail)
		return nil
	})
	return receipt, err
}

func (tx *Tx) answerTurn(id string) (answerTurn, error) {
	var turn answerTurn
	var parent, policy sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.id,t.parent_turn_id,t.agent_id,t.session_id,t.room_id,t.mode,t.exec,t.generation,t.attempt,t.terminal_event,a.recovery_block,t.policy_json,t.handoff_outcome_required,t.answer_tool FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, id).
		Scan(&turn.id, &parent, &turn.agentID, &turn.sessionID, &turn.roomID, &turn.mode, &turn.exec, &turn.generation, &turn.attempt, &turn.terminal, &turn.blocked, &policy, &turn.handoffOutcomeRequired, &turn.answerTool)
	turn.parentID, turn.policyJSON = parent.String, policy.String
	return turn, err
}

func (tx *Tx) noActionMode(raw string) bool {
	var policy TurnPolicy
	return json.Unmarshal([]byte(raw), &policy) == nil && policy.Capabilities.NoActionMode
}

var personDMRedirectDetailNoReference = "Replies in a private chat with a person must stay in that chat unless the person names the room with #room in their message. Reply in this chat instead, or ask the person to name an accessible room with #room and send the answer again."
var personDMRedirectDetailNotMember = "The person who woke this turn is not a member of that room."

// personDMRedirectAllowed says whether one message of a turn woken in a private chat with a person may also target targetRoom beside the
// chat: some waking message of the turn, written by a person, must name targetRoom with a live #room_<id> reference (the token the
// mention system already recognises, code spans excluded), and that person must still have a footing in it — a seat in the room, a
// membership row in the room's project and an enabled account, the footing UserRoomAccess reads a project room's access from. The
// agent's own membership of the room stays with the ordinary target rule checked after this one, so a missing seat there keeps its own
// refusal text. detail is the refusal text when allowed is false: without a live reference the reply stays in the chat, and the text
// says how to redirect it.
func (tx *Tx) personDMRedirectAllowed(turnID, targetRoom string) (allowed bool, gate personDMGate, detail string, err error) {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.author_id,m.body FROM turn_note tn
		JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='user'`, turnID)
	if err != nil {
		return false, personDMNoReference, personDMRedirectDetailNoReference, err
	}
	defer rows.Close()
	referenced := false
	for rows.Next() {
		var author, body string
		if err := rows.Scan(&author, &body); err != nil {
			return false, personDMNoReference, personDMRedirectDetailNoReference, err
		}
		named := false
		for _, span := range proseRoomRefSpans(body) {
			if strings.EqualFold(span.Token, targetRoom) {
				named = true
				break
			}
		}
		if !named {
			continue
		}
		referenced = true
		var member int
		// The seat alone is not the footing: a member removed from the room's project mid-turn, or a deactivated account, has no footing
		// left, the way UserRoomAccess reads a project room's access (internal/store/dm.go), so the redirect is refused.
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member rm
			WHERE rm.room_id=? AND rm.member_kind='user' AND rm.member_id=? AND rm.left_at IS NULL
			AND EXISTS(SELECT 1 FROM membership p WHERE p.project_id=(SELECT project_id FROM room WHERE id=rm.room_id) AND p.user_id=rm.member_id)
			AND EXISTS(SELECT 1 FROM user u WHERE u.id=rm.member_id AND u.disabled_at IS NULL)`, targetRoom, author).Scan(&member); err != nil {
			return false, personDMPersonNotMember, personDMRedirectDetailNotMember, err
		}
		if member == 1 {
			return true, "", "", nil
		}
	}
	if err := rows.Err(); err != nil {
		return false, personDMNoReference, personDMRedirectDetailNoReference, err
	}
	if referenced {
		return false, personDMPersonNotMember, personDMRedirectDetailNotMember, nil
	}
	return false, personDMNoReference, personDMRedirectDetailNoReference, nil
}

func (tx *Tx) validateAnswer(meta *answerMeta, turn answerTurn, input AnswerInput, requireOutcome bool, warnings *[]string, dropped *[]droppedMessage) (reason, detail string, dbErr error) {
	if input.ParseError != "" || input.Parsed == nil {
		return "invalid_answer", input.ParseError, nil
	}
	seenAttachments := make(map[string]bool)
	var turnRoomKind, turnRoomProject string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind,project_id FROM room WHERE id=?`, turn.roomID).Scan(&turnRoomKind, &turnRoomProject); err != nil {
		return "", "", err
	}
	// A chat between two agents belongs to no project, so its turn may also report into the agent's own project (a lead woken by the
	// peer's reply has to tell its people). A chat with a person stays closed to everything else.
	agentChat := turnRoomKind == "dm" && turnRoomProject == AgentDMProjectID
	var agentProject string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, turn.agentID).Scan(&agentProject); err != nil {
		return "", "", err
	}
	for i, item := range input.Parsed.Messages {
		if item.Handoff && item.Outcome == "" && requireOutcome {
			return "invalid_answer", fmt.Sprintf("message %d is a handoff without an outcome; set outcome to %s", i, answer.OutcomeChoices), nil
		}
		if turnRoomKind == "dm" && item.Room != turn.roomID && !agentChat {
			// A turn woken in a person's chat may also post into a room that person's waking message names with a live #room_<id>
			// reference, when the person is a member of it; without such a reference the reply stays in the chat.
			allowed, redirectGate, redirectDetail, err := tx.personDMRedirectAllowed(turn.id, item.Room)
			if err != nil {
				return "", "", err
			}
			if !allowed {
				*dropped = append(*dropped, droppedMessage{index: i, reason: "not_member", detail: redirectDetail, personDMGate: redirectGate})
				continue
			}
		}
		var projectID, lifecycle, itemKind string
		err := func() error {
			room, err := meta.room(tx, item.Room)
			if err != nil {
				return err
			}
			projectID, lifecycle, itemKind = room.projectID, room.roomLifecycle, room.roomKind
			return nil
		}()
		if errors.Is(err, sql.ErrNoRows) {
			detail, err := tx.unknownRoomDetail(turn.agentID, item.Room, i)
			return "invalid_answer", detail, err
		}
		if err != nil {
			return "", "", err
		}
		// Agent chats use a system project. A same-project chat may receive this answer from any turn room; a cross-project chat takes the
		// answer through dm_agent's own delivery rules, so a different room cannot bypass them.
		targetAgentChat := itemKind == "dm" && projectID == AgentDMProjectID
		if projectID != agentProject && !targetAgentChat {
			*dropped = append(*dropped, droppedMessage{index: i, reason: "not_member", detail: outsideProjectDetail})
			continue
		}
		// The lifecycle check comes before the gate, so a member of a closed foreign chat reads that the room is closed, not a dm_agent refusal.
		if lifecycle != "open" {
			// The one exception is the answer of the turn that closed the
			// room itself: the newest room_closing event records that turn's
			// ID and the closing agent as its actor, so the closing note
			// commits instead of holding (a close skips its wakes, so nobody
			// is woken by it). A later turn by the same agent, another
			// agent's answer, and every person-initiated close keep the hold.
			var closingTurn, closingActor string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(json_extract(payload_json,'$.turn_id'),''),COALESCE(json_extract(payload_json,'$.actor_id'),'') FROM event WHERE room_id=? AND kind='room_closing' ORDER BY seq DESC LIMIT 1`, item.Room).Scan(&closingTurn, &closingActor); err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", "", err
			}
			if closingTurn != turn.id || closingActor != turn.agentID {
				*dropped = append(*dropped, droppedMessage{index: i, reason: "room_closed", detail: "This room is closing or closed."})
				continue
			}
		}
		if targetAgentChat && item.Room != turn.roomID {
			// Membership first: a non-member gets the membership sentence, and only an active member's write goes through dm_agent's gate.
			memberEarly, err := meta.roomAgentMember(tx, item.Room, turn.agentID)
			if err != nil {
				return "", "", err
			}
			if memberEarly {
				var foreignPeer bool
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member rm JOIN agent a ON a.id=rm.member_id
					WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id<>? AND rm.left_at IS NULL AND a.project_id<>?)`,
					item.Room, turn.agentID, agentProject).Scan(&foreignPeer); err != nil {
					return "", "", err
				}
				if foreignPeer {
					// The same gate, caps and wake a dm_agent call into this chat would meet: a refusal there is a held answer carrying
					// dm_agent's own error text, a pass lets the message commit into the chat like dm_agent's own.
					detail, err := tx.agentChatAnswerRefusal(turn.agentID, item.Room, turn.id)
					if err != nil {
						return "", "", err
					}
					if detail != "" {
						*dropped = append(*dropped, droppedMessage{index: i, reason: "not_member", detail: detail})
						continue
					}
				}
			}
			// A non-member falls through to the membership check below, which says so.
		}
		var member bool
		member, err = meta.roomAgentMember(tx, item.Room, turn.agentID)
		if err != nil {
			return "", "", err
		}
		if !member {
			detail := notMemberDetail
			if item.Force {
				detail += " Force does not allow posting into a room you are not a member of."
			}
			*dropped = append(*dropped, droppedMessage{index: i, reason: "not_member", detail: detail})
			continue
		}
		if !item.Force {
			miss, warning, err := tx.missedAnswerMention(item.Room, projectID, turn.agentID, item.Body)
			if err != nil {
				return "", "", err
			}
			if warning != "" {
				*warnings = append(*warnings, fmt.Sprintf("message %d: %s", i, warning))
			}
			if miss != "" {
				return "missed_mention", fmt.Sprintf("message %d: %s", i, miss), nil
			}
		}
		// A reply names one message of the room the message goes to, by id or by number. A reference that names nothing, or a message of
		// another room (whether the agent may post there or not), never holds the answer: the link is dropped, the message is posted
		// without it, and the receipt carries a warning saying why.
		if item.ReplyTo != "" {
			refRoom, found, err := tx.messageRefRoom(item.ReplyTo)
			if err != nil {
				return "", "", err
			}
			switch {
			case !found:
				*warnings = append(*warnings, fmt.Sprintf("message %d: reply_to %s dropped: no message carries that reference; the message was posted without the reply link", i, safeReplyRef(item.ReplyTo)))
			case refRoom == item.Room:
			default:
				var member bool
				member, err = meta.roomAgentMember(tx, refRoom, turn.agentID)
				if err != nil {
					return "", "", err
				}
				if member {
					*warnings = append(*warnings, fmt.Sprintf("message %d: reply_to %s dropped: message is in another room; the message was posted without the reply link", i, safeReplyRef(item.ReplyTo)))
				} else {
					*warnings = append(*warnings, fmt.Sprintf("message %d: reply_to %s dropped: message is in a room you are not a member of; the message was posted without the reply link", i, safeReplyRef(item.ReplyTo)))
				}
			}
			if refRoom != item.Room || !found {
				input.Parsed.Messages[i].ReplyTo = ""
			}
		}
		if len(input.Parsed.Messages[i].ExpectsReplies) > 0 {
			if problem, err := tx.validateExpectsReplies(turn, input.Parsed.Messages[i], i, projectID); err != nil {
				return "", "", err
			} else if problem != "" {
				return "invalid_answer", problem, nil
			}
		}
		if item.Ask != nil || item.NeedsAttention || len(item.ProposedAnswers) > 0 || len(item.OpenQuestions) > 0 {
			var recipients int
			query := `SELECT COUNT(*) FROM membership WHERE project_id=? AND role IN ('owner','operator')`
			arg := projectID
			var err error
			switch {
			case targetAgentChat:
				// The Inbox shows an agent's question to the owners and operators of the agent's own project and an approval to its owners, so only
				// someone in the chat who is one of them can answer it.
				roles := `'owner','operator'`
				if item.Ask != nil && item.Ask.Kind == "approval" {
					roles = `'owner'`
				}
				err = tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member rm JOIN membership mb ON mb.project_id=? AND mb.user_id=rm.member_id
					WHERE rm.room_id=? AND rm.member_kind='user' AND rm.left_at IS NULL AND mb.role IN (`+roles+`)`, agentProject, item.Room).Scan(&recipients)
			case turnRoomKind == "dm" && item.Room == turn.roomID:
				err = tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='user' AND left_at IS NULL`, turn.roomID).Scan(&recipients)
			default:
				err = tx.tx.QueryRowContext(tx.ctx, query, arg).Scan(&recipients)
			}
			if err != nil {
				return "", "", err
			}
			if recipients == 0 {
				return "invalid_answer", "ask has no authorized recipient", nil
			}
		}
		// The per-message attachment limit a person's message meets in bindAttachments, decided here so an over-limit answer holds whole
		// before any message of it is inserted or any attachment bound (commitAnswerMessages binds through a direct UPDATE and checks
		// neither the count nor anything else).
		if count := len(item.Attachments); count > MaxMessageAttachments {
			return "invalid_answer", fmt.Sprintf("message %d carries %d attachments; a message carries at most %d", i, count, MaxMessageAttachments), nil
		}
		for _, attachment := range item.Attachments {
			if seenAttachments[attachment] {
				return "invalid_answer", fmt.Sprintf("message %d repeats an attachment", i), nil
			}
			seenAttachments[attachment] = true
			var attachmentProject, attachmentRoom, creator string
			var attached sql.NullString
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,COALESCE(room_id,''),message_id,created_by FROM attachment WHERE id=?`, attachment).Scan(&attachmentProject, &attachmentRoom, &attached, &creator)
			if errors.Is(err, sql.ErrNoRows) || err == nil && (attachmentRoom == "" && attachmentProject != projectID || attachmentRoom != "" && attachmentRoom != item.Room || attached.Valid || creator != turn.agentID) {
				return "invalid_answer", fmt.Sprintf("message %d has an invalid attachment; use attachment_put to stage your own file for that room", i), nil
			}
			if err != nil {
				return "", "", err
			}
		}
	}
	return "", "", nil
}

// unresolvedMentionMarker marks the rejection of an id-shaped mention that
// names nobody: missedMentionNote reads it out of the receipt detail to word
// its wake note for an edit, not for the dm_agent/force advice an absent agent
// gets.
const unresolvedMentionMarker = "; valid mentions: "

// candidateListLimit caps how many member candidates the unresolved-mention
// rejection lists before it says how many it left out.
const candidateListLimit = 16

// safeMentionCandidate keeps a candidate's id or name to the characters a
// mention token or a slug is made of, so a stored name cannot reshape the
// rejection text the agent (and the room note) read.
func safeMentionCandidate(text string) string {
	safe := make([]rune, 0, len(text))
	for _, r := range text {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.', r == '@':
			safe = append(safe, r)
		default:
			safe = append(safe, '?')
		}
	}
	return string(safe)
}

// mentionCandidates lists the members a room's mentions may name, each as
// `@<id> (name)`: the live agent members, then the persons @login addressing
// reads. The list is capped; the tail is counted.
func (tx *Tx) mentionCandidates(roomID string) (string, error) {
	members, err := tx.roomRecipients(roomID)
	if err != nil {
		return "", err
	}
	var out []string
	for _, member := range members {
		if member.kind == "agent" && !member.revoked {
			out = append(out, fmt.Sprintf("@%s (%s)", answer.SafeToken(member.id), answer.SafeToken(member.slug)))
		}
	}
	users, err := roomUserRows(tx.tx.QueryContext, tx.ctx, roomID)
	if err != nil {
		return "", err
	}
	for _, user := range users {
		out = append(out, fmt.Sprintf("@%s (%s)", answer.SafeToken(user.id), answer.SafeToken(user.login)))
	}
	if len(out) > candidateListLimit {
		out = append(out[:candidateListLimit], fmt.Sprintf("and %d more", len(out)-candidateListLimit))
	}
	return strings.Join(out, ", "), nil
}

// missedAnswerMention only considers live prose and active members of the
// message's project. Role keys and group tags retain their own addressing
// rules. Beyond the absent-agent guard it rejects an agent's unresolved
// mention: an id-shaped token that names no member of the room and no known
// entity can only be a typo, and it must never pass silently — the rejection
// lists the tokens and the members the room's mentions may name instead.
// A word-shaped token that names a known person of the project who cannot read
// the room (a private chat's non-peer, a disabled member) follows the same
// outside-room rule as an absent agent. A name that matches no known agent or
// person at all is not a mention (a package name, a Java annotation) and is
// left alone, as is any @ glued to a preceding word character (an email
// address); code, fenced and indented, and escaped @ are never live prose.
// An unqualified @slug picks the best matching row: a current member of the
// target room first, then a live agent, else the previous arbitrary pick; a
// project-qualified token keeps its original lookup.
func (tx *Tx) missedAnswerMention(roomID, projectID, authorID, body string) (miss, warning string, dbErr error) {
	type absentMention struct{ token, id string }
	var absent []absentMention
	addressed := false
	judged := map[string]bool{}
	absentMatched := map[string]bool{}
	mctx, err := tx.mentionContextForRoom(roomID, projectID)
	if err != nil {
		return "", "", err
	}
	var ambiguousDispatchers []roomRecipient
	for _, token := range proseMentions(body) {
		// A token may also be a person's login. Only a found agent claims it;
		// an absent agent leaves it for the person scan below.
		if groupTag(token) != "" {
			continue
		}
		if strings.EqualFold(token, "dispatcher") && mctx.dispatcherCount > 1 {
			judged[token] = true
			members, merr := tx.roomRecipients(roomID)
			if merr != nil {
				return "", "", merr
			}
			if _, ok, ambiguous := mctx.dispatcherRoleTarget(members); ok {
				addressed = true
			} else {
				ambiguousDispatchers = ambiguous
			}
			continue
		}
		var id, slug string
		var err error
		if strings.Contains(token, "@") {
			// A project-qualified token keeps its original lookup unchanged.
			err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.id,a.slug FROM agent a JOIN project p ON p.id=a.project_id
				WHERE a.project_id=? AND a.revoked_at IS NULL AND
				(LOWER(a.id)=? OR LOWER(a.slug)=? OR LOWER(a.slug || '@' || p.name)=?)`,
				projectID, token, token, token).Scan(&id, &slug)
		} else {
			// An unqualified token picks the best row: a current member of the
			// target room, then a live agent (the name-free rule), else the
			// previous arbitrary pick.
			err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.id,a.slug FROM agent a JOIN project p ON p.id=a.project_id
				WHERE a.project_id=? AND a.revoked_at IS NULL AND
				(LOWER(a.id)=? OR LOWER(a.slug)=?)
				ORDER BY CASE
					WHEN EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=? AND m.member_kind='agent' AND m.member_id=a.id AND m.left_at IS NULL) THEN 0
					WHEN `+liveAgentCondition+` THEN 1
					ELSE 2
				END, a.created_at, a.id`,
				projectID, token, token, roomID, nameFreeCutoff()).Scan(&id, &slug)
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue // the agent scan has not judged this token; the person scan reads it
		}
		if err != nil {
			return "", "", err
		}
		var member bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL)`, roomID, id).Scan(&member); err != nil {
			return "", "", err
		}
		if member {
			judged[token] = true
			addressed = true
			continue
		}
		absentMatched[token] = true
		absent = append(absent, absentMention{token, id})
	}
	// The person and unresolved-ID scan reads the spans, so it can exempt an
	// @ that a preceding word character claims (an email address).
	var unresolved, outsidePeople []string
	personAddressed := false
	if spans := proseMentionSpans(body); len(spans) > 0 {
		users, err := roomUserRows(tx.tx.QueryContext, tx.ctx, roomID)
		if err != nil {
			return "", "", err
		}
		addressable := map[string]bool{}
		for _, user := range users {
			addressable[strings.ToLower(user.id)] = true
		}
		// personByLogin names a token by project login; found says whether a
		// person of the project carries it.
		personByLogin := func(token string) (userID string, found bool, err error) {
			err = tx.tx.QueryRowContext(tx.ctx, `SELECT u.id FROM user u JOIN membership mb ON mb.project_id=? AND mb.user_id=u.id
				WHERE lower(u.login)=?`, projectID, token).Scan(&userID)
			if errors.Is(err, sql.ErrNoRows) {
				return "", false, nil
			}
			return userID, err == nil, err
		}
		// roomRoleKey reports whether the room holds a live agent whose role's
		// key is the token; such a role key addresses the agents holding it.
		// roleKeyPattern admits keys that begin with usr_ or agt_, so the
		// lookup runs after the stored-id lookups (a real id that exists wins
		// over a same-named role) and before the login fallthrough, so a
		// prefixed role key resolves instead of being held as unresolved.
		roomRoleKey := func(token string) (bool, error) {
			var role int
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member m JOIN agent a ON a.id=m.member_id JOIN role r ON r.id=a.role_id
				WHERE m.room_id=? AND m.member_kind='agent' AND m.left_at IS NULL AND a.revoked_at IS NULL AND lower(r.role_key)=?)`, roomID, token).Scan(&role); err != nil {
				return false, err
			}
			return role == 1, nil
		}
		// An id miss falls through to the person lookup: a login or slug can
		// itself begin with usr_ or agt_ (a person whose login is `usr_alice`,
		// an agent whose slug is `agt_bot`), and such a name resolves like the
		// unprefixed word it is instead of being held as an unresolved id. A
		// truly unknown id still is.
		// written keeps each parsed token's text as the body carries it: the
		// parser lowercases tokens to a lookup key, but the rejection echoes the
		// token as written.
		written := map[string]string{}
		fallThrough := func(token string) error {
			userID, found, err := personByLogin(token)
			if err != nil {
				return err
			}
			if !found {
				// A project agent already claimed this token by slug or ID.
				// Its absent-room guidance runs after the person scan.
				if !absentMatched[token] {
					// The echo keeps the token as the body carries it (the
					// leading @, its case), bounded and note-safe the way
					// every other token echo is: SafeToken caps its length
					// and maps a character a note cannot carry to '?'.
					unresolved = append(unresolved, "@"+answer.SafeToken(strings.TrimPrefix(written[token], "@")))
				}
				return nil
			}
			if addressable[strings.ToLower(userID)] {
				personAddressed = true
			} else {
				outsidePeople = append(outsidePeople, token)
			}
			return nil
		}
		for _, span := range spans {
			token := span.Token
			written[token] = strings.TrimRight(body[span.Start:span.End], "-_")
			if judged[token] || groupTag(token) != "" || !mentionStartsToken(body, span.Start) {
				continue
			}
			switch {
			case strings.HasPrefix(token, "usr_"):
				if addressable[token] {
					personAddressed = true
					continue
				}
				var known int
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM user u JOIN membership mb ON mb.project_id=? AND mb.user_id=u.id WHERE lower(u.id)=?)`, projectID, token).Scan(&known); err != nil {
					return "", "", err
				}
				if known != 0 {
					outsidePeople = append(outsidePeople, token)
					continue
				}
				// A user from another project is a known entity, but is not
				// addressable here. Treat its ID like its login: plain text.
				// A stored ID still takes precedence over a same-named role.
				var foreign int
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM user WHERE lower(id)=?)`, token).Scan(&foreign); err != nil {
					return "", "", err
				}
				if foreign != 0 {
					continue
				}
				inRole, err := roomRoleKey(token)
				if err != nil {
					return "", "", err
				}
				if inRole {
					addressed = true
					continue
				}
				if err := fallThrough(token); err != nil {
					return "", "", err
				}
			case strings.HasPrefix(token, "agt_"):
				var known int
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent WHERE lower(id)=?)`, token).Scan(&known); err != nil {
					return "", "", err
				}
				if known == 0 {
					inRole, err := roomRoleKey(token)
					if err != nil {
						return "", "", err
					}
					if inRole {
						addressed = true
						continue
					}
					if err := fallThrough(token); err != nil {
						return "", "", err
					}
				}
			default:
				// A role key still addresses the agents holding it, and those
				// agents are in the room: they count as addressed, so an
				// outside person beside them is a warning, not a hold.
				inRole, err := roomRoleKey(token)
				if err != nil {
					return "", "", err
				}
				if inRole {
					addressed = true
					continue
				}
				// A person of the project the room belongs to, named by login
				// and unable to read the room (a private chat's non-peer, a
				// disabled member), is outside it like an absent agent.
				userID, found, err := personByLogin(token)
				if err != nil {
					return "", "", err
				}
				if !found {
					continue // matches no known person: not a mention
				}
				if addressable[strings.ToLower(userID)] {
					personAddressed = true
					continue
				}
				outsidePeople = append(outsidePeople, token)
			}
		}
	}
	if len(ambiguousDispatchers) > 0 {
		return fmt.Sprintf("@dispatcher is ambiguous here (%d dispatchers are active and this room has no single dispatcher owner); write the full ID of the dispatcher you mean: %s", len(ambiguousDispatchers), dispatcherAmbiguityList(ambiguousDispatchers)), "", nil
	}
	var members []roomRecipient
	if len(unresolved) > 0 {
		var err error
		members, err = tx.roomRecipients(roomID)
		if err != nil {
			return "", "", err
		}
		// A token equal to a live member's id names that member: it counts as
		// resolved, so it neither holds the reply nor reads as an unresolved
		// near miss.
		kept := unresolved[:0]
		for _, token := range unresolved {
			if unresolvedTokenResolves(members, token) {
				continue
			}
			kept = append(kept, token)
		}
		unresolved = kept
	}
	if len(unresolved) > 0 {
		candidates, err := tx.mentionCandidates(roomID)
		if err != nil {
			return "", "", err
		}
		// A one-character typo in an id-shaped token is answered with the member
		// the writer meant: each token within edit distance two of exactly one
		// live member's id gets its did-you-mean sentence; a token with zero or
		// several near matches is named without one. Nothing in the answer is
		// ever rewritten — the agent corrects the token itself. A suggested
		// token is named only by that sentence; the tokens without one keep
		// today's phrasing, singular or plural.
		plain, suggestions := unresolvedMentionSuggestions(members, unresolved)
		var parts []string
		switch {
		case len(plain) == 1:
			parts = append(parts, plain[0]+" does not name a member of this room")
		case len(plain) > 1:
			parts = append(parts, strings.Join(plain, ", ")+" do not name members of this room")
		}
		parts = append(parts, suggestions...)
		return strings.Join(parts, "; ") + unresolvedMentionMarker + candidates, "", nil
	}
	// A person who cannot read the room is reported like an absent agent, after
	// the agents: one miss or warning at a time, the agent one first.
	personMiss := func() (string, string) {
		if len(outsidePeople) == 0 {
			return "", ""
		}
		if addressed || personAddressed {
			return "", fmt.Sprintf("@%s is outside the target room and was not notified", answer.SafeToken(outsidePeople[0]))
		}
		return fmt.Sprintf("@%s names a person who cannot read this room; retry with force:true", answer.SafeToken(outsidePeople[0])), ""
	}
	if len(absent) == 0 {
		miss, warning := personMiss()
		return miss, warning, nil
	}
	// A shared room can carry a pointer to the committed message. Keep the
	// hold only for absent agents who have no room in common with the author.
	unshared := absent[:0]
	for _, missing := range absent {
		sharedID, _, err := tx.sharedMentionRoom(roomID, projectID, authorID, missing.id)
		if err != nil {
			return "", "", err
		}
		if sharedID == "" {
			unshared = append(unshared, missing)
		}
	}
	if len(unshared) == 0 {
		miss, warning := personMiss()
		return miss, warning, nil
	}
	absent = unshared
	if addressed || personAddressed {
		return "", fmt.Sprintf("@%s is outside the target room and was not notified", answer.SafeToken(absent[0].token)), nil
	}
	missing := absent[0]
	// A room both agents can use would already have carried a pointer above.
	// Do not suggest rooms the author cannot post in.
	return fmt.Sprintf("@%s refers to agent %s, who is not in the target room; use dm_agent or retry with force:true", answer.SafeToken(missing.token), answer.SafeToken(missing.id)), "", nil
}

// committedRooms lists the rooms a committed reply actually posted into: a reply
// with no messages posted nowhere, so it clears no earlier failure by room.
func committedRooms(input AnswerInput, held []HeldMessage) []string {
	var rooms []string
	skip := make(map[int]bool, len(held))
	for _, h := range held {
		skip[h.Index] = true
	}
	if input.Parsed != nil {
		for i, message := range input.Parsed.Messages {
			if message.Room != "" && !skip[i] {
				rooms = append(rooms, message.Room)
			}
		}
	}
	return rooms
}

const heldReplyNotePrefix = "Your previous reply was held: "
const partialHeldNotePrefix = "Part of your previous reply was held: "

const personDMRedirectHeldOpening = "Your previous reply was held: none of the messages were sent. You tried to post in another room from a private chat with a person. Reply in this chat instead, or ask the person to name an accessible room with #room and send the answer again."
const personDMRedirectNoReferenceHint = "The person must name that room with #room in their message before you may post there."
const personDMRedirectNotMemberHint = "The person who woke this turn cannot enter that room."
const personDMRedirectPersonLine = "An agent reply was held because it was addressed to another room, not this chat; nothing was posted there. Ask the agent to reply here, or name an accessible room with #room in your next message."
const personDMRedirectNeutralSourcePrefix = "answer_dm_redirect:"

// The reasons a message's target is refused, each a sentence of its own; a room of another project also names the missing membership.
const notMemberDetail = "The agent is not a member of this room."

const outsideProjectDetail = "This room is outside the agent's project. " + notMemberDetail

// unknownRoomDetail gives a correction a bounded list of rooms this agent can
// actually post in. A malformed target is never echoed without filtering.
func (tx *Tx) unknownRoomDetail(agentID, target string, index int) (string, error) {
	rooms, err := tx.agentRoomSnapshot(agentID)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "message %d targets an unknown room %s", index, answer.SafeToken(target))
	if strings.HasPrefix(target, "room_") {
		suffix := strings.TrimPrefix(target, "room_")
		var projectID string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM agent WHERE id=?`, agentID).Scan(&projectID); err != nil {
			return "", err
		}
		// Only ids of the caller's own project are confirmed: the hint must not tell an agent whether an id exists in another project.
		for _, kind := range []struct{ prefix, query string }{
			{"usr_", `SELECT EXISTS(SELECT 1 FROM membership WHERE user_id=? AND project_id=?)`},
			{"agt_", `SELECT EXISTS(SELECT 1 FROM agent WHERE id=? AND project_id=?)`}} {
			var exists bool
			if err := tx.tx.QueryRowContext(tx.ctx, kind.query, kind.prefix+suffix, projectID).Scan(&exists); err != nil {
				return "", err
			}
			if exists {
				fmt.Fprintf(&b, "; this ID matches a known %s with prefix %s, not a room", map[string]string{"usr_": "person", "agt_": "agent"}[kind.prefix], kind.prefix)
			}
		}
	}
	b.WriteString("; valid rooms:")
	limit := len(rooms)
	if limit > 16 {
		limit = 16
	}
	for _, room := range rooms[:limit] {
		fmt.Fprintf(&b, " %s;", answer.SafeToken(room["room_id"]))
	}
	if len(rooms) > limit {
		fmt.Fprintf(&b, " and %d more", len(rooms)-limit)
	}
	return strings.TrimSuffix(b.String(), ";"), nil
}

// heldDetail canonicalizes a stored held-answer reason: the internal prefix is stripped and a raw decoder error receives the shared generic sentence. Semantic validation details stay verbatim (bounded).
func heldDetail(detail string) string {
	return answer.CanonicalHeldReason(detail, "")
}

// heldDetailWithClass canonicalizes a held-answer reason with its stored error class.
func heldDetailWithClass(detail, class string) string {
	return answer.CanonicalHeldReason(detail, class)
}

// recoveryEvidence reduces raw (non-held) evidence to one safe line for a recovery note: control characters and runs of space collapsed and a
// length bound, so crafted evidence cannot reshape the note.
func recoveryEvidence(detail string) string {
	detail = strings.Join(strings.Fields(detail), " ")
	runes := []rune(detail)
	if len(runes) > 240 {
		return string(runes[:240]) + "…"
	}
	return detail
}

func safeReplyRef(ref string) string {
	return answer.SafeToken(ref)
}

// routeInvalidReply decides where a held, malformed final answer goes. A person never sees a worker's malformed answer first:
//  1. two empty answers in a row, with no tool activity, are a broken session: a recovery to the lead (restart with a fresh session);
//  2. otherwise the agent is told why (the error only: the note is readable in the room, and the agent has its own answer in its session) and
//     woken to send it again (no card);
//  3. when that note was already sent for this turn (the repair failed too), the failure goes to the lead.
//
// A lead (or a worker with no lead to hand to) has nobody above it, so it is told and woken the same way, and only its failed repair becomes
// the delivery_failed card and room notice for people — except when the repair note cannot wake the agent into a repair turn at all: a
// stopped or blocked agent, or one whose machine has not been seen for machineSeenWindow, can never hold again, so its failure reaches its
// lead (or people, when it has nobody above it) at once. The note is still written and queued for when the agent can act again.
func (tx *Tx) routeInvalidReply(parent answerTurn, input AnswerInput, detail string) error {
	var isLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, parent.agentID).Scan(&isLead); err != nil {
		return err
	}
	wakeable, err := tx.repairWakeable(parent.agentID)
	if err != nil {
		return err
	}
	if isLead {
		// The lead is told why and woken to resend; its own next answer may settle the hold, so people hear of it (the Inbox card and the
		// room notice) only once that repair has failed too: a turn already woken by the note is held again. A lead the note cannot wake
		// (stopped, blocked, its machine gone) never gets that second hold, so people hear of it now.
		sent, err := tx.invalidReplyNote(parent, input, detail)
		if err != nil {
			return err
		}
		if !sent || !wakeable {
			resendNote := sent
			if !resendNote {
				resendNote, err = tx.heldReplyNoteOnTurn(parent.id)
				if err != nil {
					return err
				}
			}
			return tx.deliveryFailedInbox(parent, false, resendNote)
		}
		return nil
	}
	if strings.TrimSpace(string(input.Candidate)) == "" {
		broken, err := tx.repeatedEmptyAnswer(parent)
		if err != nil {
			return err
		}
		if broken {
			return tx.brokenSessionRecovery(parent)
		}
	}
	sent, err := tx.invalidReplyNote(parent, input, detail)
	if err != nil {
		return err
	}
	if !sent || !wakeable {
		resendNote := sent
		if !resendNote {
			resendNote, err = tx.heldReplyNoteOnTurn(parent.id)
			if err != nil {
				return err
			}
		}
		return tx.deliveryFailedInbox(parent, true, resendNote)
	}
	return nil
}

// heldReplyNoteOnTurn says whether the turn was woken by a held-reply note (whole or partial).
func (tx *Tx) heldReplyNoteOnTurn(turnID string) (bool, error) {
	var woken bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='system' AND (m.body LIKE ? OR m.body LIKE ?))`, turnID, heldReplyNotePrefix+"%", partialHeldNotePrefix+"%").Scan(&woken)
	return woken, err
}

// invalidReplyNote tells an agent why its previous reply was held, as a system turn note only it can see, and wakes it to resend it. It
// reports false when the turn was itself woken by such a note (the repair failed too), so a repeating invalid shape ends with the lead
// instead of a loop of notes and turns.
func (tx *Tx) invalidReplyNote(turn answerTurn, input AnswerInput, detail string) (bool, error) {
	woken, err := heldNoteWoken(tx, turn.id)
	if err != nil || woken {
		return false, err
	}
	// A parser error quotes what the agent wrote (a field name, a character); the room can read this note, so only the fixed
	// validation texts go in as they are and a quoting one is described instead.
	detail = heldDetail(detail)
	body := heldReplyNotePrefix
	if input.Parsed != nil && len(input.Parsed.Messages) > 0 {
		body += fmt.Sprintf("None of the %d messages in this answer were sent. Not delivered:", len(input.Parsed.Messages))
		for i, item := range input.Parsed.Messages {
			body += fmt.Sprintf(" message %d (%s);", i, safeHeldRoom(item.Room))
		}
		body = strings.TrimSuffix(body, ";") + "."
	}
	body += " " + detail + ". Your previous answer is in your session; send your final answer again as exactly one JSON object with a messages array."
	summary := "Held: the reply could not be sent"
	var tool, variant, launcherID, machineID, harnesses, roleKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.tool,a.variant,COALESCE(a.launcher_id,''),COALESCE(a.machine_id,''),COALESCE(m.harnesses_json,'[]'),r.role_key
		FROM agent a JOIN role r ON r.id=a.role_id LEFT JOIN machine m ON m.id=a.machine_id WHERE a.id=?`, turn.agentID).Scan(&tool, &variant, &launcherID, &machineID, &harnesses, &roleKey); err != nil {
		return false, err
	}
	schema := answer.SchemaFor(answer.IsDispatcherRole(roleKey))
	if tool == "opencode" || tool == "pi" {
		// What the turn actually had wins: the supervisor reports on the answer frame whether its adapter offered the tool for this
		// turn (the same test that marked the turn's bus endpoint), a launcher turn included. An answer that carries no report — an
		// older supervisor's, or one sent before the upgrade — falls back to the machine's last probed version, which knows nothing
		// about a launcher's harness.
		offered := turn.answerTool.Valid && turn.answerTool.Int64 == 1
		if !turn.answerTool.Valid {
			offered = tx.answerToolSupported(tool, variant, launcherID, harnesses)
		}
		if offered {
			body += " End the turn by calling submit_answer. If the tool is unavailable, use this exact answer schema: <json-schema>" + string(schema) + "</json-schema>."
		} else {
			// The turn had no submit_answer tool (an older or unprobed CLI), so naming it would send the agent after a tool it cannot call.
			body += " Use this exact answer schema: <json-schema>" + string(schema) + "</json-schema>."
		}
	}
	_, err = tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: body, Summary: summary, OnlyTargets: []string{turn.agentID}})
	return err == nil, err
}

// answerToolSupported is the held-reply note's fallback for an answer whose supervisor did not report whether the turn had the
// submit_answer tool (an older build): it reads the version the machine last probed for the agent's harness. The server keeps no probed
// version for a launcher's harness, so a launcher agent counts as unsupported and keeps the plain-text repair note, which is correct for
// every version; a turn whose supervisor does report the fact is judged by the turn instead.
func (tx *Tx) answerToolSupported(tool, variant, launcherID, harnesses string) bool {
	if launcherID != "" {
		return false
	}
	var rows []protocol.HarnessRow
	if json.Unmarshal([]byte(harnesses), &rows) != nil {
		return false
	}
	for _, row := range rows {
		if row.Tool == tool && row.Variant == variant {
			return adapter.SupportsAnswerTool(tool, row.Version)
		}
	}
	return false
}

// machineSeenWindow is how fresh a machine's last_seen must be for the repair note's wake to plausibly reach a running turn: supervisors
// ping every 15 s and the stored timestamp is refreshed at most once a minute, so anything older is a machine that cannot take the turn now.
const machineSeenWindow = 5 * time.Minute

// repairWakeable says whether the held-reply repair note can actually wake the agent into a repair turn: an agent that is stopped or not
// accepting, a blocked one, one already recorded lost, or one whose machine has not been seen for machineSeenWindow cannot take a turn,
// so its failure reaches its lead — or people, when it has nobody above it — at once instead of waiting for a second hold that can never
// happen. An agent in a turn is alive (the note queues behind it), and a machine with no recorded last_seen counts as gone.
func (tx *Tx) repairWakeable(agentID string) (bool, error) {
	var desired, observed, lastSeen string
	var blocked bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired,a.observed,a.recovery_block,COALESCE(m.last_seen,'')
		FROM agent a LEFT JOIN machine m ON m.id=a.machine_id WHERE a.id=?`, agentID).Scan(&desired, &observed, &blocked, &lastSeen); err != nil {
		return false, err
	}
	if desired != "active" || blocked || observed == "stopped" || observed == "lost" || lastSeen == "" {
		return false, nil
	}
	seen, err := time.Parse(timestampLayout, lastSeen)
	if err != nil {
		return false, nil
	}
	return time.Since(seen) < machineSeenWindow, nil
}

func (tx *Tx) routeMissedMention(parent answerTurn, input AnswerInput, detail string) error {
	sent, err := tx.missedMentionNote(parent, input, detail)
	if err != nil {
		return err
	}
	if !sent {
		resendNote, err := tx.heldReplyNoteOnTurn(parent.id)
		if err != nil {
			return err
		}
		return tx.deliveryFailedInbox(parent, true, resendNote)
	}
	wakeable, err := tx.repairWakeable(parent.agentID)
	if err != nil || wakeable {
		return err
	}
	return tx.deliveryFailedInbox(parent, true, true)
}

func (tx *Tx) missedMentionNote(turn answerTurn, input AnswerInput, detail string) (bool, error) {
	if woken, err := heldNoteWoken(tx, turn.id); err != nil || woken {
		return false, err
	}
	type missedMessage struct {
		index        int
		room, detail string
	}
	var misses []missedMessage
	if input.Parsed != nil {
		for i, item := range input.Parsed.Messages {
			if item.Force {
				continue
			}
			var projectID string
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM room WHERE id=?`, item.Room).Scan(&projectID); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return false, err
			}
			miss, _, err := tx.missedAnswerMention(item.Room, projectID, turn.agentID, item.Body)
			if err != nil {
				return false, err
			}
			if miss != "" {
				misses = append(misses, missedMessage{i, item.Room, miss})
			}
		}
	}
	if len(misses) == 0 {
		var index int
		if _, err := fmt.Sscanf(detail, "message %d:", &index); err != nil {
			return false, err
		}
		room := ""
		if input.Parsed != nil && index >= 0 && index < len(input.Parsed.Messages) {
			room = input.Parsed.Messages[index].Room
		}
		missDetail := strings.TrimSpace(strings.TrimPrefix(detail, fmt.Sprintf("message %d:", index)))
		misses = append(misses, missedMessage{index, room, missDetail})
	}
	unresolved := false
	var b strings.Builder
	b.WriteString(heldReplyNotePrefix)
	byIndex := make(map[int]missedMessage, len(misses))
	for _, miss := range misses {
		byIndex[miss.index] = miss
	}
	total := len(misses)
	if input.Parsed != nil && len(input.Parsed.Messages) > 0 {
		total = len(input.Parsed.Messages)
	}
	b.WriteString(fmt.Sprintf("None of the %d messages in this answer were sent. Not delivered:", total))
	if input.Parsed != nil && len(input.Parsed.Messages) > 0 {
		for i, item := range input.Parsed.Messages {
			if miss, ok := byIndex[i]; ok {
				b.WriteString("\n- " + heldMessageLine(miss.index, miss.room, heldDetail(miss.detail)))
			} else {
				b.WriteString(fmt.Sprintf("\n- message %d (%s): it had no unreachable mention, but the answer was held as a whole", i, safeHeldRoom(item.Room)))
			}
		}
	} else {
		for _, miss := range misses {
			b.WriteString("\n- " + heldMessageLine(miss.index, miss.room, heldDetail(miss.detail)))
		}
	}
	for _, miss := range misses {
		if strings.Contains(miss.detail, unresolvedMentionMarker) {
			unresolved = true
		}
	}
	if unresolved {
		b.WriteString(" Send the answer again with mentions that resolve.")
	} else {
		b.WriteString(" Use dm_agent to contact the absent agent, resolve the mention, or retry with force:true.")
	}
	b.WriteString(" Your previous answer is in your session; send your final answer again as exactly one JSON object with a messages array.")
	summary := "Held: mentioned an agent outside this room"
	if unresolved {
		summary = "Held: mentioned an address that does not exist here"
	}
	_, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: b.String(), Summary: summary, OnlyTargets: []string{turn.agentID}})
	return err == nil, err
}

// sharedMentionRoom chooses a room that both agents can read. Flow routing
// rooms take priority so a leader receives dispatcher reports there.
func (tx *Tx) sharedMentionRoom(targetRoom, projectID, authorID, recipientID string) (string, string, error) {
	var id, title string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.id,r.title FROM room r
		JOIN room_member author ON author.room_id=r.id AND author.member_kind='agent' AND author.member_id=? AND author.left_at IS NULL
		JOIN room_member recipient ON recipient.room_id=r.id AND recipient.member_kind='agent' AND recipient.member_id=? AND recipient.left_at IS NULL
		WHERE r.project_id=? AND r.id<>? AND r.lifecycle='open' AND r.kind<>'dm'
			AND EXISTS(SELECT 1 FROM room target WHERE target.id=? AND target.kind<>'dm')
		ORDER BY CASE WHEN `+routingRoomKeySQL("r.team_flow_room_key")+` THEN 0 WHEN r.team_flow_room_key='advice' THEN 1 ELSE 2 END,
			(SELECT COUNT(*) FROM room_member member WHERE member.room_id=r.id AND member.left_at IS NULL),r.created_at,r.id LIMIT 1`,
		authorID, recipientID, projectID, targetRoom, targetRoom).Scan(&id, &title)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", nil
	}
	return id, title, err
}

// partialHeldNote tells an agent, as a system note only it can see, which messages of its reply were not delivered and why, with their text so it
// can resend them correctly. Like invalidReplyNote it wakes the agent, and a turn already woken by such a note gets no second one.
func (tx *Tx) partialHeldNote(turn answerTurn, receipt AnswerReceipt) (bool, error) {
	var reachable bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room r JOIN room_member m ON m.room_id=r.id
		WHERE r.id=? AND r.lifecycle='open' AND m.member_kind='agent' AND m.member_id=? AND m.left_at IS NULL)`, turn.roomID, turn.agentID).Scan(&reachable); err != nil || !reachable {
		return false, err
	}
	if woken, err := heldNoteWoken(tx, turn.id); err != nil || woken {
		return false, err
	}
	var b strings.Builder
	b.WriteString(partialHeldNotePrefix)
	b.WriteString("the other messages were delivered and must not be sent again. Not delivered:")
	writeHeldMessages(&b, receipt.HeldMessages, false)
	writeErrorHint(&b, receipt.HeldMessages)
	_, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: b.String(), Summary: "Held: part of the reply was not sent", OnlyTargets: []string{turn.agentID}})
	return err == nil, err
}

// routeUndeliverable decides where a held reply goes when its target was refused (room_closed, not_member). A reply whose messages all go to
// other agents — a private chat with an agent, a mention of an agent, a reply to an agent's message, and no person addressed in any of them —
// raises no Inbox item: its author gets a note in the room it was woken in,
// with the reason, and sends it again. Anything else raises the
// delivery_failed card for people: a plain message, a mention of a person,
// a reply to a person,
// an ask, a mixed message that names an agent and a person, an author that no longer exists, a room the note cannot be written in, and a turn
// that the same kind of note already woke (no loop).
func (tx *Tx) routeUndeliverable(parent answerTurn, input AnswerInput, receipt AnswerReceipt, dropped []droppedMessage) error {
	toLead := receipt.HeldReason == "invalid_after_correction"
	if receipt.HeldReason == "not_member" && input.Parsed != nil && len(dropped) == len(input.Parsed.Messages) && len(dropped) > 0 && everyPersonDMRedirectDrop(dropped) {
		return tx.personDMRedirectHeld(parent, input, dropped)
	}
	sent := false
	if (receipt.HeldReason == "not_member" || receipt.HeldReason == "room_closed") && input.Parsed != nil && len(dropped) == len(input.Parsed.Messages) && len(dropped) > 0 {
		ok, err := tx.agentOnlyReply(parent.agentID, input.Parsed.Messages)
		if err != nil {
			return err
		}
		if ok {
			sent, err = tx.undeliverableAgentNote(parent, input, dropped)
			if err != nil {
				return err
			}
			if sent {
				wakeable, err := tx.repairWakeable(parent.agentID)
				if err != nil || wakeable {
					return err
				}
			}
		}
	}
	resendNote := sent
	if !resendNote {
		var err error
		resendNote, err = tx.heldReplyNoteOnTurn(parent.id)
		if err != nil {
			return err
		}
	}
	return tx.deliveryFailedInbox(parent, toLead, resendNote)
}

// everyPersonDMRedirectDrop says whether every held message met the private-chat redirect gate (personDMGate), so the whole
// hold belongs to the neutral DM path rather than the delivery-failure card.
func everyPersonDMRedirectDrop(dropped []droppedMessage) bool {
	for _, d := range dropped {
		if d.personDMGate == "" {
			return false
		}
	}
	return len(dropped) > 0
}

// personDMRedirectHeld handles a reply held whole by the private-chat redirect gate: the author gets one agent-only note (unless
// its room, membership or turn already woke it) and the person's chat gets one neutral system line. Neither copies the refused
// reply text, the target room's title, or a raw refusal reason, and no delivery-failure card is raised.
func (tx *Tx) personDMRedirectHeld(parent answerTurn, input AnswerInput, dropped []droppedMessage) error {
	if _, err := tx.personDMRedirectHeldNote(parent, input, dropped); err != nil {
		return err
	}
	return tx.personDMRedirectNeutralLine(parent)
}

// personDMRedirectHeldNote writes the agent-only redirect note and reports whether it was written. A closed room, a missing or
// revoked agent seat, or a turn already woken by a held-reply note leaves it unwritten so a repair cannot loop and no card appears.
func (tx *Tx) personDMRedirectHeldNote(turn answerTurn, input AnswerInput, dropped []droppedMessage) (bool, error) {
	var lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, turn.roomID).Scan(&lifecycle); err != nil || lifecycle != "open" {
		return false, err
	}
	var member bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member rm JOIN agent a ON a.id=rm.member_id
		WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=? AND rm.left_at IS NULL AND a.revoked_at IS NULL)`, turn.roomID, turn.agentID).Scan(&member); err != nil || !member {
		return false, err
	}
	var woken bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='system' AND (m.body LIKE ? OR m.body LIKE ?))`, turn.id, heldReplyNotePrefix+"%", partialHeldNotePrefix+"%").Scan(&woken); err != nil || woken {
		return false, err
	}
	var b strings.Builder
	b.WriteString(personDMRedirectHeldOpening)
	noReference, notMember := false, false
	for _, d := range dropped {
		fmt.Fprintf(&b, "\n- message %d (%s)", d.index+1, safeReplyRef(input.Parsed.Messages[d.index].Room))
		switch d.personDMGate {
		case personDMNoReference:
			noReference = true
		case personDMPersonNotMember:
			notMember = true
		}
	}
	if noReference {
		b.WriteString("\n" + personDMRedirectNoReferenceHint)
	}
	if notMember {
		b.WriteString("\n" + personDMRedirectNotMemberHint)
	}
	_, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: b.String(),
		Summary: "Held: reply addressed to another room", OnlyTargets: []string{turn.agentID}})
	return err == nil, err
}

// personDMRedirectNeutralLine writes the one public system line in the person's chat for this turn, keyed in source_out_id so
// a replay or a second call for the same turn writes nothing more. Closed rooms get none.
func (tx *Tx) personDMRedirectNeutralLine(parent answerTurn) error {
	var lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, parent.roomID).Scan(&lifecycle); err != nil {
		return err
	}
	if lifecycle != "open" {
		return nil
	}
	source := personDMRedirectNeutralSourcePrefix + parent.id
	var exists bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM message WHERE source_out_id=?)`, source).Scan(&exists); err != nil || exists {
		return err
	}
	_, err := tx.InsertMessage(Message{RoomID: parent.roomID, AuthorKind: "system", AuthorID: "system", Body: personDMRedirectPersonLine,
		OnlyTargets: []string{}, SourceOutID: source})
	return err
}

// agentOnlyReply says whether every message of a reply is addressed to agents and to nobody else (see routeUndeliverable).
func (tx *Tx) agentOnlyReply(authorID string, messages []answer.Message) (bool, error) {
	var revoked bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT revoked_at IS NOT NULL FROM agent WHERE id=?`, authorID).Scan(&revoked); err != nil || revoked {
		return false, err
	}
	for _, message := range messages {
		if message.Ask != nil || message.NeedsAttention || len(message.ProposedAnswers) > 0 || len(message.OpenQuestions) > 0 {
			return false, nil
		}
		agentSignal := false
		var kind, project string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT kind,project_id FROM room WHERE id=?`, message.Room).Scan(&kind, &project); err != nil {
			return false, err
		}
		members, err := tx.roomRecipients(message.Room)
		if err != nil {
			return false, err
		}
		if kind == "dm" {
			for _, m := range members {
				if m.kind == "user" && !m.implicit {
					return false, nil
				}
				agentSignal = agentSignal || m.kind == "agent" && m.id != authorID
			}
		}
		var projectName string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT name FROM project WHERE id=?`, project).Scan(&projectName); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
		mctx, err := tx.mentionContextForRoom(message.Room, project)
		if err != nil {
			return false, err
		}
		for id := range resolveMentionsCtx(message.Body, authorID, members, project, projectName, mctx, nil) {
			for _, m := range members {
				if m.id != id {
					continue
				}
				if m.kind == "user" {
					return false, nil
				}
				agentSignal = agentSignal || m.id != authorID
			}
		}
		if message.ReplyTo != "" {
			var kindOf, repliedAuthor string
			err := tx.tx.QueryRowContext(tx.ctx, `SELECT author_kind,author_id FROM message WHERE id=?`, message.ReplyTo).Scan(&kindOf, &repliedAuthor)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
			switch kindOf {
			case "user":
				return false, nil
			case "agent":
				agentSignal = agentSignal || repliedAuthor != authorID
			}
		}
		if !agentSignal {
			return false, nil
		}
	}
	return true, nil
}

// undeliverableAgentNote tells the author, as a system note only it can see in the room its turn was woken in, why messages to other agents
// were refused, without copying private text into room history. It reports false (and writes nothing) when the room is not open or the turn was already woken by a held-reply
// note, so the caller raises the card instead.
func (tx *Tx) undeliverableAgentNote(turn answerTurn, input AnswerInput, dropped []droppedMessage) (bool, error) {
	var lifecycle string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, turn.roomID).Scan(&lifecycle); err != nil || lifecycle != "open" {
		return false, err
	}
	var member bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=? AND left_at IS NULL)`, turn.roomID, turn.agentID).Scan(&member); err != nil || !member {
		return false, err
	}
	if woken, err := heldNoteWoken(tx, turn.id); err != nil || woken {
		return false, err
	}
	held := make([]HeldMessage, 0, len(dropped))
	for _, d := range dropped {
		item := input.Parsed.Messages[d.index]
		held = append(held, HeldMessage{Index: d.index, Reason: d.reason, ErrorClass: "semantic", Error: d.detail, Room: item.Room, Body: item.Body})
	}
	var b strings.Builder
	b.WriteString(heldReplyNotePrefix)
	b.WriteString("a message to another agent was not delivered, and no person was asked about it. Send it again to that agent with the `dm_agent` tool. Not delivered:")
	writeHeldMessages(&b, held, true)
	writeErrorHint(&b, held)
	_, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: b.String(), Summary: "Held: a message to another agent was not delivered", OnlyTargets: []string{turn.agentID}})
	return err == nil, err
}

// unresolvedMentionSuggestions splits the unresolved id-shaped tokens of a
// hold by their near matches: a token within edit distance two of exactly one
// live member's id (case-insensitively; an exact match is not a near miss, it
// would have resolved) yields one did-you-mean sentence naming that member,
// and a token with zero or several near matches comes back as plain, for the
// caller to name with the plain phrasing it keeps today.
func unresolvedMentionSuggestions(members []roomRecipient, unresolved []string) (plain, suggestions []string) {
	for _, token := range unresolved {
		id := strings.TrimPrefix(token, "@")
		match, count := -1, 0
		for i, member := range members {
			if member.kind != "agent" && member.kind != "user" || member.revoked {
				continue
			}
			if strings.EqualFold(id, member.id) {
				count = 0
				break
			}
			if mentionIDNearMatch(id, member.id) {
				count++
				match = i
			}
		}
		if count != 1 {
			plain = append(plain, token)
			continue
		}
		member := members[match]
		// The held token arrives bounded, but the sentence bounds its echo
		// itself too, so no caller can route an unbounded token through here.
		suggestions = append(suggestions, fmt.Sprintf("@%s matches nobody; did you mean @%s (%s)?", answer.SafeToken(strings.TrimPrefix(token, "@")), answer.SafeToken(member.id), answer.SafeToken(member.slug)))
	}
	return plain, suggestions
}

// unresolvedTokenResolves says whether an unresolved id-shaped token is in
// fact a live member's id, written in any case: such a token names that
// member and counts as resolved, not as a miss.
func unresolvedTokenResolves(members []roomRecipient, token string) bool {
	id := strings.TrimPrefix(token, "@")
	for _, member := range members {
		if member.revoked || member.kind != "agent" && member.kind != "user" {
			continue
		}
		if strings.EqualFold(id, member.id) {
			return true
		}
	}
	return false
}

// mentionIDNearMatch says whether two mention ids are the same word up to two
// edits (insertions, deletions or substitutions), case-insensitively — the
// distance a one-character typo stays inside.
func mentionIDNearMatch(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if a == b || len(a) > len(b)+2 || len(b) > len(a)+2 {
		return false
	}
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := []int{i}
		rowMin := i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			v := min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
			cur = append(cur, v)
			rowMin = min(rowMin, v)
		}
		if rowMin > 2 {
			return false
		}
		prev = cur
	}
	return prev[len(b)] <= 2
}
