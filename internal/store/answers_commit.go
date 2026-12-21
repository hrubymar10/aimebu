package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
)

// insertOutbox writes one answer message's outbox row. The room check reads
// the answer's cached room existence (a missing room is kept as the missing
// sentinel, never as a success) and keeps the turn's own room for a malformed
// target, which the outbox room_id foreign key requires; the cache decides
// only which room the row names, never whether the message may go there —
// the validation and membership reads still authorize that. The paths outside
// the answer commit pass a nil cache and read fresh.
func (tx *Tx) insertOutbox(meta *answerMeta, turn answerTurn, input AnswerInput, index int, item answer.Message, state, heldReason string) (string, error) {
	id, err := newID("out")
	if err != nil {
		return "", err
	}
	roomID := item.Room
	exists, err := meta.roomExists(tx, roomID)
	if err != nil {
		return "", err
	}
	if !exists {
		roomID = turn.roomID // Retain malformed targets privately in the receipt.
	}
	var ask, attachments any
	if item.Ask != nil {
		data, err := json.Marshal(item.Ask)
		if err != nil {
			return "", err
		}
		ask = string(data)
	}
	if item.Attachments != nil {
		data, err := json.Marshal(item.Attachments)
		if err != nil {
			return "", err
		}
		attachments = string(data)
	}
	visualPlan, err := json.Marshal(item.VisualPlan)
	if err != nil {
		return "", err
	}
	appendixPages, err := json.Marshal(item.AppendixPages)
	if err != nil {
		return "", err
	}
	proposed, err := json.Marshal(item.ProposedAnswers)
	if err != nil {
		return "", err
	}
	questions, err := json.Marshal(item.OpenQuestions)
	if err != nil {
		return "", err
	}
	_, err = tx.Exec(`INSERT INTO outbox(id,turn_id,answer_rev,idx,agent_id,room_id,body,reply_to,thread_root,ask_json,attachments_json,visual_plan_json,appendix_pages_json,digest,state,held_reason,dedupe_key,needs_attention,proposed_answers_json,open_questions_json)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, id, turn.id, input.AnswerRev, index, turn.agentID, roomID, item.Body,
		nullable(item.ReplyTo), nil, ask, attachments, nullablePlan(item.VisualPlan, visualPlan), nullablePlan(item.AppendixPages, appendixPages), input.Digest, state,
		nullable(heldReason), fmt.Sprintf("%s:%d:%d", turn.id, input.AnswerRev, index), item.NeedsAttention,
		nullableList(item.ProposedAnswers, proposed), nullableList(item.OpenQuestions, questions))
	return id, err
}

// defaultReplyTarget is the one message an answer that names no reply_to is plainly about: the turn was woken by exactly one note written in the
// room, and the answer is a single message back to that room (not an ask). The note must be a person's, unless the answer is a handoff: a handoff
// answers whoever briefed or nudged the worker, an agent as often as a person, and the link carries it back to them. It returns "" in every other
// case, because a guess is worse than no link: a turn that carries several notes, a message to another room (alone or beside one to this room), an
// ask, a plain message after an agent's note, or a second message could each be about anything.
func (tx *Tx) defaultReplyTarget(turn answerTurn, input AnswerInput) (string, error) {
	if turn.mode != "normal" || input.Parsed == nil {
		return "", nil
	}
	if len(input.Parsed.Messages) != 1 || input.Parsed.Messages[0].Room != turn.roomID {
		return "", nil
	}
	var notes int
	var messageID, authorKind, roomID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*),COALESCE(MIN(m.id),''),COALESCE(MIN(m.author_kind),''),COALESCE(MIN(m.room_id),'') FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id WHERE tn.turn_id=?`, turn.id).
		Scan(&notes, &messageID, &authorKind, &roomID)
	if err != nil || notes != 1 || roomID != turn.roomID || authorKind != "user" && !(authorKind == "agent" && input.Parsed.Messages[0].Handoff) {
		return "", err
	}
	return messageID, nil
}

