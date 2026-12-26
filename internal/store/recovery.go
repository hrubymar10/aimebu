package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/freespace"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func (tx *Tx) refreshRecoveryItemsAfterEvidence(evidence Event) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,project_id,room_id,agent_id FROM inbox_item WHERE turn_id=? AND kind='recovery' AND state='open'`, evidence.TurnID)
	if err != nil {
		return err
	}
	type item struct{ id, projectID, roomID, agentID string }
	items := []item{}
	for rows.Next() {
		var x item
		if err := rows.Scan(&x.id, &x.projectID, &x.roomID, &x.agentID); err != nil {
			rows.Close()
			return err
		}
		items = append(items, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, x := range items {
		if _, err := tx.Exec(`UPDATE inbox_item SET rev=rev+1 WHERE id=? AND state='open'`, x.id); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_updated", ProjectID: x.projectID, RoomID: x.roomID,
			AgentID: x.agentID, TurnID: evidence.TurnID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": x.id, "evidence_kind": evidence.Kind})}); err != nil {
			return err
		}
	}
	return nil
}

// ensureRecoveryPath runs after the process state is durable. A confirmed
// exit may get a verified read-only diagnostic; a lost process cannot safely
// admit another turn and goes straight to owner review.
func (tx *Tx) ensureRecoveryPath(turnID string) error {
	var mode, exec, policyJSON string
	var parent sql.NullString
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT mode,exec,COALESCE(policy_json,''),parent_turn_id FROM turn WHERE id=?`, turnID).Scan(&mode, &exec, &policyJSON, &parent); err != nil {
		return err
	}
	if mode == "diagnostic" {
		if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, turnID); err != nil {
			return err
		}
		return tx.ensureRecoveryItem(parent.String, "diagnostic_failed")
	}
	if mode != "normal" {
		return nil
	}
	var overridden bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='recovery_override')`, turnID).Scan(&overridden); err != nil {
		return err
	}
	if overridden {
		return nil
	}
	var desired string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).Scan(&desired); err != nil {
		return err
	}
	// A turn that failed before it did anything has nothing for a read-only diagnostic to find, and the diagnostic would only fail the same
	// way: it goes straight to the person, who is offered Retry.
	if definite, _, err := tx.definiteFailure(turnID); err != nil {
		return err
	} else if definite {
		return tx.ensureRecoveryItem(turnID, exec)
	}
	// A session that outgrew its context would overflow again in a diagnostic turn: it goes straight to the restart decision.
	if overflow, _, err := tx.contextOverflow(turnID); err != nil {
		return err
	} else if overflow {
		return tx.ensureRecoveryItem(turnID, exec)
	}
	// A disk without room would fail a diagnostic turn's writes the same way: it goes straight to the person, who frees space and retries.
	if full, err := tx.diskFullExit(turnID); err != nil {
		return err
	} else if full {
		return tx.ensureRecoveryItem(turnID, exec)
	}
	if exec != "lost" && desired == "active" {
		var policy TurnPolicy
		if json.Unmarshal([]byte(policyJSON), &policy) == nil && policy.Capabilities.ReadonlyVerified {
			return tx.ensureDiagnosticTurn(turnID)
		}
	}
	return tx.ensureRecoveryItem(turnID, exec)
}

// turnLimitContinuationNote is the fallback for an older supervisor that marked a limit kill without naming its deadline.
const turnLimitContinuationNote = "your previous turn was stopped by the turn limit; check state and continue; keep commands short"

// turnLimitMessage uses the watchdog's exit evidence. Unknown evidence keeps the old wording for older supervisors.
func turnLimitMessage(reason string) string {
	kind, duration, ok := protocol.ParseTurnLimitReason(reason)
	if !ok {
		return ""
	}
	// Drop the seconds only when they are exactly zero: a plain TrimSuffix("0s") turns 10s into 1 and 1m50s into 1m5.
	value := duration.String()
	if strings.HasSuffix(value, "m0s") || strings.HasSuffix(value, "h0s") {
		value = strings.TrimSuffix(value, "0s")
	}
	if strings.HasSuffix(value, "h0m") {
		value = strings.TrimSuffix(value, "0m")
	}
	switch kind {
	case "max":
		return "stopped by the " + value + " turn cap"
	case "ack":
		return "stopped after " + value + " because the warm harness did not acknowledge its prompt"
	default:
		return "stopped after " + value + " without output"
	}
}

// stoppedTurnKind names what a stopped turn was doing: an ordinary turn, a scheduled note's turn, or a
// keep-alive/empty-answer non-work turn that a limit stop drops silently before recovery.
type stoppedTurnKind string

const (
	stoppedTurnNormal    stoppedTurnKind = "normal"
	stoppedTurnScheduled stoppedTurnKind = "scheduled"
	stoppedTurnKeepAlive stoppedTurnKind = "keep-alive"
)

// stoppedTurnDescriptor is the authoritative description of a stopped turn, built from its turn row and notes:
// the exact turn id, its kind and a short summary of the source note it was answering. No wire field is needed:
// the turn id on the exit already reaches the store, where its notes and committed receipt are durable.
type stoppedTurnDescriptor struct {
	TurnID string
	Kind   stoppedTurnKind
	Source string
}

// recognized reports whether the descriptor names a stopped ordinary or scheduled turn with a source summary, the shape
// the new stop notice and its room event carry. An older supervisor's fallback and a keep-alive carry no descriptor.
func (s stoppedTurnDescriptor) recognized() bool {
	return s.TurnID != "" && (s.Kind == stoppedTurnNormal || s.Kind == stoppedTurnScheduled) && s.Source != ""
}

// classifyStoppedTurn builds the stopped-turn descriptor before store recovery. A turn that committed an empty answer,
// or that was given no notes at all (a non-work turn), is KeepAlive: it is dropped silently rather than continued or
// turned into a recovery card. A scheduled note gives the turn kind scheduled; every other source is normal.
func (tx *Tx) classifyStoppedTurn(turnID string) (stoppedTurnDescriptor, error) {
	desc := stoppedTurnDescriptor{TurnID: turnID}
	empty, err := tx.turnCommittedEmptyAnswer(turnID)
	if err != nil {
		return desc, err
	}
	if empty {
		desc.Kind = stoppedTurnKeepAlive
		return desc, nil
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT n.wake_reason,m.body,COALESCE((
		SELECT s.body FROM schedule_run sr JOIN schedule s ON s.id=sr.schedule_id
		WHERE sr.message_id=m.id AND sr.outcome='delivered' ORDER BY sr.processed_at DESC LIMIT 1),'')
		FROM turn_note tn JOIN note n ON n.id=tn.note_id JOIN message m ON m.id=n.message_id
		WHERE tn.turn_id=? ORDER BY m.seq,m.id`, turnID)
	if err != nil {
		return desc, err
	}
	type noteSource struct{ wakeReason, body, scheduledBody string }
	var notes []noteSource
	for rows.Next() {
		var note noteSource
		if err := rows.Scan(&note.wakeReason, &note.body, &note.scheduledBody); err != nil {
			rows.Close()
			return desc, err
		}
		notes = append(notes, note)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return desc, err
	}
	if len(notes) == 0 {
		desc.Kind = stoppedTurnKeepAlive
		return desc, nil
	}
	allScheduled := true
	for _, note := range notes {
		if note.wakeReason != "scheduled" && note.scheduledBody == "" {
			allScheduled = false
			break
		}
	}
	source := notes[0].body
	if allScheduled {
		desc.Kind = stoppedTurnScheduled
		source = notes[0].scheduledBody
		for _, note := range notes {
			if note.scheduledBody != "" {
				source = note.scheduledBody
				break
			}
		}
		if source == "" {
			source = notes[0].body
		}
	} else {
		desc.Kind = stoppedTurnNormal
	}
	desc.Source = shortStoppedSource(source)
	return desc, nil
}

// turnCommittedEmptyAnswer says whether the turn's answer receipt committed an empty answer (an answer with no
// messages), the empty-answer non-work turn that a limit stop drops silently. A trimmed raw candidate is not empty:
// the cleanup trimmed a real answer, only its raw bytes.
func (tx *Tx) turnCommittedEmptyAnswer(turnID string) (bool, error) {
	var result, raw string
	var trimmed bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(json_extract(result_json,'$.result'),''),
		COALESCE(json_extract(result_json,'$.candidate_raw'),''),COALESCE(json_extract(result_json,'$.candidate_raw_trimmed'),0)
		FROM receipt WHERE turn_id=? AND answer_rev=0`, turnID).Scan(&result, &raw, &trimmed)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if result != "committed" || trimmed {
		return false, nil
	}
	if strings.TrimSpace(raw) == "" {
		return true, nil
	}
	parsed, err := answer.Parse([]byte(raw), false)
	if err != nil {
		return false, nil
	}
	return len(parsed.Messages) == 0, nil
}

