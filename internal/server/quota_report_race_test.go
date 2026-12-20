package server

import (
	"context"
	"errors"
	"log"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/quota"
)

// errQuotaSource fails every observation, so every evaluation pass logs the failure
// and then reports it: the reporter is read on the runner's own goroutine.
type errQuotaSource struct {
	quotaFakeSource
}

var errQuotaProbe = errors.New("probe: the observation fails")

func (s *errQuotaSource) Observe(context.Context, string) (quota.Observation, error) {
	return quota.Observation{}, errQuotaProbe
}

// syncLog keeps the captured log readable while the runner's goroutine writes it.
type syncLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncLog) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLog) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// A runner one test started must not race a later start over the reporter: the
// first runner's goroutine keeps reading the reporter while StartQuotaSwitcher
// installs the next runner's. The first pass is observed in the log (the race
// itself uses no sleeps), the second start then installs the reporter, and the
// first goroutine goes on evaluating until it is cancelled afterwards, so the race
// detector sees both sides of the write.
func TestStartingTheQuotaSwitcherDoesNotRaceAStillDrainingRunner(t *testing.T) {
	f, _, _ := quotaEnv(t)
	runner := quota.NewRunner(f.srv.Store, &errQuotaSource{}, quotaActuator{s: f.srv}, quotaEvents{f.srv})
	cfg := quota.Default(quota.ToolClaude, []string{"A", "B"})
	cfg.Enabled = true
	if _, err := runner.SaveConfig(context.Background(), quota.ToolClaude, cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	captured := &syncLog{}
	priorLog := log.Writer()
	log.SetOutput(captured)
	defer log.SetOutput(priorLog)
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		for ctx.Err() == nil {
			runner.Evaluate(ctx)
		}
	}()
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(captured.String(), "quota: "+quota.ToolClaude+":") {
		if time.Now().After(deadline) {
			cancel()
			<-drained
			t.Fatal("the runner never reported a failed observation")
		}
		time.Sleep(time.Millisecond)
	}
	// The write the next start performs, while the first runner's goroutine is still
	// evaluating and reading the reporter. The second switcher is fenced like every
	// other start: the stop waits for its runner and guard, and it is registered
	// after the log restoration above so it runs before the writer is put back
	// (last registered runs first); stopQuotaSwitcher cancels ctx2 itself.
	ctx2, cancel2 := context.WithCancel(context.Background())
	runner2 := f.srv.StartQuotaSwitcher(ctx2)
	if runner2 == nil {
		cancel2()
		t.Fatal("StartQuotaSwitcher built nothing")
	}
	defer stopQuotaSwitcher(t, cancel2, runner2, f.srv.limitGuard())
	cancel()
	<-drained
}
