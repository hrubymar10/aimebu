package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
)

var resetTimestamp = regexp.MustCompile(`(?i)(?:resets?|reset_at|resets_at|retry|try again)[^0-9]{0,30}(\d{4}-\d{2}-\d{2}[Tt ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[Zz]|[+-]\d{2}:\d{2}))`)
var resetDelay = regexp.MustCompile(`(?i)\b(?:resets?|retry|try again)\s+in\s+(\d+)\s*(minutes?|hours?)\b`)
var resetClockUTC = regexp.MustCompile(`(?i)\bresets?(?:\s+at)?\s+(\d{1,2})(?::(\d{2}))?\s*(am|pm)\s*\(?UTC\)?`)

// A quick repeat after an automatic retry usually means the new account or
// model cannot run the request either. Stop before dispatch can loop forever.
const providerLimitAutoRetryGuard = 3 * time.Minute

func providerLimitWindow(resetAt string) string {
	if resetAt == "" {
		return "unknown"
	}
	return resetAt
}

// A provider limit is a known launcher failure only when the provider's own
// wording appears in its process evidence. A generic HTTP 429 or a user
// message mentioning a limit cannot bypass ordinary recovery.
func providerLimitEvidence(tool, stderr, errorEvent string, now time.Time) (string, bool) {
	if tool != "codex" && tool != "claude" && tool != "pi" && tool != "opencode" && tool != "vibe" {
		return "", false
	}
	evidence := stderr + "\n" + errorEvent
	providerWording := tool == "pi" || tool == "opencode" || tool == "vibe"
	if providerWording {
		// Only the provider error the harness reported counts: its stderr is
		// launcher noise, and a plain rate limit is transient, not a cap that
		// gates the agent until a reset.
		evidence = errorEvent
	}
	lower := strings.ToLower(evidence)
	if tool == "codex" && !strings.Contains(lower, "usage limit") && !strings.Contains(lower, "usage_limit_reached") ||
		tool == "claude" && (!strings.Contains(lower, "limit reached") && !strings.Contains(lower, "usage_limit_reached") || strings.Contains(lower, "rate limit reached")) ||
		providerWording && !providerCapWording(lower) {
		return "", false
	}
	for _, match := range resetTimestamp.FindAllStringSubmatch(evidence, -1) {
		value := match[1]
		value = strings.Replace(value, " ", "T", 1)
		value = strings.Replace(value, "t", "T", 1)
		if strings.HasSuffix(value, "z") {
			value = strings.TrimSuffix(value, "z") + "Z"
		}
		if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
			return parsed.UTC().Format("2006-01-02T15:04:05.000000000Z"), true
		}
	}
	if match := resetDelay.FindStringSubmatch(evidence); match != nil {
		count, _ := strconv.Atoi(match[1])
		var delay time.Duration
		hours := strings.HasPrefix(strings.ToLower(match[2]), "hour")
		if count > 0 && (hours && count <= 24 || !hours && count <= 24*60) {
			if hours {
				delay = time.Duration(count) * time.Hour
			} else {
				delay = time.Duration(count) * time.Minute
			}
			if delay <= 24*time.Hour {
				return now.Add(delay).UTC().Format("2006-01-02T15:04:05.000000000Z"), true
			}
		}
	}
	if !strings.Contains(lower, "weekly") && !strings.Contains(lower, "monthly") {
		if match := resetClockUTC.FindStringSubmatch(evidence); match != nil {
			hour, _ := strconv.Atoi(match[1])
			minute, _ := strconv.Atoi(match[2])
			if hour >= 1 && hour <= 12 && minute < 60 {
				if strings.EqualFold(match[3], "pm") {
					hour = hour%12 + 12
				} else {
					hour %= 12
				}
				utc := now.UTC()
				reset := time.Date(utc.Year(), utc.Month(), utc.Day(), hour, minute, 0, 0, time.UTC)
				if !reset.After(utc) {
					reset = reset.AddDate(0, 0, 1)
				}
				return reset.Format(timestampLayout), true
			}
		}
	}
	return "", true
}