// shortStoppedSource is the short one-line summary of a stopped turn's source note or message.
func shortStoppedSource(body string) string {
	text := strings.Join(strings.Fields(body), " ")
	if text == "" {
		return ""
	}
	return excerptRunes(text, 120)
}

// turnLimitNote includes the stopped turn (its exact id, kind and short source summary), the deadline and what the
// supervisor saw of the checkout, when available. An older supervisor with unrecognized evidence, or a turn without a
// source summary, keeps the previous wording.
func turnLimitNote(reason, workTree string, stopped stoppedTurnDescriptor) string {
	message := turnLimitMessage(reason)
	if message == "" {
		message = "stopped by the turn limit"
	} else if stopped.recognized() {
		note := "Turn " + stopped.TurnID + " (" + string(stopped.Kind) + ") was " + message
		if workTree != "" {
			note += " (work tree at the kill: " + workTree + ")"
		}
		return note + " while answering: " + sentenceEnd(stopped.Source) + " Check state and continue; keep commands short."
	}
	note := "your previous turn was " + message
	if workTree != "" {
		note += " (work tree at the kill: " + workTree + ")"
	}
	return note + "; check state and continue; keep commands short"
}

// turnInterruptedNote is the same for a turn whose harness process was cut off (killed, session restarted, container stopped);
// the reason is the supervisor's plain description of how it ended.
func turnInterruptedNote(reason string) string {
	if reason == "" {
		reason = "the harness process ended unexpectedly"
	}
	return "your previous turn was interrupted (" + reason + "); check state and continue"
}

// Kinds of automatic continuation. Both share one allowance per chain of turns: a turn born from either does not continue again. A
// continuation of a requested interrupt (see turn_interrupt.go) is outside that allowance: it neither needs it nor uses it up.
const (
	eventLimitContinuation       = "turn_limit_continuation"
	eventInterruptedContinuation = "turn_interrupted_continuation"
	eventOverflowContinuation    = "turn_overflow_continuation"
	// eventKeptFallbackContinuation rides the continuation turn that follows the failed first turn of a session a model-only
	// switch kept (kept_fallback). It is its own allowance, outside the chain's one-continuation rule: the switch row's kept →
	// kept_fallback move is what bounds the repetition, so a later genuine overflow of the chain can still continue.
	eventKeptFallbackContinuation = "turn_kept_fallback_continuation"
	eventResourceRetry            = "turn_resource_retry"
	eventResourceContinuation     = "turn_resource_continuation"
	// eventUncachedContinuation rides the continuation turn that follows the provider's uncached-tokens refusal. It is its own
	// allowance: the chain's one-continuation rule does not apply, because the cool-down (uncachedLimitWindow) is what stops the
	// loop — a second refusal inside the window takes the provider-limit gate instead of another continuation, and one after the
	// window may continue again.
	eventUncachedContinuation = "turn_uncached_limit_continuation"
)

var resourceRetryDelays = [...]time.Duration{time.Minute, 3 * time.Minute, 10 * time.Minute}

// resourceNow is the store's injectable UTC clock for retry timing and short-lived card lines.
func (s *Store) resourceNow() time.Time {
	if s.resourceRetryNow != nil {
		return s.resourceRetryNow().UTC()
	}
	return time.Now().UTC()
}

