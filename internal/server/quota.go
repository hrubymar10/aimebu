package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/quota"
	"github.com/hrubymar10/aimebu/v2/internal/switcher"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

// StartQuotaSwitcher starts the automatic account switcher: the quota Runner over
// this server's usage snapshots, switcher, token refresher and store. It does
// nothing until the owner enables a tool, and everything it does is
// an ordinary Switcher.Switch, so lock order, the incoming refresh and the
// quiescence rule are the ones the web switch has. It needs the usage reader and
// the switcher; without them it returns nil. Calling it twice is a no-op.
func (s *Server) StartQuotaSwitcher(ctx context.Context) *quota.Runner {
	if s.Usages == nil || s.Switcher == nil || s.Store == nil {
		return nil
	}
	runner := quota.NewRunner(s.Store, quotaSource{s}, quotaActuator{s: s}, quotaEvents{s})
	if !s.quota.CompareAndSwap(nil, runner) {
		return s.quota.Load()
	}
	// The quota package imports nothing of the program, so the server gives this runner and its guard the way to report to Sentry: the reporter is
	// injected once, here, before either goroutine starts, so there is no shared global for a still-draining runner of a previous start to race on.
	runner.SetReport(reportQuota)
	guard := quota.NewGuard(s.Store, quotaSource{s}, s.Store, quotaEvents{s})
	guard.SetReport(reportQuota)
	guard.CanSwitch = runner.CanSwitch
	guard.OnHold = runner.Trigger
	guard.OnHoldChange = s.guardHoldChanged
	guard.SetLimits(func(ctx context.Context, tool string) (quota.Config, error) {
		config, _, err := runner.ConfigForGuard(ctx, tool)
		return config, err
	})
	s.guard.Store(guard)
	runner.MigrateDryRun(ctx)
	telemetry.Go(ctx, func() { runner.Run(ctx) })
	telemetry.Go(ctx, func() { guard.Run(ctx) })
	return runner
}

func (s *Server) limitGuard() *quota.Guard { return s.guard.Load() }

func (s *Server) guardHoldChanged(string, bool) {
	// A guard edge changes the visible synthetic Inbox alert for every
	// global admin, including an unclear-reading release with no notice.
	s.usageAlertRevision.Add(1)
	s.nudgeUsageWatchers()
}

func (s *Server) quotaRunner() *quota.Runner { return s.quota.Load() }

// quotaSource builds the runner's observations from what the web already shows: the
// usage snapshot merged with the switcher's profiles (Switcher.OverlayUsages), plus
// the token refresher's verdict on each account.
type quotaSource struct{ s *Server }

func (q quotaSource) Profiles(_ context.Context, tool string) ([]string, error) {
	profiles, err := q.s.Switcher.List()
	if err != nil {
		return nil, err
	}
	names := []string{}
	for _, p := range profiles {
		if p.Tool == tool {
			names = append(names, p.Name)
		}
	}
	return names, nil
}

func (q quotaSource) Observe(ctx context.Context, tool string) (quota.Observation, error) {
	response := q.s.Usages.Snapshot()
	if err := q.s.Switcher.OverlayUsages(&response); err != nil {
		return quota.Observation{}, err
	}
	// A reading older than three refresh intervals (at least ten minutes) is stale: a
	// stalled poller must not leave the runner acting on old percentages.
	maxAge := 3 * time.Duration(response.Settings.RefreshIntervalSec) * time.Second
	if maxAge < 10*time.Minute {
		maxAge = 10 * time.Minute
	}
	obs := quota.Observation{SwitcherEnabled: response.SwitcherEnabled, Migrated: q.s.Switcher.TokenCopiesFor(tool), MaxAge: maxAge}
	choice, err := q.s.Switcher.ManualChoice(tool)
	if err != nil {
		q.s.noteQuotaChoiceError(tool, err)
	} else {
		q.s.noteQuotaChoiceError(tool, nil)
		obs.ManualChoiceProfile, obs.ManualChoiceAt = choice.Profile, choice.At
	}
	var parked map[string]string
	if tr := q.s.currentRefresher(); tr != nil && tr.Enabled() {
		parked = tr.AccountStates()
	}
	for _, provider := range response.Providers {
		if provider.ProviderName != usageProvider(tool) {
			continue
		}
		for _, profile := range provider.Profiles {
			solo := profile.ProfileName == "local" && len(provider.Profiles) == 1 // the implicit single entry of a tool with no stored profile
			o := quota.Obs{Name: profile.ProfileName, Status: profile.Status, Stale: profile.Stale, HasCredentials: profile.HasCredentials, TokenExpiresAt: profile.ExpiresAt, ObservedAt: profile.LastRefreshAt}
			for _, w := range profile.Windows {
				p := w.PercentUsed
				switch w.Key {
				case "session":
					o.Session = &p
				case "weekly":
					o.Weekly = &p
				}
			}
			switch parked[tool+"/"+profile.ProfileName] {
			case usages.AccountReauthRequired, usages.AccountNeedsReloginSoon:
				o.Parked = true
			}
			if solo {
				// Not a profile the switcher can move between, so it stays out of Profiles; the limit guard reads it here.
				obs.Solo = &o
				continue
			}
			if profile.Active {
				obs.Active = profile.ProfileName
				// A harness on the host met the provider's usage limit: the active login is exhausted now, even while the usage snapshot still
				// reads under the threshold (it lags, or the limit is one the endpoint does not show). A switch lifts the agents' limits.
				o.Limited = q.s.hostToolLimited(ctx, tool)
			}
			obs.Profiles = append(obs.Profiles, o)
		}
		obs.Ready = len(obs.Profiles) > 0
	}
	return obs, nil
}