func (tx *Tx) commitAnswerMessages(meta *answerMeta, turn answerTurn, input AnswerInput, receipt *AnswerReceipt, dropped []droppedMessage) error {
	defaultTo, err := tx.defaultReplyTarget(turn, input)
	if err != nil {
		return err
	}
	heldAt := make(map[int]droppedMessage, len(dropped))
	for _, d := range dropped {
		heldAt[d.index] = d
	}
	var wokeNobody []int64
	var ambiguities []string
	var missedWarnings []missedMentionWarning
	for index, item := range input.Parsed.Messages {
		if d, held := heldAt[index]; held {
			// Held alone: the row keeps what the agent wrote (its target may not exist or be readable), and the rest of the reply goes on.
			held := item
			held.ReplyTo = ""
			outID, err := tx.insertOutbox(meta, turn, input, index, held, "proposed", "")
			if err != nil {
				return err
			}
			if err := OutboxTransitions.Transition("proposed", "held"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE outbox SET state='held',held_reason=? WHERE id=?`, d.reason, outID); err != nil {
				return err
			}
			if receipt.HeldReason == "" {
				receipt.HeldReason, receipt.HeldKind, receipt.ErrorClass, receipt.Error = d.reason, d.reason, "semantic", d.detail // what the delivery-failed card shows
			}
			receipt.HeldMessages = append(receipt.HeldMessages, HeldMessage{Index: index, Reason: d.reason, ErrorClass: "semantic", Error: d.detail, Room: item.Room, Body: item.Body})
			continue
		}
		defaulted := defaultTo != "" && item.Room == turn.roomID && item.ReplyTo == "" && item.Ask == nil
		if defaulted {
			item.ReplyTo = defaultTo
		}
		outID, err := tx.insertOutbox(meta, turn, input, index, item, "proposed", "")
		if err != nil {
			return err
		}
		if err := OutboxTransitions.Transition("proposed", "validated"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE outbox SET state='validated' WHERE id=?`, outID); err != nil {
			return err
		}
		var askJSON string
		if item.Ask != nil {
			data, err := json.Marshal(item.Ask)
			if err != nil {
				return err
			}
			askJSON = string(data)
		}
		message, err := tx.insertMessage(meta, Message{RoomID: item.Room, AuthorKind: "agent", AuthorID: turn.agentID,
			Body: item.Body, ReplyTo: item.ReplyTo, AskJSON: askJSON, SourceOutID: outID, Handoff: item.Handoff, Outcome: handoffOutcome(item),
			NeedsAttention: item.NeedsAttention, ProposedAnswersJSON: jsonList(item.ProposedAnswers), OpenQuestionsJSON: jsonList(item.OpenQuestions),
			VisualPlanJSON: rawList(item.VisualPlan), AppendixPagesJSON: rawList(item.AppendixPages)})
		if err != nil {
			return err
		}
		receipt.MessageIDs = append(receipt.MessageIDs, message.ID)
		if err := tx.recordDispatcherCommit(meta, turn, item, message); err != nil {
			return err
		}
		forwarded := 0
		if !item.Force {
			if forwarded, err = tx.forwardMissingMentions(meta, message); err != nil {
				return err
			}
		}
		ambiguous, err := tx.ambiguousMentions(meta, message)
		if err != nil {
			return err
		}
		if len(ambiguous) > 0 {
			ambiguities = append(ambiguities, fmt.Sprintf("#%d: %s", message.No, strings.Join(ambiguous, "; ")))
		}
		missed, err := tx.missedMentionWarnings(meta, message, item.Force)
		if err != nil {
			return err
		}
		missedWarnings = append(missedWarnings, missed...)
		if forwarded == 0 && len(ambiguous) == 0 && len(missed) == 0 {
			silent, err := tx.messageWokeNobody(meta, turn, message)
			if err != nil {
				return err
			}
			if silent {
				wokeNobody = append(wokeNobody, message.No)
			}
		}
		if defaulted {
			if err := tx.recordReplyDefault(meta, turn, message); err != nil {
				return err
			}
		}
		room, err := meta.room(tx, item.Room)
		if err != nil {
			return err
		}
		known := make(map[string]bool, len(room.members))
		for _, member := range room.members {
			known[strings.ToLower(member.slug)] = true
		}
		if warning := legacyPrefixWarning(item.Body, known); warning != "" {
			receipt.Warnings = append(receipt.Warnings, fmt.Sprintf("message %d: %s", index, warning))
		}
		for _, attachment := range item.Attachments {
			if _, err := tx.Exec(`UPDATE attachment SET message_id=?,room_id=? WHERE id=? AND message_id IS NULL`, message.ID, item.Room, attachment); err != nil {
				return err
			}
		}
		if item.Ask != nil {
			if err := tx.askInbox(meta, turn, message, item.Ask); err != nil {
				return err
			}
		} else if item.NeedsAttention || len(item.ProposedAnswers) > 0 || len(item.OpenQuestions) > 0 {
			if err := tx.attentionInbox(meta, turn, message, item); err != nil {
				return err
			}
		}
		if err := OutboxTransitions.Transition("validated", "committed"); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE outbox SET state='committed' WHERE id=?`, outID); err != nil {
			return err
		}
	}
	if err := tx.ambiguousMentionNote(turn, ambiguities); err != nil {
		return err
	}
	if err := tx.missedMentionWarningNote(turn, missedWarnings); err != nil {
		return err
	}
	return tx.noWakeNote(turn, wokeNobody)
}

const ambiguousNotePrefix = "Your mention addressed nobody: "

// ambiguousMentions lists the live @tokens of a committed agent message that two or more agents of its room answer to. Such a token addresses
// none of them, whatever else the message reaches (a reply, a person in the room, another mention), so the sender is told at once which full
// IDs would name each one. An agent that shares its name only with people is not ambiguous: it and the people are all addressed.
func (tx *Tx) ambiguousMentions(meta *answerMeta, message Message) ([]string, error) {
	room, err := meta.room(tx, message.RoomID)
	if err != nil {
		return nil, err
	}
	projectID, projectName := room.projectID, room.projectName
	if projectID == AgentDMProjectID { // a chat between agents reads no mentions
		return nil, nil
	}
	members := room.members
	mctx, err := tx.mentionContextForRoom(message.RoomID, projectID)
	if err != nil {
		return nil, err
	}
	var trace []MentionTrace
	resolveMentionsCtx(message.Body, message.AuthorID, members, projectID, projectName, mctx, &trace)
	var out []string
	for _, entry := range trace {
		if entry.Outcome != "ambiguous" {
			continue
		}
		var forms []string
		for _, person := range entry.Reached {
			if person.Kind == "agent" {
				forms = append(forms, "@"+person.ID)
			}
		}
		if strings.EqualFold(entry.Token, "dispatcher") && mctx.dispatcherCount > 1 {
			out = append(out, fmt.Sprintf("@dispatcher is ambiguous here (%d dispatchers are active and this room has no single dispatcher owner); write the full ID of the dispatcher you mean: %s", len(forms), strings.Join(forms, " or ")))
			continue
		}
		out = append(out, fmt.Sprintf("@%s is ambiguous (%d agents in the room share the slug); write the full ID of the one you mean: %s", entry.Token, len(forms), strings.Join(forms, " or ")))
	}
	return out, nil
}

// ambiguousMentionNote tells the agent, as a system note only it can see, which of its mentions addressed nobody because several agents share the
// name. It is sent in every kind of room, with a person in it or not, because the agent believes it has addressed someone. A turn woken by such
// a note gets no second one, so an agent that repeats the ambiguous name ends there rather than in a loop of notes.
func (tx *Tx) ambiguousMentionNote(turn answerTurn, lines []string) error {
	if len(lines) == 0 {
		return nil
	}
	var woken bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='system' AND m.body LIKE ?)`, turn.id, ambiguousNotePrefix+"%").Scan(&woken); err != nil || woken {
		return err
	}
	body := ambiguousNotePrefix + strings.Join(lines, ". ") + ". Send a short pointer to your message with the right name; do not repeat the whole message."
	_, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{turn.agentID}})
	return err
}

