package usages

import (
	"context"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

// A switch hands the outgoing live snapshot to the profile that stopped being
// live: its row keeps the last known windows and their age, so the inactive
// account never falls back to "No usage data yet" while a snapshot exists.
func TestSwitchHandsTheLiveSnapshotToTheOutgoingProfile(t *testing.T) {
	g := newProfileRig(t)
	g.r.Refresh(context.Background())
	live, want := g.r.Snapshot().Providers[1].Profiles[0], time.Now()
	if live.Status != "ok" || len(live.Windows) != 1 || live.LastRefreshAt == nil {
		t.Fatalf("live snapshot = %+v", live)
	}
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")

	handed, ok := g.r.StoredProfile("claude-code", "main")
	if !ok {
		t.Fatal("the outgoing account lost its row")
	}
	if handed.Active || handed.ProfileName != "main" || handed.HasCredentials != true {
		t.Fatalf("handed row identity = %+v", handed)
	}
	if len(handed.Windows) != 1 || handed.Windows[0].PercentUsed != live.Windows[0].PercentUsed {
		t.Fatalf("handed windows = %+v, want the live ones", handed.Windows)
	}
	if live.Credits != nil && (handed.Credits == nil || handed.Credits.Balance != live.Credits.Balance) {
		t.Fatalf("handed credits = %+v, want the live ones", handed.Credits)
	}
	if handed.LastRefreshAt == nil || !handed.LastRefreshAt.Equal(*live.LastRefreshAt) {
		t.Fatalf("handed age = %v, want %v", handed.LastRefreshAt, live.LastRefreshAt)
	}
	if !handed.Stale {
		t.Fatal("a handed snapshot predates the switch and must read stale")
	}
	if got := g.r.Snapshot().Providers[1].Profiles[0]; got.Status != "refreshing" || got.ProfileName != "local" {
		t.Fatalf("live row after the switch = %+v", got)
	}
	if handed.LastRefreshAt.After(want.Add(time.Minute)) {
		t.Fatalf("handed age is from the future: %v", handed.LastRefreshAt)
	}
}

// A switch resets only the live row: the rows of the accounts that were
// already inactive keep their snapshots (windows, credits and their age), so
// an account whose own stored poll is backing off or failing never falls back
// to "No usage data yet" because some other account was switched.
func TestAKeepsTheOtherInactiveRowsWhenItSwitches(t *testing.T) {
	g := newProfileRig(t)
	g.addStoredProfile("other", "other-token")
	g.r.Refresh(context.Background())
	other, ok := g.r.StoredProfile("claude-code", "other")
	if !ok || other.Status != "ok" || len(other.Windows) != 1 || other.Windows[0].PercentUsed != 85 || other.LastRefreshAt == nil {
		t.Fatalf("precondition: the other inactive row = %+v ok=%v", other, ok)
	}
	fresh := *other.LastRefreshAt
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")

	kept, ok := g.r.StoredProfile("claude-code", "other")
	if !ok || len(kept.Windows) != 1 || kept.Windows[0].PercentUsed != 85 || kept.LastRefreshAt == nil || !kept.LastRefreshAt.Equal(fresh) {
		t.Fatalf("a switch must leave the other inactive row's snapshot alone: %+v ok=%v", kept, ok)
	}
	// The profile the switch made active had a stored row of its own; its login
	// is the live one now, so its old row must not linger as a duplicate.
	if _, ok := g.r.StoredProfile("claude-code", "work"); ok {
		t.Fatal("the incoming profile kept a stale duplicate row")
	}
	// The other inactive account's own stored poll now fails: the row stays,
	// backing off with the snapshot it kept through the switch.
	g.mu.Lock()
	g.fail = http.StatusInternalServerError
	g.mu.Unlock()
	g.r.refreshStored(context.Background(), 1)
	kept, ok = g.r.StoredProfile("claude-code", "other")
	if !ok || kept.Status != "backing_off" || len(kept.Windows) != 1 || kept.Windows[0].PercentUsed != 85 || !kept.Stale {
		t.Fatalf("the other inactive row after its own failed poll = %+v ok=%v", kept, ok)
	}
}

// A stored refresh that read its profile list before a switch must not drop
// the row the switch handed over when it finishes after a later refresh has
// already settled the handoff note: the older pass's list still called the
// outgoing profile active.
func TestALateStoredRefreshKeepsTheRowALaterRefreshHandedOver(t *testing.T) {
	g := newProfileRig(t)
	g.r.Refresh(context.Background())
	g.r.mu.RLock()
	origLister, origLock := g.r.profiles, g.r.profileLock
	g.r.mu.RUnlock()
	oldList, err := origLister()
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	staleRead := make(chan struct{})
	releaseOld := make(chan struct{})
	g.r.SetProfiles(func() ([]StoredProfile, error) {
		switch calls.Add(1) {
		case 1:
			return oldList, nil
		case 2:
			close(staleRead)
			<-releaseOld
			return oldList, nil
		default:
			return origLister()
		}
	}, origLock)

	oldDone := make(chan struct{})
	go func() {
		defer close(oldDone)
		g.r.refreshStored(context.Background(), 1)
	}()
	select {
	case <-staleRead:
	case <-time.After(5 * time.Second):
		t.Fatal("the older stored refresh never reached its stale lister read")
	}
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")
	g.r.refreshStored(context.Background(), 1)
	close(releaseOld)
	<-oldDone

	main, ok := g.r.StoredProfile("claude-code", "main")
	if !ok || len(main.Windows) != 1 || main.Windows[0].PercentUsed != 10 || !main.Stale {
		t.Fatalf("the row the switch handed over was lost by the late refresh: %+v ok=%v", main, ok)
	}
}

// The handed row is a bridge: a transient failure of the outgoing profile's
// own stored fetch keeps the handed windows instead of dropping the row back
// to nothing.
func TestHandedSnapshotSurvivesAStoredFetchFailure(t *testing.T) {
	g := newProfileRig(t)
	g.r.Refresh(context.Background())
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")
	if _, ok := g.r.StoredProfile("claude-code", "main"); !ok {
		t.Fatal("precondition: the handoff row is there")
	}
	// The outgoing profile's own stored copy now exists and its poll fails.
	valid := time.Now().Add(time.Hour)
	g.write(filepath.Join(filepath.Dir(g.stored), "main.json"), claudeCreds("stored-token", valid))
	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.mu.Unlock()
	g.r.refreshStored(context.Background(), 1)
	handed, ok := g.r.StoredProfile("claude-code", "main")
	if !ok || handed.Status != "backing_off" || len(handed.Windows) != 1 || handed.Windows[0].PercentUsed != 10 || !handed.Stale {
		t.Fatalf("the outgoing account's row after its own failed poll = %+v ok=%v", handed, ok)
	}
}

// A switch through a name the switcher no longer lists as an inactive profile
// (its removal, or an unknown name) hands off nothing: the row of a removed
// profile must not reappear.
func TestHandoffSkipsAProfileTheSwitcherDoesNotList(t *testing.T) {
	g := newProfileRig(t)
	g.r.Refresh(context.Background())
	g.r.Invalidate("claude-code", "removed")
	if _, ok := g.r.StoredProfile("claude-code", "removed"); ok {
		t.Fatal("a removed profile came back with the live snapshot")
	}
	g.r.Invalidate("claude-code", "")
	if _, ok := g.r.StoredProfile("claude-code", "main"); ok {
		t.Fatal("an unnamed switch invented a row")
	}
	if got := g.r.Snapshot().Providers[1].Profiles[0]; got.Status != "refreshing" {
		t.Fatalf("live row after the switch = %+v", got)
	}
}

// The live samples were recorded under the outgoing profile's name all along,
// so the handoff adds none: re-recording the old numbers at now would draw a
// flat stretch of chart that nobody measured.
func TestHandoffRecordsNoHistorySample(t *testing.T) {
	g := newProfileRig(t)
	g.r.Refresh(context.Background())
	key := "claude-code\x00main\x00session"
	before := len(g.r.history[key])
	if before == 0 {
		t.Fatal("precondition: the live samples are recorded under the profile's name")
	}
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")
	if len(g.r.history[key]) != before {
		t.Fatalf("history samples = %d, want the %d from before the switch", len(g.r.history[key]), before)
	}
}

// A refreshStored whose list of inactive profiles was read before the switch
// (it still says the outgoing profile is active) must not drop the row that
// was just handed off; once a later lister read has caught up, the normal
// rules apply and a profile that is active again or removed loses its row.
func TestTheRacingStoredRefreshKeepsTheHandedRow(t *testing.T) {
	g := newProfileRig(t)
	g.r.Refresh(context.Background())
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")
	// The stale list still says main is active, so present excludes it.
	g.mu.Lock()
	g.active = "main"
	g.mu.Unlock()
	g.r.mu.Lock()
	g.r.handedOff["claude-code"] = map[string]time.Time{"main": g.r.now().Add(time.Minute)}
	g.r.mu.Unlock()
	g.r.refreshStored(context.Background(), 1)
	if _, ok := g.r.StoredProfile("claude-code", "main"); !ok {
		t.Fatal("a stored refresh that started before the switch dropped the handed row")
	}
	// The note settles with the next lister read: main is active again, so
	// its row goes.
	g.r.mu.Lock()
	g.r.handedOff["claude-code"] = map[string]time.Time{"main": g.r.now().Add(-time.Minute)}
	g.r.mu.Unlock()
	g.mu.Lock()
	g.active = "main"
	g.mu.Unlock()
	g.r.refreshStored(context.Background(), 1)
	if _, ok := g.r.StoredProfile("claude-code", "main"); ok {
		t.Fatal("a profile the switcher made active again kept a handed row")
	}
}

// Two switches in a row hand the live snapshot to two different profiles; a
// stored refresh that started before both switches keeps both rows, each
// under its own name.
func TestTwoSwitchesKeepBothHandedRows(t *testing.T) {
	g := newProfileRig(t)
	g.addStoredProfile("third", "third-token")
	frozen := time.Now()
	g.r.now = func() time.Time { return frozen }
	g.r.Refresh(context.Background())
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")
	g.r.refreshLocalOne(context.Background(), 1) // the live row fills again
	g.mu.Lock()
	g.active = "third"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "work")

	// The lister's next read still says main is active (it was taken before
	// the switches): only the handoff notes keep main's row alive, while work
	// is a plain inactive profile of that list.
	g.mu.Lock()
	g.active = "main"
	g.mu.Unlock()
	g.r.refreshStored(context.Background(), 1)
	main, ok := g.r.StoredProfile("claude-code", "main")
	if !ok || !main.Stale || len(main.Windows) != 1 || main.Windows[0].PercentUsed != 10 {
		t.Fatalf("the first handed row did not survive the refresh: %+v ok=%v", main, ok)
	}
	if _, ok := g.r.StoredProfile("claude-code", "work"); !ok {
		t.Fatal("the second handed row did not survive the refresh")
	}
}

