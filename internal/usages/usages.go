// Package usages reads local harness credentials and publishes usage snapshots.
// The Reader never refreshes tokens or writes to credential paths; the only
// refresher is TargetRefresher (target_refresher.go), which the server runs on a
// migrated install.
package usages

import (
	"context"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

type Pace struct {
	ExpectedPercent float64  `json:"expected_percent"`
	DeltaPercent    float64  `json:"delta_percent"`
	State           string   `json:"state"`
	EtaSeconds      *float64 `json:"eta_seconds,omitempty"`
	LastsToReset    bool     `json:"lasts_to_reset,omitempty"`
}
type Credits struct {
	Label      string  `json:"label,omitempty"`
	Balance    float64 `json:"balance"`
	SpendLimit float64 `json:"spend_limit,omitempty"`
}
type Window struct {
	Key                   string     `json:"key"`
	PercentUsed           float64    `json:"percent_used"`
	ResetAt               *time.Time `json:"reset_at,omitempty"`
	WindowDurationSeconds int64      `json:"window_duration_seconds,omitempty"`
	Pace                  *Pace      `json:"pace,omitempty"`
	// History is attached to API output only (see history.go); it is not part
	// of the persisted snapshot.
	History []HistoryPoint `json:"history,omitempty"`
	// RejectedAt is attached to API output only, beside History: when the
	// profile's current or last rejection episode was first seen (unix
	// seconds, zero when there is none). A gap in the samples that a
	// rejected login left can be marked as such; ordinary gaps (the server
	// being down) carry nothing.
	RejectedAt int64 `json:"rejected_at,omitempty"`
}
type Profile struct {
	ProfileName     string `json:"profile_name"`
	AlertIdentity   string `json:"-"`
	AlertCredential string `json:"-"`
	// ToolMigrated says the profile's tool is on the token-copy model (the
	// server refreshes its credentials), where the expiry badge and the
	// expiry alert apply; the link model's logins are the CLI's own to renew.
	ToolMigrated   bool       `json:"-"`
	Active         bool       `json:"active"`
	HasCredentials bool       `json:"has_credentials"`
	Email          string     `json:"email,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	// LoginSource names where the login was read from, for the profile row:
	// "file" (the credentials file) or "keychain" (the macOS Keychain
	// fallback). Empty means the ordinary file story or no login at all; it
	// names no credential and is dropped from an admin's redacted snapshot
	// (ForAdmin), which never says how an account signs in.
	LoginSource string `json:"login_source,omitempty"`
	Status      string `json:"status"`
	// NeedsLogin is the server's judgement that a stored account needs a new
	// login or forced install: its refresh token is parked, or its access token
	// expired while the tool's refresh path is blocked, even if it is also
	// backing off after refresh_failed. It is false for a bare expired token
	// (including one only backing off after refresh_failed) and on the link
	// model. A stored profile always holds a full credential.
	// switcher.OverlayUsages sets it.
	NeedsLogin    bool       `json:"needs_login,omitempty"`
	Plan          string     `json:"plan,omitempty"`
	Windows       []Window   `json:"windows,omitempty"`
	Credits       *Credits   `json:"credits,omitempty"`
	LastRefreshAt *time.Time `json:"last_refresh_at,omitempty"`
	Stale         bool       `json:"stale,omitempty"`
	// RetryAt is when a backing-off profile is next fetched; the web app says it
	// in local time so it does not read it out of Error.
	// ErrorKind classifies a failure once, so a reader need not search Error:
	// rate_limited (HTTP 429), fetch_failed (any other failed fetch) or token_expired.
	ErrorKind   string                 `json:"error_kind,omitempty"`
	RetryAt     *time.Time             `json:"retry_at,omitempty"`
	Error       string                 `json:"error,omitempty"`
	ErrorDetail *providers.ErrorDetail `json:"error_detail,omitempty"`
	// TokenTail is the last six hex characters of the SHA-256 of the
	// credential a rejected fetch sent (see tokenTail): never the credential
	// itself, never a prefix of it. It is set only on a rejected snapshot and
	// is never serialized — not to cache.json, not to the API.
	TokenTail string `json:"-"`
}
type Provider struct {
	ProviderName     string    `json:"provider_name"`
	Label            string    `json:"label"`
	OrderNumber      int       `json:"order_number"`
	Enabled          bool      `json:"enabled"`
	Available        bool      `json:"available"`
	EnterpriseHost   string    `json:"enterprise_host,omitempty"`
	TokenConfigured  bool      `json:"token_configured,omitempty"`
	CookieConfigured bool      `json:"cookie_configured,omitempty"`
	APIKeyConfigured bool      `json:"api_key_configured,omitempty"`
	AuthMode         string    `json:"auth_mode,omitempty"`
	Profiles         []Profile `json:"profiles"`
}
type Response struct {
	Providers []Provider `json:"providers"`
	Settings  struct {
		PercentDisplay         string `json:"percent_display"`
		RefreshIntervalSec     int    `json:"refresh_interval_sec"`
		AlertWarningRemaining  int    `json:"alert_warning_remaining"`
		AlertCriticalRemaining int    `json:"alert_critical_remaining"`
		// The three opt-in alert toggles (off by
		// default): the predictive pace alert, the reset notice and the
		// credential-expiry alert.
		AlertPaceEnabled        bool `json:"alert_pace_enabled"`
		AlertResetNoticeEnabled bool `json:"alert_reset_notice_enabled"`
		AlertExpiryEnabled      bool `json:"alert_expiry_enabled"`
		// TokenAutoRefresh is the "Auto-refresh tokens" setting; the claude_ key
		// is its read-only legacy alias.
		TokenAutoRefresh          bool                                 `json:"token_auto_refresh"`
		ClaudeAutoRefresh         bool                                 `json:"claude_auto_refresh"`
		TokenAutoRefreshAvailable bool                                 `json:"token_auto_refresh_available"`
		TokenAutoRefreshState     map[string]TokenAutoRefreshToolState `json:"token_auto_refresh_state"`
		WarmupMode                string                               `json:"warmup_mode"`
		WarmupSchedule            string                               `json:"warmup_schedule"`
		WarmupAvailable           bool                                 `json:"warmup_available"`
	} `json:"settings"`
	SwitcherEnabled bool `json:"switcher_enabled"`
	// CredentialAlerts are the credentials of the token-copy model that need a
	// human (a rejected refresh token, one about to expire); empty unless the
	// refresher is on.
	CredentialAlerts []CredentialAlert `json:"credential_alerts,omitempty"`
}

// Reader keeps only normalized usage data. The cache never contains tokens.
type Reader struct {
	mu                 sync.RWMutex
	cachePath          string
	claudePath         string
	codexPath          string
	claudeURL          string
	codexURL           string
	client             *http.Client
	response           Response
	generation         uint64
	extra              *providers.Store
	extraOwners        map[string]string
	pendingExtra       map[string]bool
	providerGeneration map[string]uint64
	copilotEmailScope  string
	copilotEmailAt     time.Time
	copilotEmail       string
	onUpdate           func()
	tokenSetting       *TokenSetting
	credentialAlerts   func() []CredentialAlert
	// rejectionTimes, when set, says when each profile's current or last
	// rejection episode was first seen (the alert tracker's state); the
	// snapshot turns it into the windows' RejectedAt for the chart.
	rejectionTimes func() map[string]time.Time
	// refreshActivity, when set, says whether a credential refresh of the
	// tool is in flight or finished within the last minute: a poll rejected
	// inside that window may have used the login the refresh is replacing.
	refreshActivity func(tool string) bool
	forceMu         sync.Mutex
	lastForce       time.Time
	forceCooldown   time.Duration
	// profiles lists switcher profiles whose read-only usage is kept in
	// response.Providers[i].Profiles[1:] (index 0 is the live account);
	// activePrint is the fingerprint of the live credentials behind each
	// provider's last active snapshot.
	profiles     ProfileLister
	profileLock  func(func() error) error
	activePrint  map[string]string
	backoff      map[string]backoffState
	liveBackoff  map[string]backoffState
	liveInFlight map[string]uint64
	liveAttempt  uint64
	// handedOff remembers the rows a switch just handed to the profiles that
	// stopped being live, so a stored refresh whose list of inactive profiles
	// was read before the switch does not drop them (see refreshStored). It
	// holds one note per handed profile: two switches in a row hand two rows.
	handedOff   map[string]map[string]time.Time
	pollLog     map[string]time.Time
	history     map[string][]HistoryPoint
	historyPath string
	now         func() time.Time
}

func New(cacheDir string) (*Reader, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	claudeDir := os.Getenv("CLAUDE_CONFIG_DIR")
	if claudeDir == "" {
		claudeDir = filepath.Join(home, ".claude")
	}
	codexDir := os.Getenv("CODEX_HOME")
	if codexDir == "" {
		codexDir = filepath.Join(home, ".codex")
	}
	r := &Reader{
		cachePath:          filepath.Join(cacheDir, "cache.json"),
		claudePath:         filepath.Join(claudeDir, ".credentials.json"),
		codexPath:          filepath.Join(codexDir, "auth.json"),
		claudeURL:          "https://api.anthropic.com/api/oauth/usage",
		codexURL:           "https://chatgpt.com/backend-api/wham/usage",
		client:             providers.NewUsageHTTPClient(12 * time.Second),
		extra:              providers.NewStore(cacheDir),
		extraOwners:        map[string]string{},
		pendingExtra:       map[string]bool{},
		providerGeneration: map[string]uint64{},
		forceCooldown:      MinForceCooldown,
		activePrint:        map[string]string{},
		backoff:            map[string]backoffState{},
		liveBackoff:        map[string]backoffState{},
		liveInFlight:       map[string]uint64{},
		handedOff:          map[string]map[string]time.Time{},
		pollLog:            map[string]time.Time{},
		history:            map[string][]HistoryPoint{},
		historyPath:        historyPathFor(cacheDir),
		now:                time.Now,
	}
	r.response = defaultResponse()
	r.loadHistory()
	if data, err := os.ReadFile(r.cachePath); err == nil {
		var saved Response
		if json.Unmarshal(data, &saved) == nil {
			for i := 0; i < 2; i++ {
				if i < len(saved.Providers) && len(saved.Providers[i].Profiles) > 0 {
					for j, p := range saved.Providers[i].Profiles {
						p.Stale = true
						if j == 0 {
							r.response.Providers[i].Profiles[0] = p
						} else {
							r.response.Providers[i].Profiles = append(r.response.Providers[i].Profiles, p)
						}
					}
				}
			}
		}
	}
	if cfg, err := r.extra.LoadConfig(); err == nil {
		decorateResponse(&r.response, cfg)
	}
	return r, nil
}

func defaultResponse() Response {
	r := Response{Providers: []Provider{
		{ProviderName: "codex", Label: "Codex", OrderNumber: 0, Enabled: true, Available: true, Profiles: []Profile{{ProfileName: "local", Active: true, Status: "not_configured"}}},
		{ProviderName: "claude-code", Label: "Claude Code", OrderNumber: 1, Enabled: true, Available: true, Profiles: []Profile{{ProfileName: "local", Active: true, Status: "not_configured"}}},
		{ProviderName: "github-copilot", Label: "GitHub Copilot", OrderNumber: 2, Available: true, Profiles: []Profile{{ProfileName: "local", Active: true, Status: "not_configured"}}},
		{ProviderName: "mistral", Label: "Mistral", OrderNumber: 3, Available: true, Profiles: []Profile{{ProfileName: "local", Active: true, Status: "not_configured"}}},
		{ProviderName: "ollama-cloud", Label: "Ollama Cloud", OrderNumber: 4, Available: true, Profiles: []Profile{{ProfileName: "local", Active: true, Status: "not_configured"}}},
	}}
	r.Settings.PercentDisplay = "left"
	r.Settings.RefreshIntervalSec = 120
	r.Settings.AlertWarningRemaining = 20
	r.Settings.AlertCriticalRemaining = 10
	return r
}

// Snapshot returns an independent value safe for concurrent JSON encoding.
func (r *Reader) Snapshot() Response {
	cfg, configErr := r.extra.LoadConfig()
	names := r.liveHistoryNames()
	// The rejection times come from the alert tracker, which may be mid-Observe
	// holding its own lock: they are read before the Reader takes its lock.
	r.mu.RLock()
	rejectionSource := r.rejectionTimes
	r.mu.RUnlock()
	var rejections map[string]time.Time
	if rejectionSource != nil {
		rejections = rejectionSource()
	}
	r.mu.Lock()
	if configErr == nil {
		for i := range r.response.Providers {
			if pc, present := cfg.Providers[r.response.Providers[i].ProviderName]; present {
				r.response.Providers[i].Enabled = pc.Enabled
			}
		}
	}
	out := r.response
	out.Providers = append([]Provider(nil), out.Providers...)
	cutoff := r.now().Add(-historySpan)
	for i := range out.Providers {
		out.Providers[i].Profiles = append([]Profile(nil), out.Providers[i].Profiles...)
		for j := range out.Providers[i].Profiles {
			p := &out.Providers[i].Profiles[j]
			p.Windows = append([]Window(nil), p.Windows...)
			r.attachHistory(out.Providers[i].ProviderName, p, names)
			// The chart marks the gap a rejected login left: the first
			// rejection of the profile's current or last episode, when it is
			// still inside the history span. A profile the tracker does not
			// know (or whose episode aged out) carries nothing, so an
			// ordinary gap stays unmarked.
			if at, seen := rejections[out.Providers[i].ProviderName+"\x00"+p.ProfileName]; seen && at.After(cutoff) {
				stamp := at.Unix()
				for k := range p.Windows {
					p.Windows[k].RejectedAt = stamp
				}
			}
		}
	}
	setting := r.tokenSetting
	alerts := r.credentialAlerts
	r.mu.Unlock()
	if configErr == nil {
		decorateResponse(&out, cfg)
		out.Settings.TokenAutoRefresh = cfg.TokenAutoRefresh
		out.Settings.ClaudeAutoRefresh = cfg.TokenAutoRefresh
		out.Settings.AlertWarningRemaining = cfg.AlertWarningRemaining
		out.Settings.AlertCriticalRemaining = cfg.AlertCriticalRemaining
		out.Settings.AlertPaceEnabled = cfg.AlertPaceEnabled
		out.Settings.AlertResetNoticeEnabled = cfg.AlertResetNoticeEnabled
		out.Settings.AlertExpiryEnabled = cfg.AlertExpiryEnabled
		out.Settings.WarmupMode = cfg.WarmupMode
		out.Settings.WarmupSchedule = cfg.WarmupSchedule
	} else {
		for i := range out.Providers {
			if !out.Providers[i].Enabled {
				out.Providers[i].Profiles = []Profile{{ProfileName: "local", Active: true, Status: "disabled", HasCredentials: out.Providers[i].Profiles[0].HasCredentials}}
			}
		}
	}
	if alerts != nil {
		out.CredentialAlerts = alerts()
	}
	out.Settings.TokenAutoRefreshState = map[string]TokenAutoRefreshToolState{"claude": {Status: "off"}, "codex": {Status: "off"}}
	if setting != nil {
		out.Settings.TokenAutoRefreshAvailable = setting.Available()
		out.Settings.TokenAutoRefreshState = setting.States(out.Settings.TokenAutoRefresh)
		if out.Settings.TokenAutoRefreshAvailable && out.Settings.TokenAutoRefresh {
			for _, state := range out.Settings.TokenAutoRefreshState {
				if state.Status == "migrated" {
					out.Settings.WarmupAvailable = true
				}
			}
		}
	}
	return out
}

// SetCredentialAlerts installs the source of the response's credential_alerts.
func (r *Reader) SetCredentialAlerts(fn func() []CredentialAlert) {
	r.mu.Lock()
	r.credentialAlerts = fn
	r.mu.Unlock()
}

// SetRejectionTimes installs the source of the windows' RejectedAt: the
// alert tracker's per-profile first rejection times, keyed
// "provider\x00profile name" as the snapshot names them. The fn may lock the
// tracker, so the Reader calls it before taking its own lock.
func (r *Reader) SetRejectionTimes(fn func() map[string]time.Time) {
	r.mu.Lock()
	r.rejectionTimes = fn
	r.mu.Unlock()
}

// SetRefreshActivity installs the source of the per-tool refresh activity the
// rejected-poll retry is gated on. Nil (no refresher wired) means a rejected
// poll retries only when the credential file changed under it.
func (r *Reader) SetRefreshActivity(fn func(tool string) bool) {
	r.mu.Lock()
	r.refreshActivity = fn
	r.mu.Unlock()
}

// refreshRecent says whether a credential refresh of the tool is in flight or
// finished within the last minute: a poll rejected inside that window may have
// used the login the refresh is replacing, so it retries once before alerting.
func (r *Reader) refreshRecent(provider string) bool {
	r.mu.RLock()
	fn := r.refreshActivity
	r.mu.RUnlock()
	if fn == nil {
		return false
	}
	return fn(authTool(provider))
}

// SetTokenSetting installs the lifecycle of the token auto-refresh setting; the
// snapshot then reports its availability and per-tool state.
func (r *Reader) SetTokenSetting(t *TokenSetting) {
	r.mu.Lock()
	r.tokenSetting = t
	r.mu.Unlock()
}

// SetHTTPClient replaces the client that the provider fetches go through. A test that wants refreshes but not the provider's real servers (a
// fixture's credentials are made up) installs one that answers locally; the production client, with its timeout and retries, is the default. Set it before the first refresh.
func (r *Reader) SetHTTPClient(client *http.Client) {
	r.mu.Lock()
	r.client = client
	r.mu.Unlock()
}

// Invalidate clears the one local snapshot after a credential swap. The next
// refresh must fetch limits with the newly active account. from names the
// profile that stopped being live ("" when the switcher did not say, or there
// was none): that profile's row keeps the outgoing live snapshot — its last
// known windows, plan and credits with their age — instead of falling back to
// "No usage data yet" until the stored poller fetches the account again.
func (r *Reader) Invalidate(provider, from string) {
	names := r.liveHistoryNames()
	var outgoing *StoredProfile
	if from != "" {
		if list, err := r.profileList(); err == nil {
			for i := range list {
				if list[i].Tool == providerTool(provider) && list[i].Name == from && !list[i].Active {
					outgoing = &list[i]
					break
				}
			}
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.generation++
	_ = os.Remove(r.cachePath)
	for i := range r.response.Providers {
		if r.response.Providers[i].ProviderName == provider {
			live := r.response.Providers[i].Profiles[0]
			incomingName := names[provider]
			var incoming Profile
			hasIncoming := false
			for _, row := range r.response.Providers[i].Profiles[1:] {
				if incomingName != "" && row.ProfileName == incomingName {
					incoming, hasIncoming = row, true
					break
				}
			}
			outgoingWait, hadOutgoingWait := r.liveBackoff[provider]
			delete(r.liveBackoff, provider)
			delete(r.liveInFlight, provider)
			var carriedWait backoffState
			hadCarriedWait := false
			if incomingName != "" {
				storeKey := provider + "\x00" + incomingName
				if wait, ok := r.backoff[storeKey]; ok {
					carriedWait, hadCarriedWait = wait, true
					r.liveBackoff[provider] = wait
				}
				delete(r.backoff, storeKey)
			}
			liveRow := Profile{ProfileName: "local", Active: true, Status: "refreshing"}
			if hasIncoming {
				liveRow = incoming
				liveRow.ProfileName = "local"
				liveRow.Active = true
				liveRow.Stale = true
				liveRow.RetryAt = nil
				liveRow.AlertIdentity, liveRow.AlertCredential, liveRow.TokenTail = "", "", ""
				if hadCarriedWait {
					liveRow.Status = "backing_off"
					retryAt := carriedWait.until
					liveRow.RetryAt = &retryAt
				} else {
					liveRow.Status = "refreshing"
				}
			} else if hadCarriedWait {
				liveRow.Status = "backing_off"
				retryAt := carriedWait.until
				liveRow.RetryAt = &retryAt
			}
			// The inactive rows keep their snapshots: their accounts did not
			// change, and the stored poller refreshes them on its own cadence.
			// Only the row of the profile this switch made active goes — its
			// login is the live one now, and its old numbers would linger as a
			// duplicate of the live row.
			kept := rowsBesides(r.response.Providers[i].Profiles[1:], incomingName)
			r.response.Providers[i].Profiles = append([]Profile{liveRow}, kept...)
			if outgoing != nil {
				if hadOutgoingWait {
					r.backoff[provider+"\x00"+outgoing.Name] = outgoingWait
				}
				r.handOffLocked(i, provider, *outgoing, live)
			}
			// Without switcher profiles the live account changed, so its past
			// "local" samples belong to another login. With them the series are
			// kept per profile name and a switch must not drop any.
			if _, managed := names[provider]; !managed {
				r.forgetHistoryLocked(provider, "local")
			}
		}
	}
	r.signalLocked()
}

// profileList reads the switcher's profile list without holding r.mu; callers
// copy what they need before taking the lock.
func (r *Reader) profileList() ([]StoredProfile, error) {
	r.mu.RLock()
	lister := r.profiles
	r.mu.RUnlock()
	if lister == nil {
		return nil, errors.New("no switcher profiles")
	}
	return lister()
}

// providerTool maps a usage provider to the switcher tool that owns it.
func providerTool(provider string) string {
	if provider == providers.ProviderClaudeCode {
		return "claude"
	}
	return "codex"
}

// rowsBesides copies kept rows, dropping the one whose name is apart (the
// profile a switch just made active, "" keeps everything).
func rowsBesides(rows []Profile, apart string) []Profile {
	if apart == "" {
		return rows
	}
	kept := make([]Profile, 0, len(rows))
	for _, row := range rows {
		if row.ProfileName != apart {
			kept = append(kept, row)
		}
	}
	return kept
}

// handOffLocked moves the outgoing live snapshot onto the row of the profile
// that just stopped being live, marked stale: the data predates the switch.
// It adds no history sample — the samples were recorded under this profile's
// name all along, and re-recording the old numbers at now would draw a flat
// stretch nobody measured. Callers hold r.mu.
func (r *Reader) handOffLocked(i int, provider string, outgoing StoredProfile, live Profile) {
	if live.ProfileName != "local" || (len(live.Windows) == 0 && live.Credits == nil && live.LastRefreshAt == nil) {
		return
	}
	handed := live
	handed.ProfileName = outgoing.Name
	handed.Active = false
	handed.HasCredentials = outgoing.HasCredentials
	if outgoing.Email != "" {
		handed.Email = outgoing.Email
	}
	if outgoing.ExpiresAt != nil {
		handed.ExpiresAt = outgoing.ExpiresAt
	}
	// The handed login now lives in the profile's stored copy, a file; the
	// live row's source said where the live login was read from.
	if provider == providers.ProviderClaudeCode {
		handed.LoginSource = "file"
	} else {
		handed.LoginSource = ""
	}
	handed.Stale = true
	handed.AlertIdentity, handed.AlertCredential, handed.TokenTail = "", "", ""
	profiles := r.response.Providers[i].Profiles
	replaced := false
	for j := 1; j < len(profiles); j++ {
		if profiles[j].ProfileName == handed.ProfileName {
			profiles[j], replaced = handed, true
			break
		}
	}
	if !replaced {
		r.response.Providers[i].Profiles = append(profiles, handed)
	}
	notes, ok := r.handedOff[provider]
	if !ok {
		notes = map[string]time.Time{}
		r.handedOff[provider] = notes
	}
	notes[handed.ProfileName] = r.now()
	r.persistLocked()
}

func (r *Reader) Run(ctx context.Context) {
	r.Refresh(ctx)
	knownProfiles, haveProfiles := r.profileNames()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	last := r.now()
	lastConfigError := ""
	r.mu.RLock()
	lastGeneration := r.generation
	r.mu.RUnlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			knownProfiles, haveProfiles, last, lastConfigError, lastGeneration = r.pollTick(ctx, r.now(), knownProfiles, haveProfiles, last, lastConfigError, lastGeneration)
		}
	}
}

func (r *Reader) pollTick(ctx context.Context, now time.Time, knownProfiles map[string]bool, haveProfiles bool, last time.Time, lastConfigError string, lastGeneration uint64) (map[string]bool, bool, time.Time, string, uint64) {
	if current, ok := r.profileNames(); ok {
		if haveProfiles && !sameProfileNames(knownProfiles, current) {
			for key := range knownProfiles {
				if !current[key] {
					tool, name, _ := strings.Cut(key, "\x00")
					provider := tool
					if tool == "claude" {
						provider = providers.ProviderClaudeCode
					}
					r.ForgetProfile(provider, name)
				}
			}
			// A newly added or removed empty profile may have no cached usage
			// row, but Settings still needs a fresh switcher list.
			r.NotifyChanged()
		}
		knownProfiles, haveProfiles = current, true
	}
	cfg, err := r.extra.LoadConfig()
	if err != nil && err.Error() != lastConfigError {
		log.Printf("usages: config read failed, using defaults: %v", err)
		lastConfigError = err.Error()
	} else if err == nil {
		lastConfigError = ""
	}
	r.mu.RLock()
	generation := r.generation
	r.mu.RUnlock()
	if generation != lastGeneration || now.Sub(last) >= time.Duration(cfg.RefreshIntervalSec)*time.Second {
		r.mu.Lock()
		r.pendingExtra = map[string]bool{}
		r.mu.Unlock()
		r.Refresh(ctx)
		last = now
		lastGeneration = generation
	} else {
		r.mu.Lock()
		pending := r.pendingExtra
		r.pendingExtra = map[string]bool{}
		r.mu.Unlock()
		r.pollLiveChanges(ctx)
		for _, key := range providers.KnownProviders() {
			if pending[key] {
				r.RefreshProvider(ctx, key)
			}
		}
	}
	return knownProfiles, haveProfiles, last, lastConfigError, lastGeneration
}

// Refresh reads credential files, then only sends GETs with unexpired access tokens.
func (r *Reader) Refresh(ctx context.Context) {
	for i := 0; i < 2; i++ {
		r.refreshLocalOne(ctx, i)
		r.refreshStored(ctx, i)
	}
	r.refreshExtra(ctx)
}

func (r *Reader) refreshLocalOne(ctx context.Context, i int) {
	r.refreshLocalOneWithOptions(ctx, i, false)
}

func (r *Reader) refreshLocalOneWithOptions(ctx context.Context, i int, force bool) {
	key := []string{providers.ProviderCodex, providers.ProviderClaudeCode}[i]
	if cfg, err := r.extra.LoadConfig(); err == nil {
		if pc, configured := cfg.Providers[key]; configured && !pc.Enabled {
			return
		}
	} else {
		r.mu.RLock()
		enabled := r.response.Providers[i].Enabled
		r.mu.RUnlock()
		if !enabled {
			return
		}
	}
	r.mu.Lock()
	if _, busy := r.liveInFlight[key]; busy {
		r.mu.Unlock()
		return
	}
	if !force && r.now().Before(r.liveBackoff[key].until) {
		r.mu.Unlock()
		return
	}
	generation := r.generation
	providerGeneration := r.providerGeneration[key]
	r.liveAttempt++
	attempt := r.liveAttempt
	r.liveInFlight[key] = attempt
	r.mu.Unlock()
	fetch := []func(context.Context) (Profile, error){r.fetchCodex, r.fetchClaude}[i]
	livePath := []string{r.codexPath, r.claudePath}[i]
	printBefore := fileFingerprint(livePath)
	p, err := fetch(ctx)
	// A poll the provider just rejected may have used the login a refresh is
	// replacing — but only then: the retry is worth a second request only
	// inside the revocation window, which is when the credential file changed
	// under the poll (the rotation committed while the request ran) or a
	// refresh of the tool is in flight or finished within the last minute (the
	// window before the file shows it). One retry with the current login keeps
	// the rejection — and the alert it would raise, naming the old token — out
	// of that window; the alert only fires when the current login is rejected
	// too. Exactly one retry per poll.
	if rejectedLogin(p) {
		retryPrint := fileFingerprint(livePath)
		if retryPrint != printBefore || r.refreshRecent(key) {
			retried, rerr := fetch(ctx)
			if !rejectedLogin(retried) || rerr == nil {
				// The retry is the result this poll reports, and the login the
				// file held at its read is the baseline the late-drop check
				// judges: a retry inside the window would otherwise be dropped
				// as stale and its alert — when the retry is rejected too —
				// would never fire or would name the token already replaced.
				p, err, printBefore = retried, rerr, retryPrint
			}
		}
	}
	// The harness may have rotated the file, or the owner switched accounts,
	// while the request was in flight: that result describes a login that is no
	// longer live, so drop it. The next poll tick sees the new fingerprint.
	printAfter := fileFingerprint(livePath)
	names := r.liveHistoryNames()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.liveInFlight[key] == attempt {
		delete(r.liveInFlight, key)
	}
	if generation != r.generation || providerGeneration != r.providerGeneration[key] || printBefore != printAfter {
		return
	}
	r.migrateLocalHistoryLocked(names)
	r.activePrint[key] = printAfter
	previous := r.response.Providers[i].Profiles[0]
	transient := err != nil && (p.Status == "fetch_error" || p.Status == "timeout")
	if transient {
		failures := r.liveBackoff[key].fails + 1
		retryAt := backoffUntil(r.now(), failures, retryAfterOf(p))
		r.liveBackoff[key] = backoffState{fails: failures, until: retryAt}
		p.Status = "backing_off"
		p.RetryAt = &retryAt
		p.Error = "Usage endpoint failed; retrying after " + retryAt.UTC().Format("15:04") + " UTC (" + p.Error + ")"
	} else {
		delete(r.liveBackoff, key)
	}
	if err != nil {
		p.Windows = previous.Windows
		p.Plan = previous.Plan
		p.Credits = previous.Credits
		p.LastRefreshAt = previous.LastRefreshAt
		p.Stale = len(previous.Windows) > 0
		// A login that is simply absent is the quiet state of a provider the
		// host does not use, not a failed poll: only a poll that went out with
		// a login logs its failure.
		if p.HasCredentials {
			r.logPollFailureLocked(key, "local", p)
		}
	} else if rejectedLogin(p) {
		// The provider answered, and rejected the login: a failed poll that
		// carries no error, so it must not clear the rate-limit window.
		r.logPollFailureLocked(key, "local", p)
	} else {
		delete(r.pollLog, key+"\x00local")
	}
	r.response.Providers[i].Profiles[0] = p
	r.recordHistoryLocked(key, p, historySeries(key, p, names))
	if data, marshalErr := json.Marshal(r.response); marshalErr == nil {
		_ = writeCache(r.cachePath, data)
	}
	r.signalLocked()
}

func writeCache(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".usage-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err != nil {
		f.Close()
		return err
	}
	if _, err = f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func (r *Reader) fetchCodex(ctx context.Context) (Profile, error) {
	base := Profile{ProfileName: "local", Active: true, Status: "auth_missing"}
	login, err := providers.ReadCodexLogin(r.codexPath)
	if err != nil {
		return failedLogin(base, "Codex credentials unavailable", err)
	}
	provider := providers.NewCodexProviderWith(providers.CodexOptions{AuthPath: r.codexPath, URL: r.codexURL, Client: r.client, Now: r.now})
	return r.fetchLocal(ctx, base, login, "Codex", provider, func() (providers.Login, error) { return providers.ReadCodexLogin(r.codexPath) })
}

func (r *Reader) fetchClaude(ctx context.Context) (Profile, error) {
	base := Profile{ProfileName: "local", Active: true, Status: "auth_missing"}
	login, source, err := providers.ReadClaudeLoginSourced(r.claudePath)
	if err != nil {
		if source == "keychain" {
			// The login lives in the macOS Keychain even while it cannot be
			// read (refused, or the item is gone): the row says so.
			base.LoginSource = source
		}
		return failedLogin(base, "Claude credentials unavailable", err)
	}
	base.LoginSource = source
	provider := providers.NewClaudeCodeProviderWith(providers.ClaudeCodeOptions{AuthPath: r.claudePath, URL: r.claudeURL, Client: r.client, Now: r.now})
	return r.fetchLocal(ctx, base, login, "Claude", provider, func() (providers.Login, error) { return providers.ReadClaudeLogin(r.claudePath) })
}

// failedLogin reports a login file that is missing or unusable. The loader's
// error text never contains credential content, so it is shown as is.
func failedLogin(base Profile, fallback string, err error) (Profile, error) {
	base.Error = fallback
	if msg := strings.TrimSpace(err.Error()); msg != "" {
		base.Error = msg
	}
	return base, err
}

// fetchLocal sends one usage GET with the live access token. A token that has
// already expired is never sent: the previous snapshot stays, marked stale,
// until the harness renews its own login.
func (r *Reader) fetchLocal(ctx context.Context, p Profile, login providers.Login, name string, provider providers.UsageProvider, reread func() (providers.Login, error)) (Profile, error) {
	p.HasCredentials = true
	// Rotating access tokens must not rearm an alert in the same account and
	// cycle. A missing durable account claim leaves this fingerprint empty.
	if login.StableAccountID != "" {
		p.AlertCredential = alertHash("account\x00" + login.StableAccountID)
	}
	if login.ExpiresAt != nil {
		p.ExpiresAt = login.ExpiresAt
		if !login.ExpiresAt.After(time.Now()) {
			p.Status = "token_expired"
			p.ErrorKind = "token_expired"
			p.Error = "Stale – token expired"
			return p, errors.New(p.Error)
		}
	}
	snap, fetchErr := provider.Fetch(ctx, nil)
	var wrapped *providers.SnapshotError
	if errors.As(fetchErr, &wrapped) {
		snap = wrapped.Snapshot
	} else if fetchErr != nil {
		snap = providers.Snapshot{Status: providers.StatusFetchError, Error: name + " usage request failed."}
	}
	// The provider may have retried with a token the harness rotated into the
	// file meanwhile (Codex re-reads after a 401); redact that one too.
	secrets := []string{login.AccessToken}
	sent := login.AccessToken
	if current, err := reread(); err == nil && current.AccessToken != "" {
		secrets = append(secrets, current.AccessToken)
		sent = current.AccessToken
	}
	snap = snap.Redacted(secrets...)
	p = applySnapshot(p, snap)
	switch snap.Status {
	case providers.StatusOK:
		now := time.Now().UTC()
		p.LastRefreshAt = &now
		return p, nil
	case providers.StatusFetchError, providers.StatusTimeout:
		// Transient: the caller keeps the previous windows, marked stale.
		return p, errors.New(p.Error)
	case providers.StatusAuthMissing, providers.StatusScopeMissing:
		// The credential in the file was rejected. Keep only the tail of its
		// hash with the profile, so the episode can say which login stopped
		// working; the token itself is never kept or shown.
		p.TokenTail = tokenTail(sent)
	}
	// Rejected or unusable login (auth_missing, scope_missing): show the
	// status rather than a stale snapshot of a different state.
	return p, nil
}

func jwtExpiry(token string) *time.Time {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return nil
	}
	data, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if json.Unmarshal(data, &claims) != nil || claims.Exp <= 0 {
		return nil
	}
	t := time.Unix(claims.Exp, 0).UTC()
	return &t
}

func first(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
