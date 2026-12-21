package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/quota"
	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

func (s *Server) inbox(w http.ResponseWriter, r *http.Request) {
	items, err := s.Store.InboxForUser(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	// A superseded ask is out of the Inbox (its list and its badge count drop it) but not over: its answer controls stay in the chat, so its
	// row rides along here and the Inbox view leaves it out on its state.
	superseded, err := s.Store.SupersededAsksForUser(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	items = append(items, superseded...)
	if s.usageAlerts != nil {
		admin, err := s.Store.IsGlobalAdmin(r.Context(), userID(r))
		if err != nil {
			fail(w, err)
			return
		}
		if admin {
			for _, alert := range s.usageAlerts.OpenAlerts() {
				if s.strongerUsageGuard(r, alert) {
					continue
				}
				question := usageAlertQuestion(alert)
				items = append(items, store.InboxEntry{ID: alert.ID, Kind: "usage_alert", Question: question, State: "open",
					Provider: alert.Provider, Profile: alert.Profile, Window: alert.Window, Options: []string{}, CreatedAt: alert.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")})
			}
			// A window reset is good news, not a task: it rides along as a
			// `notice` row the browser shows once as a toast, and the Inbox
			// (its list and its count) leaves it out on its state.
			for _, notice := range s.usageAlerts.Notices() {
				items = append(items, store.InboxEntry{ID: notice.ID, Kind: "usage_notice", Question: usageAlertQuestion(notice), State: "notice",
					Provider: notice.Provider, Profile: notice.Profile, Window: notice.Window, Options: []string{}, CreatedAt: notice.CreatedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")})
			}
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].CreatedAt < items[j].CreatedAt || items[i].CreatedAt == items[j].CreatedAt && items[i].ID < items[j].ID
	})
	writeJSON(w, http.StatusOK, items)
}

// usageAlertQuestion renders one Inbox line per alert tier. The threshold
// tiers keep the shape the remaining-quota alerts always had; the opt-in
// alert tiers describe the episode, the reset or the expiry instead.
func usageAlertQuestion(alert usages.UsageAlert) string {
	who := providers.ProviderLabel(alert.Provider) + " · " + alert.Profile
	reset := "reset time unavailable"
	if alert.ResetAt != nil {
		reset = "resets " + alert.ResetAt.UTC().Format("2 Jan 2006 15:04 MST")
	}
	switch alert.Tier {
	case "pace":
		eta := ""
		if alert.ResetAt != nil {
			eta = " before its " + alert.ResetAt.UTC().Format("2 Jan 2006 15:04 MST") + " reset"
		}
		return fmt.Sprintf("%s · %s: projected to run out%s; %s remaining.", who, alert.Window, eta, quota.PercentText(alert.Remaining))
	case "reset":
		return fmt.Sprintf("%s · %s: the window reset; a fresh allowance is available.", who, alert.Window)
	case "expiry", "expiring", "expired":
		expires := "no expiry reported"
		if alert.ExpiresAt != nil {
			expires = alert.ExpiresAt.UTC().Format("2 Jan 2006 15:04 MST")
		}
		tool := alert.Provider
		if tool == "claude-code" {
			tool = "claude"
		}
		if alert.Tier == "expired" {
			return fmt.Sprintf("%s: the access token has expired. Run %s to renew it.", who, tool)
		}
		return fmt.Sprintf("%s: the access token expires %s. Run %s to renew it.", who, expires, tool)
	case "login_rejected":
		// Hint is a full sentence naming the CLI (codex login, claude /login)
		// or the provider's own redacted fix; an older record without one
		// still reads complete. FirstSeen and the credential's hash tail say
		// when the login stopped working and which login it was — not the
		// time the item was raised, which can be later.
		text := ""
		if alert.Hint == "" {
			text = fmt.Sprintf("%s: login rejected: log in again.", who)
		} else {
			text = fmt.Sprintf("%s: login rejected: log in again. %s", who, alert.Hint)
		}
		if alert.FirstSeen != nil && !alert.FirstSeen.IsZero() {
			text += fmt.Sprintf(" First rejected at %s", alert.FirstSeen.UTC().Format("2 Jan 2006 15:04 MST"))
			if alert.TokenTail != "" {
				text += fmt.Sprintf(" (token hash tail %s)", alert.TokenTail)
			}
			text += "."
		}
		return text
	default:
		return fmt.Sprintf("%s · %s: %s remaining; %s.", who, alert.Window, quota.PercentText(alert.Remaining), reset)
	}
}

// strongerUsageGuard says whether an active limit guard hides this alert: it
// takes over a tool's quota, so its threshold and pace notices stay hidden
// while it holds. The reset notice and the expiry alert describe facts, not
// quota pressure, and are never hidden.
func (s *Server) strongerUsageGuard(r *http.Request, alert usages.UsageAlert) bool {
	if alert.Tier != "warning" && alert.Tier != "critical" && alert.Tier != "pace" {
		return false
	}
	guard := s.limitGuard()
	if guard == nil {
		return false
	}
	tool := alert.Provider
	if tool == "claude-code" {
		tool = "claude"
	}
	if tool != "claude" && tool != "codex" {
		return false
	}
	view, err := guard.View(r.Context(), tool)
	return err == nil && view.Held
}

type agentWithdrawAskRequest struct {
	Reason string `json:"reason"`
}

// agentWithdrawBody is the body of POST /api/agent/inbox/withdraw: the card
// message's number (the item-id form is the {item} route) plus the reason.
type agentWithdrawBody struct {
	No     int64  `json:"no"`
	Reason string `json:"reason"`
}

func (s *Server) agentToolWithdrawAsk(w http.ResponseWriter, r *http.Request) {
	var req agentWithdrawAskRequest
	if !readJSON(w, r, &req) {
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	s.withdrawAsk(w, r.Context(), r.PathValue("item"), 0, req.Reason, agentToolCaller(r).ID, key)
}

// POST /api/agent/inbox/withdraw: the same withdrawal addressed by the card
// message's number instead of the inbox item id, so an agent can close its own
// card from the message number it sees in its room and snapshot.
func (s *Server) agentToolWithdrawAskByNo(w http.ResponseWriter, r *http.Request) {
	var req agentWithdrawBody
	if !readJSON(w, r, &req) {
		return
	}
	if req.No < 1 {
		apiError(w, 400, "invalid_request", "no must be a positive message number")
		return
	}
	key, ok := toolRequestKey(w, r)
	if !ok {
		return
	}
	s.withdrawAsk(w, r.Context(), "", req.No, req.Reason, agentToolCaller(r).ID, key)
}

func (s *Server) withdrawAsk(w http.ResponseWriter, ctx context.Context, itemID string, no int64, reason, agentID, idempotencyKey string) {
	var err error
	if itemID != "" {
		_, err = s.Store.WithdrawAgentAskKeyed(ctx, itemID, agentID, reason, idempotencyKey)
	} else {
		_, err = s.Store.WithdrawAgentAskByNoKeyed(ctx, no, agentID, reason, idempotencyKey)
	}
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, sql.ErrNoRows):
		apiError(w, 404, "not_found", "ask does not exist")
	case errors.Is(err, store.ErrInvalidAskReason):
		apiError(w, 400, "invalid_request", err.Error())
	case errors.Is(err, store.ErrAmbiguousNo):
		apiError(w, 400, "ambiguous_no", "message number matches more than one open item")
	case errors.Is(err, store.ErrConflict):
		apiError(w, 409, "conflict", "request key reused with a different request")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", "only the author agent may withdraw its own ask or attention card")
	case errors.Is(err, store.ErrAlreadyResolved):
		apiError(w, 409, "already_resolved", "ask is already answered or resolved")
	case errors.Is(err, store.ErrAlreadySuperseded):
		apiError(w, 409, "already_superseded", "ask is already superseded")
	case errors.Is(err, store.ErrAlreadyWithdrawn):
		apiError(w, 409, "already_withdrawn", "ask is already withdrawn")
	default:
		fail(w, err)
	}
}

func (s *Server) dismissInboxItem(w http.ResponseWriter, r *http.Request) {
	if s.usageAlerts != nil && strings.HasPrefix(r.PathValue("item"), "usage_alert_") {
		admin, err := s.Store.IsGlobalAdmin(r.Context(), userID(r))
		if err != nil {
			fail(w, err)
			return
		}
		if !admin {
			apiError(w, 403, "forbidden", "cannot dismiss this alert")
			return
		}
		if err := s.usageAlerts.Dismiss(r.PathValue("item")); err != nil {
			if errors.Is(err, usages.ErrAlertNotFound) {
				apiError(w, 404, "not_found", "usage alert does not exist")
			} else {
				fail(w, err)
			}
			return
		}
		s.usageAlertRevision.Add(1)
		s.nudgeUsageWatchers()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	var req struct {
		Rev int `json:"rev"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Rev < 0 {
		apiError(w, 400, "invalid_request", "invalid revision")
		return
	}
	err := s.Store.DismissInboxItem(r.Context(), r.PathValue("item"), userID(r), req.Rev)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, sql.ErrNoRows):
		apiError(w, 404, "not_found", "inbox item does not exist")
	case errors.Is(err, store.ErrForbidden):
		apiError(w, 403, "forbidden", "cannot dismiss this item")
	case errors.Is(err, store.ErrStaleInboxRev):
		apiError(w, 409, "stale_rev", "inbox item changed")
	case errors.Is(err, store.ErrAlreadyResolved), errors.Is(err, store.ErrAlreadyWithdrawn):
		apiError(w, 409, "already_resolved", "inbox item is no longer open")
	default:
		fail(w, err)
	}
}

func (s *Server) decideRecovery(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Choice string `json:"choice"`
		Rev    int    `json:"rev"`
		// KeepAgents are the agents of a pool_change item to leave on their current model even when the choice is respawn.
		KeepAgents []string `json:"keep_agents"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Rev < 0 || req.Choice != "resume" && req.Choice != "retry" && req.Choice != "abandon" && req.Choice != "abandon_stop" && req.Choice != "continue" && req.Choice != "override" && req.Choice != "restart" && req.Choice != "approve" && req.Choice != "deny" && req.Choice != "respawn" && req.Choice != "keep" {
		apiError(w, 400, "invalid_request", "invalid recovery choice or revision")
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if key == "" || len(key) > 128 {
		apiError(w, 400, "invalid_request", "Idempotency-Key required")
		return
	}
	// The person's right to answer the item is checked before anything about it is read: the kind, the existence, the
	// state and revision, and (for a boundary item) the worktree lock its approval would take, are none of an
	// unauthorized caller's to learn. A member of the item's project keeps the member's forbidden; anyone else gets the
	// same answer a missing item gets, so existence is not probeable from outside.
	if err := s.Store.AuthorizeInboxDecision(r.Context(), r.PathValue("item"), userID(r)); err != nil {
		fail(w, err)
		return
	}
	kind, err := s.Store.InboxKind(r.Context(), r.PathValue("item"))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			apiError(w, 404, "not_found", "inbox item does not exist")
		} else {
			fail(w, err)
		}
		return
	}
	var decision store.RecoveryDecision
	var reused bool
	// An approval can ask about a shared agent note (approve it, or decline and delete it) instead of about a boundary.
	noteID, err := s.Store.NoteApprovalID(r.Context(), r.PathValue("item"))
	if err != nil {
		fail(w, err)
		return
	}
	boundary := false
	if noteID == "" {
		if boundary, err = s.Store.IsBoundaryInbox(r.Context(), r.PathValue("item")); err != nil {
			fail(w, err)
			return
		}
	}
	if noteID != "" {
		decision = store.RecoveryDecision{ItemID: r.PathValue("item"), Choice: req.Choice, Rev: req.Rev + 1}
		err = s.Store.DecideNoteApproval(r.Context(), r.PathValue("item"), userID(r), req.Choice, int64(req.Rev))
	} else if boundary {
		// An approval starts the agent, which may work in a worktree of its own: it holds that worktree's lock, as any start does, so a removal
		// cannot take the folder between its check and this start.
		agentID, idErr := s.Store.BoundaryAgentID(r.Context(), r.PathValue("item"))
		if idErr != nil {
			fail(w, idErr)
			return
		}
		defer s.lockOwnWorktree(r.Context(), agentID)()
		decision, reused, err = s.Store.DecideBoundary(r.Context(), r.PathValue("item"), userID(r), key, req.Choice, req.Rev)
	} else if kind == "pool_change" {
		decision, reused, err = s.Store.DecidePoolChange(r.Context(), r.PathValue("item"), userID(r), key, req.Choice, req.Rev, req.KeepAgents)
		if err == nil && !reused {
			s.wakeDispatch()
		}
	} else if kind == "usage_limit" {
		decision, reused, err = s.Store.DecideUsageLimit(r.Context(), r.PathValue("item"), userID(r), key, req.Choice, req.Rev)
	} else if kind == "usage_info" {
		decision, reused, err = s.Store.DecideProviderLimit(r.Context(), r.PathValue("item"), userID(r), key, req.Choice, req.Rev)
	} else {
		decision, reused, err = s.Store.DecideRecovery(r.Context(), r.PathValue("item"), userID(r), key, req.Choice, req.Rev)
	}
	if err != nil {
		switch {
		case errors.Is(err, store.ErrForbidden):
			apiError(w, 403, "forbidden", "owner or operator required (a pool change: the project owner or an admin)")
		case errors.Is(err, store.ErrConflict):
			apiError(w, 409, "conflict", "request key reused with different decision")
		case errors.Is(err, store.ErrAlreadyResolved):
			apiError(w, 409, "already_resolved", "inbox item is resolved")
		case errors.Is(err, store.ErrAlreadyWithdrawn):
			apiError(w, 409, "already_withdrawn", "inbox item is withdrawn")
		case errors.Is(err, store.ErrStaleInboxRev):
			apiError(w, 409, "stale_rev", "inbox item or recovery evidence changed")
		case errors.Is(err, store.ErrStaleRev):
			knowledgeError(w, err)
		case errors.Is(err, store.ErrChoiceNotOffered):
			apiError(w, 400, "invalid_choice", "this item does not offer that choice")
		case errors.Is(err, store.ErrKnowledgeLimit):
			knowledgeError(w, err)
		case errors.Is(err, sql.ErrNoRows):
			apiError(w, 404, "not_found", "inbox item or memory record no longer exists")
		case errors.Is(err, store.ErrInvalidTransition):
			apiError(w, 409, "invalid_transition", recoveryRefusalText(err))
		case errors.Is(err, store.ErrNoPausedAgents):
			apiError(w, 409, "no_paused_agents", "this account card has no paused agents in its project anymore; the account's other paused agents have their own card")
		case errors.Is(err, store.ErrProjectArchived):
			apiError(w, 409, "project_archived", "this project is archived: only Abandon is possible, and it ends with the agent stopped; reopen the project to continue")
		case errors.Is(err, store.ErrResumeWorktreeGone):
			apiError(w, 409, "worktree_gone", worktreeGoneMessage)
		default:
			fail(w, err)
		}
		return
	}
	status := 201
	if reused {
		status = 200
	}
	// An Abandon in an archived project stops the agent; its machine is told as an archive tells it.
	if decision.StoppedAgent != nil && !reused {
		s.sendRoomControls(r.Context(), []store.AgentCard{*decision.StoppedAgent})
	}
	if boundary && !reused {
		agentID, lookupErr := s.Store.BoundaryAgentID(r.Context(), r.PathValue("item"))
		if lookupErr == nil {
			if card, cardErr := s.Store.AgentCardByID(r.Context(), agentID); cardErr == nil {
				_ = s.sendMachineControl(card.MachineID, protocol.Frame{V: protocol.Version, Type: protocol.Control, AgentID: agentID, Generation: card.Generation,
					DesiredRev: card.DesiredRev, DesiredState: card.Desired})
				// The remote-machines guard applies to the spawn a boundary approval would send, like the agent-control route.
				if machine, machineErr := s.machineForDispatchAllowed(card.MachineID); machineErr == nil {
					if pending, ready, spawnErr := s.Store.PendingSpawnByID(r.Context(), agentID); spawnErr == nil && ready {
						_ = s.sendPendingSpawn(r.Context(), machine, pending)
					}
				}
			}
		}
	}
	writeJSON(w, status, decision)
}
