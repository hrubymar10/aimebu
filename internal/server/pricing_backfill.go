package server

import (
	"context"
	"log"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

const pricingBackfillBatch = 200

// pricingBackfillPause is the pause between batches; a test shortens it.
var pricingBackfillPause = 250 * time.Millisecond

// StartPricingBackfill fills the cost of historical turns whose model now has
// a price. It runs in its own goroutine for the life of ctx, after startup, in
// small batches with a pause between them: each batch is one short write
// transaction, so the backfill never holds the write lock and never delays a
// request. It stops at shutdown with ctx.
func (s *Server) StartPricingBackfill(ctx context.Context) {
	telemetry.Go(ctx, func() { s.runPricingBackfill(ctx) })
}

func (s *Server) runPricingBackfill(ctx context.Context) {
	fill := s.PricingBackfill
	if fill == nil {
		fill = s.Store.BackfillUsageCosts
	}
	total := 0
	for {
		batch, err := fill(ctx, pricingBackfillBatch)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("pricing backfill: %v", err)
			}
			return
		}
		total += batch
		if batch < pricingBackfillBatch {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(pricingBackfillPause):
		}
	}
	if total > 0 {
		log.Printf("pricing backfill: filled %d historical cost estimates", total)
	}
}
