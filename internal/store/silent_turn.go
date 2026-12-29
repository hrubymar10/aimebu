package store

import (
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"

	"github.com/goccy/go-json"
)

// silentTurnEvent is the event kind that records a silent-turn notice; the debounce reads it.
const silentTurnEvent = "silent_turn"

// silentTurnDeferredEvent records the silent-turn notice a silent turn put off because the agent had a command of its own queued
// or running: the job's end will wake it, and the notice must wait for that turn instead of firing while the agent is busy.
// The payload carries the requester and room pairs the turn would have announced (silentTurnAddressKey, comma joined) and
// the addressing message's sequence of each, comma joined in the same order. The notice is deferred, not lost: the first
// later silent turn of the agent with no command of its own open fires every outstanding deferral at its original requesters.
const silentTurnDeferredEvent = "silent_turn_deferred"

// silentTurnDeferredFiredEvent consumes deferrals: its payload's `upto` is the highest deferred-event sequence the fire
// processed, so the outstanding deferrals are exactly the deferred events written after the newest fired marker. Writing
// the marker even when nothing was announced (every deferred address was answered, or its room closed) keeps a consumed
// deferral from firing twice once the per-requester debounce re-arms, without writing a silent_turn event that would
// wrongly mark older unrelated addresses as noticed for the owed path.
const silentTurnDeferredFiredEvent = "silent_turn_deferred_fired"

// addressingNoteWhere is the SQL predicate that marks a note as a personal address to an agent: its message came from another agent
// or from a person (never the agent itself), and its wake reason is neither a broadcast nor a group tag, the two reaches that name
// nobody in particular. The silent-turn owed-work path and the idle-worker sweep both read it, with the agent's own ID bound to its
// one placeholder, so the two never drift apart on what counts as addressed.
const addressingNoteWhere = `m.author_kind IN ('agent','user') AND NOT (m.author_kind='agent' AND m.author_id=?)
		AND n.wake_reason NOT IN ('broadcast','group')`