// A corrupt marker cannot stop quota switching. Its error is logged once until
// it changes or recovers, rather than on every observation pass.
func (s *Server) noteQuotaChoiceError(tool string, err error) {
	s.quotaChoiceMu.Lock()
	defer s.quotaChoiceMu.Unlock()
	if err == nil {
		delete(s.quotaChoiceErrors, tool)
		return
	}
	message := err.Error()
	if s.quotaChoiceErrors[tool] == message {
		return
	}
	if s.quotaChoiceErrors == nil {
		s.quotaChoiceErrors = make(map[string]string)
	}
	s.quotaChoiceErrors[tool] = message
	log.Printf("quota: %s: ignoring manual choice marker: %v", tool, err)
}

// hostToolLimited says a provider limit is in force for an agent of tool on the host machine (see Store.ToolProviderLimited). A failed read counts
// as no limit: the usage snapshot still guards the profile.
func (s *Server) hostToolLimited(ctx context.Context, tool string) bool {
	host, err := s.Store.HostMachine(ctx)
	if err != nil {
		return false
	}
	limited, err := s.Store.ToolProviderLimited(ctx, host.ID, tool)
	if err != nil {
		log.Printf("quota: %s: reading the host's provider limits: %v", tool, err)
		return false
	}
	return limited
}

// noteProviderLimit asks the quota switcher to decide at once when the agent's process ended at the provider's usage limit (a 429
// usage_limit_reached), instead of at its next tick.
func (s *Server) noteProviderLimit(ctx context.Context, agentID string) {
	runner := s.quotaRunner()
	if runner == nil {
		return
	}
	if limited, err := s.Store.AgentProviderLimited(ctx, agentID); err == nil && limited {
		runner.Trigger()
	}
}

// quotaSnapshotProvider maps a tool to the provider name the release decision matches in the usage snapshot. It reads the one
// snapshot-provider mapping table (snapshotProviderNames, role_spawn_defaults.go) but keeps a release whose snapshot has no entry of
// the tool's own clock-based: vibe's usage is tracked under mistral, yet its release after a known reset stays on the clock
// (TestProviderLimitWithoutSnapshotReleasesAfterKnownReset) — only the spawn gates read vibe's mistral entry, through snapshotProvider.
func quotaSnapshotProvider(tool string) string {
	if tool == "vibe" {
		return usageProvider(tool)
	}
	return snapshotProvider(tool)
}

// providerLimitHeadroom waits for a known reset clock, then uses a fresh reading
// where the tool and account have one. A tool without a snapshot uses the clock.
func (s *Server) providerLimitHeadroom(tool, login, detectedAt, resetAt string) bool {
	after, err := time.Parse("2006-01-02T15:04:05.000000000Z", detectedAt)
	if err != nil {
		return false
	}
	resetPassed := false
	if resetAt != "" {
		reset, err := time.Parse("2006-01-02T15:04:05.000000000Z", resetAt)
		if err != nil {
			return false
		}
		if time.Now().Before(reset) {
			return false
		}
		resetPassed = true
		if reset.After(after) {
			after = reset
		}
	}
	if s.Usages == nil {
		return resetPassed
	}
	response := s.Usages.Snapshot()
	if s.Switcher != nil {
		if err := s.Switcher.OverlayUsages(&response); err != nil {
			return false
		}
	}
	for _, provider := range response.Providers {
		if provider.ProviderName != quotaSnapshotProvider(tool) {
			continue
		}
		for _, profile := range provider.Profiles {
			if login != "" && profile.ProfileName != login || login == "" && !profile.Active {
				continue
			}
			if profile.Status != "ok" || profile.Stale || profile.LastRefreshAt == nil || !profile.LastRefreshAt.After(after) || len(profile.Windows) == 0 {
				return false
			}
			for _, window := range profile.Windows {
				if window.PercentUsed >= 100 {
					return false
				}
			}
			return true
		}
	}
	return resetPassed
}

