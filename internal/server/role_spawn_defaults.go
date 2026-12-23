package server

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

type roleSpawnSelection struct {
	Choice       store.SpawnDefaultChoice `json:"choice"`
	Request      spawnRequest             `json:"request"`
	Steps        int64                    `json:"-"`
	Defaults     store.RoleSpawnDefaults  `json:"-"`
	Skipped      []store.SpawnSkip        `json:"-"`
	AllUnhealthy bool                     `json:"-"`
}

// providerLoginRejected says the provider's active login is known rejected: the usage snapshot reads auth_missing (no usable login, or the
// usage endpoint refused it with a 401) or token_expired for the active profile. A stale, errored or unknown reading is not a rejection:
// the pool skips only a spawn it knows would die at once. Without a usage reader nothing is rejected.
func (s *Server) providerLoginRejected(provider string) bool {
	if s.Usages == nil || provider == "" {
		return false
	}
	for _, item := range s.Usages.Snapshot().Providers {
		if item.ProviderName != provider {
			continue
		}
		for _, profile := range item.Profiles {
			if !profile.Active {
				continue
			}
			return profile.Status == "auth_missing" || profile.Status == "token_expired"
		}
		return false
	}
	return false
}

// snapshotProviderNames is the one mapping table of the tools whose usage snapshot entry is named after the models they serve, not
// after the tool itself (boundedAdapters pairs pi with ollama-cloud and vibe with mistral, agents.go); every other tool matches by the
// name usageProvider gives it — claude runs under "claude-code", codex by its own name, and opencode stays on its own "opencode"
// provider, whose models can name other providers, so an ollama-cloud cap must not skip an opencode entry.
var snapshotProviderNames = map[string]string{
	"pi":   "ollama-cloud",
	"vibe": "mistral",
}

// snapshotProvider maps a spawn tool to the provider name the usage snapshot reports it under.
func snapshotProvider(tool string) string {
	if name, renamed := snapshotProviderNames[tool]; renamed {
		return name
	}
	return usageProvider(tool)
}

// providerWindowExhausted says the snapshot's active profile of provider reads a usage cap now: a window at 100% whose reset has not come.
// Only a profile the provider answered `ok` counts: after a failed fetch the profile keeps its previous windows under the errored status
// (`fetch_error` or `timeout`, internal/usages/extra.go:60-65 and internal/usages/usages.go:485-490), and that retained cap is not the
// account's confirmed state. A transient HTTP 429 alone is not a cap.
func providerWindowExhausted(resp usages.Response, provider string, now time.Time) bool {
	for _, item := range resp.Providers {
		if item.ProviderName != provider {
			continue
		}
		for _, profile := range item.Profiles {
			if !profile.Active || profile.Status != "ok" {
				continue
			}
			for _, window := range profile.Windows {
				if window.PercentUsed >= 100 && (window.ResetAt == nil || now.Before(*window.ResetAt)) {
					return true
				}
			}
			break
		}
		break
	}
	return false
}

// providerUsageLimited says a pool entry's provider is at a usage cap now: the usage snapshot reads an exhausted window for the provider's
// active profile (PercentUsed at 100 whose reset has not come), or the store still holds a provider limit for that tool on the launcher's
// machine — the agent's last turn met the provider's usage limit. The two signals are independent: the snapshot signal skips only on a
// reading the provider answered `ok` — an errored snapshot alone does not establish a cap, because after a failed fetch the profile keeps its
// previous windows under the errored status (`fetch_error` or `timeout`, internal/usages/extra.go and internal/usages/usages.go), so a
// retained cap is not the account's confirmed state — while a cache-loaded profile of a successful previous fetch does skip (it is marked
// stale, but its windows are a real reading of the account the login still serves); the store's provider limit, recorded from the turn's own
// process evidence, can still skip whatever the snapshot says. A transient HTTP 429 alone is not a cap: the entry stays eligible. A failed
// store read counts as no limit, the way hostToolLimited counts a failed read (quota.go).
func (s *Server) providerUsageLimited(ctx context.Context, machineID, tool string) bool {
	provider := snapshotProvider(tool)
	if s.Usages != nil && provider != "" && providerWindowExhausted(s.Usages.Snapshot(), provider, time.Now()) {
		return true
	}
	limited, err := s.Store.ToolProviderLimited(ctx, machineID, tool)
	return err == nil && limited
}

