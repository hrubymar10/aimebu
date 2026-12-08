package server

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func protocolEffort(level string) *string { return &level }

// The dispatch records the effort selection only for a supervisor whose hello
// said supports_effort: an older supervisor drops Delivery.Agent.Effort as an
// unknown JSON field, so a recorded launch_explicit would claim a decision its
// launch never made. The turn's own room-read columns stay as the test finds
// them otherwise.
func TestMachineSupportsEffortGatesTheEffortSelection(t *testing.T) {
	for _, tc := range []struct {
		name           string
		supportsEffort bool
		wantSource     string
		wantEffective  bool
	}{
		{"without the capability", false, "unknown", false},
		{"with the capability", true, "launch_explicit", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			agent, turn, _, delivery := f.execution(t)
			// The selection needs a tool whose harness has an effort control; the fixture's fake has none.
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE agent SET tool='claude',effort_preference='high' WHERE id=?`, agent.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			delivery.Agent.Tool = "claude"
			delivery.Agent.Effort = protocolEffort("high")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			header := http.Header{}
			header.Set("X-Machine-ID", f.machineID)
			header.Set("Authorization", "Bearer "+f.machineKey)
			conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(f.http.URL, "http")+"/api/machine", &websocket.DialOptions{HTTPHeader: header})
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(websocket.StatusNormalClosure, "")
			write := func(frame protocol.Frame) {
				raw, _ := json.Marshal(frame)
				if err := conn.Write(ctx, websocket.MessageText, raw); err != nil {
					t.Fatal(err)
				}
			}
			read := func() protocol.Frame {
				_, raw, err := conn.Read(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var frame protocol.Frame
				if err := json.Unmarshal(raw, &frame); err != nil {
					t.Fatal(err)
				}
				return frame
			}
			write(protocol.Frame{V: protocol.Version, Type: protocol.Hello, MachineID: f.machineID, JournalID: "journal-effort", SupportsStopReplay: true,
				SupportsEffort: tc.supportsEffort, Agents: []protocol.HelloAgent{{AgentID: agent.ID, Generation: 0}}})
			if ack := read(); ack.Type != protocol.HelloAck {
				t.Fatalf("hello_ack=%+v", ack)
			}
			if err := f.srv.Dispatch(ctx, delivery); err != nil {
				t.Fatal(err)
			}
			for read().Type != protocol.Deliver {
			}
			var source string
			var effective *string
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				rows, err := tx.QueryContextRows(`SELECT effort_source,effort_effective FROM turn WHERE id=?`, turn.ID)
				if err != nil {
					return err
				}
				defer rows.Close()
				if !rows.Next() {
					return errors.New("the turn is gone")
				}
				return rows.Scan(&source, &effective)
			}); err != nil {
				t.Fatal(err)
			}
			if source != tc.wantSource || (effective != nil) != tc.wantEffective {
				t.Fatalf("effort = %v %q, want source %q effective=%t", effective, source, tc.wantSource, tc.wantEffective)
			}
		})
	}
}