const missedMentionNotePrefix = "Your message mentioned an agent who received nothing: "
const missedMentionWakeReason = "missed_mention"
const missedMentionPlaceholder = "Private delivery notice"

type missedMentionWarning struct {
	messageNo int64
	agentID   string
	agentSlug string
	roomID    string
}

// missedMentionWarnings lists the live same-project agents a committed message named in ordinary prose that are not
// members of its room and received nothing. With force, every such agent counts because no pointer was forwarded; without
// force only an agent with no shared room to forward into counts, because forwardMissingMentions already woke the rest.
func (tx *Tx) missedMentionWarnings(meta *answerMeta, message Message, force bool) ([]missedMentionWarning, error) {
	room, err := meta.room(tx, message.RoomID)
	if err != nil {
		return nil, err
	}
	projectID := room.projectID
	if projectID == AgentDMProjectID { // a chat between agents reads no mentions
		return nil, nil
	}
	members := room.members
	present := map[string]bool{}
	liveRoles := map[string]bool{}
	for _, member := range members {
		if member.kind != "agent" {
			continue
		}
		present[strings.ToLower(member.id)] = true
		if !member.revoked {
			liveRoles[strings.ToLower(member.role)] = true
		}
	}
	seen := map[string]bool{}
	var out []missedMentionWarning
	for _, token := range proseMentions(message.Body) {
		if groupTag(token) != "" || liveRoles[token] {
			continue
		}
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT a.id,a.slug FROM agent a JOIN project p ON p.id=a.project_id
			WHERE a.project_id=? AND a.revoked_at IS NULL AND
			(LOWER(a.id)=? OR LOWER(a.slug)=? OR LOWER(a.slug || '@' || p.name)=? OR LOWER(a.slug || '@' || p.id)=?)
			ORDER BY CASE WHEN `+liveAgentCondition+` THEN 0 ELSE 1 END, a.created_at, a.id`,
			projectID, token, token, token, token, nameFreeCutoff())
		if err != nil {
			return nil, err
		}
		var ids, slugs []string
		for rows.Next() {
			var id, slug string
			if err := rows.Scan(&id, &slug); err != nil {
				rows.Close()
				return nil, err
			}
			ids = append(ids, id)
			slugs = append(slugs, slug)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if len(ids) != 1 { // unresolved, a person, or ambiguous: not one missed agent
			continue
		}
		id, slug := ids[0], slugs[0]
		key := strings.ToLower(id)
		if id == message.AuthorID || present[key] || seen[key] {
			continue
		}
		seen[key] = true
		sharedID, _, err := tx.sharedMentionRoom(message.RoomID, projectID, message.AuthorID, id)
		if err != nil {
			return nil, err
		}
		if !force && sharedID != "" {
			continue // forwardMissingMentions woke this agent through the shared room
		}
		out = append(out, missedMentionWarning{messageNo: message.No, agentID: id, agentSlug: slug, roomID: sharedID})
	}
	return out, nil
}

// missedMentionNote tells the sender, in a system message only it can see, which named agents received nothing and how to
// reach them. The visible message carries no details; the private text and wake reason live on the sender's note, which
// dispatch delivers in place of the visible body. A turn already woken by such a note gets no second one (no warning loop).
func (tx *Tx) missedMentionWarningNote(turn answerTurn, warnings []missedMentionWarning) error {
	if len(warnings) == 0 {
		return nil
	}
	var woken bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='system' AND COALESCE(NULLIF(n.delivery_body,''),m.body) LIKE ?)`, turn.id, missedMentionNotePrefix+"%").Scan(&woken); err != nil || woken {
		return err
	}
	var b strings.Builder
	b.WriteString(missedMentionNotePrefix)
	for i, warning := range warnings {
		if i > 0 {
			b.WriteString("; ")
		}
		route := "use dm_agent or ask your lead or dispatcher to relay a short pointer"
		if warning.roomID != "" {
			route = "post a short pointer in #" + warning.roomID
		}
		fmt.Fprintf(&b, "#%d @%s (%s): %s", warning.messageNo, safeMentionCandidate(warning.agentSlug), warning.agentID, route)
	}
	b.WriteString(". Do not repeat the whole message, a short pointer to it is enough.")
	message, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system",
		Body: missedMentionPlaceholder, Summary: "Private delivery notice", OnlyTargets: []string{turn.agentID}, Routine: true})
	if err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE note SET delivery_body=?,wake_reason=? WHERE message_id=? AND agent_id=?`,
		b.String(), missedMentionWakeReason, message.ID, turn.agentID)
	return err
}

const noWakeNotePrefix = "Your message woke nobody: "

// messageWokeNobody says an agent's message addressed nobody at all and woke nobody, so whoever should act next never hears of it: no target (a
// person counts), no note. Not when it was not meant to reach anyone, or was meant to and was stopped on purpose: a reply (to a person it
// targets them; to an agent with no wake it was stopped by the reply guard), a private chat, a message that asks a person for something, a
// message in a turn a person in that room woke (it is said to them), and an unaddressed message the broadcast limit stopped. Nor a lead's
// message, nor any message in a room with a person in it (an explicit human member, or the home room): people read their rooms without being
// woken, so a lead's status line to them is not lost. The note is for rooms of agents alone, where nobody will ever read it.
func (tx *Tx) messageWokeNobody(meta *answerMeta, turn answerTurn, message Message) (bool, error) {
	if message.ReplyTo != "" || asksAPerson(message) {
		return false, nil
	}
	if t := strings.TrimSpace(message.TargetsJSON); t != "" && t != "[]" && t != "null" {
		return false, nil
	}
	if meta == nil {
		// The callers outside the answer commit keep the one composite read.
		var kind string
		var notes int
		var human, lead bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.kind,(SELECT COUNT(*) FROM note WHERE message_id=?),
			EXISTS(SELECT 1 FROM room_member m WHERE m.room_id=r.id AND m.member_kind='user' AND m.left_at IS NULL),
			COALESCE((SELECT ro.cap_is_lead FROM agent a JOIN role ro ON ro.id=a.role_id WHERE a.id=?),0)
			FROM room r WHERE r.id=?`, message.ID, message.AuthorID, message.RoomID).Scan(&kind, &notes, &human, &lead); err != nil {
			return false, err
		}
		if kind == "dm" || kind == "home" || human || lead || notes > 0 {
			return false, nil
		}
		return tx.messageWokeNobodyTail(message)
	}
	// With the cache, only the note count stays per message: its value is the
	// message itself. The room kind, the room's explicit human membership and
	// the author's lead capability are room and agent metadata the cache
	// already holds.
	var notes int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM note WHERE message_id=?`, message.ID).Scan(&notes); err != nil {
		return false, err
	}
	room, err := meta.room(tx, message.RoomID)
	if err != nil {
		return false, err
	}
	author, err := meta.agent(tx, message.AuthorID)
	if err != nil {
		return false, err
	}
	var human bool
	for _, member := range room.members {
		if member.kind == "user" && !member.implicit {
			human = true
			break
		}
	}
	if room.roomKind == "dm" || room.roomKind == "home" || human || author.capIsLead || notes > 0 {
		return false, nil
	}
	return tx.messageWokeNobodyTail(message)
}

// messageWokeNobodyTail is the per-message part every path shares: whether
// the turn was woken by a person in this room, and the reply-wake guard.
func (tx *Tx) messageWokeNobodyTail(message Message) (bool, error) {
	if answersPerson, err := tx.turnHasPersonNote(message.SourceOutID, message.RoomID); err != nil || answersPerson {
		return false, err
	}
	if len(proseMentions(message.Body)) == 0 {
		prior, err := tx.recentReplyWakes(message.RoomID, message.ID)
		if err != nil || prior >= ReplyWakeHops {
			return false, err
		}
	}
	return true, nil
}

// noWakeNote tells an agent, as a system note only it can see, that messages it just wrote woke nobody, so it can say again who should act.
// A turn woken by such a note gets no second one: an agent that again writes to nobody ends there rather than in a loop of notes.
func (tx *Tx) noWakeNote(turn answerTurn, numbers []int64) error {
	if len(numbers) == 0 || turn.mode != "normal" {
		return nil
	}
	var woken bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind='system' AND m.body LIKE ?)`, turn.id, noWakeNotePrefix+"%").Scan(&woken); err != nil || woken {
		return err
	}
	refs := make([]string, len(numbers))
	for i, no := range numbers {
		refs[i] = fmt.Sprintf("#%d", no)
	}
	body := noWakeNotePrefix + strings.Join(refs, ", ") + " reached no agent and no person. Mention who should act (a live @name in ordinary prose) or reply to their message; do not repeat the whole message, a short pointer to it is enough."
	_, err := tx.InsertMessage(Message{RoomID: turn.roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{turn.agentID}})
	return err
}

