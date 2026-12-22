package server

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/switcher"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

func (s *Server) switcherReady(w http.ResponseWriter) bool {
	if s.Switcher == nil {
		apiError(w, 503, "unavailable", "account switcher unavailable")
		return false
	}
	return true
}

func switcherError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, switcher.ErrProfileNotFound) {
		status = http.StatusNotFound
	}
	if errors.Is(err, switcher.ErrProfileExists) || errors.Is(err, switcher.ErrNoActiveProfile) || errors.Is(err, switcher.ErrActiveProfile) || errors.Is(err, switcher.ErrActiveChanged) || errors.Is(err, switcher.ErrDisabled) || errors.Is(err, switcher.ErrNotEligible) || errors.Is(err, switcher.ErrTargetCopy) || errors.Is(err, switcher.ErrMaintenanceBusy) || errors.Is(err, switcher.ErrLoginPending) || errors.Is(err, switcher.ErrIncomingRefresh) || errors.Is(err, switcher.ErrLinkedProfile) || errors.Is(err, switcher.ErrMigrationRaced) || errors.Is(err, switcher.ErrCodexRunning) || errors.Is(err, switcher.ErrInvalidCredentials) {
		status = http.StatusConflict
	}
	apiError(w, status, "switcher_error", err.Error())
}

func (s *Server) switcherImpact(r *http.Request, tool string) ([]store.SwitcherAgent, store.SwitcherHidden, error) {
	host, err := s.Store.HostMachine(r.Context())
	if err != nil {
		return nil, store.SwitcherHidden{}, err
	}
	return s.Store.SwitcherAgents(r.Context(), host.ID, tool, userID(r))
}