// uncachedLimitClock is the clock the uncached-tokens cool-down is measured with; tests inject it.
func (s *Store) uncachedLimitClock() time.Time {
	if s.uncachedLimitNow != nil {
		return s.uncachedLimitNow().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) ResourceRetriesLastHour(ctx context.Context, machineID string, now time.Time) (int, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return 0, err
	}
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM event e JOIN agent a ON a.id=e.agent_id
		WHERE a.machine_id=? AND e.kind IN ('turn_resource_retry','turn_resource_continuation') AND e.created_at>=?`,
		machineID, now.UTC().Add(-time.Hour).Format(timestampLayout)).Scan(&count)
	return count, err
}

// createResourceRetry repeats work that aimebu-supervisor verified never started.
// No new note is added, so the child carries precisely the original task.
func (tx *Tx) createResourceRetry(originID, detail string, exitCode int) (bool, error) {
	var retries int
	if err := tx.tx.QueryRowContext(tx.ctx, `WITH RECURSIVE chain(id,parent) AS (
		SELECT id,parent_turn_id FROM turn WHERE id=?
		UNION ALL SELECT t.id,t.parent_turn_id FROM turn t JOIN chain c ON t.id=c.parent
	) SELECT COUNT(*) FROM event e JOIN chain c ON e.turn_id=c.id WHERE e.kind=?`, originID, eventResourceRetry).Scan(&retries); err != nil {
		return false, err
	}
	if retries >= len(resourceRetryDelays) {
		return false, nil
	}
	next := tx.store.resourceNow().Add(resourceRetryDelays[retries]).Format(timestampLayout)
	payload := map[string]string{"reason": "resource_exhausted", "detail": detail, "exit_code": fmt.Sprint(exitCode),
		"next_attempt_at": next, "retry_number": fmt.Sprint(retries + 1)}
	return tx.createAutoContinuation(originID, eventResourceRetry, "", "", payload, false)
}

func (tx *Tx) createResourceContinuation(originID, detail string, exitCode int) (bool, error) {
	next := tx.store.resourceNow().Add(2 * time.Minute).Format(timestampLayout)
	payload := map[string]string{"reason": "resource_exhausted", "detail": detail, "exit_code": fmt.Sprint(exitCode), "next_attempt_at": next}
	note := "your previous turn ended for lack of resources (" + detail + "); check state and continue"
	return tx.createAutoContinuation(originID, eventResourceContinuation, "turn_resource_exhausted", note, payload, false)
}

// createLimitContinuation continues once, on its own, a turn the supervisor's turn-limit watchdog killed: the turn's notes are
// re-queued on a child turn with a note that says why, so a long but legitimate turn does not leave the agent behind a recovery
// card waiting for a person to click Resume. It reports whether it continued; a turn whose chain already had its one
// continuation, one that already has a child, or an agent that is not active, falls back to the ordinary recovery path.
//
// workTree is the supervisor's description of the checkout at the kill (see adapter.ExitInfo.WorkTree), "" when it had none: it goes into
// the note and the event's payload (work_tree). stopped is the authoritative descriptor classified before recovery;
// its kind normal or scheduled selects the new stop notice and adds turn_kind and source_summary to the event payload
// (origin_turn_id names the stopped turn), and KeepAlive is dropped by the caller without reaching here.
func (tx *Tx) createLimitContinuation(originID, reason, workTree string, stopped stoppedTurnDescriptor) (bool, error) {
	payload := map[string]string{"reason": reason}
	if message := turnLimitMessage(reason); message != "" {
		payload["limit_message"] = strings.ToUpper(message[:1]) + message[1:]
		if stopped.recognized() {
			payload["turn_kind"] = string(stopped.Kind)
			payload["source_summary"] = stopped.Source
		}
	}
	if workTree != "" {
		payload["work_tree"] = workTree
	}
	return tx.createAutoContinuation(originID, eventLimitContinuation, "turn_limit", turnLimitNote(reason, workTree, stopped), payload, false)
}

// createInterruptedContinuation is the same for a turn the supervisor marked interrupted: reason is how the process ended, and the
// event records turn_interrupted with the exit code.
func (tx *Tx) createInterruptedContinuation(originID, reason string, exitCode int) (bool, error) {
	return tx.createAutoContinuation(originID, eventInterruptedContinuation, "turn_interrupted", turnInterruptedNote(reason),
		map[string]string{"reason": "turn_interrupted", "detail": reason, "exit_code": fmt.Sprint(exitCode)}, false)
}

// createRequestedContinuation continues a turn that was interrupted on request with the continue disposition. Its event is marked
// requested, which keeps it out of the chain's one automatic continuation: a later cut-off of the same chain is still continued once.
func (tx *Tx) createRequestedContinuation(originID, reason string, exitCode int) (bool, error) {
	return tx.createAutoContinuation(originID, eventInterruptedContinuation, "turn_interrupted", turnInterruptedNote(reason),
		map[string]string{"reason": "turn_interrupted", "detail": reason, "exit_code": fmt.Sprint(exitCode), "requested": "1"}, true)
}

// overflowContinuationNote is what the agent is told with an automatic context-overflow continuation: the note a restart after a context
// overflow carries (where the checkout stood, which commands are open), with the compaction re-orientation block appended, since the fresh
// native session remembers neither the rooms it may address nor what it still owes.
func (tx *Tx) overflowContinuationNote(agentID, workTree string) (string, []string, error) {
	body, err := tx.contextOverflowHandoff(agentID, workTree)
	if err != nil {
		return "", nil, err
	}
	block, rooms, err := tx.reorientation(agentID)
	if err != nil {
		// Best effort: the handoff alone still restarts the agent on a fresh session.
		return body, nil, nil
	}
	return body + "\n\n" + block, rooms, nil
}

// createOverflowContinuation continues once, on its own, a normal turn whose harness ended with a context-length error: like a restart
// decision it forgets the dead native session, and the turn's notes move to a child turn whose note carries the overflow handoff and the
// re-orientation block, so a session that outgrew its context does not leave the agent behind a recovery card. The chain's one
// continuation applies (see createAutoContinuation): a second overflow of the same chain raises the recovery item as before. It reports
// whether it continued.
func (tx *Tx) createOverflowContinuation(originID, workTree string) (bool, error) {
	var agentID, roomID, projectID, sessionID, desired string
	var attempt, generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.room_id,a.project_id,t.session_id,t.attempt,t.generation,a.desired
		FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&agentID, &roomID, &projectID, &sessionID, &attempt, &generation, &desired); err != nil {
		return false, err
	}
	if desired != "active" {
		return false, nil
	}
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, originID).Scan(&existing); err != nil {
		return false, err
	}
	if existing > 0 {
		return false, nil
	}
	var already bool
	if err := tx.tx.QueryRowContext(tx.ctx, `WITH RECURSIVE chain(id,parent) AS (
			SELECT id,parent_turn_id FROM turn WHERE id=?
			UNION ALL
			SELECT t.id,t.parent_turn_id FROM turn t JOIN chain c ON t.id=c.parent
		) SELECT EXISTS(SELECT 1 FROM event e JOIN chain c ON e.turn_id=c.id WHERE e.kind IN ('turn_limit_continuation','turn_interrupted_continuation','turn_overflow_continuation','turn_resource_continuation')
			AND COALESCE(json_extract(e.payload_json,'$.requested'),'')<>'1')`, originID).Scan(&already); err != nil {
		return false, err
	}
	if already {
		return false, nil
	}
	// The native session the turn ran in is dead: every later turn of the session would resume it and fail the same way. Forget it, so
	// the child starts a fresh native session with the room's history, and forget what the dead session had been delivered and spent.
	return tx.createResetContinuation(originID, agentID, roomID, projectID, sessionID, attempt, generation, workTree,
		"context_overflow", eventOverflowContinuation, "turn_overflow", tx.overflowContinuationNote)
}

// createKeptFallbackContinuation continues once, on its own, the failed first turn of a session a model-only switch kept: the switch
// kept the native session under the new model and its first turn failed before any receipt with nothing the special paths name, so the
// kept session resets and the switch falls back the way an overflow does — a fresh native session with a handoff note naming the reason.
// The switch row moves kept to kept_fallback, so the fallback fires at most once per switch. It reports whether it continued; anything
// else (not the kept session's first turn, a turn with a receipt or a child, an agent not active, a switch already fallen back) falls to
// the ordinary recovery path.
func (tx *Tx) createKeptFallbackContinuation(originID, workTree, errorSummary, stderr, errorEvent string) (bool, error) {
	var agentID, roomID, projectID, sessionID, tool, desired string
	var attempt, generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.room_id,a.project_id,t.session_id,t.attempt,t.generation,a.tool,a.desired
		FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&agentID, &roomID, &projectID, &sessionID, &attempt, &generation, &tool, &desired); err != nil {
		return false, err
	}
	if desired != "active" {
		return false, nil
	}
	// Only the first turn of a kept session: its session started as the switch's native resume, and the turn has no parent.
	var startMode string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT start_mode FROM session WHERE id=?`, sessionID).Scan(&startMode); err != nil {
		return false, err
	}
	if startMode != "native_resume" {
		return false, nil
	}
	var root int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE id=? AND parent_turn_id IS NULL`, originID).Scan(&root); err != nil {
		return false, err
	}
	if root == 0 {
		return false, nil
	}
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, originID).Scan(&existing); err != nil {
		return false, err
	}
	if existing > 0 {
		return false, nil
	}
	var hasReceipt bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM receipt WHERE turn_id=?) OR EXISTS(SELECT 1 FROM usage_record WHERE turn_id=?)`, originID, originID).Scan(&hasReceipt); err != nil {
		return false, err
	}
	if hasReceipt {
		return false, nil
	}
	// The once-per-switch bound: only a switch still in a kept status falls back here.
	res, err := tx.Exec(`UPDATE switch_handoff SET status='kept_fallback' WHERE agent_id=? AND successor_generation=? AND status IN ('kept','kept_started')`, agentID, generation)
	if err != nil {
		return false, err
	}
	if affected, _ := res.RowsAffected(); affected == 0 {
		return false, nil
	}
	reason := "its first turn under the new model failed before any answer"
	if line := keptFallbackReasonLine(errorSummary, stderr, errorEvent); line != "" {
		reason += ": " + line
	}
	return tx.createResetContinuation(originID, agentID, roomID, projectID, sessionID, attempt, generation, workTree,
		"kept_switch_failed", eventKeptFallbackContinuation, "turn_overflow",
		func(agentID, workTree string) (string, []string, error) {
			return tx.keptFallbackContinuationNote(agentID, workTree, reason)
		})
}

// keptFallbackReasonLine turns what the harness said into one line the fallback notice can name.
func keptFallbackReasonLine(errorSummary, stderr, errorEvent string) string {
	line := errorSummary
	if line == "" {
		line = errorEvent
	}
	if line == "" {
		line = strings.TrimSpace(stderr)
	}
	if line == "" {
		return ""
	}
	line = strings.ReplaceAll(strings.TrimSpace(line), "\n", " ")
	return excerptRunes(line, 200)
}

// keptFallbackContinuationNote is what the agent is told with the continuation that follows the failed first turn of a kept session:
// the kept session is gone and a fresh one starts in the same checkout, with the same state notes the overflow handoff carries.
func (tx *Tx) keptFallbackContinuationNote(agentID, workTree, reason string) (string, []string, error) {
	state, err := tx.switchHandoffState(agentID, workTree)
	if err != nil {
		return "", nil, err
	}
	body := "Handoff: a model-only switch kept your previous session, but " + reason + "; the session starts fresh in the same checkout. " + state
	block, rooms, err := tx.reorientation(agentID)
	if err != nil {
		// Best effort: the handoff alone still restarts the agent on a fresh session.
		return body, nil, nil
	}
	return body + "\n\n" + block, rooms, nil
}