// usagePrelimitFreshAge is how old a reading may be and still count for the prelimit skip: a fresher one reflects the account
// the pool would spawn onto; an older one does not (no reading, no skip).
const usagePrelimitFreshAge = 15 * time.Minute

// usagePrelimitDetail says the snapshot's active profile of provider reads a window at or above the prelimit threshold whose
// reset has not come, and returns the window detail for the skip notice ("session 92% resets 2026-12-06T00:26:00Z"). Only a
// profile the provider answered `ok` with a fresh reading (at most usagePrelimitFreshAge old) counts, the same two-signal rule
// providerWindowExhausted follows: an errored, stale or older reading is not the account's confirmed state. A window whose
// reset has already passed is spent, not pending. An empty result means the entry stays eligible.
func usagePrelimitDetail(resp usages.Response, provider string, threshold int, now time.Time) string {
	if threshold < 1 || threshold > 100 {
		return ""
	}
	for _, item := range resp.Providers {
		if item.ProviderName != provider {
			continue
		}
		for _, profile := range item.Profiles {
			if !profile.Active || profile.Status != "ok" {
				continue
			}
			if profile.LastRefreshAt == nil || now.Sub(*profile.LastRefreshAt) > usagePrelimitFreshAge {
				return ""
			}
			var parts []string
			for _, window := range profile.Windows {
				if window.PercentUsed < float64(threshold) || window.Key != "session" && window.Key != "weekly" {
					continue
				}
				if window.ResetAt != nil && !now.Before(*window.ResetAt) {
					continue
				}
				detail := window.Key + " " + strconv.FormatFloat(window.PercentUsed, 'f', -1, 64) + "%"
				if window.ResetAt != nil {
					detail += " resets " + window.ResetAt.UTC().Format(time.RFC3339)
				}
				parts = append(parts, detail)
			}
			if len(parts) > 0 {
				return strings.Join(parts, ", ")
			}
			return ""
		}
		break
	}
	return ""
}

// providerUsagePrelimit says a pool entry's provider reads a fresh window at or above the project's prelimit threshold
// (settings_project.usage_skip_threshold, default 90), so a default spawn there would likely stop at the limit before the
// window resets. It returns the window detail for the skip notice. The threshold read follows the same failed-read rule
// providerUsageLimited counts by (a failed read is no skip): an error or a row out of range falls back to the default 90. No
// usage reader, no skip. Only the pool's default pick walks here, so an explicit tool/variant/model spawn is never blocked.
func (s *Server) providerUsagePrelimit(ctx context.Context, projectID, tool string) (bool, string) {
	if s.Usages == nil {
		return false, ""
	}
	threshold, err := s.Store.ProjectUsageSkipThreshold(ctx, projectID)
	if err != nil || threshold < 1 || threshold > 100 {
		threshold = 90
	}
	detail := usagePrelimitDetail(s.Usages.Snapshot(), snapshotProvider(tool), threshold, time.Now())
	return detail != "", detail
}

// skippedSpawnNote is the room notice's tail naming the pool entries a default spawn passed over:
// " (skipped codex/native/gpt-6-sol: login rejected)"; when every entry was skipped it says so instead.
func skippedSpawnNote(selection roleSpawnSelection) string {
	if len(selection.Skipped) == 0 {
		return ""
	}
	parts := make([]string, 0, len(selection.Skipped))
	for _, skip := range selection.Skipped {
		part := skip.Tool + "/" + skip.Variant + "/" + skip.Model + ": " + strings.ReplaceAll(skip.Reason, "_", " ")
		if skip.Detail != "" {
			part += " (" + skip.Detail + ")"
		}
		parts = append(parts, part)
	}
	if selection.AllUnhealthy {
		return " (every configured default entry is unhealthy: " + strings.Join(parts, "; ") + ")"
	}
	return " (skipped " + strings.Join(parts, "; ") + ")"
}