// forwardMissingMentions posts a short pointer in a room shared by the
// author and each absent addressee. The grant exposes only this message,
// never the rest of its room, and the targeted note wakes its recipient.
// It reports how many pointers it posted.
func (tx *Tx) forwardMissingMentions(meta *answerMeta, message Message) (int, error) {
	room, err := meta.room(tx, message.RoomID)
	if err != nil {
		return 0, err
	}
	projectID, kind := room.projectID, room.roomKind
	if kind == "dm" {
		return 0, nil
	}
	forwarded := 0
	seen := map[string]bool{}
	for _, token := range proseMentions(message.Body) {
		if groupTag(token) != "" {
			continue
		}
		var recipientID string
		// Live-first like missedAnswerMention: a stopped namesake must never
		// win the lookup while a live agent holds the slug.
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.id FROM agent a JOIN project p ON p.id=a.project_id
			WHERE a.project_id=? AND a.revoked_at IS NULL AND
			(LOWER(a.id)=? OR LOWER(a.slug)=? OR LOWER(a.slug || '@' || p.name)=?)
			ORDER BY CASE WHEN `+liveAgentCondition+` THEN 0 ELSE 1 END, a.created_at, a.id LIMIT 1`,
			projectID, token, token, token, nameFreeCutoff()).Scan(&recipientID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if seen[recipientID] || recipientID == message.AuthorID {
			continue
		}
		seen[recipientID] = true
		var member bool
		for _, candidate := range room.members {
			if candidate.kind == "agent" && candidate.id == recipientID {
				member = true
				break
			}
		}
		if member {
			continue
		}
		sharedID, _, err := tx.sharedMentionRoom(message.RoomID, projectID, message.AuthorID, recipientID)
		if err != nil {
			return 0, err
		}
		if sharedID == "" {
			continue
		}
		// The pointer names the author and the room the mention lives in by their stored tokens, even when the recipient
		// may not see the room (a room the reader has no access to renders as #private-room, never by its title); the
		// message reference itself carries the grant that lets the recipient read it.
		pointer, err := tx.InsertMessage(Message{RoomID: sharedID, AuthorKind: "system", AuthorID: "system",
			Body:        fmt.Sprintf("@%s mentioned you in #%s: #%d", message.AuthorID, message.RoomID, message.No),
			OnlyTargets: []string{recipientID}})
		if err != nil {
			return 0, err
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO message_reference_grant(source_message_id,target_no) VALUES (?,?)`, pointer.ID, message.No); err != nil {
			return 0, err
		}
		forwarded++
	}
	return forwarded, nil
}