func TestSwitchClearsOutgoingLiveWaitAndHandsItToStoredProfile(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	g.r.now = func() time.Time { return now }
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	g.write(g.stored, claudeCreds("stored-token", far))
	ctx := context.Background()
	g.r.Refresh(ctx)

	g.mu.Lock()
	g.fail = http.StatusTooManyRequests
	g.failLive = true
	g.mu.Unlock()
	now = now.Add(5 * time.Second)
	g.r.refreshLocalOne(ctx, 1)
	live := g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "backing_off" || live.RetryAt == nil {
		t.Fatalf("live before the switch = %+v", live)
	}
	deadline := *live.RetryAt

	g.mu.Lock()
	g.active = "work"
	g.usage["incoming-token"] = 30
	g.usage["main-stored-token"] = 55
	g.mu.Unlock()
	g.write(g.live, claudeCreds("incoming-token", far))
	g.write(filepath.Join(filepath.Dir(g.stored), "main.json"), claudeCreds("main-stored-token", far))
	g.r.Invalidate("claude-code", "main")

	handed, ok := g.r.StoredProfile("claude-code", "main")
	if !ok || handed.Status != "backing_off" || handed.RetryAt == nil || !handed.RetryAt.Equal(deadline) {
		t.Fatalf("handed outgoing row = %+v ok=%v, want deadline %v", handed, ok, deadline)
	}
	state, ok := g.r.backoff["claude-code\x00main"]
	if !ok || !state.until.Equal(deadline) {
		t.Fatalf("handed outgoing wait = %+v ok=%v, want deadline %v", state, ok, deadline)
	}
	now = deadline.Add(-time.Minute)
	g.r.refreshStored(ctx, 1)
	if got := g.requestsFor("main-stored-token"); got != 0 {
		t.Fatalf("outgoing stored profile was fetched inside its handed wait: %d", got)
	}
	g.r.refreshLocalOne(ctx, 1)
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "ok" || len(live.Windows) != 1 || live.Windows[0].PercentUsed != 30 {
		t.Fatalf("incoming live after the switch = %+v", live)
	}
	if got := g.requestsFor("incoming-token"); got != 1 {
		t.Fatalf("incoming live requests = %d, want 1", got)
	}
}