// createResetContinuation finishes a reset continuation the overflow path shapes: the dead native session is forgotten, the turn's notes
// move to a child turn, and a targeted note carries the caller's handoff body and the re-orientation block, so a session whose native
// context is gone does not leave the agent behind a recovery card. note builds the body (it may keep the room reads it computed); reason
// names the reset in the stored state and the event; wakeReason is the note's wake reason when the addressing machinery made none. It
// reports whether it continued.
func (tx *Tx) createResetContinuation(originID, agentID, roomID, projectID, sessionID string, attempt, generation int,
	workTree, reason, eventKind, wakeReason string, note func(agentID, workTree string) (string, []string, error)) (bool, error) {
	if err := tx.resetNativeSessionState(originID, agentID, projectID, roomID, reason, false); err != nil {
		return false, err
	}
	noteBody, readRooms, err := note(agentID, workTree)
	if err != nil {
		return false, err
	}
	turn, err := tx.RecordTurn(Turn{AgentID: agentID, SessionID: sessionID, Generation: generation,
		RoomID: roomID, ParentTurnID: originID, Attempt: attempt + 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		return false, err
	}
	for _, id := range readRooms {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO turn_room_read(turn_id,room_id) VALUES (?,?)`, turn.ID, id); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('in_turn','unknown')`, originID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) SELECT ?,note_id FROM turn_note WHERE turn_id=?`, turn.ID, originID); err != nil {
		return false, err
	}
	message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{agentID},
		Body: noteBody})
	if err != nil {
		return false, err
	}
	// A message addressed to the agent wakes it through the addressing machinery, which creates its note; this turn carries that note.
	// (Should the machinery ever have skipped the agent, the note is made here instead.)
	var noteID string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM note WHERE agent_id=? AND message_id=?`, agentID, message.ID).Scan(&noteID)
	if errors.Is(err, sql.ErrNoRows) {
		note, err := tx.InsertNote(Note{AgentID: agentID, MessageID: message.ID, RoomID: roomID, WakeReason: wakeReason})
		if err != nil {
			return false, err
		}
		noteID = note.ID
	} else if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, noteID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed='idle' WHERE id=?`, agentID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, originID); err != nil {
		return false, err
	}
	payload := map[string]string{"reason": reason, "origin_turn_id": originID}
	if workTree != "" {
		payload["work_tree"] = workTree
	}
	_, err = tx.AppendEvent(Event{Kind: eventKind, ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: turn.ID, PayloadJSON: payloadJSON(payload)})
	if err != nil {
		return false, err
	}
	if err := tx.resolveOpenRecoveryItemsAutomatically(originID, "turn continued after context overflow", "auto_continuation"); err != nil {
		return false, err
	}
	return true, nil
}

// uncachedContinuationNote is what the agent is told with the continuation that follows a Pi refusal: the session is compacted
// before the turn starts, so the wake should not repeat the request that was refused unchanged.
const uncachedContinuationNote = "your previous turn was refused by the provider (uncached token limit); your session is compacted before this turn starts; check state and continue"

// createUncachedLimitContinuation continues once, on its own, a normal turn whose provider refused it with the uncached-tokens
// refusal. The turn's notes move to a child turn: for Pi the child is marked compact_session, so the supervisor compacts the
// native session before the turn starts and the session carries on; for OpenCode, which has no explicit compact operation, the
// native session is forgotten and the child starts a fresh one with the overflow handoff and the re-orientation block, the way a
// context overflow continues. It reports whether it continued; an agent that is not active, or a turn that already has a child,
// falls back to the ordinary recovery path. The chain's one-continuation rule does not apply: the cool-down checked by the caller
// (uncachedRefusalRecentlyContinued) is what bounds the repetition.
func (tx *Tx) createUncachedLimitContinuation(originID string) (bool, error) {
	var agentID, roomID, projectID, sessionID, tool, desired string
	var attempt, generation int
	var err error
	if err = tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.room_id,a.project_id,t.session_id,t.attempt,t.generation,a.tool,a.desired
		FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&agentID, &roomID, &projectID, &sessionID, &attempt, &generation, &tool, &desired); err != nil {
		return false, err
	}
	if desired != "active" {
		return false, nil
	}
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, originID).Scan(&existing); err != nil {
		return false, err
	}
	if existing > 0 {
		return false, nil
	}
	var compact bool
	var noteBody string
	var readRooms []string
	if tool == "opencode" {
		// The provider's own advice is to start a fresh session: forget the dead one, so the child starts anew with the room's
		// history, and forget what the dead session had been delivered and spent.
		if err := tx.resetNativeSessionState(originID, agentID, projectID, roomID, "uncached_tokens_limit", false); err != nil {
			return false, err
		}
		noteBody, readRooms, err = tx.overflowContinuationNote(agentID, "")
		if err != nil {
			return false, err
		}
	} else {
		compact = true
		noteBody = uncachedContinuationNote
	}
	turn, err := tx.RecordTurn(Turn{AgentID: agentID, SessionID: sessionID, Generation: generation,
		RoomID: roomID, ParentTurnID: originID, Attempt: attempt + 1, Mode: "normal", Exec: "pending", CompactSession: compact})
	if err != nil {
		return false, err
	}
	for _, id := range readRooms {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO turn_room_read(turn_id,room_id) VALUES (?,?)`, turn.ID, id); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('in_turn','unknown')`, originID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) SELECT ?,note_id FROM turn_note WHERE turn_id=?`, turn.ID, originID); err != nil {
		return false, err
	}
	message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", OnlyTargets: []string{agentID},
		Body: noteBody})
	if err != nil {
		return false, err
	}
	// A message addressed to the agent wakes it through the addressing machinery, which creates its note; this turn carries that note.
	// (Should the machinery ever have skipped the agent, the note is made here instead.)
	var noteID string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM note WHERE agent_id=? AND message_id=?`, agentID, message.ID).Scan(&noteID)
	if errors.Is(err, sql.ErrNoRows) {
		note, err := tx.InsertNote(Note{AgentID: agentID, MessageID: message.ID, RoomID: roomID, WakeReason: "turn_uncached_limit"})
		if err != nil {
			return false, err
		}
		noteID = note.ID
	} else if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, noteID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed='idle' WHERE id=?`, agentID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, originID); err != nil {
		return false, err
	}
	payload := map[string]string{"reason": "uncached_tokens_limit", "tool": tool, "origin_turn_id": originID}
	if compact {
		payload["compact_session"] = "1"
	}
	_, err = tx.AppendEvent(Event{Kind: eventUncachedContinuation, ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: turn.ID, PayloadJSON: payloadJSON(payload)})
	if err != nil {
		return false, err
	}
	if err := tx.resolveOpenRecoveryItemsAutomatically(originID, "turn continued after provider refusal", "auto_continuation"); err != nil {
		return false, err
	}
	return true, nil
}

