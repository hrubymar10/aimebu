package supervisor

import (
	"context"
	"fmt"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// trimToolOverview caps what a forwarded activity's tool events carry. Every activity row is journaled and stored through the single
// event writer, so a tool start keeps its name and a command overview at the overview cap only: the full command line stays in the
// turnWatch and goes out solely in a tool_stalled report. The events the adapters emit are already redacted; this only re-bounds them.
func trimToolOverview(tools []adapter.ToolEvent) []adapter.ToolEvent {
	out := tools
	for i, tool := range tools {
		if len(tool.Name) <= adapter.ToolNameLimit && len(tool.Command) <= adapter.ToolNameLimit {
			continue
		}
		if len(out) == len(tools) && &out[0] == &tools[0] { // copy once, before the first write
			out = append([]adapter.ToolEvent(nil), tools...)
		}
		out[i].Name = adapter.CleanConversationText(tool.Name, adapter.ToolNameLimit)
		out[i].Command = adapter.CleanConversationText(tool.Command, adapter.ToolNameLimit)
	}
	return out
}

// reportToolStall sends one hung-tool report for a turn whose open tool call (or unannounced tool process) has had no adapter events for
// the watchdog's threshold. It never changes the turn: the report is a notice to the agent's manager, and the turn keeps running under
// its own limits (the idle deadline is suspended while a tool is in flight, and the wall-clock cap still bounds it).
func (c *Client) reportToolStall(ctx context.Context, delivery protocol.Delivery, watch *turnWatch, stalled time.Duration) {
	name, command, _ := watch.openTool()
	stall := protocol.ToolStall{AgentID: delivery.AgentID, Generation: delivery.Generation, TurnID: delivery.TurnID,
		Tool: adapter.RedactSecrets(name), Command: adapter.RedactSecrets(command), StalledSeconds: int(stalled.Seconds())}
	if c.toolStallSink != nil {
		c.toolStallSink(stall)
		return
	}
	if err := c.sendCurrent(ctx, protocol.Frame{V: protocol.Version, Type: protocol.ToolStalled,
		AgentID: stall.AgentID, Generation: stall.Generation, TurnID: stall.TurnID, ToolStall: &stall}); err != nil {
		c.report("a turn's hung tool could not be reported", fmt.Errorf("agent %s turn %s: %w", stall.AgentID, stall.TurnID, err))
	}
}
