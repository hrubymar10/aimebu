package usages

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/usages/providers"
)

// StoredProfile is one named account profile of the optional switcher. The
// usages package cannot import the switcher (it validates credentials with
// this package), so the server hands the Reader a lister instead.
type StoredProfile struct {
	Tool           string // "claude" or "codex"
	Name           string
	Active         bool
	CredPath       string // the stored credential copy; unused for the active profile
	HasCredentials bool
	Email          string
	ExpiresAt      *time.Time
	// SwitchedAwayAt is when the profile last stopped being active; nil when it
	// never was or the time is unknown.
	SwitchedAwayAt *time.Time
}

// ProfileLister lists every switcher profile across tools.
type ProfileLister func() ([]StoredProfile, error)

// profileNames reads the switcher's current profile names without asking usage
// endpoints. The CLI may change this set in another process while Settings is
// open, outside the server's request handlers.
func (r *Reader) profileNames() (map[string]bool, bool) {
	r.mu.RLock()
	lister := r.profiles
	r.mu.RUnlock()
	if lister == nil {
		return nil, false
	}
	list, err := lister()
	if err != nil {
		return nil, false
	}
	names := make(map[string]bool, len(list))
	for _, profile := range list {
		names[profile.Tool+"\x00"+profile.Name] = true
	}
	return names, true
}