// uncachedRefusalRecentlyContinued says the agent's latest uncached-tokens refusal was already continued within the cool-down
// (uncachedLimitWindow): this refusal is the window's repeat, and it takes the provider-limit gate instead of another continuation.
func (tx *Tx) uncachedRefusalRecentlyContinued(agentID string) (bool, error) {
	var latest sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT created_at FROM event WHERE agent_id=? AND kind=? ORDER BY seq DESC LIMIT 1`,
		agentID, eventUncachedContinuation).Scan(&latest)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	cutoff := tx.store.uncachedLimitClock().Add(-uncachedLimitWindow).Format(timestampLayout)
	return latest.String >= cutoff, nil
}

// announceAutoResolvedRecovery posts one system room line for a recovery item that settled automatically and, while the item still belonged to a
// healthy manager in an open room, queues that manager one note pointing at the line.
func (tx *Tx) announceAutoResolvedRecovery(itemID, projectID, roomID, agentID, leadID string, leadDue bool, reason string) error {
	if agentID == "" || tx.omitRawHash {
		// A migration replay runs before the later message columns InsertMessage writes exist; its one-time settlement records the item
		// without a room announcement.
		return nil
	}
	body := fmt.Sprintf("Recovery for agent @%s in room #%s settled automatically: %s. Item ID: %s.", agentID, roomID, reason, itemID)
	roomMessage, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
	if err != nil {
		return err
	}
	if leadID == "" || !leadDue {
		return nil
	}
	healthy, err := tx.recoveryLeadHealthy(leadID)
	if err != nil || !healthy {
		return err
	}
	leadRoom, err := tx.openLeadRoomFor(projectID, roomID, leadID)
	if err != nil || leadRoom == "" {
		return err
	}
	messageID := roomMessage.ID
	if leadRoom != roomID {
		managerMessage, err := tx.InsertMessage(Message{RoomID: leadRoom, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
		if err != nil {
			return err
		}
		messageID = managerMessage.ID
	}
	_, err = tx.InsertNote(Note{AgentID: leadID, MessageID: messageID, RoomID: leadRoom, WakeReason: "worker_recovery"})
	return err
}

// resolveOpenRecoveryItemsAutomatically resolves the open recovery items of origin that a system action made unnecessary, records one
// inbox_item_resolved event per item and announces each item once.
func (tx *Tx) resolveOpenRecoveryItemsAutomatically(originID, reason, source string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,project_id,room_id,COALESCE(agent_id,''),COALESCE(recovery_lead_id,''),lead_due_at IS NOT NULL
		FROM inbox_item WHERE turn_id=? AND kind='recovery' AND state='open' ORDER BY id`, originID)
	if err != nil {
		return err
	}
	type item struct {
		id, projectID, roomID, agentID, leadID string
		leadDue                                bool
	}
	items := []item{}
	for rows.Next() {
		var x item
		if err := rows.Scan(&x.id, &x.projectID, &x.roomID, &x.agentID, &x.leadID, &x.leadDue); err != nil {
			rows.Close()
			return err
		}
		items = append(items, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	actor := "system (automatic continuation)"
	for _, x := range items {
		updated, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state='open'`, actor, timestamp(), x.id)
		if err != nil {
			return err
		}
		n, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			continue
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: x.projectID, RoomID: x.roomID, AgentID: x.agentID, TurnID: originID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": x.id, "choice": "continue", "actor": actor, "reason": reason, "source": source})}); err != nil {
			return err
		}
		if err := tx.announceAutoResolvedRecovery(x.id, x.projectID, x.roomID, x.agentID, x.leadID, x.leadDue, reason); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) createAutoContinuation(originID, eventKind, wakeReason, noteBody string, payload map[string]string, requested bool) (bool, error) {
	var agentID, roomID, projectID, sessionID, desired string
	var attempt, generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.room_id,a.project_id,t.session_id,t.attempt,t.generation,a.desired
		FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&agentID, &roomID, &projectID, &sessionID, &attempt, &generation, &desired); err != nil {
		return false, err
	}
	if desired != "active" {
		return false, nil
	}
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, originID).Scan(&existing); err != nil {
		return false, err
	}
	if existing > 0 {
		return false, nil
	}
	// One continuation per chain of limit kills: the marker event rides the continuation turn itself, so a turn that was born
	// this way (or descends from one) goes to recovery as before instead of continuing without end.
	var already bool
	if err := tx.tx.QueryRowContext(tx.ctx, `WITH RECURSIVE chain(id,parent) AS (
			SELECT id,parent_turn_id FROM turn WHERE id=?
			UNION ALL
			SELECT t.id,t.parent_turn_id FROM turn t JOIN chain c ON t.id=c.parent
		) SELECT EXISTS(SELECT 1 FROM event e JOIN chain c ON e.turn_id=c.id WHERE e.kind IN ('turn_limit_continuation','turn_interrupted_continuation','turn_overflow_continuation','turn_resource_continuation')
			AND COALESCE(json_extract(e.payload_json,'$.requested'),'')<>'1')`, originID).Scan(&already); err != nil {
		return false, err
	}
	if already && !requested && eventKind != eventResourceRetry {
		return false, nil
	}
	turn, err := tx.RecordTurn(Turn{AgentID: agentID, SessionID: sessionID, Generation: generation,
		RoomID: roomID, ParentTurnID: originID, Attempt: attempt + 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id IN(SELECT note_id FROM turn_note WHERE turn_id=?) AND state IN ('in_turn','unknown')`, originID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) SELECT ?,note_id FROM turn_note WHERE turn_id=?`, turn.ID, originID); err != nil {
		return false, err
	}
	if noteBody != "" {
		message, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: noteBody})
		if err != nil {
			return false, err
		}
		note, err := tx.InsertNote(Note{AgentID: agentID, MessageID: message.ID, RoomID: roomID, WakeReason: wakeReason})
		if err != nil {
			return false, err
		}
		if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, note.ID); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed='idle' WHERE id=?`, agentID); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, originID); err != nil {
		return false, err
	}
	payload["origin_turn_id"] = originID
	_, err = tx.AppendEvent(Event{Kind: eventKind, ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: turn.ID, PayloadJSON: payloadJSON(payload)})
	if err != nil {
		return false, err
	}
	if err := tx.resolveOpenRecoveryItemsAutomatically(originID, "turn continued automatically", "auto_continuation"); err != nil {
		return false, err
	}
	return true, nil
}