func (s *Server) switcherStatus(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	owner, err := s.Store.IsGlobalOwner(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	enabled, err := s.Switcher.Enabled()
	if err != nil {
		fail(w, err)
		return
	}
	profiles, err := s.Switcher.List()
	if err != nil {
		fail(w, err)
		return
	}
	eligibility, err := s.Switcher.Eligibility()
	if err != nil {
		fail(w, err)
		return
	}
	affected := map[string][]store.SwitcherAgent{}
	hidden := map[string]store.SwitcherHidden{}
	for _, tool := range switcher.Tools() {
		affected[tool], hidden[tool], err = s.switcherImpact(r, tool)
		if err != nil {
			fail(w, err)
			return
		}
	}
	writeJSON(w, 200, map[string]any{"enabled": enabled, "owner": owner, "profiles": profiles, "eligibility": eligibility, "affected_agents": affected, "affected_hidden": hidden})
}

func (s *Server) switcherEnabled(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	var req struct {
		Enabled bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.Switcher.SetEnabled(req.Enabled); err != nil {
		switcherError(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"enabled": req.Enabled})
}

func (s *Server) switcherProfile(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.Switcher.Add(r.PathValue("tool"), req.Name); err != nil {
		switcherError(w, err)
		return
	}
	writeJSON(w, 201, map[string]string{"name": req.Name})
}

func (s *Server) switcherImport(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.Switcher.Import(r.PathValue("tool"), req.Name); err != nil {
		switcherError(w, err)
		return
	}
	// Import adopts the login that is live right now, so the account itself
	// did not change: the live row stays valid, and only a re-poll is due (the
	// profile that was active before it lost nothing — its own stored copy is
	// its own account, and the stored poller fetches it on its own cadence).
	s.clearReactiveStop(r.PathValue("tool")) // an imported login is a new situation for the reactive refresh's stop
	s.rePollUsage(r.PathValue("tool"))
	writeJSON(w, 201, map[string]string{"active": req.Name})
}

func (s *Server) switcherUse(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	var req struct {
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// A switch never waits for agents: a running turn keeps the token it holds, and the swap itself keeps what protects the credentials (the account
	// lock, the incoming refresh and, for Claude, its own refresh locks). The warm processes of the tool are ended in the background afterwards.
	// The switcher is the word on which profile stopped being live: its row
	// must receive the live snapshot the reader holds before the swap drops it.
	// from is also the guard: the page rendered this form against the profile
	// that was active then, and another process can move the active profile in
	// the switch's pre-lock window (a CLI, a quota actuator) — the switch must
	// refuse rather than act on a state nobody saw. An empty from (nothing was
	// active when the page rendered) keeps today's behavior.
	from, _ := s.Switcher.Active(r.PathValue("tool"))
	var active string
	var changed bool
	var err error
	guard := switcher.SwitchGuard{ExpectedActive: from}
	if req.Force {
		active, changed, err = s.Switcher.SwitchForceGuarded(r.PathValue("tool"), req.Name, guard)
	} else {
		active, changed, err = s.Switcher.SwitchGuarded(r.PathValue("tool"), req.Name, guard)
	}
	if err != nil {
		switcherError(w, err)
		return
	}
	if changed {
		s.accountSwitched(r.Context(), r.PathValue("tool"), from)
	}
	writeJSON(w, 200, map[string]any{"active": active, "switched": changed})
}

func (s *Server) switcherRemove(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	tool, name := r.PathValue("tool"), r.PathValue("name")
	active, err := s.Switcher.Active(tool)
	if err != nil {
		switcherError(w, err)
		return
	}
	if active == name {
		// Removing the active profile deletes the live login: like a switch, it does not wait for agents, and the warm processes of the tool
		// are ended in the background afterwards. There is no row to hand the
		// live snapshot to: the profile itself is gone.
		defer s.retireWarmAfterSwitch(tool)
	}
	started := time.Now()
	if err := s.Switcher.Remove(tool, name, active == name); err != nil {
		reportSwitcherRemoveFailure(tool, name, err, time.Since(started))
		switcherError(w, err)
		return
	}
	if active == name {
		s.refreshSwitchedUsage(tool, "")
	} else if reader := s.usageReader(); reader != nil {
		reader.ForgetProfile(usageProvider(tool), name)
	}
	w.WriteHeader(204)
}

// reportSwitcherRemoveFailure logs why a profile removal failed, with the failure's class and how long the call ran (a long call is a wait on the
// switcher lock), so a refused removal is told apart from a bug. A refusal the switcher anticipates stays in the log; anything else goes to
// Sentry as an error under a fixed phrase, since the error text names a profile (docs/telemetry.md, "Caught failures").
func reportSwitcherRemoveFailure(tool, name string, err error, took time.Duration) {
	class, expected := "unexpected", false
	switch {
	case errors.Is(err, switcher.ErrProfileNotFound):
		class, expected = "not_found", true
	case errors.Is(err, switcher.ErrActiveProfile):
		class, expected = "active_profile", true
	case errors.Is(err, switcher.ErrTargetCopy):
		class, expected = "target_copy_guard", true
	case errors.Is(err, switcher.ErrDisabled):
		class, expected = "switcher_disabled", true
	case errors.Is(err, switcher.ErrInvalidName):
		class, expected = "invalid_name", true
	case errors.Is(err, switcher.ErrSwitcherLock):
		class = "lock_unavailable"
	}
	log.Printf("switcher: remove %s/%s failed: class=%s took=%s: %s", tool, name, class, took.Round(time.Millisecond), safeErrorChain(err))
	if !expected {
		telemetry.ReportCause(context.Background(), "switcher", "a profile removal failed: "+class)
	}
}

// switcherRename renames a profile in place. The live credential file is not
// touched, so running harnesses are unaffected and no quiescence check applies.
func (s *Server) switcherRename(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) || !s.switcherReady(w) {
		return
	}
	var req struct {
		Name string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	tool, oldName := r.PathValue("tool"), r.PathValue("name")
	if err := s.Switcher.Rename(tool, oldName, req.Name); err != nil {
		switcherError(w, err)
		return
	}
	// A rename never touches the live credential file, so no account changed
	// and the snapshots stay: only a re-poll is due, so the renamed profile's
	// row is fetched without dropping the live one.
	s.rePollUsage(tool)
	writeJSON(w, 200, map[string]string{"name": req.Name})
}

// refreshSwitchedUsage drops the live snapshot the reader holds after the
// login of tool changed, handing the outgoing one to the profile from that
// stopped being live ("" when none did), and re-polls every snapshot.
func (s *Server) refreshSwitchedUsage(tool, from string) {
	reader := s.usageReader()
	if reader == nil {
		return
	}
	reader.Invalidate(usageProvider(tool), from)
	s.rePollUsage(tool)
}

// SetUsages is a startup and test setup method, not a runtime hot-swap API:
// the server installs its reader once at start and only tests swap it
// afterwards. It replaces the usage reader after every background usage
// refresh that has already started finishes. A refresh reads the reader when
// it runs, so swapping the field under a running refresh is a data race;
// unlike WaitUsageRefreshes this keeps the background work a switch left
// running.
func (s *Server) SetUsages(reader *usages.Reader) {
	s.usagesSwapMu.Lock()
	defer s.usagesSwapMu.Unlock()
	s.usageRefreshes.Wait()
	s.Usages = reader
}

// usageReader returns the current usage reader under the swap lock.
func (s *Server) usageReader() *usages.Reader {
	s.usagesSwapMu.Lock()
	defer s.usagesSwapMu.Unlock()
	return s.Usages
}

// rePollUsage re-polls every usage snapshot without dropping any: for an
// operation that did not change which login is live (an import, a rename).
func (s *Server) rePollUsage(tool string) {
	s.usagesSwapMu.Lock()
	reader := s.Usages
	if reader == nil {
		s.usagesSwapMu.Unlock()
		return
	}
	s.usageRefreshes.Add(1)
	s.usagesSwapMu.Unlock()
	// A refresh runs while the request is answered: a panic in it is reported (when telemetry is on) and raised
	// again, so the process dies as it always did (telemetry.Go).
	telemetry.Go(context.Background(), func() {
		defer s.usageRefreshes.Done()
		reader.Refresh(context.Background())
	})
}

// WaitUsageRefreshes blocks until the usage refreshes that switches started in the background have finished. A refresh writes the usage
// cache into the usages directory, so whoever is about to remove or replace that directory (a test's cleanup) waits first; a refresh that was
// not waited for can recreate the directory, or land a file in it while it is being removed ("directory not empty").
func (s *Server) WaitUsageRefreshes() {
	s.waitReactiveRefreshes()   // a reactive refresh re-reads the usage poll when it rotates, so it is joined before that wait
	s.switchBackgroundContext() // so cancelling below always has a context to cancel
	s.switchBgMu.Lock()
	cancel := s.switchBgCancel
	s.switchBgMu.Unlock()
	cancel() // the waits of a switch's background work end here: a Codex check does not outlive its test
	s.switchBg.Wait()
	s.usageRefreshes.Wait()
}

// usageProvider maps a switcher tool to its usage provider name.
func usageProvider(tool string) string {
	if tool == switcher.ToolClaude {
		return "claude-code"
	}
	return tool
}