// accountSwitched is what follows a switch that changed the host's login of tool: the usage snapshot is refreshed with the outgoing one handed to
// the profile from that stopped being live, and the provider limits the
// host's agents of the tool met on the old login are lifted, so they go on with the new one instead of waiting for the old one's reset.
func (s *Server) accountSwitched(ctx context.Context, tool, from string) {
	s.clearReactiveStop(tool) // a switch is a new situation for the reactive refresh's stop
	s.refreshSwitchedUsage(tool, from)
	// A switch never waits for agents: the warm processes of the tool are ended in the background, and a Codex login that a running session writes
	// back is put right again.
	s.retireWarmAfterSwitch(tool)
	if tool == switcher.ToolCodex {
		s.watchCodexOverwrite()
	}
	host, err := s.Store.HostMachine(ctx)
	if err != nil {
		log.Printf("switcher: %s switched, but the host's provider limits were not lifted: %v", tool, err)
		return
	}
	if _, err := s.Store.ClearToolProviderLimits(context.WithoutCancel(ctx), host.ID, tool); err != nil {
		log.Printf("switcher: %s switched, but the host's provider limits were not lifted: %v", tool, err)
		telemetry.ReportError(context.Background(), "switcher", fmt.Errorf("lifting the provider limits after an account switch: %w", err))
	}
}

// hostLogin is Store.SetHostLogin's source: the switcher's active profile of tool, the login live on the host ("" when there is no switcher or
// no active profile, and the store then counts provider limits as it did before logins were recorded).
func (s *Server) hostLogin(tool string) string {
	sw := s.Switcher
	if sw == nil {
		return ""
	}
	active, err := sw.Active(tool)
	if err != nil {
		return ""
	}
	return active
}

func (s *Server) currentRefresher() *usages.TargetRefresher {
	s.refresherMu.Lock()
	defer s.refresherMu.Unlock()
	return s.refresher
}

// quotaActuator switches through Switcher.Switch. It never waits for agents (see accountSwitched): running turns keep the token they hold.
type quotaActuator struct {
	s *Server
}

func (a quotaActuator) Switch(ctx context.Context, tool, from, to string) (bool, string, error) {
	// from is the profile the switch is expected to retire: the guard verifies
	// it is still active when the swap lands, so its row receives the live
	// snapshot the usage reader holds.
	_, changed, err := a.s.Switcher.SwitchGuarded(tool, to, switcher.SwitchGuard{ExpectedActive: from, Automatic: true})
	switch {
	case err == nil:
		if changed {
			a.s.accountSwitched(ctx, tool, from)
		}
		return changed, "", nil
	case errors.Is(err, switcher.ErrMaintenanceBusy), errors.Is(err, switcher.ErrMigrationRaced):
		return false, quota.ReasonAccountBusy, nil
	case errors.Is(err, switcher.ErrIncomingRefresh):
		return false, quota.ReasonRefreshFailed, nil
	case errors.Is(err, switcher.ErrLoginPending):
		return false, quota.ReasonLoginPending, nil
	case errors.Is(err, switcher.ErrDisabled):
		return false, quota.ReasonSwitcherOff, nil
	case errors.Is(err, switcher.ErrActiveChanged):
		return false, quota.ReasonActiveChanged, nil
	}
	return false, "", err
}

// quotaEvents writes the quota events as project-less (owner-only) system events.
type quotaEvents struct{ s *Server }

func (e quotaEvents) Event(kind string, payload map[string]string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := e.s.Store.RecordQuotaEvent(ctx, kind, payload); err != nil {
		log.Printf("quota: record %s event: %v", kind, err)
		telemetry.ReportError(context.Background(), "quota", fmt.Errorf("recording a quota event: %w", err))
	}
}