func sameProfileNames(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

// SetProfiles enables usage snapshots for inactive switcher profiles. withLock
// is the switcher's lock: a stored credential copy is read under it so a
// switch, rename or removal cannot replace the file mid-read. Everything is
// read-only: no token is ever refreshed and no credential file is written.
func (r *Reader) SetProfiles(lister ProfileLister, withLock func(func() error) error) {
	r.mu.Lock()
	r.profiles, r.profileLock = lister, withLock
	r.mu.Unlock()
	r.migrateLocalHistory()
}

// migrateLocalHistory runs the one-time fold of "local" history series into the
// live switcher profile; it does nothing once none are left.
func (r *Reader) migrateLocalHistory() {
	names := r.liveHistoryNames()
	if len(names) == 0 {
		return
	}
	r.mu.Lock()
	r.migrateLocalHistoryLocked(names)
	r.mu.Unlock()
}

// StoredProfile returns the last read-only snapshot of an inactive profile.
func (r *Reader) StoredProfile(provider, name string) (Profile, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for i := range r.response.Providers {
		if r.response.Providers[i].ProviderName != provider {
			continue
		}
		for _, p := range r.response.Providers[i].Profiles[1:] {
			if p.ProfileName == name {
				p.Windows = append([]Window(nil), p.Windows...)
				return p, true
			}
		}
	}
	return Profile{}, false
}

// setStoredLocked records an inactive profile's snapshot after the live one
// and persists it with the rest of the cache. Callers hold r.mu.
func (r *Reader) setStoredLocked(i int, profile Profile) {
	profiles := r.response.Providers[i].Profiles
	replaced := false
	for j := 1; j < len(profiles); j++ {
		if profiles[j].ProfileName == profile.ProfileName {
			profiles[j], replaced = profile, true
			break
		}
	}
	if !replaced {
		r.response.Providers[i].Profiles = append(profiles, profile)
	}
	r.recordHistoryLocked(r.response.Providers[i].ProviderName, profile, profile.ProfileName)
	r.persistLocked()
}

// dropStoredLocked forgets snapshots of profiles that are gone or no longer
// inactive. Callers hold r.mu.
func (r *Reader) dropStoredLocked(i int, keep map[string]bool) {
	profiles := r.response.Providers[i].Profiles
	kept := profiles[:1]
	for _, p := range profiles[1:] {
		if keep[p.ProfileName] {
			kept = append(kept, p)
		}
		// The series stays: a profile that merely became the live one keeps its
		// history. ForgetProfile deletes it when the profile is removed.
	}
	if len(kept) != len(profiles) {
		r.response.Providers[i].Profiles = kept
		r.persistLocked()
	}
}

func (r *Reader) persistLocked() {
	if data, err := json.Marshal(r.response); err == nil {
		_ = writeCache(r.cachePath, data)
	}
	r.signalLocked()
}

const (
	backoffBase = 2 * time.Minute
	backoffMax  = 30 * time.Minute
)

// backoffState throttles one stored profile after transient failures
// (rate limiting, 5xx, timeouts), so many profiles cannot hammer an endpoint
// that is already unhappy. The delay doubles per consecutive failure up to
// backoffMax, a longer valid Retry-After extends it beyond that, and the state
// resets on any answer the endpoint gave on purpose.
type backoffState struct {
	fails int
	until time.Time
}

func backoffDelay(fails int) time.Duration {
	delay := backoffBase
	for i := 1; i < fails && delay < backoffMax; i++ {
		delay *= 2
	}
	if delay > backoffMax {
		delay = backoffMax
	}
	return delay
}

// retryAfterOf is the provider's typed Retry-After metadata, if any.
func retryAfterOf(p Profile) time.Duration {
	if p.ErrorDetail == nil {
		return 0
	}
	return p.ErrorDetail.RetryAfter
}

// backoffUntil is the one deadline a failed poll uses for its snapshot and its
// back-off state: the exponential delay (capped at backoffMax by backoffDelay),
// extended by a longer valid Retry-After, which therefore wins even past
// backoffMax.
func backoffUntil(now time.Time, fails int, retryAfter time.Duration) time.Time {
	delay := backoffDelay(fails)
	if retryAfter > delay {
		delay = retryAfter
	}
	return now.Add(delay)
}

// ForgetProfile drops a removed profile's cached snapshot and backoff right
// away (any profile, not only the active one), and invalidates stored fetches
// of that provider that are still in flight.
func (r *Reader) ForgetProfile(provider, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for i := range r.response.Providers {
		if r.response.Providers[i].ProviderName != provider {
			continue
		}
		r.providerGeneration[provider]++
		delete(r.backoff, provider+"\x00"+name)
		if notes, ok := r.handedOff[provider]; ok {
			delete(notes, name)
			if len(notes) == 0 {
				delete(r.handedOff, provider)
			}
		}
		delete(r.pollLog, provider+"\x00"+name)
		r.forgetHistoryLocked(provider, name)
		r.dropStoredLocked(i, func() map[string]bool {
			keep := map[string]bool{}
			for _, p := range r.response.Providers[i].Profiles[1:] {
				if p.ProfileName != name {
					keep[p.ProfileName] = true
				}
			}
			return keep
		}())
	}
}

func fingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// fileFingerprint hashes a credential file without keeping its content.
// "unreadable" stands for a missing file so a login appearing or vanishing is
// also a change.
func fileFingerprint(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "unreadable"
	}
	return fingerprint(data)
}

// liveChanged reports whether the live credentials of provider i differ from
// those behind its current active snapshot, so the poller refreshes it without
// waiting for the interval (a re-login, or the harness rotating its token).
func (r *Reader) liveChanged(i int) bool {
	if !r.providerOn(i) {
		return false
	}
	key := []string{providers.ProviderCodex, providers.ProviderClaudeCode}[i]
	path := []string{r.codexPath, r.claudePath}[i]
	r.mu.RLock()
	last, known := r.activePrint[key]
	r.mu.RUnlock()
	return known && last != fileFingerprint(path)
}

// livePollDue reports whether a live provider should be polled now: its
// back-off deadline is due, or it has no active wait and its credential file
// changed. The deadline is checked before the file fingerprint while waiting.
func (r *Reader) livePollDue(i int) bool {
	if !r.providerOn(i) {
		return false
	}
	key := []string{providers.ProviderCodex, providers.ProviderClaudeCode}[i]
	r.mu.RLock()
	state, waiting := r.liveBackoff[key]
	now := r.now()
	r.mu.RUnlock()
	if waiting {
		return !now.Before(state.until)
	}
	return r.liveChanged(i)
}