// silentTurnNotice runs after a normal turn committed an answer with no message. A worker that was addressed (a note from an agent or a person
// that is not a broadcast or a group tag) and ended its turn without a word may have left work behind (a harness background job that will
// never wake it), so each room the turn was addressed in gets the system line "<agent> ended its turn without a message", and every agent
// that addressed it is woken (reason silent_turn) to check whether it still owes something, unless it already answered that author after the
// note or reacted to the message that woke it (answeredAfter; the reaction check in the loop). A turn that added a reaction has answered (the
// prompt asks for a reaction instead of an acknowledgement message), so it is not announced. A lead has nobody above it to tell. A turn woken
// only by system notes (a command's end, a scheduled note) owes nobody an answer from this turn — but an agent whose role owes work, one that
// can neither spawn nor manage the flow (a worker, researcher or reviewer; not a dispatcher, coordinator or advisor, which never hand off, so
// their window would reach back to their spawn and the lead's newest address would look owed forever), that still owes work from an earlier
// address must not sit idle unnoticed either (a held reply settled quietly once left a worker idle for hours), so such a turn still raises
// the notice when the agent owes work: it has been addressed since its last handoff, or since it was spawned when it never handed off, and
// has not handed off since; it has no command of its own queued or running (the command's end will wake it); no note is queued for it; and
// it has not answered or acknowledged the address since (after the address a message of its own in that room mentions the author or replies
// to one of the author's messages, or it reacted to the address or to a later message of the author there). That notice goes to whoever
// addressed it last among the addresses it has not answered, in the room that note came from. A turn that carried a broadcast or a group tag
// stays excluded either way. A direct notice is said once per requester (the address author, by kind and ID) and room, until the agent posts
// a message in that room, so a worker that keeps answering nothing does not wake its author again and again while a different requester in
// the same room still gets one and a post in another room re-arms nothing here; an address the owed path has announced is not announced
// again even after the agent posts elsewhere. The notice itself is a system note for the author, so the author's own silent answer to it
// never raises another one.
//
// A turn that would announce but finds a command job of the agent itself queued or running defers instead: the job's end will wake the
// agent, so the notice waits (event `silent_turn_deferred`, the requester and room pairs and their address sequences) and no line or wake
// is written while the agent is only waiting for its own job. The deferral is not a cancellation: the first later silent turn of the agent
// with no such command open fires every outstanding deferral at its original requesters — the same line, wake reason, answered and
// reaction checks and per-requester debounce, judged against the deferred address's own sequence — and marks them consumed with a
// `silent_turn_deferred_fired` marker, so a job that ends between two silent turns still tells whoever addressed the agent, for a worker
// and just as much for a dispatcher or coordinator, whose roles the owed path below never judges. The broadcast and group exclusion is
// judged before anything is announced, deferred, fired or consumed: a turn woken only by a broadcast or a group tag leaves an outstanding
// deferral untouched, for the first later silent turn that is not excluded.
func (tx *Tx) silentTurnNotice(turn answerTurn) error {
	var isLead, spawn bool
	var roleKey, cardinality, projectID, flowKey string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead,r.cap_can_spawn,r.role_key,r.cardinality,a.project_id,p.team_flow_key FROM agent a JOIN role r ON r.id=a.role_id JOIN project p ON p.id=a.project_id WHERE a.id=?`, turn.agentID).Scan(&isLead, &spawn, &roleKey, &cardinality, &projectID, &flowKey); err != nil {
		return err
	}
	if isLead {
		return nil
	}
	// A reaction is how the prompt asks agents to acknowledge, so a turn that reacted to anything has answered: it is not silent. The turn's
	// window starts when it started running, or (for a turn never marked running) when its first note was queued.
	var reacted bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM reaction WHERE member_kind='agent' AND member_id=? AND created_at>=
		COALESCE((SELECT started_at FROM turn WHERE id=?),(SELECT MIN(n.created_at) FROM turn_note tn JOIN note n ON n.id=tn.note_id WHERE tn.turn_id=?),''))`,
		turn.agentID, turn.id, turn.id).Scan(&reacted); err != nil {
		return err
	}
	if reacted {
		return nil
	}
	// A command job of the agent itself that is queued or running will wake it when it ends: announcing a silent turn now would
	// fire while the agent is only waiting for its own job. The notice is deferred (below and in the direct path), not dropped.
	openJob, err := tx.agentHasOpenCommandJob(turn.agentID)
	if err != nil {
		return err
	}
	// Debounce: a notice already given for a requester in a room is not repeated until the agent posts a message in that room, so the
	// check runs per note below (silentTurnAnnounced), not once for the whole turn: one requester's notice must not consume another's.
	lines := map[string]string{}   // room → the notice's message ID
	woken := map[string]bool{}     // agent authors woken this turn, across rooms
	announced := map[string]bool{} // the requester and room pairs this turn announces, for the event's payload
	var authors []string
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.room_id,m.author_kind,m.author_id,n.wake_reason,m.seq,m.id FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? AND m.author_kind IN ('agent','user') AND NOT (m.author_kind='agent' AND m.author_id=?)
		ORDER BY m.seq`, turn.id, turn.agentID)
	if err != nil {
		return err
	}
	type addressed struct {
		roomID, authorKind, authorID, wakeReason, messageID string
		seq                                                 int64 // the addressing message's seq: a post by this worker after it answers the author
	}
	var notes, excluded []addressed
	for rows.Next() {
		var item addressed
		if err := rows.Scan(&item.roomID, &item.authorKind, &item.authorID, &item.wakeReason, &item.seq, &item.messageID); err != nil {
			rows.Close()
			return err
		}
		if item.wakeReason == "broadcast" || item.wakeReason == "group" {
			excluded = append(excluded, item)
		} else {
			notes = append(notes, item)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(excluded) > 0 {
		// A turn woken by a broadcast or a group tag is not an answer to anybody in particular: it stays excluded even when the worker owes
		// work, and it neither announces, defers, fires nor consumes an outstanding deferral — the exclusion is judged before the fire below,
		// so the deferral waits for the first later silent turn that is not excluded.
		return nil
	}
	if len(notes) == 0 {
		// Woken only by system notes (or by nothing): the worker may still owe work from an earlier address. Only a role that owes work is
		// judged: one that can neither spawn nor manage the flow (flowCoreRole is the same core-versus-worker split the metered-agent
		// count uses). A dispatcher, coordinator or advisor never hands off, so its "since" would reach back to its spawn and its lead's
		// newest address would look owed forever; the direct path above still holds such an agent to the address its current turn served.
		if !spawn && !flowCoreRole(flowKey, roleKey, isLead, cardinality) {
			if err := tx.silentTurnOwedNotice(turn, lines, woken, announced, &authors); err != nil {
				return err
			}
		}
	}
	// With no command of its own open, every deferral an earlier silent turn recorded while one was is fired here, after this turn's own
	// exclusions are judged, so an excluded turn fires and consumes nothing; the deferred addresses are still judged before this turn's
	// own, and both share one notice line, one wake set and one event.
	if !openJob {
		if err := tx.silentTurnFireDeferrals(turn, projectID, lines, woken, announced, &authors); err != nil {
			return err
		}
	}
	seen := map[string]bool{} // the requester and room pairs this turn's notes already judged
	deferred := []silentTurnDeferral{}
	for _, item := range notes {
		key := silentTurnAddressKey(item.roomID, item.authorKind, item.authorID)
		// The note's own exclusions are judged before the requester dedup: an answered note does not announce its requester or take its
		// slot in this turn, so an unanswered note of the same requester later in the turn (or in a later turn, the address never having
		// been announced) still warns, and a reaction to the waking message is the acknowledgement the prompt asks for. A note judged
		// answered or reacted gives no line and no wake: the worker answered, and a line would repeat on every later silent turn nothing
		// dedups (no event is written without an announced requester).
		if item.authorKind == "agent" {
			answered, err := tx.answeredAfter(turn.agentID, item.roomID, item.authorID, item.seq)
			if err != nil {
				return err
			}
			if answered {
				continue
			}
			var reacted bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM reaction WHERE message_id=? AND member_kind='agent' AND member_id=?)`,
				item.messageID, turn.agentID).Scan(&reacted); err != nil {
				return err
			}
			if reacted {
				continue
			}
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		already, err := tx.silentTurnAnnounced(turn.agentID, item.roomID, item.authorKind, item.authorID)
		if err != nil {
			return err
		}
		if already {
			continue
		}
		if openJob {
			// The agent is only waiting for its own command job: put the notice off instead of firing it now. The room's
			// lifecycle is judged again when the deferral fires, so an open check here would only spend a query.
			deferred = append(deferred, silentTurnDeferral{key: key, seq: item.seq})
			continue
		}
		var open bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, item.roomID).Scan(&open); err != nil {
			return err
		}
		if !open {
			continue
		}
		messageID, ok := lines[item.roomID]
		if !ok {
			// Shown to the room, waking nobody by itself (OnlyTargets empty): only the agents that addressed the worker are woken, below.
			// The notice names the worker by its stored @agt_<id> token (names are reusable); the human view translates it.
			message, err := tx.InsertMessage(Message{RoomID: item.roomID, AuthorKind: "system", AuthorID: "system", Body: "@" + turn.agentID + " ended its turn without a message", OnlyTargets: []string{}})
			if err != nil {
				return err
			}
			messageID = message.ID
			lines[item.roomID] = messageID
		}
		announced[key] = true
		if item.authorKind != "agent" || woken[item.authorID] {
			continue
		}
		var live bool
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.revoked_at IS NULL AND EXISTS(SELECT 1 FROM room_member rm WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=a.id AND rm.left_at IS NULL)
			FROM agent a WHERE a.id=?`, item.roomID, item.authorID).Scan(&live)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if !live {
			continue
		}
		if _, err := tx.InsertNote(Note{AgentID: item.authorID, MessageID: messageID, RoomID: item.roomID, WakeReason: silentTurnEvent}); err != nil {
			return err
		}
		woken[item.authorID] = true
		authors = append(authors, item.authorID)
	}
	if len(deferred) > 0 {
		// Nothing was announced: the turn only put its notice off. The deferral event records the requester and room pairs and
		// their address sequences, and the first later silent turn with no command of its own open fires them (silentTurnFireDeferrals).
		// Every silent turn with a command of its own open records its own event, even when an earlier one for the same requester
		// and room is still outstanding: the fire judges every recorded event at its own address's sequence, and the shared lines,
		// woken and announced maps keep one line per room and one wake per requester no matter how many events name the same key —
		// so a newer unanswered address is never swallowed by an older deferral whose address the agent has since answered or
		// reacted to (judging that at defer time would race the agent's own later acknowledgement).
		keys := make([]string, 0, len(deferred))
		seqs := make([]string, 0, len(deferred))
		for _, item := range deferred {
			keys = append(keys, item.key)
			seqs = append(seqs, strconv.Itoa(int(item.seq)))
		}
		if _, err := tx.AppendEvent(Event{Kind: silentTurnDeferredEvent, ProjectID: projectID, RoomID: turn.roomID, AgentID: turn.agentID, TurnID: turn.id, PayloadJSON: payloadJSON(map[string]string{"addresses": strings.Join(keys, ","), "seqs": strings.Join(seqs, ",")})}); err != nil {
			return err
		}
		return nil
	}
	if len(lines) == 0 {
		return nil
	}
	// notices names the notice messages, so a delivery of one to an agent that addressed the worker can add the end of this turn's output;
	// addresses names the requester and room pairs this notice announced, so the next silent turn can skip an already announced requester
	// (silentTurnAnnounced) without also skipping a different one.
	notices := make([]string, 0, len(lines))
	for _, messageID := range lines {
		notices = append(notices, messageID)
	}
	slices.Sort(notices)
	addresses := make([]string, 0, len(announced))
	for key := range announced {
		addresses = append(addresses, key)
	}
	slices.Sort(addresses)
	_, err = tx.AppendEvent(Event{Kind: silentTurnEvent, ProjectID: projectID, RoomID: turn.roomID, AgentID: turn.agentID, TurnID: turn.id, PayloadJSON: payloadJSON(map[string]string{"woken": strings.Join(authors, ","), "notices": strings.Join(notices, ","), "addresses": strings.Join(addresses, ",")})})
	return err
}

// silentTurnAddressKey marks one announced requester: the room and the address author's kind and ID, "|" joined. The IDs are
// server-generated (room_, agt_, usr_) and carry neither character.
func silentTurnAddressKey(roomID, authorKind, authorID string) string {
	return roomID + "|" + authorKind + "|" + authorID
}

// silentTurnDeferral is one requester a silent turn put off while the agent had a command of its own queued or running: the requester and
// room pair (silentTurnAddressKey) and the addressing message's sequence, so the fire can judge the very address that was put off.
type silentTurnDeferral struct {
	key string
	seq int64
}

// agentHasOpenCommandJob is whether the agent has a command job of its own queued or running: its end will wake the agent,
// so a silent turn while it waits defers its notice instead of firing it.
func (tx *Tx) agentHasOpenCommandJob(agentID string) (bool, error) {
	var open bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM command_job WHERE agent_id=? AND state IN ('queued','running'))`, agentID).Scan(&open)
	return open, err
}

