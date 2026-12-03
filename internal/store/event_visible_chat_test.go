package store

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// roomEventKinds lists, from the code itself, every event kind that is appended with a room id: the Event composite literals of the store and of the
// server (which appends through the same type) that name both a Kind given as a string literal and a RoomID. A new kind appended with a room id is
// found here without anybody editing a list, so the test below covers it the day it is written. Kinds a caller computes at run time cannot be read
// from the source; the ones the event visibility clause names itself are added by the test.
func roomEventKinds(t *testing.T) []string {
	t.Helper()
	kinds := map[string]bool{}
	for _, dir := range []string{".", "../server"} {
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(parsed, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				name := ""
				switch typ := lit.Type.(type) {
				case *ast.Ident:
					name = typ.Name
				case *ast.SelectorExpr:
					name = typ.Sel.Name
				}
				if name != "Event" {
					return true
				}
				kind, hasRoom := "", false
				for _, element := range lit.Elts {
					pair, ok := element.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, _ := pair.Key.(*ast.Ident)
					if key == nil {
						continue
					}
					switch key.Name {
					case "Kind":
						if value, ok := pair.Value.(*ast.BasicLit); ok && value.Kind == token.STRING {
							kind, _ = strconv.Unquote(value.Value)
						}
					case "RoomID":
						hasRoom = true
					}
				}
				if kind != "" && hasRoom {
					kinds[kind] = true
				}
				return true
			})
		}
	}
	out := make([]string, 0, len(kinds))
	for kind := range kinds {
		out = append(out, kind)
	}
	sort.Strings(out)
	return out
}

func TestRoomEventKindsAreReadFromTheCode(t *testing.T) {
	t.Parallel()
	kinds := roomEventKinds(t)
	have := map[string]bool{}
	for _, kind := range kinds {
		have[kind] = true
	}
	for _, kind := range []string{"room_closed", "room_reopened", "inbox_item_resolved", "message_not_woken"} {
		if !have[kind] {
			t.Fatalf("the scan lost %q: %v", kind, kinds)
		}
	}
	if len(kinds) < 20 {
		t.Fatalf("only %d room event kinds found: %v", len(kinds), kinds)
	}
}