// Only an omitted machine may inherit the machine of a matching default.
// Resolve an omitted model before deciding: the selected harness's default
// model may differ from the role's configured model.
func (s *Server) inheritRoleDefaultMachine(ctx context.Context, req *spawnRequest, selection roleSpawnSelection) error {
	if req.Tool != selection.Request.Tool {
		return nil
	}
	if req.LauncherID == selection.Request.LauncherID && req.Variant == "" {
		req.Variant = selection.Request.Variant
	}
	if req.MachineID != "" || !(req.LauncherID == selection.Request.LauncherID ||
		req.LauncherID == "" && req.Variant == selection.Request.Variant) {
		return nil
	}
	model, listed, err := s.checkSpawnModel(ctx, selection.Request.MachineID, req.Tool,
		selection.Request.Variant, selection.Request.LauncherID, req.Model)
	if _, ambiguous := err.(ambiguousModelError); ambiguous {
		return nil // the selected harness cannot settle a machine for this name; the final spawn check reports 400
	}
	if err != nil {
		return err
	}
	if listed && model == selection.Request.Model {
		req.MachineID = selection.Request.MachineID
	}
	return nil
}

// nextRoleSpawnDefault skips choices that cannot be started now, and a choice whose provider's active login is known rejected, which it
// reports (reason "login_rejected"): a worker spawned there would die at once and cost a recovery. When every entry the pool could start
// was skipped that way it does not loop or fail: it falls back to the first skipped entry in rotation order and says so (AllUnhealthy).
// A successful spawn advances the durable cursor in the same transaction as the agent.
// rolePoolChoicesText lists the tool/variant pairs a role's configured default
// pool offers, each with its model and launcher id, so the invalid_request
// refusal of the agent spawn route names the choices the caller may spawn
// without approved_by (an in-pool choice is always allowed). Entries whose
// launcher no longer exists are skipped, as the pool pick skips them; a role
// with no configured pool, or one whose every entry lost its launcher, says so.
// emptyPoolText is the refusal for a spawn that needs a role's pool and finds it empty: it names the role and the settings paths that
// fix it, per the approved spec (no silent default).
func emptyPoolText(roleLabel string) string {
	return fmt.Sprintf("The %s role has no models. Ask a person to set its pool in Settings → Agents → Harnesses & models, or the project's Settings → Agents → Default agents per role for a project override.", roleLabel)
}