// silentTurnFireDeferrals fires every deferral a previous silent turn of the agent recorded (silentTurnDeferredEvent) that no
// fire has consumed yet: the first silent turn of the agent with no command of its own queued or running tells the original
// requesters, the same line, wake reason, answered and reaction checks and per-requester debounce as a direct notice, judged
// against the deferred address's own sequence. It marks them consumed with a `silent_turn_deferred_fired` marker even when
// nothing was announced, so a consumed deferral cannot fire twice once the debounce re-arms. Announcements join the caller's
// shared notice state, so a turn that both fires deferred addresses and announces its own writes one line per room and one event.
func (tx *Tx) silentTurnFireDeferrals(turn answerTurn, projectID string, lines map[string]string, woken map[string]bool, announced map[string]bool, authors *[]string) error {
	var upto int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(MAX(CAST(json_extract(payload_json,'$.upto') AS INTEGER)),0) FROM event WHERE agent_id=? AND kind=?`, turn.agentID, silentTurnDeferredFiredEvent).Scan(&upto); err != nil {
		return err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT seq,payload_json FROM event WHERE agent_id=? AND kind=? AND seq>? ORDER BY seq`, turn.agentID, silentTurnDeferredEvent, upto)
	if err != nil {
		return err
	}
	type deferredEvent struct {
		seq  int64
		keys []string
		seqs []int64
	}
	var events []deferredEvent
	for rows.Next() {
		var seq int64
		var raw string
		if err := rows.Scan(&seq, &raw); err != nil {
			rows.Close()
			return err
		}
		var payload struct {
			Addresses string `json:"addresses"`
			Seqs      string `json:"seqs"`
		}
		if err := json.Unmarshal([]byte(raw), &payload); err != nil {
			rows.Close()
			return err
		}
		item := deferredEvent{seq: seq, keys: strings.Split(payload.Addresses, ","), seqs: []int64{}}
		for _, field := range strings.Split(payload.Seqs, ",") {
			value, err := strconv.ParseInt(field, 10, 64)
			if err != nil {
				rows.Close()
				return err
			}
			item.seqs = append(item.seqs, value)
		}
		events = append(events, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(events) == 0 {
		return nil
	}
	for _, event := range events {
		for i, key := range event.keys {
			if i >= len(event.seqs) {
				break
			}
			parts := strings.SplitN(key, "|", 3)
			if len(parts) != 3 {
				continue
			}
			roomID, authorKind, authorID := parts[0], parts[1], parts[2]
			var open bool
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, roomID).Scan(&open); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				return err
			}
			if !open {
				continue
			}
			answered, err := tx.answeredAfter(turn.agentID, roomID, authorID, event.seqs[i])
			if err != nil {
				return err
			}
			if answered {
				continue
			}
			if authorKind == "agent" {
				reacted, err := tx.reactedAfter(turn.agentID, roomID, authorKind, authorID, event.seqs[i])
				if err != nil {
					return err
				}
				if reacted {
					continue
				}
			}
			already, err := tx.silentTurnAnnounced(turn.agentID, roomID, authorKind, authorID)
			if err != nil {
				return err
			}
			if already {
				continue
			}
			messageID, ok := lines[roomID]
			if !ok {
				// Shown to the room, waking nobody by itself (OnlyTargets empty): only the agents that addressed the worker are woken, below.
				message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: "@" + turn.agentID + " ended its turn without a message", OnlyTargets: []string{}})
				if err != nil {
					return err
				}
				messageID = message.ID
				lines[roomID] = messageID
			}
			announced[key] = true
			if authorKind != "agent" || woken[authorID] {
				continue
			}
			var live bool
			err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.revoked_at IS NULL AND EXISTS(SELECT 1 FROM room_member rm WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=a.id AND rm.left_at IS NULL)
				FROM agent a WHERE a.id=?`, roomID, authorID).Scan(&live)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			if !live {
				continue
			}
			if _, err := tx.InsertNote(Note{AgentID: authorID, MessageID: messageID, RoomID: roomID, WakeReason: silentTurnEvent}); err != nil {
				return err
			}
			woken[authorID] = true
			*authors = append(*authors, authorID)
		}
	}
	if _, err := tx.AppendEvent(Event{Kind: silentTurnDeferredFiredEvent, ProjectID: projectID, RoomID: turn.roomID, AgentID: turn.agentID, TurnID: turn.id, PayloadJSON: payloadJSON(map[string]string{"upto": strconv.Itoa(int(events[len(events)-1].seq))})}); err != nil {
		return err
	}
	return nil
}

// silentTurnAnnounced is whether a silent-turn event of this agent written after the agent's last message in the room has already announced
// this requester (the address author's kind and ID): the direct notice is one per silent agent, room and requester until the agent posts a
// message in that room, so a different requester in the room still gets one, a repeated mention from the same requester before such a post
// gets no second notice, and a post in another room re-arms nothing here. Messages and events share one sequence.
func (tx *Tx) silentTurnAnnounced(agentID, roomID, authorKind, authorID string) (bool, error) {
	var lastSeq int64
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(MAX(seq),0) FROM message WHERE room_id=? AND author_kind='agent' AND author_id=?`, roomID, agentID).Scan(&lastSeq); err != nil {
		return false, err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT COALESCE(json_extract(payload_json,'$.addresses'),'') FROM event WHERE agent_id=? AND kind=? AND seq>?`, agentID, silentTurnEvent, lastSeq)
	if err != nil {
		return false, err
	}
	want := silentTurnAddressKey(roomID, authorKind, authorID)
	found := false
	for rows.Next() {
		var addresses string
		if err := rows.Scan(&addresses); err != nil {
			rows.Close()
			return false, err
		}
		for _, entry := range strings.Split(addresses, ",") {
			if entry == want {
				found = true
				break
			}
		}
		if found {
			break
		}
	}
	if err := rows.Close(); err != nil {
		return false, err
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return found, nil
}

// answeredAfter is whether the silent agent already posted in the room, after the message at seq by waker, a message that mentions waker or
// replies to one of waker's messages: the answer the waker's note was waiting for, so a silent turn does not wake it again. A mention is the
// stored @agt_<id> token in the body, not targets_json: a message that names nobody is a broadcast, and its targets list every member.
func (tx *Tx) answeredAfter(agentID, roomID, waker string, seq int64) (bool, error) {
	tx.store.answeredAfterQueries.Add(1)
	var answered bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM message p WHERE p.room_id=? AND p.author_kind='agent' AND p.author_id=? AND p.seq>?
		AND (instr(p.body,?)>0
		 OR EXISTS(SELECT 1 FROM message r WHERE r.id=p.reply_to AND r.author_kind='agent' AND r.author_id=?)))`,
		roomID, agentID, seq, "@"+waker, waker).Scan(&answered)
	return answered, err
}