// ProviderLimitEvidence classifies process evidence as the provider's usage
// limit, exactly as the store classifies a failed turn's (providerLimitEvidence):
// it is the one copy of those rules, so the eval runner marks a case failure
// the same failure the store holds a turn for. It returns the reset time the
// provider reported (empty when it did not) and whether the evidence is a
// provider limit at all.
func ProviderLimitEvidence(tool, stderr, errorEvent string, now time.Time) (string, bool) {
	return providerLimitEvidence(tool, stderr, errorEvent, now)
}

// providerCapWording recognises the wording providers behind Pi, OpenCode and Vibe
// use for a plan or quota cap, the same kind the harness itself refuses to
// retry. A bare "rate limit" or HTTP 429 is deliberately not enough.
func providerCapWording(lower string) bool {
	if strings.Contains(lower, "rate limit") || strings.Contains(lower, "rate_limit") {
		return false
	}
	for _, phrase := range []string{"usage limit", "usage_limit", "weekly limit", "hourly limit", "monthly limit", "daily limit"} {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return false
}

// uncachedTokensLimitCode is the provider's refusal code for a prompt that would re-read too many uncached tokens within its window
// (an HTTP 429 whose message carries the code). The advice it gives is to compact the session or start a fresh one, so it is its own
// kind of refusal, neither a usage cap that gates the agent nor an ordinary failure.
const uncachedTokensLimitCode = "uncached_tokens_limit"

// uncachedLimitWindow is how long the provider remembers a key's uncached-token reads. A second refusal of the same agent within
// the window means the session was not shrunk enough to matter: it is recorded as a provider limit that resets when the window
// ends (a 15-minute cool-down that lifts on its own), while the first refusal of the window compacts or restarts the session.
const uncachedLimitWindow = 15 * time.Minute

// uncachedTokensLimitRefusal says whether a turn's exit evidence is the provider's uncached-tokens refusal. Only Pi and OpenCode
// carry the provider's own error in their exit evidence (internal/adapter/pi/pi.go and internal/adapter/opencode/opencode.go put
// it in ExitInfo.ErrorEvent), and only that error counts: their stderr is launcher noise, the same rule providerLimitEvidence
// applies to the cap wording. A refusal the classifier does not know takes the ordinary recovery path.
func uncachedTokensLimitRefusal(tool, errorEvent string) bool {
	if tool != "pi" && tool != "opencode" {
		return false
	}
	return strings.Contains(errorEvent, uncachedTokensLimitCode)
}

// loginGone says a provider limit met on login no longer concerns the agent: a switch has installed another login of the tool on the host since
// (live names the one installed now). A limit with no login recorded, or with no live login known, is never gone this way.
func loginGone(login string, live func() string) bool {
	if login == "" || live == nil {
		return false
	}
	current := live()
	return current != "" && current != login
}

// recordProviderLimit pauses the agent's new turns after its turn met the provider's usage limit, until resetAt (or until a switch, Retry now or a
// stop lifts it). The limit is recorded against the login the turn was admitted on (turn.login). When a switch has installed another login since
// (live answers the login live now), the limit is the old login's and does not pause the agent: its notes go back to the queue for the new login,
// and no limit, notice or event is recorded.
func (tx *Tx) recordProviderLimit(turnID, agentID, projectID, roomID, tool, resetAt string, live func() string) error {
	var login string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COALESCE(login,'') FROM turn WHERE id=?`, turnID).Scan(&login); err != nil {
		return err
	}
	var retriedAt string
	var repeat bool
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT retried_at, retry_turn_id=? OR (tool=? AND login=? AND window_key=?)
		FROM provider_limit_auto_retry WHERE agent_id=? AND retried_at IS NOT NULL`, turnID, tool, login, providerLimitWindow(resetAt), agentID).
		Scan(&retriedAt, &repeat)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if err := tx.requeueTurnNotes(turnID, agentID, "failed"); err != nil {
		return err
	}
	if repeat {
		if _, err := tx.Exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, agentID); err != nil {
			return err
		}
		reason := "provider_limit_repeat"
		if retriedAt >= time.Now().Add(-providerLimitAutoRetryGuard).UTC().Format(timestampLayout) {
			reason = "provider_limit_repeat_quick"
		}
		return tx.ensureRecoveryItem(turnID, reason)
	}
	if loginGone(login, live) {
		return nil
	}
	if _, err := tx.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool,login) VALUES (?,?,?,?,?,?)
		ON CONFLICT(agent_id) DO UPDATE SET turn_id=excluded.turn_id,detected_at=excluded.detected_at,
		reset_at=excluded.reset_at,tool=excluded.tool,login=excluded.login`, agentID, turnID, timestamp(), nullable(resetAt), tool, nullable(login)); err != nil {
		return err
	}
	var machineID string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT machine_id FROM agent WHERE id=?`, agentID).Scan(&machineID); err != nil {
		return err
	}
	if err := tx.syncProviderLimitNotice(machineID, tool, login, projectID, roomID, turnID, agentID); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "provider_limit_detected", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
		PayloadJSON: payloadJSON(map[string]string{"reset_at": resetAt})})
	return err
}