// Whatever the kind, an event that carries the room of a chat between agents is decided by the one rule for that chat (eventVisible's gate, which
// asks agentChatPeopleSQL), so the people of the projects of its agents, who have no footing in a bug-report chat, receive none of them, while the
// instance owner receives every one. A recovery item raised in the chat (the case the project clause of eventVisible used to let through to the
// owners and operators of the asking agent's project) is created for both projects, with the event kinds that name it.
func TestEventVisibleGatesEveryKindOfABugChat(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner fallback"
		if configured {
			name = "configured target"
		}
		t.Run(name, func(t *testing.T) {
			f := newDMFixture(t)
			ctx := context.Background()
			target := ""
			if configured {
				target = f.lead2.ID
			}
			var result BugReportResult
			if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
				result, err = tx.ReportBug(f.lead1.ID, target, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e", Tool: "t", Code: "c"})
				return err
			}); err != nil || result.DeliveredTo == "" {
				t.Fatalf("report: %+v %v", result, err)
			}
			var room string
			if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
				t.Fatal(err)
			}
			items := map[string]string{"inb_bug_p1": f.p1.ID, "inb_bug_p2": f.p2.ID}
			agents := map[string]string{f.p1.ID: f.lead1.ID, f.p2.ID: f.lead2.ID}
			for id, project := range items {
				if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at) VALUES (?,?,?,?,'agent',?,'recovery','{"text":"r","options":[]}',?)`,
					id, project, room, agents[project], agents[project], timestamp()); err != nil {
					t.Fatal(err)
				}
			}
			kinds := append(roomEventKinds(t), "inbox_item_created", "inbox_item_updated", "inbox_item_resolved", "room_created")
			sort.Strings(kinds)
			var appended int
			if err := f.s.Tx(ctx, func(tx *Tx) error {
				for _, kind := range kinds {
					for _, project := range []string{f.p1.ID, f.p2.ID, AgentDMProjectID} {
						inbox := "inb_bug_p1"
						if project == f.p2.ID {
							inbox = "inb_bug_p2"
						}
						if _, err := tx.AppendEvent(Event{Kind: kind, ProjectID: project, RoomID: room, AgentID: agents[f.p1.ID],
							PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": inbox, "room_id": room})}); err != nil {
							return err
						}
						appended++
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			count := func(user string) (n int, leaked []string) {
				events, err := f.s.EventsAfter(ctx, user, 0, 1<<40)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if event.RoomID == room || strings.Contains(event.PayloadJSON, room) {
						n++
						leaked = append(leaked, event.Kind+"@"+event.ProjectID)
					}
				}
				return n, leaked
			}
			for _, person := range []struct{ name, id string }{{"owner of the reporter's project", f.alice}, {"operator of the target's project", f.bob}, {"viewer of the target's project", f.vera}, {"a stranger", f.carol}} {
				if n, leaked := count(person.id); n != 0 {
					t.Errorf("%s: the %s receives %d events of the bug chat: %v", name, person.name, n, leaked)
				}
			}
			// The instance owner receives every event appended for the chat (each kind, for each of the three projects), plus the chat's own.
			if n, _ := count(f.owner); n < appended {
				t.Errorf("%s: the instance owner receives %d of the %d appended events of the bug chat", name, n, appended)
			}
		})
	}
}

// A question or approval raised in a bug-report chat reaches the instance owner's event stream: the bug-chat branch of eventVisible admits the
// chat's inbox events (the owner alone has a footing there), and the final deny — which keeps a chat's question and approval items with the
// asking project's owners and operators — must not undo that for the chat the owner alone can read, where it has no membership to point at.
// The Inbox lists the card either way (the unjoined-owner branch of inboxVisibleSQL), so the two readers must not drift apart.
func TestBugChatQuestionAndApprovalEventsReachTheOwner(t *testing.T) {
	f := newDMFixture(t)
	ctx := context.Background()
	var result BugReportResult
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		result, err = tx.ReportBug(f.lead1.ID, f.lead2.ID, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e"})
		return err
	}); err != nil || result.DeliveredTo == "" {
		t.Fatalf("report: %+v %v", result, err)
	}
	var room string
	if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
		t.Fatal(err)
	}
	ask, err := json.Marshal(inboxAsk{Text: "which fix?", Options: []string{"A", "B"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at)
		VALUES ('inb_bug_q',?,?,?,?,?,'question',?,?)`, f.p1.ID, room, f.lead1.ID, "agent", f.lead1.ID, string(ask), timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
		_, err = tx.AppendEvent(Event{Kind: "inbox_item_created", ProjectID: f.p1.ID, RoomID: room, AgentID: f.lead1.ID,
			PayloadJSON: payloadJSON(map[string]string{"inbox_item_id": "inb_bug_q", "room_id": room})})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	count := func(user string) (created, any int) {
		t.Helper()
		events, err := f.s.EventsAfter(ctx, user, 0, 1<<40)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range events {
			if event.RoomID != room {
				continue
			}
			any++
			if event.Kind == "inbox_item_created" && strings.Contains(event.PayloadJSON, "inb_bug_q") {
				created++
			}
		}
		return
	}
	if created, any := count(f.owner); created != 1 || any == 0 {
		t.Errorf("the instance owner receives %d inbox_item_created events of the bug chat (%d events of the chat), want the question's one", created, any)
	}
	for _, person := range []struct{ name, id string }{{"owner of the reporter's project", f.alice}, {"operator of the target's project", f.bob}, {"viewer of the target's project", f.vera}, {"a stranger", f.carol}} {
		if _, any := count(person.id); any != 0 {
			t.Errorf("%s receives events of the bug chat, want 0", person.name)
		}
	}
}