// reactedAfter is whether the agent reacted, in the room, to the address or to any later message of the author that made it: the address and
// whatever that author says after it are acknowledged together, the way the direct path reads a reaction to the message that woke it. The
// filter is the address author's kind and id, so a reaction to another agent's message does not answer the address and a person's address
// answered with a reaction counts.
func (tx *Tx) reactedAfter(agentID, roomID, authorKind string, authorID string, seq int64) (bool, error) {
	var reacted bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM reaction r JOIN message m ON m.id=r.message_id
		WHERE m.room_id=? AND m.author_kind=? AND m.author_id=? AND m.seq>=? AND r.member_kind='agent' AND r.member_id=?)`,
		roomID, authorKind, authorID, seq, agentID).Scan(&reacted)
	return reacted, err
}

// silentTurnOwedNotice raises the silent-turn notice for an agent whose role owes work (it can neither spawn nor manage the flow; the caller
// gates that) and whose silent turn carried no note from an agent or a person at all — it was woken only by system notes (a command's end, a
// scheduled note), or by nothing. Such a turn owes nobody an answer from itself, but the agent must not sit idle with work owed from an
// earlier address unnoticed. The agent owes work when all four hold: it has been addressed by an agent or a person since its last handoff
// (or since it was spawned, when it never handed off) and has not handed off since; it has no command of its own queued or running (the
// command's end will wake it); no note is queued for it; and it has not already answered or acknowledged the address (after the address a
// message of its own in that room mentions the author or replies to one of the author's messages, or it reacted to the address or to a later
// message of the author that made it — the reaction is the acknowledgement the prompt asks for). The notice goes to whoever addressed it last among
// the addresses it has not answered, in the room that note came from: the same line, wake reason and per-requester debounce as the notice for an
// addressed turn; a person author reads the line, an agent author is woken only while still a live member there.
func (tx *Tx) silentTurnOwedNotice(turn answerTurn, lines map[string]string, woken map[string]bool, announced map[string]bool, authors *[]string) error {
	// The worker's last handoff: a committed handoff with an outcome, or a legacy handoff delivered as a handoff wake note (the lead or
	// coordinator it reached), on a message the worker authored; before that, its spawn. This is the same committed-handoff predicate
	// idle_worker.go uses: an outcome handoff in an agent chat or a room with no lead/coordinator creates no handoff wake note.
	var since string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE((SELECT MAX(m.created_at) FROM message m
		WHERE m.author_kind='agent' AND m.author_id=? AND (m.outcome<>''
		OR EXISTS(SELECT 1 FROM note n WHERE n.message_id=m.id AND n.wake_reason='handoff'))),(SELECT created_at FROM agent WHERE id=?))`,
		turn.agentID, turn.agentID).Scan(&since); err != nil {
		return err
	}
	var addressed bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND `+addressingNoteWhere+` AND n.created_at>=?)`, turn.agentID, turn.agentID, since).Scan(&addressed); err != nil {
		return err
	}
	if !addressed {
		return nil
	}
	var running bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM command_job WHERE agent_id=? AND state IN ('queued','running'))`, turn.agentID).Scan(&running); err != nil {
		return err
	}
	if running {
		return nil
	}
	// A note queued for the worker is a wakeup that is still coming — but not the notes this very turn is serving: they were dispatched
	// with it, and it has just answered them.
	var queued bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM note n JOIN room r ON r.id=n.room_id
		WHERE n.agent_id=? AND n.state='queued' AND r.lifecycle='open'
		AND NOT EXISTS(SELECT 1 FROM turn_note tn WHERE tn.note_id=n.id AND tn.turn_id=?))`, turn.agentID, turn.id).Scan(&queued); err != nil {
		return err
	}
	if queued {
		return nil
	}
	// Only the newest address per author and room can be owed: an answer after it is after every older address from that author there, so the
	// same rule answers those too. Grouping keeps the lookup count to one per author and room, not one per note, however far back a worker's
	// addresses reach (a dispatcher never hands off, so its list reaches back to its spawn). The direct path above uses the same rule for a
	// note this very turn served.
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT m.author_kind,m.author_id,n.room_id,MAX(m.seq) FROM note n JOIN message m ON m.id=n.message_id
		WHERE n.agent_id=? AND `+addressingNoteWhere+` AND n.created_at>=?
		GROUP BY m.author_kind,m.author_id,n.room_id ORDER BY MAX(m.seq) DESC`,
		turn.agentID, turn.agentID, since)
	if err != nil {
		return err
	}
	var authorKind, authorID, roomID string
	var owed bool
	for rows.Next() {
		var kind, id, room string
		var seq int64
		if err := rows.Scan(&kind, &id, &room, &seq); err != nil {
			rows.Close()
			return err
		}
		answered, err := tx.answeredAfter(turn.agentID, room, id, seq)
		if err != nil {
			rows.Close()
			return err
		}
		if answered {
			continue
		}
		// A reaction to the address, or to any later message of the author that made it, is the acknowledgement the prompt asks for: the
		// address is answered the same way the direct path reads a reaction to the message that woke it.
		reacted, err := tx.reactedAfter(turn.agentID, room, kind, id, seq)
		if err != nil {
			rows.Close()
			return err
		}
		if reacted {
			continue
		}
		// The notice is per address: once this address has been announced (a silent_turn event of this agent written after it — events and
		// messages share one sequence), the agent's own unrelated messages elsewhere do not arm it again, and a fresh address from the
		// author (a later message) is judged on its own.
		var noticed bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE agent_id=? AND kind=? AND seq>?)`, turn.agentID, silentTurnEvent, seq).Scan(&noticed); err != nil {
			rows.Close()
			return err
		}
		if noticed {
			continue
		}
		authorKind, authorID, roomID, owed = kind, id, room, true
		break
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !owed {
		return nil
	}
	var open bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle='open' FROM room WHERE id=?`, roomID).Scan(&open); err != nil {
		return err
	}
	if !open {
		return nil
	}
	messageID, ok := lines[roomID]
	if !ok {
		message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: "@" + turn.agentID + " ended its turn without a message", OnlyTargets: []string{}})
		if err != nil {
			return err
		}
		messageID = message.ID
		lines[roomID] = messageID
	}
	announced[silentTurnAddressKey(roomID, authorKind, authorID)] = true
	if authorKind != "agent" || woken[authorID] {
		return nil
	}
	var live bool
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT a.revoked_at IS NULL AND EXISTS(SELECT 1 FROM room_member rm WHERE rm.room_id=? AND rm.member_kind='agent' AND rm.member_id=a.id AND rm.left_at IS NULL)
		FROM agent a WHERE a.id=?`, roomID, authorID).Scan(&live)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !live {
		return nil
	}
	if _, err := tx.InsertNote(Note{AgentID: authorID, MessageID: messageID, RoomID: roomID, WakeReason: silentTurnEvent}); err != nil {
		return err
	}
	woken[authorID] = true
	*authors = append(*authors, authorID)
	return nil
}