func TestSwitchCarriesStoredWaitOntoTheIncomingLiveRow(t *testing.T) {
	g := newProfileRig(t)
	now := time.Now().UTC().Truncate(time.Second)
	g.r.now = func() time.Time { return now }
	far := time.Now().Add(48 * time.Hour)
	g.write(g.live, claudeCreds("live-token", far))
	g.write(g.stored, claudeCreds("stored-token", far))
	ctx := context.Background()
	g.r.Refresh(ctx)

	g.mu.Lock()
	g.fail = http.StatusInternalServerError
	g.mu.Unlock()
	now = now.Add(5 * time.Second)
	g.r.refreshStored(ctx, 1)
	work, ok := g.r.StoredProfile("claude-code", "work")
	if !ok || work.Status != "backing_off" || work.RetryAt == nil {
		t.Fatalf("stored work before the switch = %+v ok=%v", work, ok)
	}
	deadline := *work.RetryAt

	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.write(g.live, claudeCreds("stored-token", far))
	g.r.Invalidate("claude-code", "main")

	live := g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "backing_off" || live.RetryAt == nil || !live.RetryAt.Equal(deadline) {
		t.Fatalf("incoming live row = %+v, want carried deadline %v", live, deadline)
	}
	if len(live.Windows) != 1 || live.Windows[0].PercentUsed != 70 || !live.Stale || live.ErrorKind != "fetch_failed" {
		t.Fatalf("incoming live snapshot = %+v", live)
	}
	if _, ok := g.r.StoredProfile("claude-code", "work"); ok {
		t.Fatal("the incoming profile kept a duplicate stored row")
	}
	if _, ok := g.r.backoff["claude-code\x00work"]; ok {
		t.Fatal("the incoming stored wait was not moved to the live row")
	}
	before := g.requestsFor("stored-token")
	g.r.refreshLocalOne(ctx, 1)
	if got := g.requestsFor("stored-token"); got != before {
		t.Fatalf("live fetched inside the carried wait: %d -> %d", before, got)
	}
	g.mu.Lock()
	g.fail = 0
	g.mu.Unlock()
	now = deadline
	g.r.refreshLocalOne(ctx, 1)
	live = g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "ok" || live.RetryAt != nil || len(live.Windows) != 1 || live.Windows[0].PercentUsed != 70 {
		t.Fatalf("live after the carried wait = %+v", live)
	}
	if got := g.requestsFor("stored-token"); got != before+1 {
		t.Fatalf("live requests after the carried wait = %d, want %d", got, before+1)
	}
}

func TestSwitchCarriesIncomingStoredSnapshotOntoTheLiveRow(t *testing.T) {
	g := newProfileRig(t)
	ctx := context.Background()
	g.r.Refresh(ctx)
	work, ok := g.r.StoredProfile("claude-code", "work")
	if !ok || work.Status != "ok" || len(work.Windows) != 1 || work.Windows[0].PercentUsed != 70 {
		t.Fatalf("precondition: stored work = %+v ok=%v", work, ok)
	}
	g.mu.Lock()
	g.active = "work"
	g.mu.Unlock()
	g.r.Invalidate("claude-code", "main")

	live := g.r.Snapshot().Providers[1].Profiles[0]
	if live.Status != "refreshing" || live.ProfileName != "local" || !live.Active || !live.Stale {
		t.Fatalf("live row after the switch = %+v", live)
	}
	if len(live.Windows) != 1 || live.Windows[0].PercentUsed != 70 {
		t.Fatalf("the incoming stored snapshot was not carried onto the live row: %+v", live)
	}
	if _, ok := g.r.StoredProfile("claude-code", "work"); ok {
		t.Fatal("the incoming profile kept a duplicate stored row")
	}
}