func (s *Server) rolePoolChoicesText(ctx context.Context, projectID, roleKey string) string {
	defaults, err := s.Store.RoleSpawnDefaults(ctx, projectID, roleKey)
	if err != nil || len(defaults.DefaultAgents) == 0 {
		return "this role has no configured default pool; pass tool and variant and model (or launcher_id) yourself"
	}
	parts := make([]string, 0, len(defaults.DefaultAgents))
	for _, choice := range defaults.DefaultAgents {
		launcher, err := s.Store.SpawnDefaultLauncher(ctx, choice.LauncherID)
		if err != nil {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s/%s (model %s, launcher %s)", launcher.Tool, launcherAlias(launcher.Name), choice.Model, choice.LauncherID))
	}
	if len(parts) == 0 {
		return "this role has no usable default pool entry; pass tool and variant and model (or launcher_id) yourself"
	}
	return defaults.RoleKey + " accepts without approved_by: " + strings.Join(parts, ", ")
}

// spawnPin is the part of the harness choice a spawn request pins: every field
// it names must hold in the pool entry the walk picks, while the pool decides
// the rest. An empty field matches anything, like spawnChoiceInPool judges.
type spawnPin struct {
	Tool, Variant, LauncherID, Model string
}

// pinMatchesChoice says whether a pool entry answers a pin: the launcher id,
// the launcher's tool and variant, and the entry's model, each compared only
// when the pin names it. The same matching spawnChoiceInPool uses judges a
// finished choice, so a filled pin and the gate agree on what is in the pool.
// The comparison stays exact: a pin model that is not the entry's verbatim
// slug is resolved against the entry's harness models by the walk before this
// answer is taken as final.
func pinMatchesChoice(pin spawnPin, choice store.SpawnDefaultChoice, launcher store.SpawnDefaultLauncher) bool {
	if pin.LauncherID != "" && pin.LauncherID != choice.LauncherID {
		return false
	}
	if pin.Tool != "" && pin.Tool != launcher.Tool {
		return false
	}
	if pin.Variant != "" && pin.Variant != launcherAlias(launcher.Name) && pin.Variant != launcher.Name {
		return false
	}
	if pin.Model != "" && pin.Model != choice.Model {
		return false
	}
	return true
}

// spawnPinOf extracts the pin of a harness choice the role's default pool may
// complete: a pinned harness without a model (a tool and variant named, no
// launcher — a named launcher pins the model to the request, which the pool
// must never fill with another entry's model), or a model without a harness
// (the pool's entry whose model the request's model names, resolved against
// the entry's harness models, so a friendly label or a case difference
// matches the entry whose slug it is). A request that names nothing needs
// the whole pool, and a tool or variant alone, a launcher with or without a
// model, or a tool and model without a variant, is an incomplete request no
// pool entry completes.
func spawnPinOf(tool, variant, launcherID, model string) (spawnPin, bool) {
	switch {
	case model == "" && tool != "" && variant != "" && launcherID == "":
		return spawnPin{Tool: tool, Variant: variant}, true
	case model != "" && tool == "" && variant == "" && launcherID == "":
		return spawnPin{Model: model}, true
	}
	return spawnPin{}, false
}

// roleSpawnWalk is one pass over a role's default pool. selection and
// available are the unpinned answer the cursor and the refusal paths work
// with, exactly as nextRoleSpawnDefault always returned them. When the caller
// pins a partial choice, pinMatched and pinned carry the first startable
// entry that matches the pin, with the cursor steps a spawn of it may advance:
// the pinned pick only moves the cursor when it is the entry the unpinned walk
// would have picked (the pool is consumed in rotation order either way), so a
// pin that reaches past the cursor's entry leaves the cursor alone.
type roleSpawnWalk struct {
	selection  roleSpawnSelection
	available  bool
	pinMatched bool
	pinned     roleSpawnSelection
}

func (s *Server) nextRoleSpawnDefault(ctx context.Context, projectID, roleKey, requestedMachineID string) (roleSpawnSelection, bool, error) {
	walk, err := s.walkRoleSpawnDefaults(ctx, projectID, roleKey, requestedMachineID, nil)
	return walk.selection, walk.available, err
}

func (s *Server) walkRoleSpawnDefaults(ctx context.Context, projectID, roleKey, requestedMachineID string, pin *spawnPin) (roleSpawnWalk, error) {
	defaults, err := s.Store.RoleSpawnDefaults(ctx, projectID, roleKey)
	if err != nil {
		return roleSpawnWalk{}, err
	}
	walk := roleSpawnWalk{selection: roleSpawnSelection{Defaults: defaults}}
	n := len(defaults.DefaultAgents)
	if n == 0 {
		return walk, nil
	}
	start := int(defaults.NextPosition % int64(n))
	// A priority pool always starts at its first entry: no cursor moves it, so the first entry that is not skipped wins.
	if defaults.PickMode == "randomly" || defaults.PickMode == "priority" {
		start = 0
	}
	available := []roleSpawnSelection{}
	pinAvailable := []roleSpawnSelection{}
	var skipped []store.SpawnSkip
	var fallback *roleSpawnSelection
	pinnedOffset := -1
	unpinnedOffset := -1
	// How many skipped entries the walk had recorded when each pick was made: a pool entry rejected after the pick in rotation
	// order was never passed over by this spawn, so it must not be reported (the next spawn skips it and says so then). A random
	// pick is made after the whole walk, so every rejected entry was passed over and the pick reports the whole list.
	unpinnedPickSkips := -1
	pinnedPickSkips := -1
	for offset := 0; offset < n; offset++ {
		choice := defaults.DefaultAgents[(start+offset)%n]
		launcher, err := s.Store.SpawnDefaultLauncher(ctx, choice.LauncherID)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return roleSpawnWalk{}, err
		}
		if !launcher.Enabled {
			continue
		}
		if requestedMachineID != "" && launcher.MachineID != requestedMachineID {
			continue
		}
		if err := s.Store.CheckMachineProject(ctx, projectID, launcher.MachineID); err != nil {
			if errors.Is(err, store.ErrMachineScope) {
				continue
			}
			return roleSpawnWalk{}, err
		}
		variant := launcherAlias(launcher.Name)
		if _, _, err := s.selectedMachineForProject(ctx, projectID, launcher.MachineID, launcher.Tool, variant, choice.LauncherID); err != nil {
			if errors.Is(err, ErrMachineUnavailable) || errors.Is(err, errLauncherUnavailable) ||
				errors.Is(err, errDockerBindUnavailable) || errors.Is(err, errRemoteMachinesDisabled) || errors.Is(err, sql.ErrNoRows) {
				continue
			}
			return roleSpawnWalk{}, err
		}
		folder, err := s.Store.ProjectMachineFolder(ctx, projectID, launcher.MachineID)
		if errors.Is(err, sql.ErrNoRows) || folder == "" && err == nil {
			continue
		}
		if err != nil {
			return roleSpawnWalk{}, err
		}
		if _, listed, err := s.checkSpawnModel(ctx, launcher.MachineID, launcher.Tool, variant, choice.LauncherID, choice.Model); err != nil {
			return roleSpawnWalk{}, err
		} else if !listed {
			continue
		}
		item := roleSpawnSelection{Choice: choice, Defaults: defaults, Steps: int64(offset + 1), Request: spawnRequest{
			MachineID: launcher.MachineID, Tool: launcher.Tool, Variant: variant, LauncherID: choice.LauncherID, Model: choice.Model,
		}}
		provider := snapshotProvider(launcher.Tool)
		// A provider login the usage snapshot already knows is rejected would kill the agent at once: pick the next healthy entry in
		// rotation order instead, and remember the first skipped one in case every entry turns out unhealthy.
		skipReason := ""
		skipDetail := ""
		if s.providerLoginRejected(provider) {
			skipReason = "login_rejected"
		} else if s.providerUsageLimited(ctx, launcher.MachineID, launcher.Tool) {
			// A provider at its usage cap would stop the agent's first turn as well: the snapshot reads an exhausted window for the active
			// profile, or the store still holds the provider limit the tool's last turn on this machine met. Skip it too and say why, naming
			// the provider the snapshot reports (pi serves ollama-cloud). A transient 429 without an exhausted window is not a cap and stays
			// eligible.
			skipReason = "usage_limited"
		} else if prelimited, detail := s.providerUsagePrelimit(ctx, projectID, launcher.Tool); prelimited {
			// A provider near its limit would likely stop the agent's first turn too: the project's prelimit threshold (default 90)
			// passes an entry over when its latest fresh reading puts any session or weekly window at or above the threshold. Only a
			// fresh `ok` reading counts (no reading, no skip); the detail names the windows and when they reset.
			skipReason, skipDetail = "usage_prelimit", detail
		}
		if skipReason != "" {
			skipped = append(skipped, store.SpawnSkip{LauncherID: choice.LauncherID, Tool: launcher.Tool,
				Variant: variant, Model: choice.Model, Provider: snapshotProvider(launcher.Tool), Reason: skipReason, Detail: skipDetail})
			if fallback == nil {
				fallback = &item
				unpinnedOffset = offset
			}
			continue
		}
		// A healthy entry. The unpinned track takes the first one in rotation order (or collects them all for a random pick); the
		// pinned track does the same over the entries that match the pin.
		if unpinnedOffset < 0 {
			unpinnedOffset = offset
		}
		matches := false
		if pin == nil {
			matches = true
		} else if pinMatchesChoice(*pin, choice, launcher) {
			matches = true
		} else if pin.Model != "" && pin.Model != choice.Model {
			// A model-only pin may name the model the way a caller does — a friendly label or a case difference — while the pool
			// entry stores the harness slug: resolve the pin's model against the entry's harness models the way a final spawn
			// resolves it (resolveHarnessModel), and match the entry whose model it names. A name that resolves to nothing or to
			// several models matches no entry here and keeps its own refusal in the request's model check.
			resolved, listed, err := s.checkSpawnModel(ctx, launcher.MachineID, launcher.Tool, variant, choice.LauncherID, pin.Model)
			var ambiguous ambiguousModelError
			if err != nil && !errors.As(err, &ambiguous) {
				return roleSpawnWalk{}, err
			}
			matches = err == nil && listed && resolved == choice.Model
		}
		if defaults.PickMode == "randomly" {
			available = append(available, item)
			if matches {
				pinAvailable = append(pinAvailable, item)
			}
		} else {
			if walk.selection.Request.Model == "" {
				walk.selection = item
				walk.available = true
				unpinnedOffset = offset
				unpinnedPickSkips = len(skipped)
			}
			if matches && !walk.pinMatched {
				walk.pinMatched = true
				walk.pinned = item
				pinnedOffset = offset
				pinnedPickSkips = len(skipped)
			}
			if pin == nil && walk.available {
				// The unpinned pick is made and no pin waits to be filled: no later entry can change this spawn (the pick, its skip
				// prefix and its cursor step are all fixed, and the all-unhealthy fallback only runs without a pick), so stop the walk
				// here instead of spending the remaining entries' launcher, machine and usage checks on a pick that is already taken.
				// A random pool keeps walking: it collects every healthy entry before it picks one.
				break
			}
		}
	}
	if defaults.PickMode == "randomly" {
		if len(available) > 0 {
			pick, err := rand.Int(rand.Reader, big.NewInt(int64(len(available))))
			if err != nil {
				return roleSpawnWalk{}, err
			}
			at := int(pick.Int64())
			walk.selection, walk.available, unpinnedOffset, unpinnedPickSkips = available[at], true, -1, len(skipped)
		}
		if pin != nil && len(pinAvailable) > 0 {
			pick, err := rand.Int(rand.Reader, big.NewInt(int64(len(pinAvailable))))
			if err != nil {
				return roleSpawnWalk{}, err
			}
			at := int(pick.Int64())
			picked := pinAvailable[at]
			picked.Steps = 0 // a random pick never moves the cursor; only an in_turn pool does
			walk.pinMatched, walk.pinned = true, picked
			pinnedPickSkips = len(skipped)
		}
	}
	if walk.available && unpinnedPickSkips >= 0 {
		walk.selection.Skipped = skippedPrefix(skipped, unpinnedPickSkips)
	}
	if fallback != nil && !walk.available {
		// Every entry the pool could start was login-rejected: fall back to today's pick (the first skipped entry in rotation order) and
		// say that everything was unhealthy, instead of looping or refusing a spawn the old code would have made.
		fallback.Skipped = skipped
		fallback.AllUnhealthy = true
		walk.selection, walk.available = *fallback, true
	}
	if walk.pinMatched {
		// The pinned pick advances the cursor only when it is the entry the unpinned walk picked; otherwise the pool's rotation is left
		// for the next unpinned spawn (Steps 0, and the spawn guards the advance).
		if pinnedOffset >= 0 && pinnedOffset == unpinnedOffset {
			walk.pinned.Steps = int64(pinnedOffset + 1)
		} else {
			walk.pinned.Steps = 0
		}
		walk.pinned.Skipped = skippedPrefix(skipped, pinnedPickSkips)
	}
	return walk, nil
}

// skippedPrefix copies the skipped entries the walk had recorded up to a pick (three-index so no later append can alias into a
// reported slice); the fallback that reports every entry unhealthy keeps the whole list instead.
func skippedPrefix(skipped []store.SpawnSkip, upto int) []store.SpawnSkip {
	if upto <= 0 {
		return nil
	}
	return skipped[:upto:upto]
}

func (s *Server) projectRoleSpawnDefaultNext(w http.ResponseWriter, r *http.Request) {
	projectID, roleKey := r.PathValue("project"), r.PathValue("role")
	if err := s.Store.ProjectAccess(r.Context(), userID(r), projectID); err != nil {
		definitionError(w, err)
		return
	}
	machineID := r.URL.Query().Get("machine_id")
	item, available, err := s.nextRoleSpawnDefault(r.Context(), projectID, roleKey, machineID)
	if err != nil {
		definitionError(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"available": available, "configured": len(item.Defaults.DefaultAgents) > 0,
		"choice": item.Choice, "machine_id": item.Request.MachineID, "tool": item.Request.Tool,
		"variant": item.Request.Variant, "launcher_id": item.Request.LauncherID, "model": item.Request.Model})
}
