package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/goccy/go-json"
)

const switchHandoffWindow = 3 * time.Minute
const switchOverallWindow = 15 * time.Minute

// switchStartedVisibleWindow is how long a card says a finished switch started ("New session started: …") and how long a
// manual compaction result stays on the card. Past it the server stops sending the line, so a reload does not bring it back
// (the switch line also hides itself on a card already open in a browser). The two minutes are the owner decision; the
// handoff record itself stays for history, and only the card line goes.
const switchStartedVisibleWindow = 2 * time.Minute

// ensureSwitchHandoffCompletedAtColumn adds the time a switch completed, the same way migration 188 adds its column, so a
// replayed migration cannot meet a column an earlier run already added.
func ensureSwitchHandoffCompletedAtColumn(ctx context.Context, tx *sql.Tx) error {
	var present int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('switch_handoff') WHERE name='completed_at'`).Scan(&present); err != nil {
		return err
	}
	if present > 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `ALTER TABLE switch_handoff ADD COLUMN completed_at TEXT`)
	return err
}

// cardLineRemaining reports how much of switchStartedVisibleWindow is left for a short-lived card line written at
// writtenAt, and whether the line is still visible at now. A missing or unparsable time is past the window too and reports
// no remaining time. The parse accepts the trimmed RFC3339Nano form as well as the store's nine-digit layout, so a time
// written by another path (a test seed, an older build) cannot hide the line.
func cardLineRemaining(writtenAt string, now time.Time) (time.Duration, bool) {
	written, err := time.Parse(time.RFC3339Nano, writtenAt)
	if err != nil {
		return 0, false
	}
	elapsed := now.Sub(written)
	if elapsed > switchStartedVisibleWindow {
		return 0, false
	}
	return switchStartedVisibleWindow - elapsed, true
}

// cardLineVisible reports whether a short-lived card line written at writtenAt is still visible at now.
func cardLineVisible(writtenAt string, now time.Time) bool {
	_, visible := cardLineRemaining(writtenAt, now)
	return visible
}

// switchStartedVisible reports whether a finished switch still says a new session started on the card. A row that finished
// before migration 189 recorded no time, and its switch ended before the window was measured, so one without a time is past it
// too.
func switchStartedVisible(completedAt string, now time.Time) bool {
	return cardLineVisible(completedAt, now)
}

// switchStartedLineShows says whether a switch_handoff status shows the started card line: an ordinary cutover ("started")
// and a kept switch's confirmed cutover ("kept_started") both carry the completed time and show their line while
// switchStartedVisible lasts. Every card builder that synthesizes the started line from a switch_handoff row decides with
// this, so a kept switch keeps its "Session kept" card on every path that shows an ordinary one.
func switchStartedLineShows(status string) bool {
	return status == "started" || status == "kept_started"
}

// SwitchHandoffBody is written by the outgoing agent or assembled from room history.
type SwitchHandoffBody struct {
	CurrentTask   string `json:"current_task"`
	Status        string `json:"status"`
	WorkState     string `json:"work_state"`
	NextSteps     string `json:"next_steps"`
	OpenQuestions string `json:"open_questions"`
	Cautions      string `json:"cautions"`
}

func (body SwitchHandoffBody) valid() bool {
	return strings.TrimSpace(body.CurrentTask) != "" && strings.TrimSpace(body.Status) != "" && strings.TrimSpace(body.NextSteps) != ""
}

func formatSwitchHandoffBody(body SwitchHandoffBody) string {
	return "Current task: " + body.CurrentTask + "\nStatus: " + body.Status + "\nWork state: " + body.WorkState +
		"\nNext steps: " + body.NextSteps + "\nOpen questions: " + body.OpenQuestions + "\nCautions: " + body.Cautions
}

// BeginAgentSwitchWithContinuity retains the outgoing session until its one
// handoff turn settles or the fallback path is chosen. A freshSession request
// (an explicit session plan, or a machine whose supervisor cannot resume a
// session under another model) always takes the handoff path; otherwise a
// model-only switch of a harness that can resume under another model, with a
// started native handle and context room under the new model's window, is
// recorded as kept: no handoff turn runs, and the cutover resumes the native
// session the new model.
func (tx *Tx) BeginAgentSwitchWithContinuity(id, actorID, roomID, tool, variant, model, provider string, effort *string, machineID, checkoutPath, launcherID string, rev int64, freshSession bool) (AgentCard, error) {
	var prior string
	var currentTool, currentVariant, currentProvider, currentModel, currentMachine string
	var generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT desired,tool,variant,provider,model,COALESCE(machine_id,''),generation FROM agent WHERE id=?`, id).
		Scan(&prior, &currentTool, &currentVariant, &currentProvider, &currentModel, &currentMachine, &generation); err != nil {
		return AgentCard{}, err
	}
	var priorSwitch string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT state FROM agent_switch WHERE agent_id=?`, id).Scan(&priorSwitch); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AgentCard{}, err
	}
	oldTool, oldVariant, oldProvider, oldModel, oldMachine := currentTool, currentVariant, currentProvider, currentModel, currentMachine
	var oldMoved bool
	if priorSwitch == "failed" {
		var storedTool, storedVariant, storedProvider, storedModel, storedMachine string
		var storedMoved, spawnFailed bool
		var successorGeneration int
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT old_tool,old_variant,old_provider,old_model,old_machine_id,moved_checkout,successor_generation,
			EXISTS(SELECT 1 FROM event e WHERE e.agent_id=? AND e.kind='agent_spawn_failed' AND json_extract(e.payload_json,'$.generation')=?) FROM switch_handoff WHERE agent_id=?`, id, generation, id).
			Scan(&storedTool, &storedVariant, &storedProvider, &storedModel, &storedMachine, &storedMoved, &successorGeneration, &spawnFailed)
		if err == nil && successorGeneration > 0 && successorGeneration == generation && spawnFailed {
			if storedTool != "" {
				oldTool, oldVariant, oldProvider, oldModel, oldMachine, oldMoved = storedTool, storedVariant, storedProvider, storedModel, storedMachine, storedMoved
			}
			if err := tx.dropQueuedSwitchHandoffNotes(id); err != nil {
				return AgentCard{}, err
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return AgentCard{}, err
		}
	}
	// The prior handoff record gives way to this switch; its card line is already gone after switchStartedVisibleWindow.
	if _, err := tx.Exec(`DELETE FROM switch_handoff WHERE agent_id=?`, id); err != nil {
		return AgentCard{}, err
	}
	if _, err := tx.BeginAgentSwitchToLauncher(id, actorID, roomID, tool, variant, model, provider, effort, machineID, checkoutPath, launcherID, rev); err != nil {
		return AgentCard{}, err
	}
	// The keep decision reads the target the way the switch stored it: an empty machine is the agent's own.
	if machineID == "" {
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(machine_id,'') FROM agent WHERE id=?`, id).Scan(&machineID); err != nil {
			return AgentCard{}, err
		}
	}
	keep, _, err := tx.switchKeepDecision(id, tool, variant, machineID, checkoutPath, launcherID, model, freshSession)
	if err != nil {
		return AgentCard{}, err
	}
	now := time.Now().UTC()
	status := "waiting"
	if prior != "active" {
		status = "automatic"
	}
	if keep {
		status = "kept"
	}
	if _, err := tx.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired,old_tool,old_variant,old_provider,old_model,old_machine_id,moved_checkout) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, roomID, status, now.Format(timestampLayout), now.Add(switchOverallWindow).Format(timestampLayout), prior, oldTool, oldVariant, oldProvider, oldModel, oldMachine, oldMoved); err != nil {
		return AgentCard{}, err
	}
	switch {
	case keep:
		// The agent stays not-accepting (BeginAgentSwitchToLauncher set it) and
		// drains: the cutover resumes the native session under the new model, so
		// no handoff turn runs and desired does not go back to active.
	case prior == "active":
		if err := tx.guardActiveWorktree(id); err != nil {
			return AgentCard{}, err
		}
		if _, err := tx.Exec(`UPDATE agent SET desired='active',desired_rev=desired_rev+1 WHERE id=?`, id); err != nil {
			return AgentCard{}, err
		}
	default:
		if err := tx.switchAutomaticHandoff(id, roomID, "The outgoing agent was not accepting turns."); err != nil {
			return AgentCard{}, err
		}
	}
	return tx.agentCardByID(id)
}

// switchKeepCapableTool names the harness whose CLI resumes a native session
// under a different model: Claude Code takes --resume with --model, and Codex
// resumes a thread with exec resume and a model override.
func switchKeepCapableTool(tool string) bool {
	return tool == "claude" || tool == "codex"
}

// switchKeepDecision decides whether this switch can keep the native session:
// it must not have been forced fresh, it must change the model only (same
// tool, variant, launcher, machine and checkout), the harness must resume a
// session under another model, the current generation must have a started native
// handle to resume, and the context must sit under the new model's window.
// The caller passes the target machine already resolved to the agent's own
// when the request left it empty, and an empty checkout path when the switch
// keeps the current checkout. An empty launcher means the machine's default
// launcher, the same way the cutover writes the agent's launcher back. It
// reports the decision and, when false, the
// reason the switch falls back, in the words the dialog and the preview show.
func (tx *Tx) switchKeepDecision(id, tool, variant, machineID, checkoutPath, launcherID, newModel string, freshSession bool) (bool, string, error) {
	if freshSession {
		return false, "", nil
	}
	var currentTool, currentVariant, currentMachine, currentLauncher string
	var generation int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT tool,variant,COALESCE(machine_id,''),COALESCE(launcher_id,''),generation FROM agent WHERE id=?`, id).Scan(&currentTool, &currentVariant, &currentMachine, &currentLauncher, &generation); err != nil {
		return false, "", err
	}
	if tool != currentTool || variant != currentVariant || machineID != currentMachine || checkoutPath != "" || launcherID != currentLauncher {
		return false, "only a model change keeps the session", nil
	}
	if !switchKeepCapableTool(tool) {
		return false, "this harness cannot resume a session under another model", nil
	}
	var handle, started sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT native_session_id,native_session_started_at FROM session WHERE agent_id=? AND generation=?`, id, generation).Scan(&handle, &started)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "the outgoing session has no started native handle to resume", nil
	} else if err != nil {
		return false, "", err
	}
	if !handle.Valid || !started.Valid {
		return false, "the outgoing session has no started native handle to resume", nil
	}
	blocked, err := tx.switchWindowBlocksKeep(id, newModel)
	if blocked {
		return false, "the session is at or over 90% of the new model's context window", err
	}
	return true, "", err
}

// cleanupSwitchHandoff removes a pending switch's handoff marker and its not-yet-dispatched turn. A handing-off turn keeps its mapping so a late answer can be consumed and discarded.
func (tx *Tx) cleanupSwitchHandoff(agentID string) error {
	var status string
	var turnID sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT status,turn_id FROM switch_handoff WHERE agent_id=?`, agentID).Scan(&status, &turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if turnID.Valid && turnID.String != "" && status != "handing_off" {
		if _, err := tx.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=? AND exec='pending'`, timestamp(), turnID.String); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM switch_handoff_turn WHERE turn_id=?`, turnID.String); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM switch_handoff WHERE agent_id=?`, agentID)
	return err
}

func (tx *Tx) dropQueuedSwitchHandoffNotes(agentID string) error {
	_, err := tx.Exec(`UPDATE note SET state='dropped' WHERE agent_id=? AND state='queued' AND message_id IN (
		SELECT id FROM message WHERE switch_handoff_json IS NOT NULL
		OR (author_kind='system' AND author_id='system' AND body LIKE 'Switched model from % to %; the native session continues with its history. No handoff was needed.'))`, agentID)
	return err
}

func (tx *Tx) switchAutomaticHandoff(agentID, roomID, reason string) error {
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT author_id,body FROM message WHERE room_id=? ORDER BY seq DESC LIMIT 8`, roomID)
	if err != nil {
		return err
	}
	var lines []string
	for rows.Next() {
		var author, body string
		if err := rows.Scan(&author, &body); err != nil {
			rows.Close()
			return err
		}
		lines = append(lines, author+": "+excerptRunes(strings.ReplaceAll(body, "\n", " "), 500))
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	body := SwitchHandoffBody{CurrentTask: "Review the recent room history", Status: "Automatic fallback: " + reason, WorkState: strings.Join(lines, "\n"), NextSteps: "Verify the current task and repository state before proceeding.", Cautions: "No outgoing-agent handoff was available."}
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE agent_switch SET force_handoff=0 WHERE agent_id=?`, agentID); err != nil {
		return err
	}
	_, err = tx.Exec(`UPDATE switch_handoff SET status='automatic',source='automatic',body_json=?,error=? WHERE agent_id=?`, string(encoded), reason, agentID)
	return err
}

func (tx *Tx) beginSwitchHandoffTurn(agentID, roomID string, generation int) error {
	var exists bool
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM switch_handoff_turn ht JOIN turn t ON t.id=ht.turn_id WHERE ht.agent_id=? AND (t.exec IN ('pending','running') OR t.settle='pending'))`, agentID).Scan(&exists); err != nil {
		return err
	}
	if exists {
		return nil
	}
	var sessionID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT id FROM session WHERE agent_id=? AND generation=?`, agentID, generation).Scan(&sessionID); err != nil {
		return err
	}
	turn, err := tx.RecordTurn(Turn{AgentID: agentID, SessionID: sessionID, Generation: generation, RoomID: roomID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO switch_handoff_turn(turn_id,agent_id) VALUES (?,?)`, turn.ID, agentID); err != nil {
		return err
	}
	res, err := tx.Exec(`UPDATE switch_handoff SET status='pending',turn_id=? WHERE agent_id=? AND status='waiting' AND turn_id IS NULL`, turn.ID, agentID)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		if _, err := tx.Exec(`DELETE FROM switch_handoff_turn WHERE turn_id=?`, turn.ID); err != nil {
			return err
		}
		_, err = tx.Exec(`DELETE FROM turn WHERE id=? AND exec='pending'`, turn.ID)
		return err
	}
	return nil
}