func (tx *Tx) ensureDiagnosticTurn(originID string) error {
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='diagnostic'`, originID).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}
	var agentID, sessionID, roomID, projectID string
	var generation, attempt int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.session_id,t.room_id,a.project_id,t.generation,t.attempt FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&agentID, &sessionID, &roomID, &projectID, &generation, &attempt); err != nil {
		return err
	}
	turn, err := tx.RecordTurn(Turn{AgentID: agentID, SessionID: sessionID, Generation: generation,
		RoomID: roomID, ParentTurnID: originID, Attempt: attempt + 1, Mode: "diagnostic", Exec: "pending"})
	if err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "diagnostic_requested", ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: turn.ID, PayloadJSON: payloadJSON(map[string]string{"origin_turn_id": originID})})
	return err
}

// sentenceEnd closes a harness's error text with a full stop when it has none, so the sentence that follows it does not run on from it.
func sentenceEnd(text string) string {
	text = strings.TrimSpace(text)
	if text == "" || strings.ContainsAny(text[len(text)-1:], ".!?") {
		return text
	}
	return text + "."
}

func (tx *Tx) ensureRecoveryItem(originID, reason string) error {
	if originID == "" {
		return ErrInvalidTransition
	}
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM inbox_item WHERE turn_id=? AND kind='recovery' AND state='open'`, originID).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return nil
	}
	var projectID, roomID, agentID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&projectID, &roomID, &agentID); err != nil {
		return err
	}
	id, err := newID("inb")
	if err != nil {
		return err
	}
	question := "An agent turn has an uncertain outcome. Review the evidence before continuing."
	options := []string{"Resume", "Retry", "Abandon"}
	if reason == "lost" {
		question = "The previous process may still be running; no diagnostic was run. Resume or Retry may repeat an action."
	}
	definite, resultText, err := tx.definiteFailure(originID)
	if err != nil {
		return err
	}
	overflow, _, err := tx.contextOverflow(originID)
	if err != nil {
		return err
	}
	full, err := tx.diskFullExit(originID)
	if err != nil {
		return err
	}
	var fullUsage freespace.Usage
	var fullMachine string
	var fullSettings DiskSettings
	var fullStartFailure bool
	var fullDetail string
	if full {
		fullSettings, _ = diskSettingsQuery(tx.ctx, tx.tx)
		machineID, machineName, checkout := machineDiskFolderForTurn(tx.ctx, tx.tx, originID)
		if usage, name, readingMachineID, _, usageErr := diskReadingForTurn(tx.ctx, tx.store, tx.tx, originID, machineID, machineName, checkout, time.Now()); usageErr == nil && usage.Volume != "" {
			fullUsage = usage
			fullMachine = name
			if effective, err := effectiveDiskSettingsQuery(tx.ctx, tx.tx, readingMachineID, usage.Volume, fullSettings); err == nil {
				fullSettings = effective
			}
		}
		var fullEvidence sql.NullString
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(json_extract(payload_json,'$.start_failure'),'')='1',
			COALESCE(json_extract(payload_json,'$.evidence'),'') FROM event
			WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, originID).Scan(&fullStartFailure, &fullEvidence); err != nil {
			return err
		}
		fullDetail = diskFullDetail(fullEvidence.String)
	}
	phase := ""
	if full {
		// The disk is the cause: the card names it, the sentence the process gave and the room left, and the item stays with the people,
		// because a manager resuming it would only fill the volume again (see diskFullReason).
		question, options = diskFullQuestion(fullUsage, fullMachine, fullSettings, fullStartFailure, fullDetail)
		phase = diskFullReason
	} else if overflow {
		// A broken session, not an uncertain outcome: Resume and Retry would hit the same limit at once. Restart starts a fresh session in
		// the same checkout, with a handoff note (see decideAnswerRecovery).
		question = "The agent's conversation outgrew the model's context window, so its session cannot continue. Restart starts a fresh session in the same checkout with a handoff note naming the last commit and the open commands; Resume and Retry would fail the same way."
		options = []string{"Restart", "Abandon"}
		phase = brokenSessionReason
	} else if definite && reason != "lost" {
		question = "The turn failed before it did anything: " + sentenceEnd(resultText) + " Nothing needs checking, so Retry is safe and Resume cannot help. Fix the cause first (for example sign in again), then Retry."
		options = []string{"Retry", "Abandon"}
		var startFailure bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(json_extract(payload_json,'$.start_failure'),'')='1' FROM event
			WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, originID).Scan(&startFailure); err != nil {
			return err
		}
		if startFailure {
			question = "The agent could not start: " + sentenceEnd(resultText) + " The harness did not run. Retry after fixing the start problem."
			if strings.Contains(resultText, "warm process could not be confirmed ended") {
				question = "The agent could not start: its previous warm process was not confirmed ended (its launcher did not confirm the end, or its container could not be checked, for example after a harness-docker rebuild), so no second process is started on its session. The supervisor keeps checking: Retry once it has settled, or Abandon. Restart does not apply here."
			}
			if strings.Contains(resultText, "normal turn requires agent tools access") {
				question = "The agent could not start: " + sentenceEnd(resultText) + " Start the agent again to restore tools access, then Retry."
			}
		}
	}
	if repeated, err := tx.repeatsParentFailure(originID); err != nil {
		return err
	} else if repeated {
		question = "Same failure again — fix the cause first; doing the same thing will fail the same way. " + question
	}
	if reason == "provider_limit_repeat" || reason == "provider_limit_repeat_quick" {
		question = "The provider usage limit returned after the automatic retry. Check the account and model before retrying by hand."
		if reason == "provider_limit_repeat_quick" {
			question = "The automatic retry failed again within 3 min. Check the account and model before retrying by hand."
		}
		options = []string{"Retry", "Abandon"}
	}
	optionsBytes, err := json.Marshal(inboxAsk{Text: question, Options: options, Phase: phase})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,created_at) VALUES (?,?,?,?,?,'agent',?,'recovery',?,?)`,
		id, projectID, roomID, originID, agentID, agentID, string(optionsBytes), timestamp()); err != nil {
		return err
	}
	handReason, handDetail := reason, ""
	if overflow {
		handReason, handDetail = brokenSessionReason, contextOverflowDetail
	}
	if !full {
		// A disk-full recovery is not handed to the worker's manager: resuming into a full volume would repeat the death, so the people
		// decide it after freeing space.
		handed, err := tx.handRecoveryToLead(id, projectID, roomID, agentID, originID, handReason, handDetail, false)
		if err != nil || handed {
			return err
		}
	}
	_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: originID, PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "kind": "recovery", "reason": reason})})
	return err
}

// handRecoveryToLead routes a just-inserted worker recovery item to whoever manages the worker (see workerRecoveryLead) and wakes it with
// a note. detail carries the reason a held answer could not be delivered (empty for the other reasons); it is stated in the note, so the
// lead decides on evidence instead of retrying blind. It reports false when there is no manager to hand it to, and the item then stays
// with the people.
func (tx *Tx) handRecoveryToLead(id, projectID, roomID, agentID, originID, reason, detail string, resendNote bool) (bool, error) {
	leadID, leadRoom, due, err := tx.workerRecoveryLead(projectID, roomID, agentID)
	if err != nil || leadID == "" {
		return false, err
	}
	if _, err := tx.Exec(`UPDATE inbox_item SET recovery_lead_id=?,lead_due_at=? WHERE id=?`, leadID, due, id); err != nil {
		return false, err
	}
	var evidence, exitCode sql.NullString
	if originID != "" {
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.evidence'),json_extract(payload_json,'$.exit_code') FROM event WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, originID).Scan(&evidence, &exitCode)
		if err != nil && err != sql.ErrNoRows {
			return false, err
		}
	}
	// Server-written notices name who they are about the same way agents do:
	// `@agt_<id>` and `#room_<id>` tokens, so the entities table covers them
	// and only the human view translates. The worker-output link keeps the raw
	// ids: it is a URL, not prose.
	settledBy := "a correction note did not settle it"
	if resendNote {
		settledBy = "a held-reply resend note did not settle it"
	}
	var body string
	if reason == "lost" {
		body = fmt.Sprintf("Recovery handed to the lead for agent @%s in room #%s: the supervisor connection dropped and the process outcome is unknown, so Resume or Retry may repeat an action. [Worker output](/api/rooms/%s/agents/%s/output). Item ID: %s.", agentID, roomID, roomID, agentID, id)
	} else {
		body = fmt.Sprintf("Recovery handed to the lead for agent @%s in room #%s: %s", agentID, roomID, reason)
		if exitCode.Valid && exitCode.String != "" {
			body += fmt.Sprintf(" (exit code %s)", exitCode.String)
		}
		body += "."
		if evidence.Valid && strings.TrimSpace(evidence.String) != "" {
			body += fmt.Sprintf(" Evidence: %s", evidence.String)
		}
		body += fmt.Sprintf(" [Worker output](/api/rooms/%s/agents/%s/output). Item ID: %s.", roomID, agentID, id)
	}
	switch reason {
	case answerHeldReason:
		body = fmt.Sprintf("Agent @%s in room #%s sent a final answer that could not be delivered, and %s. Item ID: %s. resolve_recovery with choice \"retry\" asks it once more to resend; \"abandon\" drops the held answer. [Worker output](/api/rooms/%s/agents/%s/output).", agentID, roomID, settledBy, id, roomID, agentID)
		if detail != "" {
			body = fmt.Sprintf("Agent @%s in room #%s sent a final answer that could not be delivered, and %s. Reason: %s. Item ID: %s. resolve_recovery with choice \"retry\" asks it once more to resend; \"abandon\" drops the held answer. [Worker output](/api/rooms/%s/agents/%s/output).", agentID, roomID, settledBy, recoveryEvidence(detail), id, roomID, agentID)
		}
	case brokenSessionReason:
		if detail == contextOverflowDetail {
			body = fmt.Sprintf("Agent @%s in room #%s ended with a context-length error: its conversation outgrew the model's context window, so Resume and Retry would fail the same way. Item ID: %s. resolve_recovery with choice \"restart\" starts it on a fresh session in the same checkout, with a handoff note naming the last commit and the open commands; \"abandon\" leaves it as it is. Evidence: %s. [Worker output](/api/rooms/%s/agents/%s/output).", agentID, roomID, id, recoveryEvidence(evidence.String), roomID, agentID)
			break
		}
		body = fmt.Sprintf("Agent @%s in room #%s answered twice in a row with an empty answer and no tool activity: its session looks broken. Item ID: %s. resolve_recovery with choice \"restart\" starts it on a fresh session; \"abandon\" leaves it as it is. [Worker output](/api/rooms/%s/agents/%s/output).", agentID, roomID, id, roomID, agentID)
	case turnBudgetReason:
		body = fmt.Sprintf("Agent @%s in room #%s was paused after %d turns in %d minutes (loop budget). Item ID: %s. resolve_recovery with choice \"continue\" resets the budget and makes it active again; \"abandon\" aborts its queued notes. [Worker output](/api/rooms/%s/agents/%s/output).", agentID, roomID, turnBudgetLimit, int(turnBudgetWindow.Minutes()), id, roomID, agentID)
	case compactionLoopReason:
		body = fmt.Sprintf("Agent @%s in room #%s was paused after repeated automatic compactions without progress (compaction loop). Item ID: %s. resolve_recovery with choice \"continue\" resets the guard and makes it active again; \"abandon\" aborts its queued notes in this room created at or before the pause. [Worker output](/api/rooms/%s/agents/%s/output).", agentID, roomID, id, roomID, agentID)
	}
	if leadRoom != roomID {
		notice := "Recovery handed to the lead"
		if reason == compactionLoopReason {
			notice = "Agent paused: compaction loop; recovery handed to the lead"
		}
		if _, err := tx.InsertMessage(Message{RoomID: roomID, AuthorKind: "system", AuthorID: "system", Body: notice, OnlyTargets: []string{}}); err != nil {
			return false, err
		}
	}
	message, err := tx.InsertMessage(Message{RoomID: leadRoom, AuthorKind: "system", AuthorID: "system", Body: body, OnlyTargets: []string{}})
	if err != nil {
		return false, err
	}
	if _, err := tx.InsertNote(Note{AgentID: leadID, MessageID: message.ID, RoomID: leadRoom, WakeReason: "worker_recovery"}); err != nil {
		return false, err
	}
	_, err = tx.AppendEvent(Event{Kind: "recovery_handed_to_lead", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: originID, PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "lead_id": leadID, "reason": reason, "message_id": message.ID})})
	return err == nil, err
}