func jsonList[T any](items []T) string {
	if len(items) == 0 {
		return ""
	}
	data, _ := json.Marshal(items)
	return string(data)
}

func nullableList[T any](items []T, encoded []byte) any {
	if len(items) == 0 {
		return nil
	}
	return string(encoded)
}

// agentProject is an agent's project through the answer's metadata cache: one read per distinct agent instead of one per committed message. A
// missing agent row keeps the not-found error the direct query returned.
func agentProject(meta *answerMeta, tx *Tx, agentID string) (string, error) {
	agent, err := meta.agent(tx, agentID)
	if err != nil {
		return "", err
	}
	if !agent.found {
		return "", sql.ErrNoRows
	}
	return agent.projectID, nil
}

// attentionInbox writes the Inbox row for an agent's attention card (needs_attention without a structured ask, with or without proposed
// answers or open questions). An agent whose manager would take its ask hands the card to the same manager (handCardToManager): the item
// is hidden from the people's Inbox by lead_due_at, carries no attention mark, so an escalated card is an ordinary question item listed
// in the people's Inbox in any room, and the manager is woken with the handover note. An agent with no manager keeps its card with the
// people, marked attention as before.
func (tx *Tx) attentionInbox(meta *answerMeta, turn answerTurn, message Message, item answer.Message) error {
	projectID, err := agentProject(meta, tx, turn.agentID)
	if err != nil {
		return err
	}
	route, err := tx.workerAskManager(projectID, message.RoomID, turn.agentID)
	if err != nil {
		return err
	}
	options := struct {
		Text            string                `json:"text"`
		Options         []string              `json:"options"`
		FreeText        bool                  `json:"free_text"`
		ProposedAnswers []string              `json:"proposed_answers,omitempty"`
		OpenQuestions   []answer.OpenQuestion `json:"open_questions,omitempty"`
		Attention       bool                  `json:"attention"`
	}{Text: message.Body, Options: item.ProposedAnswers, FreeText: true,
		ProposedAnswers: item.ProposedAnswers, OpenQuestions: item.OpenQuestions, Attention: route.ID == ""}
	itemID, err := tx.insertAnswerItem(meta, turn, message, "question", options, route.ID == "")
	if err != nil || route.ID == "" {
		return err
	}
	_, err = tx.handCardToManager(itemID, projectID, message.RoomID, turn.agentID, turn.id, message.ID, route, "Attention card", message.Body)
	return err
}