// pollLiveChanges re-polls the active snapshot of any enabled provider whose
// live credential file changed (a re-login, or the harness rotating its
// token) or whose back-off deadline is due. Stored profiles are not touched:
// they wait for the interval.
func (r *Reader) pollLiveChanges(ctx context.Context) {
	for i := 0; i < 2; i++ {
		if r.livePollDue(i) {
			r.refreshLocalOne(ctx, i)
		}
	}
}

func (r *Reader) providerOn(i int) bool {
	key := []string{providers.ProviderCodex, providers.ProviderClaudeCode}[i]
	if cfg, err := r.extra.LoadConfig(); err == nil {
		pc, configured := cfg.Providers[key]
		return !configured || pc.Enabled
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.response.Providers[i].Enabled
}

// readStored reads a stored credential copy under the switcher lock.
func (r *Reader) readStored(path string) ([]byte, error) {
	r.mu.RLock()
	withLock := r.profileLock
	r.mu.RUnlock()
	var data []byte
	read := func() (err error) {
		data, err = os.ReadFile(path)
		return err
	}
	if withLock != nil {
		if err := withLock(read); err != nil {
			return nil, err
		}
		return data, nil
	}
	return data, read()
}

// refreshStored reads usage for every inactive profile of provider i.
func (r *Reader) refreshStored(ctx context.Context, i int) {
	r.refreshStoredWithOptions(ctx, i, false)
}

func (r *Reader) refreshStoredWithOptions(ctx context.Context, i int, force bool) {
	key := []string{providers.ProviderCodex, providers.ProviderClaudeCode}[i]
	tool := []string{"codex", "claude"}[i]
	r.mu.RLock()
	lister := r.profiles
	generation := r.generation
	providerGeneration := r.providerGeneration[key]
	r.mu.RUnlock()
	if lister == nil || !r.providerOn(i) {
		return
	}
	readAt := r.now()
	list, err := lister()
	if err != nil {
		return
	}
	livePrint := fileFingerprint([]string{r.codexPath, r.claudePath}[i])
	present := map[string]bool{}
	for _, sp := range list {
		if sp.Tool != tool || sp.Active {
			continue
		}
		present[sp.Name] = true
		if ctx.Err() != nil {
			return
		}
		r.refreshStoredProfile(ctx, i, key, sp, livePrint, lister, force)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	// A switch or provider change that landed after the list read owns the
	// inactive rows now; this pass must not settle them from the old list.
	if generation != r.generation || providerGeneration != r.providerGeneration[key] {
		return
	}
	// A switch that landed while this refresh ran hands the outgoing live
	// snapshot to the profile that stopped being active; a list read before
	// that switch still calls it active, so the row must survive this pass.
	// Each note settles on its own: the next list read decides normally.
	keep := present
	keptHanded := false
	if notes, ok := r.handedOff[key]; ok {
		for name, at := range notes {
			if at.Before(readAt) {
				delete(notes, name)
				continue
			}
			if !keptHanded {
				keptHanded = true
				keep = make(map[string]bool, len(present)+len(notes))
				for name := range present {
					keep[name] = true
				}
			}
			keep[name] = true
		}
		if len(notes) == 0 {
			delete(r.handedOff, key)
		}
	}
	r.dropStoredLocked(i, keep)
	for k := range r.backoff {
		name := strings.TrimPrefix(k, key+"\x00")
		if strings.HasPrefix(k, key+"\x00") && !keep[name] {
			delete(r.backoff, k)
		}
	}
}

func (r *Reader) refreshStoredProfile(ctx context.Context, i int, key string, sp StoredProfile, livePrint string, lister ProfileLister, force bool) {
	storeKey := key + "\x00" + sp.Name
	r.mu.RLock()
	generation := r.generation
	providerGeneration := r.providerGeneration[key]
	waiting := !force && r.now().Before(r.backoff[storeKey].until)
	r.mu.RUnlock()
	if waiting {
		return
	}
	previous, _ := r.StoredProfile(key, sp.Name)

	base := Profile{ProfileName: sp.Name, HasCredentials: sp.HasCredentials, Email: sp.Email, ExpiresAt: sp.ExpiresAt, Status: "not_selected"}
	if i == 1 {
		// A stored Claude profile's login is always its own file copy; only the
		// live login can come from the macOS Keychain.
		base.LoginSource = "file"
	}
	var profile Profile
	var fetchErr error
	var credPrint string
	switch {
	case !sp.HasCredentials || sp.CredPath == "":
		profile = base
	default:
		data, err := r.readStored(sp.CredPath)
		if err != nil {
			// Lock contention or a transient read failure says nothing about the
			// login itself: keep the last snapshot and retry on the next tick.
			base.Status, base.Error = "read_error", "Stored credentials could not be read; will retry."
			profile, fetchErr = base, err
			break
		}
		credPrint = fingerprint(data)
		if credPrint == livePrint {
			// The same login as the active profile (a stale copy of the live
			// account): polling it again would only double the requests.
			base.Error = "Same login as the active profile."
			profile = base
			break
		}
		profile, fetchErr = r.fetchStoredProfile(ctx, i, base, data)
	}
	// A stored poll the provider just rejected may have used the login a
	// refresh is replacing — but only then: the retry is worth a second
	// request only inside the revocation window, which is when this profile's
	// copy changed under the poll (the rotation committed while the request
	// ran) or a refresh of the tool is in flight or finished within the last
	// minute. One retry with the login the copy holds now keeps the rejection
	// — and the bell event it would raise, naming the old token — out of that
	// window; the alert only fires when the current login is rejected too.
	// Exactly one retry per poll.
	if rejectedLogin(profile) && sp.CredPath != "" {
		if fresh, rerr := r.readStored(sp.CredPath); rerr == nil && len(fresh) > 0 {
			freshPrint := fingerprint(fresh)
			if freshPrint != credPrint || r.refreshRecent(key) {
				retried, ferr2 := r.fetchStoredProfile(ctx, i, base, fresh)
				if !rejectedLogin(retried) || ferr2 == nil {
					// The retry is the result this poll reports, and the copy's
					// state at its read is the baseline the late-drop check
					// judges, so a retry inside the window is neither dropped
					// nor reported under the token it replaced.
					profile, fetchErr, credPrint = retried, ferr2, freshPrint
				}
			}
		}
	}
	transient := fetchErr != nil && (profile.Status == "fetch_error" || profile.Status == "timeout")
	var failures int
	var retryAt time.Time
	if transient {
		r.mu.RLock()
		failures = r.backoff[storeKey].fails + 1
		r.mu.RUnlock()
		retryAt = backoffUntil(r.now(), failures, retryAfterOf(profile))
		profile.Status = "backing_off"
		profile.RetryAt = &retryAt
		profile.Error = "Usage endpoint failed; retrying after " + retryAt.UTC().Format("15:04") + " UTC (" + profile.Error + ")"
	}
	if fetchErr != nil {
		profile.Windows, profile.Plan, profile.Credits = previous.Windows, previous.Plan, previous.Credits
		profile.LastRefreshAt = previous.LastRefreshAt
		profile.Stale = len(previous.Windows) > 0
	}

	// Late results are dropped, not stored: the owner may have switched, the
	// profile may have become the active one, or its stored copy may have been
	// replaced while the request was in flight.
	if credPrint != "" {
		if data, err := r.readStored(sp.CredPath); err != nil || fingerprint(data) != credPrint {
			return
		}
	}
	if current, err := lister(); err != nil || !stillInactive(current, sp) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if generation != r.generation || providerGeneration != r.providerGeneration[key] {
		return
	}
	if transient {
		r.backoff[storeKey] = backoffState{fails: failures, until: retryAt}
	} else {
		delete(r.backoff, storeKey)
	}
	if fetchErr != nil {
		r.logPollFailureLocked(key, sp.Name, profile)
	} else if rejectedLogin(profile) {
		// The provider answered and rejected the stored login: a failed poll
		// that carries no error, so it logs like any other failure.
		r.logPollFailureLocked(key, sp.Name, profile)
	}
	r.setStoredLocked(i, profile)
}

// rejectedLogin reports whether a snapshot describes a login the provider
// rejected (auth_missing, scope_missing) rather than a successful poll: those
// come back without an error, so a caller that logs only on errors misses them.
func rejectedLogin(p Profile) bool {
	return p.HasCredentials && (p.Status == string(providers.StatusAuthMissing) || p.Status == string(providers.StatusScopeMissing))
}

// pollFailureLogInterval is the least time between two log lines about one
// profile's failed usage polls, so a long outage cannot flood the log while
// every failure stays visible on the next line after the interval passes.
// A successful poll does not clear the throttle, so an endpoint that alternates
// failures and successes still logs at most once per interval; only
// ForgetProfile clears it when the profile is removed.
const pollFailureLogInterval = 5 * time.Minute

// logPollFailureLocked logs one rate-limited line per failed usage poll, with
// the login and the failure's class. Callers hold r.mu.
func (r *Reader) logPollFailureLocked(key, name string, p Profile) {
	at := key + "\x00" + name
	now := r.now()
	if last, ok := r.pollLog[at]; ok && now.Sub(last) < pollFailureLogInterval {
		return
	}
	r.pollLog[at] = now
	log.Printf("usages: %s/%s: usage poll failed: %s", key, name, pollFailureCause(p))
}

// pollFailureCause names why a usage poll failed, from the class the snapshot
// already carries (its error kind, or its status when unclassified) and the
// HTTP status when the provider reported one. It is always a class, never a
// token or a provider response body.
func pollFailureCause(p Profile) string {
	kind := p.ErrorKind
	if kind == "" {
		kind = p.Status
	}
	if kind == "" {
		kind = "unknown"
	}
	if p.ErrorDetail != nil {
		for key, value := range p.ErrorDetail.Fields {
			if strings.HasSuffix(key, ".http_status") {
				if code := httpStatusCode(value); code != "" {
					return kind + " (HTTP " + code + ")"
				}
			}
		}
	}
	return kind
}

// httpStatusCode reads the digits of an "http_429"-style error field, and
// returns "" when the value is not a numeric status, matching the page's
// /^http_\d+$/ helper.
func httpStatusCode(value string) string {
	if !strings.HasPrefix(value, "http_") {
		return ""
	}
	code := strings.TrimPrefix(value, "http_")
	if code == "" {
		return ""
	}
	for _, digit := range code {
		if digit < '0' || digit > '9' {
			return ""
		}
	}
	return code
}

func stillInactive(list []StoredProfile, sp StoredProfile) bool {
	for _, current := range list {
		if current.Tool == sp.Tool && current.Name == sp.Name {
			return !current.Active
		}
	}
	return false
}

// fetchStoredProfile sends one usage GET with a stored profile's access token,
// held in memory (data). A token already past its expiry is never sent.
func (r *Reader) fetchStoredProfile(ctx context.Context, i int, base Profile, data []byte) (Profile, error) {
	var login providers.Login
	var err error
	var provider providers.UsageProvider
	var name string
	if i == 0 {
		name = "Codex"
		login, err = providers.ParseCodexLogin(data)
		provider = providers.NewCodexProviderWith(providers.CodexOptions{AuthData: data, URL: r.codexURL, Client: r.client, Now: r.now})
	} else {
		name = "Claude"
		login, err = providers.ParseClaudeLogin(data)
		provider = providers.NewClaudeCodeProviderWith(providers.ClaudeCodeOptions{AuthData: data, URL: r.claudeURL, Client: r.client, Now: r.now})
	}
	if err != nil {
		base.Status = "auth_missing"
		base.Error = err.Error()
		return base, nil
	}
	reread := func() (providers.Login, error) { return login, nil }
	p, ferr := r.fetchLocal(ctx, base, login, name, provider, reread)
	if p.Status == "token_expired" {
		p.Error = "Stored login expired; switch to this profile and run the CLI to renew it."
		return p, errors.New(p.Error)
	}
	return p, ferr
}
