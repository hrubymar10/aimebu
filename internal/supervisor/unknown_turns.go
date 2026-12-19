package supervisor

import (
	"context"
	"log"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

// settleUnknownTurns applies the hello_ack's unknown_turns: the open turns the server dropped from the hello instead of
// refusing it — turns the store does not know (recording a supervisor_journal_unknown_turn event) and turns still in the
// journal for an agent no longer bound on that machine because it was revoked or moved away (reason "unbound_agent",
// recording a supervisor_journal_stale_turn event). The server's own paths can never settle such a turn again — an unknown
// turn's row is gone, and an unbound agent's frames on this connection fail the binding check — so the journal would hold
// the turn for ever, Owes would stay true and a drain would never finish. For each named turn a live process of this run is
// ended first, the way a stop's cancel ends one; then the row is settled in the journal (SettleUnknownTurn) so it leaves the
// hello inventory, the pending exits and the pending answers. The agent's admission is left alone: the process's own waiter
// frees it once the process has really gone, so no second delivery can start on the session while this one is still dying.
// The settled rows have exit_acked=1, so they are not pending and the exits replay later in helloAck sends nothing for them;
// a live process ended here by Cancel or Terminate reports its own end through the turn's waiter, which the journal refuses
// with ErrNoRows (the row is settled) and nothing is sent for it — the same quiet path a dead-turn settle takes
// (internal/supervisor/client.go:1960-1972). An older supervisor ignores the unknown ack field and takes no settle.
func (c *Client) settleUnknownTurns(ctx context.Context, ack protocol.Frame) error {
	if len(ack.UnknownTurns) == 0 {
		return nil
	}
	for _, item := range ack.UnknownTurns {
		c.mu.Lock()
		turn := c.running[item.AgentID]
		info := c.activeTurns[item.AgentID]
		if turn != nil && c.active[item.AgentID] == item.TurnID {
			// Admission is left alone: the process's own waiter frees it (release, internal/supervisor/client.go:1692-1698) only
			// once the process has really gone, so no second delivery can start on the session while this one is still dying.
			c.mu.Unlock()
			// The way a stop's cancel ends a turn, with the same kill fallback: a container launcher whose end its launcher
			// confirms is asked to terminate, anything else is cancelled and killed if it has not gone after
			// turnInterruptKillAfter (the shared helpers signalTurnInterrupt uses, internal/supervisor/turn_interrupt.go:103).
			// The terminate runs in its own goroutine with telemetry.Recover, the way signalTurnInterrupt runs it
			// (turn_interrupt.go:117-122): a grace period that a slow launcher uses in full must not stall the hello handling
			// (RunOnce) for all that time.
			if canTerminate(turn, info) {
				go func(turn adapter.Turn) {
					defer telemetry.Recover(context.Background())
					_ = terminatorOf(turn).Terminate(turnInterruptTerminateGrace)
				}(turn)
			} else {
				_ = turn.Cancel()
				time.AfterFunc(turnInterruptKillAfter, func() {
					c.killTurnIfRunning(item.AgentID, item.TurnID, turn)
				})
			}
		} else {
			c.mu.Unlock()
		}
		// The row settles whatever the process did: a live process is recorded ended (the exit above), an already-ended one is
		// acked. A turn with no row at all settles nothing.
		settled, err := c.Journal.SettleUnknownTurn(ctx, item.TurnID)
		if err != nil {
			return err
		}
		if settled {
			if item.Reason != "" {
				log.Printf("supervisor: agent %s turn %s generation %d: the server dropped this turn (%s); dropping it from the journal", item.AgentID, item.TurnID, item.Generation, item.Reason)
			} else {
				log.Printf("supervisor: agent %s turn %s generation %d: the server does not know this turn; dropping it from the journal", item.AgentID, item.TurnID, item.Generation)
			}
		}
	}
	return nil
}
