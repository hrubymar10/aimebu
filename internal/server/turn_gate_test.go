package server

import (
	"errors"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"
)

// A switch refreshes the usage snapshot in the background, and that refresh writes the usage cache into the usages directory. Once
// WaitUsageRefreshes has returned nothing writes there any more: a test that removes the directory next (its cleanup) does not race the write.
func TestWaitUsageRefreshesJoinsTheRefreshASwitchStarted(t *testing.T) {
	f, _, _ := quotaEnv(t)
	dir := t.TempDir()
	reader, err := newIsolatedUsages(dir)
	if err != nil {
		t.Fatal(err)
	}
	f.useUsages(reader)
	for i := 0; i < 20; i++ {
		f.srv.refreshSwitchedUsage("claude", "")
	}
	f.srv.WaitUsageRefreshes()
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("a refresh wrote into %s after WaitUsageRefreshes returned (stat: %v)", dir, err)
	}
}

type gatedUsageTransport struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (g *gatedUsageTransport) RoundTrip(*http.Request) (*http.Response, error) {
	g.once.Do(func() { close(g.entered) })
	<-g.release
	return nil, errors.New("network off in test")
}

// Swapping the usage reader waits for a background refresh a switch has already
// started, so no refresh goroutine reads the reader field while it is replaced. It
// keeps the switch's other background work running, unlike WaitUsageRefreshes, and
// repeated switch-then-swap cycles are race-free.
func TestSetUsagesWaitsForStartedRefreshesWithoutCancellingSwitchWork(t *testing.T) {
	f, m, _ := quotaEnv(t)
	reader := f.srv.Usages
	entered := make(chan struct{})
	release := make(chan struct{})
	reader.SetHTTPClient(&http.Client{Transport: &gatedUsageTransport{entered: entered, release: release}})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	resp := f.request(http.MethodPost, "/api/switcher/claude/use", map[string]string{"name": "B"}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 || activeProfile(t, m) != "B" {
		t.Fatalf("switch status=%d active=%s", resp.StatusCode, activeProfile(t, m))
	}
	select {
	case <-entered:
	case <-time.After(waitGuard):
		timedOut(t, "the switch starting a usage refresh", waitGuard)
	}

	next, err := newIsolatedUsages(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.srv.WaitUsageRefreshes)
	swapped := make(chan struct{})
	go func() {
		f.srv.SetUsages(next)
		close(swapped)
	}()
	select {
	case <-swapped:
		t.Fatal("SetUsages returned while a started refresh was still running")
	case <-time.After(100 * time.Millisecond):
	}
	if err := f.srv.switchBackgroundContext().Err(); err != nil {
		t.Fatalf("SetUsages cancelled the switch's background work: %v", err)
	}
	unblock()
	select {
	case <-swapped:
	case <-time.After(waitGuard):
		timedOut(t, "SetUsages returning after the refresh finished", waitGuard)
	}

	for i := 0; i < 10; i++ {
		target := "A"
		if i%2 == 1 {
			target = "B"
		}
		resp := f.request(http.MethodPost, "/api/switcher/claude/use", map[string]string{"name": target}, true)
		resp.Body.Close()
		if resp.StatusCode != 200 || activeProfile(t, m) != target {
			t.Fatalf("switch %d to %s status=%d active=%s", i, target, resp.StatusCode, activeProfile(t, m))
		}
		if i%2 == 0 {
			f.srv.SetUsages(reader)
		} else {
			f.srv.SetUsages(next)
		}
	}
}