func (tx *Tx) workerRecoveryLead(projectID, roomID, workerID string) (string, string, string, error) {
	var targetIsLead bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT r.cap_is_lead FROM agent a JOIN role r ON r.id=a.role_id WHERE a.id=?`, workerID).Scan(&targetIsLead); err != nil {
		return "", "", "", err
	}
	if targetIsLead {
		return "", "", "", nil
	}
	var enabled bool
	var minutes int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT worker_recovery_to_lead,worker_recovery_escalate_minutes FROM settings_project WHERE project_id=?`, projectID).Scan(&enabled, &minutes); err != nil {
		return "", "", "", err
	}
	if !enabled {
		return "", "", "", nil
	}
	// The worker's durable owner gets its recovery; when that owner cannot act,
	// fail over to the project's healthy lead.
	managerID, err := tx.resolveManagerOwner(projectID, workerID, false)
	if err != nil {
		return "", "", "", err
	}
	if managerID == "" {
		return "", "", "", nil
	}
	leadRoom, err := tx.leadRoomFor(projectID, roomID, managerID)
	if err != nil || leadRoom == "" {
		return "", "", "", err
	}
	return managerID, leadRoom, time.Now().UTC().Add(time.Duration(minutes) * time.Minute).Format(timestampLayout), nil
}

// recoveryLeadHealthySQL is the shared predicate for a manager that can still take a worker recovery or its notice: active, not
// recovery-blocked, and not revoked.
func recoveryLeadHealthySQL(alias string) string {
	return alias + ".desired='active' AND " + alias + ".recovery_block=0 AND " + alias + ".revoked_at IS NULL"
}

// recoveryLeadHealthy reports whether a manager still passes the shared healthy-manager predicate.
func (tx *Tx) recoveryLeadHealthy(leadID string) (bool, error) {
	var healthy bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM agent a WHERE a.id=? AND `+recoveryLeadHealthySQL("a")+`)`, leadID).Scan(&healthy)
	return healthy, err
}

// definiteFailure says whether the turn's process exit reported a failure before it did anything (see adapter.ExitInfo.DefiniteFailure),
// with the sentence the harness gave.
func (tx *Tx) definiteFailure(turnID string) (bool, string, error) {
	var definite sql.NullString
	var text sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.definite_failure'),json_extract(payload_json,'$.result_text') FROM event
		WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&definite, &text)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return definite.String == "1" && text.String != "", text.String, nil
}

// contextOverflowDetail is the detail a broken-session item carries when the harness ended with a context-length error (as opposed to
// answering with nothing).
const contextOverflowDetail = "context_overflow"

// contextOverflow says whether the turn's process exit reported a context-length error (see adapter.ContextOverflow), with the supervisor's
// description of the checkout at that point ("tip ab31772 <subject>, tree clean"), when it had one.
func (tx *Tx) contextOverflow(turnID string) (bool, string, error) {
	var flag, workTree sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.context_overflow'),json_extract(payload_json,'$.work_tree') FROM event
		WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, turnID).Scan(&flag, &workTree)
	if err == sql.ErrNoRows {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return flag.String == "1", workTree.String, nil
}

// repeatsParentFailure says whether this turn is a retry or a resume of a turn that failed the same way: its process exit says the same as its
// parent's, so doing the same again would fail again. The person is told, instead of the cycle going round silently. "The same" is the
// sentence the harness gave when both exits have one; otherwise the evidence of both, but only when it says more than an exit code (two
// unrelated failures that both exited with code 1 are not the same failure). Raw output is not compared when a sentence exists: it carries
// costs, token counts and ids that differ from one run to the next.
func (tx *Tx) repeatsParentFailure(turnID string) (bool, error) {
	var parent sql.NullString
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT parent_turn_id FROM turn WHERE id=?`, turnID).Scan(&parent); err != nil {
		return false, err
	}
	if !parent.Valid || parent.String == "" {
		return false, nil
	}
	exit := func(turn string) (evidence, result string, err error) {
		var e, r sql.NullString
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT json_extract(payload_json,'$.evidence'),json_extract(payload_json,'$.result_text') FROM event
			WHERE turn_id=? AND kind='turn_process_exit' ORDER BY seq DESC LIMIT 1`, turn).Scan(&e, &r)
		if err == sql.ErrNoRows {
			return "", "", nil
		}
		return e.String, r.String, err
	}
	evidence, result, err := exit(turnID)
	if err != nil {
		return false, err
	}
	parentEvidence, parentResult, err := exit(parent.String)
	if err != nil {
		return false, err
	}
	switch {
	case result != "" && parentResult != "":
		return result == parentResult, nil
	case result != "" || parentResult != "":
		return false, nil
	}
	// Evidence with nothing but the exit code ("Process exited with code 1.") is on every failure, so it proves nothing.
	return strings.Contains(evidence, "\n") && evidence == parentEvidence, nil
}

func (tx *Tx) completeDiagnostic(turnID string) error {
	var parentID, exec, settle, reportJSON, policyJSON string
	var terminal bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(parent_turn_id,''),exec,settle,COALESCE(report_json,''),terminal_event,COALESCE(policy_json,'') FROM turn WHERE id=? AND mode='diagnostic'`, turnID).
		Scan(&parentID, &exec, &settle, &reportJSON, &terminal, &policyJSON); err != nil {
		return err
	}
	if exec != "exited" && exec != "killed" || settle != "settled" {
		return nil
	}
	if !terminal {
		return tx.ensureRecoveryItem(parentID, "diagnostic_incomplete")
	}
	var report struct {
		Reconciliation struct {
			Status string `json:"status"`
		} `json:"reconciliation"`
	}
	if err := json.Unmarshal([]byte(reportJSON), &report); err != nil {
		return tx.ensureRecoveryItem(parentID, "diagnostic_invalid")
	}
	var policy TurnPolicy
	if report.Reconciliation.Status == "clean" && json.Unmarshal([]byte(policyJSON), &policy) == nil &&
		policy.Capabilities.ReadonlyVerified && policy.AutoResumeAfterCleanDiagnostic {
		var desired string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.desired FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, turnID).Scan(&desired); err != nil {
			return err
		}
		if desired != "active" {
			return tx.ensureRecoveryItem(parentID, "paused_after_diagnostic")
		}
		policy.AutoResumeActor = "system (auto-resume setting)"
		updated, err := json.Marshal(policy)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE turn SET policy_json=? WHERE id=?`, string(updated), turnID); err != nil {
			return err
		}
		return tx.createRecoveryContinuation(parentID, "resume", "system (auto-resume setting)", turnID)
	}
	return tx.ensureRecoveryItem(parentID, "diagnostic_report")
}

func (tx *Tx) createRecoveryContinuation(originID, choice, actorID, diagnosticID string) error {
	var agentID, roomID, projectID, desired string
	var attempt, generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.room_id,a.project_id,a.desired,t.attempt,a.generation FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&agentID, &roomID, &projectID, &desired, &attempt, &generation); err != nil {
		return err
	}
	if desired != "active" {
		return ErrInvalidTransition
	}
	var existing int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM turn WHERE parent_turn_id=? AND mode='normal'`, originID).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return ErrStaleInboxRev
	}
	var sessionID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM session WHERE agent_id=? AND generation=? AND ended_at IS NULL ORDER BY started_at DESC LIMIT 1`, agentID, generation).Scan(&sessionID); err != nil {
		return err
	}
	turn, err := tx.RecordTurn(Turn{AgentID: agentID, SessionID: sessionID, Generation: generation,
		RoomID: roomID, ParentTurnID: originID, Attempt: attempt + 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		return err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT note_id FROM turn_note WHERE turn_id=?`, originID)
	if err != nil {
		return err
	}
	notes := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		notes = append(notes, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range notes {
		if _, err := tx.Exec(`UPDATE note SET state='queued' WHERE id=? AND state='unknown'`, id); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turn.ID, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed='idle' WHERE id=?`, agentID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE turn SET settle='settled' WHERE id=? AND settle='pending'`, originID); err != nil {
		return err
	}
	if _, err := tx.AppendEvent(Event{Kind: "recovery_override", ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: originID, PayloadJSON: payloadJSON(map[string]string{"choice": choice, "actor": actorID})}); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "recovery_decision", ProjectID: projectID, RoomID: roomID,
		AgentID: agentID, TurnID: turn.ID, PayloadJSON: payloadJSON(map[string]string{
			"choice": choice, "actor": actorID, "origin_turn_id": originID, "diagnostic_turn_id": diagnosticID})})
	return err
}