func rawList(items []json.RawMessage) string {
	if items == nil {
		return ""
	}
	data, _ := json.Marshal(items)
	return string(data)
}

func nullablePlan(items []json.RawMessage, encoded []byte) any {
	if items == nil {
		return nil
	}
	return string(encoded)
}

func (tx *Tx) recordNonCommittedOutbox(turn answerTurn, input AnswerInput, receipt AnswerReceipt) error {
	if input.Parsed == nil {
		return nil
	}
	state := "held"
	if receipt.Result == "correction_requested" {
		state = "superseded"
	}
	for index, item := range input.Parsed.Messages {
		// Invalid references remain in the raw candidate on the receipt;
		// nullable outbox foreign keys cannot point at missing messages.
		item.ReplyTo = ""
		if _, err := tx.insertOutbox(nil, turn, input, index, item, "proposed", ""); err != nil {
			return err
		}
		if state == "superseded" {
			// The proposed row is invalid until the repair turn replaces the
			// entire revision; the old revision cannot be partly committed.
			if err := OutboxTransitions.Transition("proposed", "invalid"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE outbox SET state='invalid' WHERE turn_id=? AND answer_rev=? AND idx=?`, turn.id, input.AnswerRev, index); err != nil {
				return err
			}
			if err := OutboxTransitions.Transition("invalid", "superseded"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE outbox SET state='superseded' WHERE turn_id=? AND answer_rev=? AND idx=?`, turn.id, input.AnswerRev, index); err != nil {
				return err
			}
		} else {
			if err := OutboxTransitions.Transition("proposed", "held"); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE outbox SET state='held',held_reason=? WHERE turn_id=? AND answer_rev=? AND idx=?`, receipt.HeldReason, turn.id, input.AnswerRev, index); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *Tx) askInbox(meta *answerMeta, turn answerTurn, message Message, ask *answer.Ask) error {
	itemID, err := tx.insertAnswerItem(meta, turn, message, ask.Kind, ask, false)
	if err != nil {
		return err
	}
	projectID, err := agentProject(meta, tx, turn.agentID)
	if err != nil {
		return err
	}
	route, err := tx.workerAskManager(projectID, message.RoomID, turn.agentID)
	if err != nil {
		return err
	}
	handed, err := tx.handCardToManager(itemID, projectID, message.RoomID, turn.agentID, turn.id, message.ID, route, "Ask", ask.Text)
	if err != nil || handed {
		return err
	}
	// The ask stays with the people: the ordinary creation event raises the human card and notification.
	_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: message.RoomID, AgentID: turn.agentID, TurnID: turn.id,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "message_id": message.ID})})
	return err
}

// insertAnswerItem writes the Inbox row for an agent-raised card. created says whether the ordinary inbox_item_created event rides the
// insert: a card routing hands to a manager (an ask, or an attention card) must not raise it, so its caller appends the event itself only
// when nobody took the item, and handCardToManager raises the handover note and event instead.
func (tx *Tx) insertAnswerItem(meta *answerMeta, turn answerTurn, message Message, kind string, payload any, created bool) (string, error) {
	// The item belongs to the asking agent's project, whatever room it asked in: a chat between agents has no members of its own to see it.
	projectID, err := agentProject(meta, tx, turn.agentID)
	if err != nil {
		return "", err
	}
	id, err := newID("inb")
	if err != nil {
		return "", err
	}
	options, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,message_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES (?,?,?,?,?,?,'agent',?,?,?,?)`, id, projectID, message.RoomID, message.ID, turn.id, turn.agentID, turn.agentID, kind, string(options), timestamp()); err != nil {
		return "", err
	}
	if created {
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: message.RoomID, AgentID: turn.agentID, TurnID: turn.id,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "message_id": message.ID})})
	}
	return id, err
}

// recordReplyDefault notes in the turn's events that the server, not the agent, chose this message's reply_to.
func (tx *Tx) recordReplyDefault(meta *answerMeta, turn answerTurn, message Message) error {
	projectID, err := agentProject(meta, tx, turn.agentID)
	if err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "reply_defaulted", ProjectID: projectID, RoomID: message.RoomID, AgentID: turn.agentID, TurnID: turn.id,
		PayloadJSON: payloadJSON(map[string]string{"message_id": message.ID, "reply_to": message.ReplyTo})})
	return err
}

// handoffOutcome is the outcome a message stores: a handoff's own, nothing for any other message (the parser already dropped one there).
func handoffOutcome(item answer.Message) string {
	if !item.Handoff {
		return ""
	}
	return item.Outcome
}