// quotaReady answers the owner-only quota routes: 503 until the runner exists.
func (s *Server) quotaReady(w http.ResponseWriter, r *http.Request) (*quota.Runner, bool) {
	if !s.ownerMachine(w, r) {
		return nil, false
	}
	runner := s.quotaRunner()
	if runner == nil {
		apiError(w, 503, "unavailable", "the quota switcher is not running (it needs the usage reader and the account switcher)")
		return nil, false
	}
	return runner, true
}

func quotaError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, quota.ErrInvalid):
		apiError(w, 400, "invalid_request", err.Error())
	case errors.Is(err, quota.ErrUnknownTool):
		apiError(w, 404, "not_found", "unknown tool")
	default:
		fail(w, err)
	}
}

// GET /api/quota-switcher
func (s *Server) quotaOverview(w http.ResponseWriter, r *http.Request) {
	runner, ok := s.quotaReady(w, r)
	if !ok {
		return
	}
	overview, err := runner.Overview(r.Context())
	if err != nil {
		quotaError(w, err)
		return
	}
	writeJSON(w, 200, overview)
}

// PUT /api/quota-switcher/{tool}
func (s *Server) quotaSave(w http.ResponseWriter, r *http.Request) {
	runner, ok := s.quotaReady(w, r)
	if !ok {
		return
	}
	// `dry_run` is gone: an old client may still send it, and is answered as if it had not.
	var body struct {
		quota.Config
		DryRun *bool `json:"dry_run"`
	}
	if !readJSON(w, r, &body) {
		return
	}
	if body.DryRun != nil {
		log.Printf("quota: PUT %s: ignoring dry_run (the automatic switch has no dry run any more)", r.PathValue("tool"))
	}
	view, err := runner.SaveConfig(r.Context(), r.PathValue("tool"), body.Config)
	if err != nil {
		quotaError(w, err)
		return
	}
	if guard := s.limitGuard(); guard != nil {
		guard.Trigger()
	}
	writeJSON(w, 200, view)
}

// POST /api/quota-switcher/{tool}/rearm and /reenable
func (s *Server) quotaClear(rearm bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		runner, ok := s.quotaReady(w, r)
		if !ok {
			return
		}
		var body struct{}
		if !readJSON(w, r, &body) {
			return
		}
		var view quota.ToolView
		var err error
		if rearm {
			view, err = runner.Rearm(r.Context(), r.PathValue("tool"))
		} else {
			view, err = runner.Reenable(r.Context(), r.PathValue("tool"))
		}
		if err != nil {
			quotaError(w, err)
			return
		}
		writeJSON(w, 200, view)
	}
}

// guardReady answers the owner-only limit guard routes: 503 until it is running.
func (s *Server) guardReady(w http.ResponseWriter, r *http.Request) (*quota.Guard, bool) {
	if !s.ownerMachine(w, r) {
		return nil, false
	}
	guard := s.limitGuard()
	if guard == nil {
		apiError(w, 503, "unavailable", "the limit guard is not running (it needs the usage reader and the account switcher)")
		return nil, false
	}
	return guard, true
}

// GET /api/limit-guard
func (s *Server) guardOverview(w http.ResponseWriter, r *http.Request) {
	guard, ok := s.guardReady(w, r)
	if !ok {
		return
	}
	tools, err := guard.Overview(r.Context())
	if err != nil {
		quotaError(w, err)
		return
	}
	status := map[string]any{}
	for tool, view := range tools {
		result := map[string]any{"state": view.Result.State, "profile": view.Result.Profile,
			"percent": view.Result.Percent, "window": view.Result.Window, "limit": view.Result.Limit}
		status[tool] = map[string]any{"result": result, "held": view.Held, "since": view.Since}
	}
	// The owner's percent-left or percent-used choice (Settings -> Usages), so every place that says where a tool stands says it the same way.
	display := "left"
	if s.Usages != nil {
		if shown := s.Usages.Snapshot().Settings.PercentDisplay; shown == "used" {
			display = shown
		}
	}
	writeJSON(w, 200, map[string]any{"tools": status, "percent_display": display})
}

// reportQuota is the reporter the server injects into the quota runner and the limit guard: what they say went wrong, to Sentry (area `quota`), once per
// cause. Only the package's fixed phrase goes out: the errors behind it can name accounts and profiles.
func reportQuota(cause string, warning bool) {
	if warning {
		telemetry.WarnCause(context.Background(), "quota", cause)
		return
	}
	telemetry.ReportCause(context.Background(), "quota", cause)
}