// quiescenceWaitReason is the reason a recovery item carries (and a lead is told) while a continuation waits for the old process to be confirmed gone.
const quiescenceWaitReason = "quiescence_wait"

// answerHeldReason and brokenSessionReason name the recoveries raised for a worker's undeliverable answer and for a session that answers
// with nothing; each has its own phase and choices (see decideAnswerRecovery). turnBudgetReason names a loop-budget pause routed to the
// worker's manager; it has no turn (the guard stops before one is built), so the release is Continue, not Resume.
const (
	answerHeldReason    = "answer_held"
	brokenSessionReason = "broken_session"
	turnBudgetReason    = "turn_budget"
)

func (tx *Tx) createQuiescenceWaitingItem(originID, childID string) error {
	var projectID, roomID, agentID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&projectID, &roomID, &agentID); err != nil {
		return err
	}
	id, err := newID("inb")
	if err != nil {
		return err
	}
	// Why nothing proved the old process gone, so the person or lead deciding sees it: a replaced journal has no record of the process at all,
	// otherwise no supervisor hello or exit report has covered it since the turn was lost.
	var replaced bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='supervisor_journal_changed')`, originID).Scan(&replaced); err != nil {
		return err
	}
	why := "no supervisor report of the process ending has arrived since the turn was lost"
	if replaced {
		why = "the supervisor's journal was replaced, so nothing records whether the process is still running"
	}
	options, err := json.Marshal(inboxAsk{Text: "Waiting for the old process to be confirmed gone before continuing (" + why + "). Override the overlap risk or abandon the continuation.",
		Options: []string{"Override", "Abandon"}, Phase: "quiescence_wait"})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES (?,?,?,?,?,'agent',?,'recovery',?,?)`, id, projectID, roomID, originID, agentID, agentID, string(options), timestamp()); err != nil {
		return err
	}
	// The overlap risk (the old process may still be running) is a person's call, not the lead's: the item goes to people, never to the lead.
	_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: originID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id, "kind": "recovery", "phase": "quiescence_wait", "continuation_turn_id": childID, "why": why})})
	return err
}

func (tx *Tx) replaceUnstartedRecoveryContinuation(oldID string) error {
	var old Turn
	var projectID, decisionJSON string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT t.agent_id,t.session_id,t.generation,t.room_id,t.parent_turn_id,t.attempt,a.project_id,
		(SELECT e.payload_json FROM event e WHERE e.turn_id=t.id AND e.kind='recovery_decision' ORDER BY e.seq DESC LIMIT 1)
		FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, oldID).
		Scan(&old.AgentID, &old.SessionID, &old.Generation, &old.RoomID, &old.ParentTurnID, &old.Attempt, &projectID, &decisionJSON); err != nil {
		return err
	}
	replacement, err := tx.RecordTurn(Turn{AgentID: old.AgentID, SessionID: old.SessionID, Generation: old.Generation,
		RoomID: old.RoomID, ParentTurnID: old.ParentTurnID, Attempt: old.Attempt + 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO turn_note(turn_id,note_id) SELECT ?,note_id FROM turn_note WHERE turn_id=?`, replacement.ID, oldID); err != nil {
		return err
	}
	if _, err := tx.AppendEvent(Event{Kind: "recovery_decision", ProjectID: projectID, RoomID: old.RoomID,
		AgentID: old.AgentID, TurnID: replacement.ID, PayloadJSON: decisionJSON}); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "recovery_continuation_requeued", ProjectID: projectID, RoomID: old.RoomID,
		AgentID: old.AgentID, TurnID: replacement.ID, PayloadJSON: payloadJSON(map[string]string{"prior_turn_id": oldID})})
	return err
}

func (tx *Tx) recordRecoveryQuiescence(originID, source string) error {
	var projectID, roomID, agentID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&projectID, &roomID, &agentID); err != nil {
		return err
	}
	var existing bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM event WHERE turn_id=? AND kind='recovery_quiescent')`, originID).Scan(&existing); err != nil {
		return err
	}
	if !existing {
		if _, err := tx.AppendEvent(Event{Kind: "recovery_quiescent", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: originID,
			PayloadJSON: payloadJSON(map[string]string{"source": source})}); err != nil {
			return err
		}
	}
	if err := tx.resolveQuiescenceWaitingItems(originID, "system (quiescence verified)", "quiescence_verified", source); err != nil {
		return err
	}
	// Quiescence only releases the origin's continuation when no independent
	// hold still needs the block: another open recovery, a provider limit, an
	// unresolved lost turn, or a pending/running turn other than that pending
	// continuation. A resolved origin's late exit must not clear any of them.
	if _, err := tx.Exec(`UPDATE agent SET recovery_block=0,observed=CASE WHEN desired='stopped' THEN 'stopped' WHEN observed='in_turn' THEN observed ELSE 'idle' END
		WHERE id=?
		AND EXISTS(SELECT 1 FROM turn child WHERE child.parent_turn_id=? AND child.mode='normal' AND child.exec='pending')
		AND NOT EXISTS(SELECT 1 FROM inbox_item i WHERE i.agent_id=agent.id AND i.kind='recovery' AND i.state='open')
		AND NOT EXISTS(SELECT 1 FROM provider_limit p WHERE p.agent_id=agent.id)
		AND NOT EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=agent.id AND t.mode='diagnostic' AND t.exec IN ('pending','running'))
		AND NOT EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=agent.id AND t.exec='lost'
			AND NOT EXISTS(SELECT 1 FROM event e WHERE e.turn_id=t.id AND e.kind IN ('recovery_override','recovery_quiescent','recovery_overlap_override')))
		AND NOT EXISTS(SELECT 1 FROM turn t WHERE t.agent_id=agent.id AND t.exec IN ('pending','running')
			AND NOT (t.parent_turn_id=? AND t.mode='normal' AND t.exec='pending'))`, agentID, originID, originID); err != nil {
		return err
	}
	return nil
}

func (tx *Tx) resolveQuiescenceWaitingItems(originID, actor, choice, source string) error {
	var projectID, roomID, agentID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,t.agent_id FROM turn t JOIN agent a ON a.id=t.agent_id WHERE t.id=?`, originID).
		Scan(&projectID, &roomID, &agentID); err != nil {
		return err
	}
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT id,COALESCE(recovery_lead_id,''),lead_due_at IS NOT NULL FROM inbox_item WHERE turn_id=? AND kind='recovery' AND state='open'
		AND json_extract(options_json,'$.phase')='quiescence_wait' ORDER BY id`, originID)
	if err != nil {
		return err
	}
	type waiting struct {
		id, leadID string
		leadDue    bool
	}
	var items []waiting
	for rows.Next() {
		var x waiting
		if err := rows.Scan(&x.id, &x.leadID, &x.leadDue); err != nil {
			rows.Close()
			return err
		}
		items = append(items, x)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, x := range items {
		updated, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_by=?,resolved_at=? WHERE id=? AND state='open'`, actor, timestamp(), x.id)
		if err != nil {
			return err
		}
		n, err := updated.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			continue
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: originID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": x.id, "choice": choice, "reason": source, "source": source, "actor": actor})}); err != nil {
			return err
		}
		if err := tx.announceAutoResolvedRecovery(x.id, projectID, roomID, agentID, x.leadID, x.leadDue, source); err != nil {
			return err
		}
	}
	return nil
}

// openLeadRoomFor is leadRoomFor for a notice that must land in a room the lead can still read: the chosen room is returned only while its
// lifecycle is open, and empty otherwise.
func (tx *Tx) openLeadRoomFor(projectID, roomID, leadID string) (string, error) {
	room, err := tx.leadRoomFor(projectID, roomID, leadID)
	if err != nil || room == "" {
		return "", err
	}
	var lifecycle string
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT lifecycle FROM room WHERE id=?`, room).Scan(&lifecycle)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil || lifecycle != "open" {
		return "", err
	}
	return room, nil
}

// leadRoomFor is the room a notice about a worker of roomID reaches the lead in: roomID when the lead is seated there, else the project's
// home room. It is empty when the lead outside the worker's room has no home room to be told in.
func (tx *Tx) leadRoomFor(projectID, roomID, leadID string) (string, error) {
	return tx.idleNoticeRoom(projectID, roomID, leadID)
}