// providerLimitNoticeWindow is the notice's window_key: one open usage_info
// card per account (a machine's agents of a tool on one login), whatever reset
// time each paused agent met — every agent's own cool-down used to open its
// own card, keyed by the exact reset timestamp (the per-window key the old
// syncProviderLimitNotice matched on). Rows still carrying a reset timestamp
// as their window_key are cards an older schema left open; the next sync
// folds them into the account card.
const providerLimitNoticeWindow = "account"

// foldProviderLimitNotices reduces the account's notice rows to at most one,
// the account card. A card an older schema left open (its window_key is the
// exact reset time it was keyed by) is adopted as the account card when none
// exists yet, or resolved and dropped when one does, so no old card stays open
// forever beside the new one.
func (tx *Tx) foldProviderLimitNotices(machineID, tool, login, projectID, roomID string) error {
	type noticeRow struct{ itemID, window, state string }
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT pn.inbox_item_id,pn.window_key,i.state
		FROM provider_limit_notice pn JOIN inbox_item i ON i.id=pn.inbox_item_id
		WHERE pn.machine_id=? AND pn.tool=? AND pn.login=? ORDER BY pn.window_key`, machineID, tool, login)
	if err != nil {
		return err
	}
	notices := []noticeRow{}
	for rows.Next() {
		var n noticeRow
		if err := rows.Scan(&n.itemID, &n.window, &n.state); err != nil {
			rows.Close()
			return err
		}
		notices = append(notices, n)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	account := -1
	for i, n := range notices {
		if n.window == providerLimitNoticeWindow {
			account = i
			break
		}
	}
	if account < 0 && len(notices) > 0 {
		// Adopt the newest legacy card (ISO timestamps order lexicographically;
		// "unknown" sorts after them, so prefer a real timestamp when there is one).
		account = len(notices) - 1
		for i := len(notices) - 1; i >= 0; i-- {
			if notices[i].window != "unknown" {
				account = i
				break
			}
		}
		if _, err := tx.Exec(`UPDATE provider_limit_notice SET window_key=? WHERE machine_id=? AND tool=? AND login=? AND window_key=? AND inbox_item_id=?`,
			providerLimitNoticeWindow, machineID, tool, login, notices[account].window, notices[account].itemID); err != nil {
			return err
		}
	}
	for i, n := range notices {
		if i == account {
			continue
		}
		if n.state == "open" {
			if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_at=? WHERE id=?`, timestamp(), n.itemID); err != nil {
				return err
			}
			if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID,
				PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": n.itemID})}); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`DELETE FROM provider_limit_notice WHERE machine_id=? AND tool=? AND login=? AND window_key=? AND inbox_item_id=?`,
			machineID, tool, login, n.window, n.itemID); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) syncProviderLimitNotice(machineID, tool, login, projectID, roomID, turnID, agentID string) error {
	if err := tx.foldProviderLimitNotices(machineID, tool, login, projectID, roomID); err != nil {
		return err
	}
	var count int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM provider_limit p JOIN agent a ON a.id=p.agent_id
		WHERE a.machine_id=? AND p.tool=? AND COALESCE(p.login,'')=?`,
		machineID, tool, login).Scan(&count); err != nil {
		return err
	}
	var reset sql.NullString
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT MAX(p.reset_at) FROM provider_limit p JOIN agent a ON a.id=p.agent_id
		WHERE a.machine_id=? AND p.tool=? AND COALESCE(p.login,'')=? AND p.reset_at IS NOT NULL AND p.reset_at<>''`,
		machineID, tool, login).Scan(&reset); err != nil {
		return err
	}
	windowKey := providerLimitNoticeWindow
	var itemID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT inbox_item_id FROM provider_limit_notice
		WHERE machine_id=? AND tool=? AND login=? AND window_key=?`, machineID, tool, login, windowKey).Scan(&itemID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if count == 0 {
		if itemID == "" {
			return nil
		}
		if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_at=? WHERE id=? AND state='open'`, timestamp(), itemID); err != nil {
			return err
		}
		if _, err := tx.Exec(`DELETE FROM provider_limit_notice WHERE inbox_item_id=?`, itemID); err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID})})
		return err
	}
	account := login
	if account == "" {
		account = tool
	}
	resetAt := reset.String
	agents := "agents"
	it := "they continue on their own"
	if count == 1 {
		agents = "agent"
		it = "it continues on its own"
	}
	// The text itself carries no clock time: the reset time rides in the
	// payload (ResetAt, ISO UTC) and the client renders it in the viewer's
	// local time. The sentence still says the limit lifts on its own and the
	// paused turns continue — the native apps, which show only the text, read
	// the continuation here; no "by hand" advice.
	message := fmt.Sprintf("account %s: %d %s paused by the provider limit; %s", account, count, agents, it)
	if resetAt != "" {
		message += " when it lifts."
	} else {
		message += " once fresh usage shows headroom."
	}
	options, err := json.Marshal(inboxAsk{Text: message, Options: []string{"Retry now", "Abandon"},
		Account: account, AgentsPaused: count, ResetAt: resetAt})
	if err != nil {
		return err
	}
	if itemID == "" {
		itemID, err = newID("inb")
		if err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
			VALUES (?,?,?,?,?,'system','provider_limit','usage_info',?,?)`, itemID, projectID, roomID, turnID, agentID, string(options), timestamp()); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO provider_limit_notice(machine_id,tool,login,window_key,inbox_item_id) VALUES (?,?,?,?,?)`,
			machineID, tool, login, windowKey, itemID); err != nil {
			return err
		}
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID, "kind": "usage_info"})})
		return err
	}
	// One card per account lives in one project's room. A decide is scoped to the card's project (DecideProviderLimit), so after
	// it the card can sit in a project with no paused agents left while the account's other agents still wait in another project:
	// re-bind the card to a project that still has paused agents (the deciding project first, then the lowest project id), so
	// every project with paused agents can act, and the count==0 branch above closes it when none are left.
	var boundProject string
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id FROM inbox_item WHERE id=?`, itemID).Scan(&boundProject); err != nil {
		return err
	}
	var pausedInBound int
	if err := tx.tx.QueryRowContext(tx.ctx, `SELECT COUNT(*) FROM provider_limit p JOIN agent a ON a.id=p.agent_id
		WHERE a.machine_id=? AND p.tool=? AND COALESCE(p.login,'')=? AND a.project_id=?`,
		machineID, tool, login, boundProject).Scan(&pausedInBound); err != nil {
		return err
	}
	if pausedInBound == 0 {
		var newProject, newRoom, newAgent string
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,p.agent_id FROM provider_limit p JOIN agent a ON a.id=p.agent_id
			JOIN turn t ON t.id=p.turn_id
			WHERE a.machine_id=? AND p.tool=? AND COALESCE(p.login,'')=?
			ORDER BY (a.project_id=?) DESC,a.project_id,p.agent_id LIMIT 1`,
			machineID, tool, login, projectID).Scan(&newProject, &newRoom, &newAgent)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil {
			if _, err := tx.Exec(`UPDATE inbox_item SET project_id=?,room_id=?,agent_id=?,options_json=?,rev=rev+1 WHERE id=? AND state='open'`,
				newProject, newRoom, newAgent, string(options), itemID); err != nil {
				return err
			}
			// The update event carries the card's new home, so the project that now holds the card sees it move in.
			_, err = tx.AppendEvent(Event{Kind: "inbox_item_updated", ProjectID: newProject, RoomID: newRoom, AgentID: newAgent, TurnID: turnID,
				PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID})})
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE inbox_item SET options_json=?,rev=rev+1 WHERE id=? AND state='open'`, string(options), itemID); err != nil {
		return err
	}
	_, err = tx.AppendEvent(Event{Kind: "inbox_item_updated", ProjectID: projectID, RoomID: roomID, AgentID: agentID, TurnID: turnID,
		PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": itemID})})
	return err
}

// clearProviderLimitAuto remembers the released window until the next turn
// actually takes its queued notes. That turn is the single automatic retry.
func (tx *Tx) clearProviderLimitAuto(agentID string) error {
	var sourceTurn, machineID, tool, login string
	var resetAt sql.NullString
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT p.turn_id,a.machine_id,p.tool,COALESCE(p.login,''),p.reset_at
		FROM provider_limit p JOIN agent a ON a.id=p.agent_id WHERE p.agent_id=?`, agentID).
		Scan(&sourceTurn, &machineID, &tool, &login, &resetAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO provider_limit_auto_retry(agent_id,source_turn_id,machine_id,tool,login,window_key,released_at)
		VALUES (?,?,?,?,?,?,?) ON CONFLICT(agent_id) DO UPDATE SET source_turn_id=excluded.source_turn_id,
		retry_turn_id=NULL,machine_id=excluded.machine_id,tool=excluded.tool,login=excluded.login,
		window_key=excluded.window_key,released_at=excluded.released_at,retried_at=NULL`,
		agentID, sourceTurn, machineID, tool, login, providerLimitWindow(resetAt.String), timestamp()); err != nil {
		return err
	}
	return tx.clearProviderLimit(agentID)
}

func (tx *Tx) clearProviderLimit(agentID string) error {
	var projectID, roomID, machineID, tool, login, turnID string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT a.project_id,t.room_id,a.machine_id,p.tool,COALESCE(p.login,''),p.turn_id FROM provider_limit p
		JOIN agent a ON a.id=p.agent_id JOIN turn t ON t.id=p.turn_id WHERE a.id=?`, agentID).
		Scan(&projectID, &roomID, &machineID, &tool, &login, &turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM provider_limit WHERE agent_id=?`, agentID); err != nil {
		return err
	}
	// One card per account: the sync folds any card an older schema left open,
	// updates the account card in place, and resolves it when this was the last
	// agent of the account.
	if err := tx.syncProviderLimitNotice(machineID, tool, login, projectID, roomID, turnID, agentID); err != nil {
		return err
	}
	// Legacy per-agent notices can exist after an upgrade or in old fixtures.
	rows, err := tx.tx.QueryContext(tx.ctx, `SELECT i.id FROM inbox_item i LEFT JOIN provider_limit_notice pn ON pn.inbox_item_id=i.id
		WHERE i.agent_id=? AND i.kind='usage_info' AND i.requester_kind='system' AND i.requester_id='provider_limit'
		AND i.state='open' AND pn.inbox_item_id IS NULL`, agentID)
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
		if _, err := tx.Exec(`UPDATE inbox_item SET state='resolved',rev=rev+1,resolved_at=? WHERE id=?`, timestamp(), id); err != nil {
			return err
		}
		if _, err := tx.AppendEvent(Event{Kind: "inbox_item_resolved", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": id})}); err != nil {
			return err
		}
	}
	_, err = tx.AppendEvent(Event{Kind: "provider_limit_cleared", ProjectID: projectID, RoomID: roomID, AgentID: agentID,
		PayloadJSON: payloadJSON(map[string]string{"agent_id": agentID})})
	return err
}

// providerLimitBlocked says the agent's provider limit holds its new turns. A limit that no longer applies is lifted here: its reset time has come,
// the agent's tool changed, or the login it was met on is no longer the one live (live, see loginGone).
func (tx *Tx) providerLimitBlocked(agentID, tool string, live func() string, headroom func(string, string, string, string) bool) (bool, error) {
	var resetAt sql.NullString
	var limitedTool, login, detectedAt string
	err := tx.tx.QueryRowContext(tx.ctx, `SELECT reset_at,tool,COALESCE(login,''),detected_at FROM provider_limit WHERE agent_id=?`, agentID).Scan(&resetAt, &limitedTool, &login, &detectedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if limitedTool != tool || loginGone(login, live) || headroom != nil && headroom(tool, login, detectedAt, resetAt.String) {
		return false, tx.clearProviderLimitAuto(agentID)
	}
	return true, nil
}

// AdvanceProviderLimits resolves expired limits even when an agent has no
// queued notes. The dispatcher calls this at a coarse cadence.
func (s *Store) AdvanceProviderLimits(ctx context.Context) error {
	return s.Tx(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT p.agent_id,p.tool<>a.tool,p.tool,COALESCE(p.login,''),p.detected_at,COALESCE(p.reset_at,'')
			FROM provider_limit p JOIN agent a ON a.id=p.agent_id ORDER BY p.agent_id`)
		if err != nil {
			return err
		}
		ids := []string{}
		for rows.Next() {
			var id, tool, login, detectedAt, resetAt string
			var changed bool
			if err := rows.Scan(&id, &changed, &tool, &login, &detectedAt, &resetAt); err != nil {
				rows.Close()
				return err
			}
			if changed || loginGone(login, func() string { return s.HostLogin(tool) }) ||
				s.ProviderLimitHeadroom(tool, login, detectedAt, resetAt) {
				ids = append(ids, id)
			}
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := tx.clearProviderLimitAuto(id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) DecideProviderLimit(ctx context.Context, itemID, actorID, key, choice string, rev int) (RecoveryDecision, bool, error) {
	if choice != "retry" && choice != "abandon" {
		return RecoveryDecision{}, false, ErrInvalidTransition
	}
	digest := sha256.Sum256([]byte(itemID + "\x00" + choice + "\x00" + strconv.Itoa(rev)))
	result, reused, err := s.WithRequestKey(ctx, RequestKey{ActorKind: "user", ActorID: actorID,
		Kind: "recovery_decision", Key: key, Digest: hex.EncodeToString(digest[:])}, func(tx *Tx) (string, error) {
		var projectID, agentID, state, kind, requester string
		var currentRev int
		err := tx.tx.QueryRowContext(tx.ctx, `SELECT project_id,COALESCE(agent_id,''),state,kind,requester_id,rev FROM inbox_item WHERE id=?`, itemID).
			Scan(&projectID, &agentID, &state, &kind, &requester, &currentRev)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrForbidden
		}
		if err != nil {
			return "", err
		}
		if err := tx.roomLifecyclePermission(projectID, actorID); err != nil {
			return "", err
		}
		if kind != "usage_info" || requester != "provider_limit" || agentID == "" {
			return "", ErrForbidden
		}
		if currentRev != rev {
			return "", ErrStaleInboxRev
		}
		if state != "open" {
			return "", ErrAlreadyResolved
		}
		var machineID, tool, login string
		err = tx.tx.QueryRowContext(tx.ctx, `SELECT machine_id,tool,login FROM provider_limit_notice WHERE inbox_item_id=?`, itemID).
			Scan(&machineID, &tool, &login)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		ids := []string{agentID}
		hasNotice := err == nil
		if hasNotice {
			ids = nil
			// The account's agents of the card's project: another project's agent on the same machine, tool and login has its own
			// decision to make, and an abandon here must not abort its queued notes or lift its hold.
			rows, err := tx.tx.QueryContext(tx.ctx, `SELECT p.agent_id FROM provider_limit p JOIN agent a ON a.id=p.agent_id
				WHERE a.machine_id=? AND p.tool=? AND COALESCE(p.login,'')=? AND a.project_id=? ORDER BY p.agent_id`,
				machineID, tool, login, projectID)
			if err != nil {
				return "", err
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					rows.Close()
					return "", err
				}
				ids = append(ids, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil {
				return "", err
			}
			if len(ids) == 0 {
				// The card's project has no paused agents left (the sync re-binds the account card to a project that still has
				// paused agents, so a live card is not expected to sit here): a decide would be a silent no-op while the account's
				// other agents wait in another project's card. Refuse it, so a stale press is never mistaken for a decision.
				return "", ErrNoPausedAgents
			}
		}
		for _, id := range ids {
			if choice == "abandon" {
				if _, err := tx.Exec(`UPDATE note SET state='aborted' WHERE state='queued' AND id IN (
					SELECT tn.note_id FROM provider_limit p JOIN turn_note tn ON tn.turn_id=p.turn_id WHERE p.agent_id=?)`, id); err != nil {
					return "", err
				}
			}
			if err := tx.clearProviderLimit(id); err != nil {
				return "", err
			}
		}
		var decidedRev int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT rev FROM inbox_item WHERE id=?`, itemID).Scan(&decidedRev); err != nil {
			return "", err
		}
		encoded, err := json.Marshal(RecoveryDecision{ItemID: itemID, Choice: choice, Rev: decidedRev})
		return string(encoded), err
	})
	if err != nil {
		return RecoveryDecision{}, false, err
	}
	var decision RecoveryDecision
	if err := json.Unmarshal([]byte(result), &decision); err != nil {
		return RecoveryDecision{}, false, err
	}
	return decision, reused, nil
}

// ProviderLimitedAgents lists the agents on a machine whose provider limit is in force now (it has no reset time yet, or the reset time has not come):
// they get no turns, and a cache keep-alive ping would only meet the same limit.
func (s *Store) ProviderLimitedAgents(ctx context.Context, machineID string) ([]string, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT p.agent_id,p.tool,COALESCE(p.login,'') FROM provider_limit p JOIN agent a ON a.id=p.agent_id
		WHERE a.machine_id=? AND p.tool=a.tool AND (p.reset_at IS NULL OR p.reset_at>?) ORDER BY p.agent_id`, machineID, timestamp())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var id, tool, login string
		if err := rows.Scan(&id, &tool, &login); err != nil {
			return nil, err
		}
		if loginGone(login, func() string { return s.HostLogin(tool) }) {
			continue // the old login's limit: the agent goes on with the login live now
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// ToolProviderLimited says whether a provider limit is in force now for an agent of tool on the machine: a harness met the provider's usage limit on
// the login the machine's agents of that tool share. The quota switcher counts the host's active profile as exhausted while it is. Only a limit
// met on the login live now counts (one with no login recorded counts as well): a turn that ran on the previous login and met its limit after a
// switch never marks the new login limited.
func (s *Store) ToolProviderLimited(ctx context.Context, machineID, tool string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	current := s.HostLogin(tool)
	var limited bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM provider_limit p JOIN agent a ON a.id=p.agent_id
		WHERE a.machine_id=? AND a.tool=? AND p.tool=a.tool AND (p.reset_at IS NULL OR p.reset_at>?)
		AND (p.login IS NULL OR p.login='' OR ?='' OR p.login=?))`, machineID, tool, timestamp(), current, current).Scan(&limited)
	return limited, err
}

// AgentProviderLimited says whether the agent has a provider limit on record.
func (s *Store) AgentProviderLimited(ctx context.Context, agentID string) (bool, error) {
	if err := s.checkTxReentry(ctx); err != nil {
		return false, err
	}
	var limited bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM provider_limit WHERE agent_id=?)`, agentID).Scan(&limited)
	return limited, err
}

// ClearToolProviderLimits lifts the provider limits of the machine's agents of tool, after the account they share was switched: the limit belonged to the
// login that is gone, so the agents go on with the new one instead of waiting for the old one's reset. Each lift is the ordinary one (its
// provider_limit_cleared event, its open inbox notice resolved). It returns how many it lifted.
func (s *Store) ClearToolProviderLimits(ctx context.Context, machineID, tool string) (int, error) {
	cleared := 0
	err := s.Tx(ctx, func(tx *Tx) error {
		cleared = 0
		rows, err := tx.tx.QueryContext(tx.ctx, `SELECT p.agent_id FROM provider_limit p JOIN agent a ON a.id=p.agent_id
			WHERE a.machine_id=? AND a.tool=? AND p.tool=a.tool ORDER BY p.agent_id`, machineID, tool)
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
			if err := tx.clearProviderLimitAuto(id); err != nil {
				return err
			}
			cleared++
		}
		return nil
	})
	return cleared, err
}