// eventVisible's placeholders are exactly the user-ID arguments eventVisibleArgs supplies, so a clause added there cannot be passed too few ids.
func TestEventVisibleTakesTheArgumentsItIsGiven(t *testing.T) {
	t.Parallel()
	if got := strings.Count(eventVisible, "?"); got != eventVisibleUsers {
		t.Fatalf("eventVisible has %d placeholders, eventVisibleUsers is %d", got, eventVisibleUsers)
	}
	if got := len(eventVisibleArgs("u")); got != eventVisibleUsers {
		t.Fatalf("eventVisibleArgs gives %d", got)
	}
}

// The real path of the recovery case: a turn of an agent in a bug chat that ends with an uncertain outcome raises its recovery item through
// ensureRecoveryItem (recovery.go), which appends inbox_item_created with the project of the AGENT (the project clause of eventVisible used to
// send it to that project's owners and operators) and the turn's room in the event's room column (RoomID, read from the turn row), so the gate
// of eventVisible, which joins the room by that column, decides it. None of the people of the reporter's or the target's project receives
// anything the turn or its recovery appended for the bug chat; the instance owner receives the item's creation.
func TestEventVisibleGatesTheRecoveryEventOfARealTurnInABugChat(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner fallback"
		if configured {
			name = "configured target"
		}
		t.Run(name, func(t *testing.T) {
			f := newDMFixture(t)
			ctx := context.Background()
			target := ""
			if configured {
				target = f.lead2.ID
			}
			var result BugReportResult
			if err := f.s.Tx(ctx, func(tx *Tx) (err error) {
				result, err = tx.ReportBug(f.lead1.ID, target, BugReport{Summary: "s", Call: "c", Actual: "a", Expected: "e", Tool: "t", Code: "c"})
				return err
			}); err != nil || result.DeliveredTo == "" {
				t.Fatalf("report: %+v %v", result, err)
			}
			var room, session string
			if err := f.s.db.QueryRow(`SELECT room_id FROM message WHERE id=?`, result.MessageID).Scan(&room); err != nil {
				t.Fatal(err)
			}
			if err := f.s.db.QueryRow(`SELECT id FROM session WHERE agent_id=?`, f.lead1.ID).Scan(&session); err != nil {
				t.Fatal(err)
			}
			turn, err := f.s.RecordTurn(ctx, Turn{AgentID: f.lead1.ID, SessionID: session, Generation: 0, RoomID: room, Attempt: 1, Mode: "normal", Exec: "running"})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.s.Tx(ctx, func(tx *Tx) error { return tx.ensureRecoveryItem(turn.ID, "lost") }); err != nil {
				t.Fatal(err)
			}
			// The event the production code appended: the agent's project, the bug chat in the room column, no room id in its payload.
			var project, eventRoom, payload string
			if err := f.s.db.QueryRow(`SELECT COALESCE(project_id,''),COALESCE(room_id,''),payload_json FROM event WHERE kind='inbox_item_created' AND turn_id=? ORDER BY seq DESC LIMIT 1`, turn.ID).
				Scan(&project, &eventRoom, &payload); err != nil {
				t.Fatalf("the recovery appended no inbox_item_created: %v", err)
			}
			if project != f.p1.ID || eventRoom != room || strings.Contains(payload, room) {
				t.Fatalf("the event is not the shape this test is about: project=%q room=%q payload=%s", project, eventRoom, payload)
			}
			seen := func(user string) (kinds []string) {
				events, err := f.s.EventsAfter(ctx, user, 0, 1<<40)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if event.RoomID == room || event.TurnID == turn.ID {
						kinds = append(kinds, event.Kind)
					}
				}
				return kinds
			}
			for _, person := range []struct{ name, id string }{{"owner of the reporter's project", f.alice}, {"operator of the target's project", f.bob}, {"viewer of the target's project", f.vera}, {"a stranger", f.carol}} {
				if got := seen(person.id); len(got) != 0 {
					t.Errorf("%s: the %s receives %v", name, person.name, got)
				}
			}
			created := false
			for _, kind := range seen(f.owner) {
				created = created || kind == "inbox_item_created"
			}
			if !created {
				t.Errorf("%s: the instance owner did not receive the recovery's inbox_item_created: %v", name, seen(f.owner))
			}
		})
	}
}
