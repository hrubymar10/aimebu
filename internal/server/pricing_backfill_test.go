package server

import (
	"context"
	"net/http"
	"testing"
	"time"
)

// The backfill runs beside the server: while its first batch is held, a
// request still answers, and the pass ends without waiting for it.
func TestServerAnswersWhilePricingBackfillRuns(t *testing.T) {
	f := newFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	calls := 0
	f.srv.PricingBackfill = func(context.Context, int) (int, error) {
		calls++
		if calls == 1 {
			close(entered)
			<-release
			return pricingBackfillBatch, nil
		}
		close(done)
		return 0, nil
	}
	oldPause := pricingBackfillPause
	pricingBackfillPause = time.Millisecond
	t.Cleanup(func() { pricingBackfillPause = oldPause })

	f.srv.StartPricingBackfill(ctx)
	<-entered // the pass is holding inside its first batch
	response := f.request(http.MethodGet, "/api/health", nil, false)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("a request during the backfill answered %d", response.StatusCode)
	}
	response.Body.Close()
	close(release)
	select {
	case <-done:
	case <-time.After(waitGuard):
		timedOut(t, "the backfill reaching its end", waitGuard)
	}
}