func (tx *Tx) switchHandoffStatus(agentID string) (status, roomID, deadline, turnID string, err error) {
	err = tx.tx.QueryRowContext(tx.ctx, `SELECT status,room_id,overall_deadline,COALESCE(turn_id,'') FROM switch_handoff WHERE agent_id=?`, agentID).Scan(&status, &roomID, &deadline, &turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", "", nil
	}
	return
}

func (tx *Tx) finishSwitchHandoff(agentID, roomID string, source string, body SwitchHandoffBody) error {
	encoded, err := json.Marshal(body)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE agent_switch SET force_handoff=0 WHERE agent_id=?`, agentID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE switch_handoff SET status='ready',source=?,body_json=? WHERE agent_id=?`, source, string(encoded), agentID); err != nil {
		return err
	}
	return nil
}

// applySwitchHandoffAnswer consumes the dedicated turn's answer without
// publishing an agent-authored message. The later room handoff is system-owned.
func (tx *Tx) applySwitchHandoffAnswer(turn answerTurn, input AnswerInput, receipt *AnswerReceipt) (bool, error) {
	var agentID, status, roomID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT ht.agent_id,COALESCE(h.status,''),COALESCE(h.room_id,'') FROM switch_handoff_turn ht LEFT JOIN switch_handoff h ON h.agent_id=ht.agent_id AND h.turn_id=ht.turn_id WHERE ht.turn_id=?`, turn.id).Scan(&agentID, &status, &roomID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	if agentID != turn.agentID {
		return true, ErrScopeMismatch
	}
	receipt.Result = "committed"
	if status != "pending" && status != "handing_off" {
		return true, nil
	}
	var body SwitchHandoffBody
	valid := input.ParseError == "" && input.Parsed != nil && len(input.Parsed.Messages) == 1 && input.Parsed.Messages[0].Room == roomID
	if valid {
		message := input.Parsed.Messages[0]
		valid = message.Ask == nil && len(message.Attachments) == 0 && !message.NeedsAttention && len(message.ProposedAnswers) == 0 && len(message.OpenQuestions) == 0 && !message.Handoff
		if valid {
			decoder := json.NewDecoder(bytes.NewReader([]byte(message.Body)))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&body) == nil && body.valid() {
				var extra any
				valid = errors.Is(decoder.Decode(&extra), io.EOF)
			} else {
				valid = false
			}
		}
	}
	if valid {
		if err := tx.finishSwitchHandoff(agentID, roomID, "agent", body); err != nil {
			return true, err
		}
	} else {
		if err := tx.switchAutomaticHandoff(agentID, roomID, "Outgoing handoff answer was missing or invalid."); err != nil {
			return true, err
		}
		receipt.Warnings = append(receipt.Warnings, "switch used an automatic handoff summary")
	}
	return true, nil
}

// SwitchContinuityAction is a user action while the old session still owns the agent.
func (tx *Tx) SwitchContinuityAction(agentID, actorID, action string, rev int64) (AgentCard, error) {
	var card AgentCard
	err := func() error {
		var projectID, desired, prior, state, status, roomID, turnID string
		var currentRev int64
		var forceHandoff bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,a.desired,a.desired_rev,h.prior_desired,sw.state,h.status,h.room_id,COALESCE(h.turn_id,''),sw.force_handoff FROM agent a JOIN agent_switch sw ON sw.agent_id=a.id JOIN switch_handoff h ON h.agent_id=a.id WHERE a.id=?`, agentID).Scan(&projectID, &desired, &currentRev, &prior, &state, &status, &roomID, &turnID, &forceHandoff); err != nil {
			return err
		}
		if rev != currentRev {
			return ErrStaleRev
		}
		if err := tx.authorizeSpawnActor(projectID, "user", actorID, false); err != nil {
			return err
		}
		if state != "draining" {
			return ErrInvalidTransition
		}
		if status != "waiting" && status != "pending" && status != "handing_off" && status != "automatic" && status != "ready" && status != "kept" {
			return ErrInvalidTransition
		}
		switch action {
		case "cancel":
			if err := tx.withdrawBoundaryPending(agentID); err != nil {
				return err
			}
			if turnID != "" {
				if _, err := tx.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=? AND exec='pending'`, timestamp(), turnID); err != nil {
					return err
				}
				if status == "pending" {
					if _, err := tx.Exec(`DELETE FROM switch_handoff_turn WHERE turn_id=?`, turnID); err != nil {
						return err
					}
				}
			}
			if _, err := tx.Exec(`UPDATE agent_switch SET force_handoff=0 WHERE agent_id=?`, agentID); err != nil {
				return err
			}
			if _, err := tx.Exec(`UPDATE switch_handoff SET status='cancelled' WHERE agent_id=?`, agentID); err != nil {
				return err
			}
			if _, err := tx.Exec(`DELETE FROM agent_switch WHERE agent_id=?`, agentID); err != nil {
				return err
			}
			if desired != prior {
				if prior == "active" {
					if err := tx.guardActiveWorktree(agentID); err != nil {
						return err
					}
				}
				if _, err := tx.Exec(`UPDATE agent SET desired=?,desired_rev=desired_rev+1 WHERE id=?`, prior, agentID); err != nil {
					return err
				}
			}
		case "continue":
			if status == "kept" {
				// A kept switch continues without a handoff by design; turning it
				// into an automatic handoff would lose the keep.
				return ErrInvalidTransition
			}
			if turnID != "" {
				if _, err := tx.Exec(`UPDATE turn SET exec='killed',settle='settled',ended_at=? WHERE id=? AND exec='pending'`, timestamp(), turnID); err != nil {
					return err
				}
			}
			if err := tx.switchAutomaticHandoff(agentID, roomID, "Continued without an outgoing-agent handoff."); err != nil {
				return err
			}
			if desired != "not_accepting" {
				if _, err := tx.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=?`, agentID); err != nil {
					return err
				}
			}
		case "retry-handoff":
			if status != "automatic" {
				return ErrInvalidTransition
			}
			if _, err := tx.Exec(`UPDATE agent_switch SET force_handoff=0 WHERE agent_id=?`, agentID); err != nil {
				return err
			}
			if turnID != "" {
				var open bool
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT exec IN ('pending','running') OR settle='pending' FROM turn WHERE id=?`, turnID).Scan(&open); err != nil {
					return err
				}
				if open {
					return ErrInvalidTransition
				}
			}
			if _, err := tx.Exec(`UPDATE switch_handoff SET status='waiting',source='',body_json='',error='',turn_id=NULL,started_at=NULL,handoff_deadline=NULL,overall_deadline=? WHERE agent_id=?`, time.Now().UTC().Add(switchOverallWindow).Format(timestampLayout), agentID); err != nil {
				return err
			}
			if desired != "active" {
				if err := tx.guardActiveWorktree(agentID); err != nil {
					return err
				}
				if _, err := tx.Exec(`UPDATE agent SET desired='active',desired_rev=desired_rev+1 WHERE id=?`, agentID); err != nil {
					return err
				}
			}
		case "force-handoff":
			if status != "waiting" && status != "pending" {
				return ErrInvalidTransition
			}
			if !forceHandoff {
				if _, err := tx.Exec(`UPDATE agent_switch SET force_handoff=1 WHERE agent_id=? AND state='draining' AND force_handoff=0`, agentID); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("%w: unknown switch action", ErrInvalidTransition)
		}
		var err error
		card, err = tx.agentCardByID(agentID)
		return err
	}()
	return card, err
}

func (s *Store) SwitchContinuityAction(ctx context.Context, agentID, actorID, action string, rev int64) (AgentCard, error) {
	var card AgentCard
	err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.SwitchContinuityAction(agentID, actorID, action, rev)
		return err
	})
	return card, err
}

// SwitchPreview describes the context the successor will receive. It does not
// start a switch or read the handbook's contents.
type SwitchPreview struct {
	HandoffStatus    string `json:"handoff_status"`
	HistoryWindow    int    `json:"history_window"`
	HandbookIncluded bool   `json:"handbook_included"`
	CanCancel        bool   `json:"can_cancel"`
	CanRetry         bool   `json:"can_retry"`
	CanContinue      bool   `json:"can_continue"`
	ForceHandoff     bool   `json:"force_handoff"`
	CanForceHandoff  bool   `json:"can_force_handoff"`
	// SessionPlan is the plan this switch will follow: "keep" when the native session is kept under the new model, "fresh"
	// when a new session starts with a handoff summary. The plan follows the request's session_plan: an empty one keeps where
	// possible and falls back to fresh with the reason in SessionPlanReason.
	SessionPlan string `json:"session_plan"`
	// SessionPlanReason, when the plan is fresh though a keep was possible to hope for, says why the switch falls back.
	SessionPlanReason string `json:"session_plan_reason,omitempty"`
	// KeepPossible and KeepBlockedReason are computed for the target whatever the request asked for, so the dialog's
	// "Start as a new session" checkbox shows the same possibility whatever it is set to and can always be turned back.
	KeepPossible      bool   `json:"keep_possible"`
	KeepBlockedReason string `json:"keep_blocked_reason,omitempty"`
}

// AgentSwitchPreview previews a switch of the agent. tool, variant, model, machineID and launcherID are the target the request asks
// about, the machine resolved to the agent's own when the request left it empty; sessionPlan is the request's session_plan
// ("", "keep" or "fresh"); canKeepCapability says the target machine's supervisor can resume a session under another model.
func (s *Store) AgentSwitchPreview(ctx context.Context, agentID, actorID, roomID, tool, variant, model, machineID, launcherID, sessionPlan string, canKeepCapability bool) (SwitchPreview, error) {
	var out SwitchPreview
	err := s.Tx(ctx, func(tx *Tx) error {
		var projectID, roleID, desired, observed string
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,role_id,desired,observed FROM agent WHERE id=? AND revoked_at IS NULL`, agentID).Scan(&projectID, &roleID, &desired, &observed); err != nil {
			return err
		}
		if err := tx.authorizeSpawnActor(projectID, "user", actorID, false); err != nil {
			return err
		}
		var joined bool
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT EXISTS(SELECT 1 FROM room r JOIN room_member rm ON rm.room_id=r.id AND rm.member_kind='agent' AND rm.member_id=? AND rm.left_at IS NULL WHERE r.id=? AND r.project_id=? AND r.lifecycle='open')`, agentID, roomID, projectID).Scan(&joined); err != nil {
			return err
		}
		if !joined {
			return ErrInvalidTransition
		}
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT cap_is_lead FROM role WHERE id=?`, roleID).Scan(&out.HandbookIncluded); err != nil {
			return err
		}
		out.HistoryWindow = 40
		out.HandoffStatus = "available"
		if desired != "active" || observed == "stopped" || observed == "lost" {
			out.HandoffStatus = "automatic"
		}
		var status, turnID, switchState string
		var forceHandoff bool
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT h.status,COALESCE(h.turn_id,''),sw.state,sw.force_handoff FROM switch_handoff h JOIN agent_switch sw ON sw.agent_id=h.agent_id WHERE h.agent_id=?`, agentID).Scan(&status, &turnID, &switchState, &forceHandoff)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			out.HandoffStatus = status
			out.CanCancel = switchState == "draining" && (status == "waiting" || status == "pending" || status == "handing_off" || status == "automatic" || status == "ready" || status == "kept")
			// A kept switch already continues without a handoff; it offers no
			// continue action (the same rule as the card's setContinuityActions).
			out.CanContinue = out.CanCancel && status != "kept"
			out.CanRetry = switchState == "draining" && status == "automatic"
			out.ForceHandoff = forceHandoff
			out.CanForceHandoff = switchState == "draining" && (status == "waiting" || status == "pending") && !forceHandoff
			if out.CanRetry && turnID != "" {
				var open bool
				if err := tx.tx.QueryRowContext(tx.ctx, `SELECT exec IN ('pending','running') OR settle='pending' FROM turn WHERE id=?`, turnID).Scan(&open); err != nil {
					return err
				}
				out.CanRetry = !open
			}
		}
		if machineID == "" {
			if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(machine_id,'') FROM agent WHERE id=?`, agentID).Scan(&machineID); err != nil {
				return err
			}
		}
		// The keep picture is computed for the target whatever the request asked for: the dialog's checkbox must show the same
		// possibility whatever it is set to now, so a user can always turn it back.
		keepPossible, keepBlockedReason := false, ""
		if canKeepCapability {
			var keep bool
			keep, keepBlockedReason, err = tx.switchKeepDecision(agentID, tool, variant, machineID, "", launcherID, model, false)
			if err != nil {
				return err
			}
			keepPossible = keep
		} else {
			keepBlockedReason = "the machine's supervisor cannot resume a session under another model"
		}
		out.KeepPossible = keepPossible
		out.KeepBlockedReason = keepBlockedReason
		switch sessionPlan {
		case "fresh":
			out.SessionPlan = "fresh"
		case "", "keep":
			if keepPossible {
				out.SessionPlan = "keep"
			} else {
				out.SessionPlan = "fresh"
				out.SessionPlanReason = keepBlockedReason
			}
		}
		return nil
	})
	return out, err
}
