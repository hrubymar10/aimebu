package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// finishCompactionLoopGuard sends the turn interrupt for a committed compaction-loop pause and records every fallback on the open
// recovery item. There is no stop fallback: queued notes, the pause and the recovery item stay as committed.
func (s *Server) finishCompactionLoopGuard(ctx context.Context, c *machineConn, outcome store.CompactionGuardOutcome) {
	if !outcome.Tripped {
		return
	}
	update := func(addition string) {
		if err := s.Store.UpdateCompactionLoopRecovery(context.WithoutCancel(ctx), outcome.RecoveryItemID, addition); err != nil {
			log.Printf("compaction loop: agent %s recovery update failed: %v", outcome.AgentID, err)
		}
	}
	if outcome.Interrupt == nil {
		return // the transaction already described why no interrupt was requested
	}
	if !c.supportsTurnInterrupt {
		update("The supervisor could not interrupt the current turn (it does not report supports_turn_interrupt); queued notes stay queued and no stop was sent.")
		return
	}
	result, err := s.interruptTurn(ctx, *outcome.Interrupt, "compaction loop")
	if err != nil {
		if errors.Is(err, errTurnInterruptUnsupported) {
			update("The supervisor could not interrupt the current turn; queued notes stay queued and no stop was sent.")
			return
		}
		log.Printf("compaction loop: interrupt for agent %s turn %s failed: %v", outcome.AgentID, outcome.Interrupt.TurnID, err)
		if errors.Is(err, ErrSlowMachine) || errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "did not answer") {
			update("The interrupt timed out; queued notes stay queued and no stop was sent.")
		} else {
			update("The interrupt send failed; queued notes stay queued and no stop was sent.")
		}
		return
	}
	switch result {
	case "ok":
		return
	case "not_running":
		update("The supervisor answered not_running: the current turn was no longer running, so it was not interrupted; queued notes stay queued and no stop was sent.")
	case "unsupported_mode":
		update("The supervisor answered unsupported_mode: the current turn cannot be interrupted and will run to its end; queued notes stay queued and no stop was sent.")
	default:
		update(fmt.Sprintf("The supervisor answered %q: the current turn was not interrupted; queued notes stay queued and no stop was sent.", result))
	}
}
