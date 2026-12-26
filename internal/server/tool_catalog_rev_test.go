package server

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

// A delivery carries the toolbox's tool catalogue revision only to a supervisor whose hello advertised supports_tool_catalog_rev: an older one
// gets no field, and the new one's value is the revision the toolbox serves.
func TestDeliveryCarriesTheToolCatalogRevisionOnlyToASupervisorThatAdvertisedIt(t *testing.T) {
	t.Parallel()
	for _, supports := range []bool{true, false} {
		f := newFixture(t)
		agent, _, _, delivery := f.execution(t)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		header := http.Header{}
		header.Set("X-Machine-ID", f.machineID)
		header.Set("Authorization", "Bearer "+f.machineKey)
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
		if err != nil {
			t.Fatal(err)
		}
		raw, _ := json.Marshal(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-rev", SupportsStopReplay: true,
			SupportsToolCatalogRev: supports, SupportsCompactionSetting: supports, Agents: []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}}})
		if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
			t.Fatal(err)
		}
		read := func() (protocol.Frame, []byte) {
			_, data, err := conn.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var frame protocol.Frame
			if err := json.Unmarshal(data, &frame); err != nil {
				t.Fatal(err)
			}
			return frame, data
		}
		if ack, _ := read(); ack.Type != protocol.HelloAck {
			t.Fatalf("hello_ack=%+v", ack)
		}
		if err := f.srv.Dispatch(ctx, delivery); err != nil {
			t.Fatal(err)
		}
		for {
			frame, data := read()
			if frame.Type != protocol.Deliver {
				continue
			}
			want := ""
			if supports {
				want = agenttools.CatalogRevision(true, false)
			}
			if frame.ToolCatalogRev != want || strings.Contains(string(data), "tool_catalog_rev") != supports {
				t.Fatalf("supports=%v: tool_catalog_rev=%q want %q in %s", supports, frame.ToolCatalogRev, want, data)
			}
			if (frame.Compaction != nil) != supports || strings.Contains(string(data), `"compaction"`) != supports {
				t.Fatalf("supports=%v: compaction field in %s", supports, data)
			}
			break
		}
		conn.Close(websocket.StatusNormalClosure, "")
		cancel()
	}
}
