package store

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// keepFixture turns the wake fixture's worker into a codex agent whose current
// session carries a started native handle, the state a model-only switch needs
// to keep the session.
func keepFixture(t *testing.T) (*Store, Project, Room, Agent) {
	t.Helper()
	s, project, room, agent, _ := wakeFixture(t)
	if _, err := s.db.Exec(`UPDATE agent SET tool='codex',observed='idle' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	agent.Tool = "codex"
	if _, err := s.db.Exec(`UPDATE session SET native_session_id='thr_keep',native_session_started_at=? WHERE id='ses_one'`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_switch_keep','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_switch_keep','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	return s, project, room, agent
}

// keepReport records one complete usage report for the agent's current
// generation through the real event path, so the window rule reads what a
// turn's report leaves behind.
func keepReport(t *testing.T, s *Store, agent Agent, room Room, model string, used, window int64) {
	t.Helper()
	ctx := context.Background()
	turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: "ses_one", Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{"usage": map[string]any{"context_used": used, "context_window": window, "model": model, "partial": false}})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordTurnEvent(ctx, turn.ID, agent.ID, "evt_keep_"+turn.ID, "usage", "usage", payload); err != nil {
		t.Fatal(err)
	}
}

func beginKeepSwitch(t *testing.T, s *Store, room Room, agent Agent, freshSession bool) AgentCard {
	return beginKeepSwitchModel(t, s, room, agent, freshSession, "gpt-5-codex")
}

func beginKeepSwitchModel(t *testing.T, s *Store, room Room, agent Agent, freshSession bool, model string) AgentCard {
	t.Helper()
	var card AgentCard
	err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_keep", room.ID, agent.Tool, agent.Variant, model, "openai", nil, "", "", "", 0, freshSession)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return card
}

// beginSeededSwitch plants the durable rows of an ordinary switch the way the
// fresh path writes them, without the keep decision: the state a kept switch
// shares until the advance tells the paths apart.
func beginSeededSwitch(t *testing.T, s *Store, room Room, agent Agent, actor string) {
	t.Helper()
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		_, err := tx.BeginAgentSwitchToLauncher(agent.ID, actor, room.ID, agent.Tool, agent.Variant, "gpt-5-codex", "openai", nil, "", "", "", 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(timestampLayout)
	if _, err := s.db.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired) VALUES (?,?,?,?,?,'active')`, agent.ID, room.ID, "waiting", now, time.Now().UTC().Add(switchOverallWindow).Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
}

func TestSwitchKeepsNativeSessionOnModelOnlySwitch(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	card := beginKeepSwitch(t, s, room, agent, false)
	if card.Switch == nil || card.Switch.HandoffStatus != "kept" {
		t.Fatalf("keep decision not recorded: %+v", card.Switch)
	}
	if card.Desired != "not_accepting" {
		t.Fatalf("a kept switch must leave the agent draining, got desired %q", card.Desired)
	}
	// The same request forced fresh takes today's handoff path.
	s2, _, room2, agent2 := keepFixture(t)
	fresh := beginKeepSwitch(t, s2, room2, agent2, true)
	if fresh.Switch == nil || fresh.Switch.HandoffStatus != "waiting" || fresh.Desired != "active" {
		t.Fatalf("fresh request must keep today's behaviour: %+v", fresh.Switch)
	}
}

func TestSwitchKeepFallsBackWithoutAStartedHandle(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	if _, err := s.db.Exec(`UPDATE session SET native_session_started_at=NULL WHERE id='ses_one'`); err != nil {
		t.Fatal(err)
	}
	card := beginKeepSwitch(t, s, room, agent, false)
	if card.Switch == nil || card.Switch.HandoffStatus != "waiting" {
		t.Fatalf("a session with no started handle takes the handoff path: %+v", card.Switch)
	}
}

func TestSwitchKeepFallsBackForAnotherHarnessOrTarget(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	// A harness whose CLI cannot resume under another model never keeps.
	if _, err := s.db.Exec(`UPDATE agent SET tool='fake' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	var card AgentCard
	err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_keep", room.ID, "fake", agent.Variant, "other", "test", nil, "", "", "", 0, false)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if card.Switch == nil || card.Switch.HandoffStatus != "waiting" {
		t.Fatalf("a harness outside the keep set takes the handoff path: %+v", card.Switch)
	}
	// A tool change never keeps, whatever the harnesses are.
	s2, _, room2, agent2 := keepFixture(t)
	err = s2.Tx(context.Background(), func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitchWithContinuity(agent2.ID, "usr_switch_keep", room2.ID, "claude", "native", "sonnet", "anthropic", nil, "", "", "", 0, false)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if card.Switch == nil || card.Switch.HandoffStatus != "waiting" {
		t.Fatalf("a tool change takes the handoff path: %+v", card.Switch)
	}
}

func TestSwitchKeepWindowRule(t *testing.T) {
	cases := []struct {
		name         string
		reportModel  string
		targetModel  string
		used, window int64
		wantKeep     bool
	}{
		{"under 90 percent keeps", "gpt-5-codex", "gpt-5-codex", 5000, 10000, true},
		{"at 90 percent takes fresh", "gpt-5-codex", "gpt-5-codex", 9000, 10000, false},
		{"over 90 percent takes fresh", "gpt-5-codex", "gpt-5-codex", 9500, 10000, false},
		{"a model no report named has no window", "gpt-5", "gpt-5-codex", 9900, 10000, true},
		{"a long-context report name matches its base model", "gpt-5-codex[1m]", "gpt-5-codex", 9500, 10000, false},
		{"a long-context target matches a base report", "gpt-5-codex", "gpt-5-codex[1m]", 9500, 10000, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, _, room, agent := keepFixture(t)
			keepReport(t, s, agent, room, c.reportModel, c.used, c.window)
			var card AgentCard
			err := s.Tx(context.Background(), func(tx *Tx) error {
				var err error
				card, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_keep", room.ID, agent.Tool, agent.Variant, c.targetModel, "openai", nil, "", "", "", 0, false)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			want := "waiting"
			if c.wantKeep {
				want = "kept"
			}
			if card.Switch == nil || card.Switch.HandoffStatus != want {
				t.Fatalf("handoff status %v, want %q", card.Switch, want)
			}
		})
	}
}

// TestSwitchKeptAdvancesBesideAnOrdinarySwitch drives a kept switch and a
// second agent's ordinary switch through one AdvanceAgentSwitches pass: the
// kept status must ride the same advance instead of aborting it, so a missing
// kept entry in one of the advance's status branches can never block every
// agent's switch again. The kept status is seeded the way the keep path writes
// it, so the test also runs red against a tree without the kept branch.
func TestSwitchKeptAdvancesBesideAnOrdinarySwitch(t *testing.T) {
	s, project, room, agent := keepFixture(t)
	ctx := context.Background()
	second, err := s.CreateAgent(ctx, Agent{Slug: "two", ProjectID: project.ID, RoleID: "role_worker", Tool: "fake", Variant: "test", Model: "test", Provider: "test", MachineID: "mch_wake", CheckoutID: "chk_wake", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, room.ID, "agent", second.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_two',?,0,'fresh_with_history',?)`, second.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	for _, a := range []Agent{agent, second} {
		beginSeededSwitch(t, s, room, a, "usr_switch_keep")
	}
	if _, err := s.db.Exec(`UPDATE switch_handoff SET status='kept' WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatalf("a kept switch must not abort the advance: %v", err)
	}
	for _, a := range []Agent{agent, second} {
		var state string
		if err := s.db.QueryRow(`SELECT state FROM agent_switch WHERE agent_id=?`, a.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != "starting" {
			t.Fatalf("switch of %s advanced to %q, want starting", a.Slug, state)
		}
	}
}

// TestSwitchHandoffStatusListsKnowKept walks every place a switch_handoff
// status is listed, so a missing kept entry fails a test instead of blocking
// every agent's switch or re-sending a kept leader its handbook: the card's
// action flags, the preview flags and the continuity cancel action, the
// advance's status switch, the cutover's spawn-confirm list, the dispatch
// block and the dispatch handbook suppression, and the kept-fallback bound
// that moves kept and kept_started to kept_fallback.
func TestSwitchHandoffStatusListsKnowKept(t *testing.T) {
	// The card's action flags.
	actions := map[string]AgentSwitch{}
	for _, status := range []string{"waiting", "pending", "handing_off", "ready", "automatic", "kept"} {
		item := AgentSwitch{State: "draining", HandoffStatus: status}
		item.setContinuityActions(false)
		actions[status] = item
	}
	if !actions["kept"].CanCancel || actions["kept"].CanContinue {
		t.Fatalf("kept must be cancellable without a continue action: %+v", actions["kept"])
	}
	if actions["kept"].CanRetry {
		t.Fatal("kept must not offer a handoff retry")
	}

	for _, status := range []string{"waiting", "pending", "handing_off", "ready", "automatic", "cancelled", "started", "kept"} {
		t.Run(status, func(t *testing.T) {
			s, _, room, agent := keepFixture(t)
			ctx := context.Background()
			// A fresh switch plants the durable rows the preview and the actions read.
			beginSeededSwitch(t, s, room, agent, "usr_switch_keep")
			// ready and automatic carry the handoff body every real handoff has
			// before the advance reads it.
			body := ""
			if status == "ready" || status == "automatic" {
				body = `{"current_task":"ship the switch","status":"done"}`
			}
			if _, err := s.db.Exec(`UPDATE switch_handoff SET status=?,body_json=? WHERE agent_id=?`, status, body, agent.ID); err != nil {
				t.Fatal(err)
			}
			// The preview and the cancel action must read the seeded status
			// before any advance mutates it.
			preview, err := s.AgentSwitchPreview(ctx, agent.ID, "usr_switch_keep", room.ID, agent.Tool, agent.Variant, "gpt-5-codex", agent.MachineID, "", "", true)
			if err != nil {
				t.Fatalf("preview with status %q: %v", status, err)
			}
			// A cancelled or finished switch has left the draining state behind.
			if status == "waiting" || status == "pending" || status == "handing_off" || status == "ready" || status == "automatic" || status == "kept" {
				if !preview.CanCancel {
					t.Fatalf("preview must keep %q cancellable: %+v", status, preview)
				}
				if status == "kept" && preview.CanContinue {
					t.Fatalf("preview must not offer continue for kept: %+v", preview)
				}
				if _, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_keep", "cancel", previewCardRev(t, s, agent.ID)); err != nil {
					t.Fatalf("cancel with status %q: %v", status, err)
				}
			}
		})
	}

	// The advance's status switch (agent_switch.go): every status a draining switch can carry rides the advance, and a kept
	// switch reaches the spawn step like ready and automatic do instead of aborting the pass.
	t.Run("advance status switch", func(t *testing.T) {
		for _, status := range []string{"waiting", "pending", "handing_off", "ready", "automatic", "kept", "cancelled", "started"} {
			t.Run(status, func(t *testing.T) {
				s, _, room, agent := keepFixture(t)
				beginSeededSwitch(t, s, room, agent, "usr_switch_keep")
				body := ""
				if status == "ready" || status == "automatic" {
					body = `{"current_task":"ship the switch","status":"done"}`
				}
				if _, err := s.db.Exec(`UPDATE switch_handoff SET status=?,body_json=? WHERE agent_id=?`, status, body, agent.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.AdvanceAgentSwitches(context.Background()); err != nil {
					t.Fatalf("the advance must ride status %q: %v", status, err)
				}
				if status == "kept" {
					var state string
					if err := s.db.QueryRow(`SELECT state FROM agent_switch WHERE agent_id=?`, agent.ID).Scan(&state); err != nil || state != "starting" {
						t.Fatalf("kept must reach the spawn step: state=%q err=%v", state, err)
					}
				}
			})
		}
	})

	// The spawn-confirm list (the cutover's status CASE): a kept switch comes out kept_started where ready and automatic
	// come out started.
	t.Run("spawn confirm", func(t *testing.T) {
		for _, tc := range []struct{ seeded, want string }{{"kept", "kept_started"}, {"ready", "started"}, {"automatic", "started"}} {
			t.Run(tc.seeded, func(t *testing.T) {
				s, _, room, agent := keepFixture(t)
				beginSeededSwitch(t, s, room, agent, "usr_switch_keep")
				body := ""
				if tc.seeded != "kept" {
					body = `{"current_task":"ship the switch","status":"done"}`
				}
				if _, err := s.db.Exec(`UPDATE switch_handoff SET status=?,body_json=? WHERE agent_id=?`, tc.seeded, body, agent.ID); err != nil {
					t.Fatal(err)
				}
				advanceSwitches(t, s)
				if err := s.ConfirmSpawn(context.Background(), agent.ID, 1); err != nil {
					t.Fatal(err)
				}
				advanceSwitches(t, s)
				var status string
				if err := s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, agent.ID).Scan(&status); err != nil || status != tc.want {
					t.Fatalf("the confirm of %q left status %q, want %q (err=%v)", tc.seeded, status, tc.want, err)
				}
			})
		}
	})

	// The dispatch block (dispatch.go): while a draining switch holds any of the listed statuses, the agent's ordinary
	// notes wait instead of dispatching beside it.
	t.Run("dispatch blocks normal turns", func(t *testing.T) {
		for _, status := range []string{"waiting", "pending", "handing_off", "ready", "automatic", "kept"} {
			t.Run(status, func(t *testing.T) {
				s, _, room, agent := keepFixture(t)
				beginSeededSwitch(t, s, room, agent, "usr_switch_keep")
				if _, err := s.db.Exec(`UPDATE switch_handoff SET status=? WHERE agent_id=?`, status, agent.ID); err != nil {
					t.Fatal(err)
				}
				note, err := s.InsertMessage(context.Background(), Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "go on"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.NoteForAgentMessage(context.Background(), agent.ID, note.ID); err != nil {
					t.Fatal(err)
				}
				_, ready, err := s.PrepareDispatch(context.Background(), agent.ID, "")
				if err != nil {
					t.Fatal(err)
				}
				if ready {
					t.Fatalf("a draining %q switch must block normal dispatch", status)
				}
			})
		}
	})

	// The kept-fallback bound (recovery.go): the once-per-switch move to kept_fallback reads both kept statuses the cutover
	// and the confirm can leave behind.
	t.Run("kept fallback moves both kept statuses", func(t *testing.T) {
		for _, status := range []string{"kept", "kept_started"} {
			t.Run(status, func(t *testing.T) {
				s, f, _ := recoveryFixture(t, false)
				keptTurnFixture(t, s, f, status)
				if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, keptFailure); err != nil {
					t.Fatal(err)
				}
				var childID string
				if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
					t.Fatalf("no kept fallback continuation turn from %q: %v", status, err)
				}
				var rowStatus string
				if err := s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, f.agent.ID).Scan(&rowStatus); err != nil || rowStatus != "kept_fallback" {
					t.Fatalf("switch row status=%q err=%v, want kept_fallback", rowStatus, err)
				}
			})
		}
	})
}

func previewCardRev(t *testing.T, s *Store, agentID string) int64 {
	t.Helper()
	card, err := s.AgentCardByID(context.Background(), agentID)
	if err != nil {
		t.Fatal(err)
	}
	return card.DesiredRev
}

// TestSwitchKeptStartedShowsOnTheCard pins the kept card line's lifetime: the
// kept_started status carries the completed time and shows while the started
// window lasts, then the card carries no switch again.
func TestSwitchKeptStartedShowsOnTheCard(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	ctx := context.Background()
	now := timestamp()
	if _, err := s.db.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired,completed_at) VALUES (?,?, 'kept_started',?,?, 'active',?)`, agent.ID, room.ID, now, now, now); err != nil {
		t.Fatal(err)
	}
	card, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if card.Switch == nil || card.Switch.State != "started" || card.Switch.HandoffStatus != "kept_started" || card.Switch.CompletedAt == "" {
		t.Fatalf("kept_started must show on the card: %+v", card.Switch)
	}
	past := time.Now().UTC().Add(-3 * time.Minute).Format(timestampLayout)
	if _, err := s.db.Exec(`UPDATE switch_handoff SET completed_at=? WHERE agent_id=?`, past, agent.ID); err != nil {
		t.Fatal(err)
	}
	if card, err = s.AgentCardByID(ctx, agent.ID); err != nil {
		t.Fatal(err)
	}
	if card.Switch != nil {
		t.Fatalf("a kept switch past the window leaves the card: %+v", card.Switch)
	}
}

// TestSwitchWindowBlocksKeepUnit pins the window rule directly, including the
// unknown-window case that keeps the session.
func TestSwitchWindowBlocksKeepUnit(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	keepReport(t, s, agent, room, "gpt-5-codex", 9000, 10000)
	err := s.Tx(context.Background(), func(tx *Tx) error {
		blocked, err := tx.switchWindowBlocksKeep(agent.ID, "gpt-5-codex")
		if err != nil {
			return err
		}
		if !blocked {
			t.Fatal("90 percent of the window must block the keep")
		}
		blocked, err = tx.switchWindowBlocksKeep(agent.ID, "unreported-model")
		if err != nil {
			return err
		}
		if blocked {
			t.Fatal("an unknown window must keep the session")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// advanceSwitches runs the switch advance once and reports whether it worked.
func advanceSwitches(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.AdvanceAgentSwitches(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// The cutover of a kept switch copies the outgoing session's native session into the new one — the handle and its start
// stamp, never a re-minted id — leaves the agent active on the new model, moves the switch row to kept_started, and tells
// the agent in one targeted notice instead of a handoff summary.
func TestSwitchKeptCutoverCarriesTheNativeHandle(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	beginKeepSwitch(t, s, room, agent, false)
	advanceSwitches(t, s)
	var start, handle, started, forkOf any
	if err := s.db.QueryRow(`SELECT start_mode,native_session_id,native_session_started_at,fork_of FROM session WHERE agent_id=? AND generation=1`, agent.ID).Scan(&start, &handle, &started, &forkOf); err != nil {
		t.Fatal(err)
	}
	if start != "native_resume" || handle != "thr_keep" {
		t.Fatalf("kept session start=%v handle=%v", start, handle)
	}
	var original string
	if err := s.db.QueryRow(`SELECT native_session_started_at FROM session WHERE agent_id=? AND generation=0`, agent.ID).Scan(&original); err != nil {
		t.Fatal(err)
	}
	if started != original {
		t.Fatalf("kept session start stamp %v, want the copied %q", started, original)
	}
	if forkOf != nil {
		t.Fatalf("a copied handle is not a fork: %v", forkOf)
	}
	var desired, observed string
	if err := s.db.QueryRow(`SELECT desired,observed FROM agent WHERE id=?`, agent.ID).Scan(&desired, &observed); err != nil || desired != "active" || observed != "idle" {
		t.Fatalf("agent after cutover desired=%s observed=%s err=%v", desired, observed, err)
	}
	var successor int
	if err := s.db.QueryRow(`SELECT successor_generation FROM switch_handoff WHERE agent_id=?`, agent.ID).Scan(&successor); err != nil || successor != 1 {
		t.Fatalf("switch row successor=%d err=%v", successor, err)
	}
	var notices, summaries int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND body LIKE 'Switched model from test to gpt-5-codex%'`, room.ID).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND (body LIKE 'Continue the work in this room after the switch%' OR body LIKE 'Switch handoff (%')`, room.ID).Scan(&summaries); err != nil {
		t.Fatal(err)
	}
	if notices != 1 || summaries != 0 {
		t.Fatalf("kept cutover notices=%d handoff summaries=%d", notices, summaries)
	}
	// The spawn confirm moves the switch row from kept to kept_started, the status the card line and the handbook
	// suppression read.
	if err := s.ConfirmSpawn(context.Background(), agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	advanceSwitches(t, s)
	var status string
	if err := s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, agent.ID).Scan(&status); err != nil || status != "kept_started" {
		t.Fatalf("confirmed switch status=%s err=%v", status, err)
	}
}

// A kept switch whose outgoing session lost its native handle before the cutover falls back to the ordinary handoff and
// says why, instead of resuming nothing.
func TestSwitchKeptCutoverDowngradesWithoutAHandle(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	beginKeepSwitch(t, s, room, agent, false)
	if _, err := s.db.Exec(`UPDATE session SET native_session_id=NULL,native_session_started_at=NULL WHERE agent_id=? AND generation=0`, agent.ID); err != nil {
		t.Fatal(err)
	}
	advanceSwitches(t, s)
	var status string
	if err := s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, agent.ID).Scan(&status); err != nil || status != "automatic" {
		t.Fatalf("downgraded switch status=%s err=%v", status, err)
	}
	var start, handle any
	if err := s.db.QueryRow(`SELECT start_mode,native_session_id FROM session WHERE agent_id=? AND generation=1`, agent.ID).Scan(&start, &handle); err != nil {
		t.Fatal(err)
	}
	if start != "fresh_with_history" {
		t.Fatalf("downgraded session start=%v handle=%v", start, handle)
	}
	var summaries int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND (body LIKE 'Continue the work in this room after the switch%' OR body LIKE 'Switch handoff (%')`, room.ID).Scan(&summaries); err != nil {
		t.Fatal(err)
	}
	if summaries != 1 {
		t.Fatalf("downgraded switch summaries=%d", summaries)
	}
}

// The spend a kept chain has already reported is identical before and after the cutover, for both harnesses: the delta
// rows keep their values, and a cost-less row that carried the chain's remembered total forward keeps the spend unchanged
// too. What differs is the chain's remembered total — the baseline the next cumulative report subtracts, the newest row
// that carries one, cost-less or not. Codex's estimate is rebuilt from tokens at the new model's base rate (its next
// report covers the whole thread); Claude Code reports its own cumulative cost, so its remembered total stays as reported.
func TestSwitchKeptCostRebaseFollowsTheHarness(t *testing.T) {
	for _, tc := range []struct {
		tool, newModel string
		wantRebased    bool
	}{
		// Both targets are priced models, so a mistaken rebase on the Claude side moves the remembered total and fails the test:
		// at gpt-6-sol's base rate the reported tokens price to 0.007, at gpt-6-astra's to 0.035.
		{"codex", "gpt-6-sol", true},
		{"claude", "gpt-6-astra", false},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			s, _, room, agent := keepFixture(t)
			if _, err := s.db.Exec(`UPDATE agent SET tool=?,model='gpt-6-luna' WHERE id=?`, tc.tool, agent.ID); err != nil {
				t.Fatal(err)
			}
			agent.Tool = tc.tool
			turn, err := s.RecordTurn(context.Background(), Turn{AgentID: agent.ID, SessionID: "ses_one", Generation: 0,
				RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
			if err != nil {
				t.Fatal(err)
			}
			frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{
				"tokens_in": 1000, "tokens_out": 500, "tokens_cumulative": true,
				"cost_estimate": 0.05, "cost_cumulative": true, "model": "gpt-6-luna",
			}})
			if err := s.RecordTurnEvent(context.Background(), turn.ID, agent.ID, "kept-cost", "usage", "", frame); err != nil {
				t.Fatal(err)
			}
			// A cost-less report (nothing to price) carries the chain's remembered total and token totals forward, so it —
			// not the costed row — is the newest row that carries a total when the cutover's rebase reads its baseline.
			carried, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"model": "gpt-6-luna"}})
			if err := s.RecordTurnEvent(context.Background(), turn.ID, agent.ID, "kept-cost-carried", "usage", "", carried); err != nil {
				t.Fatal(err)
			}
			// The switch advance waits for the agent's open turns, so the reporting turn settles first.
			if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
				t.Fatal(err)
			}
			var before, beforeTotal float64
			if err := s.db.QueryRow(`SELECT cost_est,cost_total FROM usage_record WHERE turn_id=? AND cost_est IS NOT NULL`, turn.ID).Scan(&before, &beforeTotal); err != nil {
				t.Fatal(err)
			}
			if math.Abs(beforeTotal-0.05) > 1e-9 {
				t.Fatalf("recorded total %v, want 0.05", beforeTotal)
			}
			var carriedTotal float64
			if err := s.db.QueryRow(`SELECT cost_total FROM usage_record WHERE turn_id=? AND cost_est IS NULL`, turn.ID).Scan(&carriedTotal); err != nil {
				t.Fatal(err)
			}
			if math.Abs(carriedTotal-0.05) > 1e-9 {
				t.Fatalf("cost-less row carried %v, want the chain's 0.05 forward", carriedTotal)
			}
			beginKeepSwitchModel(t, s, room, agent, false, tc.newModel)
			advanceSwitches(t, s)
			var after, afterTotal float64
			if err := s.db.QueryRow(`SELECT cost_est,cost_total FROM usage_record WHERE turn_id=? AND cost_est IS NOT NULL`, turn.ID).Scan(&after, &afterTotal); err != nil {
				t.Fatal(err)
			}
			if math.Abs(after-before) > 1e-9 {
				t.Fatalf("reported spend changed at the cutover: %v -> %v", before, after)
			}
			var carriedAfter float64
			if err := s.db.QueryRow(`SELECT cost_total FROM usage_record WHERE turn_id=? AND cost_est IS NULL`, turn.ID).Scan(&carriedAfter); err != nil {
				t.Fatal(err)
			}
			var spent float64
			if err := s.db.QueryRow(`SELECT SUM(cost_est) FROM usage_record WHERE agent_id=?`, agent.ID).Scan(&spent); err != nil {
				t.Fatal(err)
			}
			if math.Abs(spent-before) > 1e-9 {
				t.Fatalf("reported spend for the chain changed at the cutover: %v -> %v", before, spent)
			}
			if tc.wantRebased {
				// The carried row is the baseline the next report subtracts, so it is the one the rebase re-prices; the costed
				// row keeps its own recorded total.
				if math.Abs(carriedAfter-0.007) > 1e-9 {
					t.Fatalf("codex carried baseline %v, want the new model's base-rate price 0.007", carriedAfter)
				}
				if math.Abs(afterTotal-beforeTotal) > 1e-9 {
					t.Fatalf("codex costed row's remembered total moved: %v -> %v", beforeTotal, afterTotal)
				}
			} else if math.Abs(carriedAfter-beforeTotal) > 1e-9 || math.Abs(afterTotal-beforeTotal) > 1e-9 {
				t.Fatalf("claude remembered totals changed: %v -> %v/%v", beforeTotal, afterTotal, carriedAfter)
			}
		})
	}
}

// keptTurnFixture plants the rows a completed kept cutover leaves behind a live first turn: the session the switch kept and
// the switch row that says the cutover happened, around a turn already admitted to the machine. status is the switch row's
// status the cutover left: kept_started on the real path, kept for the status-walk.
func keptTurnFixture(t *testing.T, s *Store, f executionFixture, status string) {
	t.Helper()
	if _, err := s.db.Exec(`UPDATE session SET start_mode='native_resume',native_session_id='thr_kept',native_session_started_at=? WHERE id='ses_test'`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired,successor_generation) VALUES (?,?,?,?,?,'active',0)`,
		f.agent.ID, f.room.ID, status, timestamp(), time.Now().UTC().Add(switchOverallWindow).Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
}

// keptFailure is the evidence of an ordinary crash: no provider limit, no interrupt, no context overflow — the shape of
// failure nothing in the delivery path owns, so a kept session's first turn falls back on its own.
var keptFailure = adapter.ExitInfo{ExitCode: 1, ErrorEvent: "segmentation fault", StderrTail: "panic: runtime error"}

// The failed first turn of a kept session continues on its own, once: the kept native session is reset, the notes move to a
// child turn, and the handoff note names the reason. No recovery card is raised.
func TestKeptSwitchFirstTurnFailureFallsBackOnItsOwn(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	keptTurnFixture(t, s, f, "kept_started")
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, keptFailure); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("a kept fallback must not raise a recovery card: items=%+v err=%v", items, err)
	}
	var childID string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
		t.Fatalf("no kept fallback continuation turn: %v", err)
	}
	var native any
	var start string
	if err := s.db.QueryRow(`SELECT native_session_id,start_mode FROM session WHERE id='ses_test'`).Scan(&native, &start); err != nil || native != nil || start != "fresh_with_history" {
		t.Fatalf("native=%v start=%q err=%v", native, start, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, f.agent.ID).Scan(&status); err != nil || status != "kept_fallback" {
		t.Fatalf("switch row status=%s err=%v", status, err)
	}
	var noteState, messageBody string
	if err := s.db.QueryRow(`SELECT n.state,m.body FROM note n JOIN message m ON m.id=n.message_id WHERE n.agent_id=? AND m.body LIKE 'Handoff: a model-only switch kept your previous session%'`, f.agent.ID).Scan(&noteState, &messageBody); err != nil {
		t.Fatalf("no fallback note: %v", err)
	}
	if noteState != "queued" || !strings.Contains(messageBody, "its first turn under the new model failed before any answer") {
		t.Fatalf("fallback note=%s body=%q", noteState, messageBody)
	}
	var kind string
	if err := s.db.QueryRow(`SELECT kind FROM event WHERE turn_id=? AND kind='turn_kept_fallback_continuation'`, childID).Scan(&kind); err != nil {
		t.Fatalf("no fallback event: %v", err)
	}
}

// The fallback fires once per switch: the second failure of the chain takes the ordinary recovery path.
func TestKeptSwitchFallbackFiresOnce(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	keptTurnFixture(t, s, f, "kept_started")
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, keptFailure); err != nil {
		t.Fatal(err)
	}
	var childID string
	if err := s.db.QueryRow(`SELECT id FROM turn WHERE parent_turn_id=? AND mode='normal'`, f.turn.ID).Scan(&childID); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(context.Background(), childID, f.agent.ID, 0, keptFailure); err != nil {
		t.Fatal(err)
	}
	var grandchildren int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=?`, childID).Scan(&grandchildren); err != nil {
		t.Fatal(err)
	}
	if grandchildren != 0 {
		t.Fatalf("the fallback continued twice: %d children", grandchildren)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("the second failure must raise the recovery card: items=%+v err=%v", items, err)
	}
}

// A kept session's first turn that already reported spend did accomplish something: it takes the ordinary recovery path.
func TestKeptSwitchFallbackLeavesAReportingTurnAlone(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	keptTurnFixture(t, s, f, "kept_started")
	frame, _ := json.Marshal(map[string]any{"type": "usage", "usage": map[string]any{"tokens_in": 10, "tokens_out": 5}})
	if err := s.RecordTurnEvent(context.Background(), f.turn.ID, f.agent.ID, "kept-receipt", "usage", "", frame); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, keptFailure); err != nil {
		t.Fatal(err)
	}
	var children int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM turn WHERE parent_turn_id=?`, f.turn.ID).Scan(&children); err != nil {
		t.Fatal(err)
	}
	if children != 0 {
		t.Fatalf("a reporting turn must not fall back: %d children", children)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("a reporting turn takes the ordinary recovery path: items=%+v err=%v", items, err)
	}
	var status string
	if err := s.db.QueryRow(`SELECT status FROM switch_handoff WHERE agent_id=?`, f.agent.ID).Scan(&status); err != nil || status != "kept_started" {
		t.Fatalf("switch row status=%s err=%v", status, err)
	}
}

// An ordinary session's first turn is not a kept session's: its failure takes the ordinary recovery path.
func TestKeptSwitchFallbackIgnoresAnOrdinarySession(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, keptFailure); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(context.Background(), owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("an ordinary first turn raises the recovery card: items=%+v err=%v", items, err)
	}
	var notes int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE body LIKE 'Handoff: a model-only switch kept your previous session%'`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 0 {
		t.Fatalf("an ordinary session must not get the kept fallback note")
	}
}

// A kept leader's first turn is not a fresh leader start: the handbook is not re-sent as state from the previous leader.
func TestKeptLeaderKeepsItsHandbook(t *testing.T) {
	// Both kept statuses the dispatch list names: the cutover leaves kept_started, and the walk pins kept with it, so a
	// dropped entry in either fails here instead of re-sending a kept leader its handbook.
	for _, status := range []string{"kept", "kept_started"} {
		t.Run(status, func(t *testing.T) {
			s, project, room, _, lead := wakeFixture(t)
			ctx := context.Background()
			state := "Prior leader's state"
			if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", &state, nil, nil, 0); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, lead.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`UPDATE session SET start_mode='native_resume',native_session_id='thr_kept',native_session_started_at=? WHERE agent_id=?`, timestamp(), lead.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired,successor_generation) VALUES (?,?,?,?,?,'active',0)`,
				lead.ID, room.ID, status, timestamp(), time.Now().UTC().Add(switchOverallWindow).Format(timestampLayout)); err != nil {
				t.Fatal(err)
			}
			note, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "resume"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.NoteForAgentMessage(ctx, lead.ID, note.ID); err != nil {
				t.Fatal(err)
			}
			delivery, ready, err := s.PrepareDispatch(ctx, lead.ID, "")
			if err != nil || !ready {
				t.Fatalf("delivery: %t %v", ready, err)
			}
			var data map[string]json.RawMessage
			if err := json.Unmarshal(delivery.Context, &data); err != nil {
				t.Fatal(err)
			}
			if _, ok := data["project_handbook"]; ok {
				t.Fatalf("a kept leader must not get the handbook re-sent: %s", delivery.Context)
			}
		})
	}
}

// A fresh switch's first turn is a fresh leader start as before: the handbook is re-sent with the previous-leader note.
func TestFreshSwitchLeaderStillGetsItsHandbook(t *testing.T) {
	t.Parallel()
	s, project, room, _, lead := wakeFixture(t)
	ctx := context.Background()
	state := "Prior leader's state"
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", &state, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE session SET start_mode='native_resume',native_session_started_at=? WHERE agent_id=?`, timestamp(), lead.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired,successor_generation,source,body_json) VALUES (?,?,?,?,?,'active',0,'automatic','{"current_task":"t","status":"s","next_steps":"n"}')`,
		lead.ID, room.ID, "started", timestamp(), time.Now().UTC().Add(switchOverallWindow).Format(timestampLayout)); err != nil {
		t.Fatal(err)
	}
	note, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "resume"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NoteForAgentMessage(ctx, lead.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, lead.ID, "")
	if err != nil || !ready {
		t.Fatalf("delivery: %t %v", ready, err)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data["project_handbook"]), state) || !strings.Contains(string(data["project_handbook_note"]), "previous leader") {
		t.Fatalf("context: %s", delivery.Context)
	}
}

// The keep decision names why a switch falls back, in the words the dialog shows: a harness or target change is "only a
// model change", a harness that cannot resume says so, a missing handle says so, and the window rule says the session is
// at or over the new model's context window.
func TestSwitchKeepDecisionNamesItsReasons(t *testing.T) {
	s, _, room, agent := keepFixture(t)
	// The window rule's reason needs a complete report in the chain: record one at 90% of the target's window through the
	// real event path before the decision cases run.
	keepReport(t, s, agent, room, "gpt-5-codex", 9000, 10000)
	// A harness that cannot resume under another model still reaches the capability branch only when the target names the
	// harness the agent already runs, so the fixture gains a second agent on a non-resuming harness.
	other, err := s.CreateAgent(context.Background(), Agent{Slug: "pi-agent", ProjectID: agent.ProjectID, RoleID: "role_worker", Tool: "pi", Variant: "native", Model: "test", Provider: "test", MachineID: "mch_wake", CheckoutID: "chk_wake", KeyHash: "key", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_pi_agent',?,0,'fresh_with_history',?)`, other.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		cases := []struct {
			name                          string
			agentID                       string
			tool, variant, machine, model string
			want                          string
		}{
			{"a tool change", agent.ID, "claude", "test", "mch_wake", "other", "only a model change keeps the session"},
			{"a machine change", agent.ID, "codex", "test", "mch_other", "other", "only a model change keeps the session"},
			{"a harness that cannot resume", other.ID, "pi", "native", "mch_wake", "other", "this harness cannot resume a session under another model"},
		}
		for _, tc := range cases {
			keep, reason, err := tx.switchKeepDecision(tc.agentID, tc.tool, tc.variant, tc.machine, "", "", tc.model, false)
			if err != nil {
				return err
			}
			if keep {
				t.Errorf("%s must not keep", tc.name)
			}
			if reason != tc.want {
				t.Errorf("%s reason %q, want %q", tc.name, reason, tc.want)
			}
		}
		if _, err := tx.Exec(`UPDATE session SET native_session_id=NULL WHERE id='ses_one'`); err != nil {
			return err
		}
		_, reason, err := tx.switchKeepDecision(agent.ID, "codex", "test", "mch_wake", "", "", "other", false)
		if err != nil {
			return err
		}
		if reason != "the outgoing session has no started native handle to resume" {
			t.Errorf("a cleared handle reason %q", reason)
		}
		if _, err := tx.Exec(`UPDATE session SET native_session_id='thr_keep',native_session_started_at=? WHERE id='ses_one'`, timestamp()); err != nil {
			return err
		}
		_, reason, err = tx.switchKeepDecision(agent.ID, "codex", "test", "mch_wake", "", "", "gpt-5-codex", false)
		if err != nil {
			return err
		}
		if reason != "the session is at or over 90% of the new model's context window" {
			t.Errorf("the window reason %q", reason)
		}
		// The launcher joins the model-only rule: a switch that names another launcher, or that omits the launcher an agent
		// runs under (the cutover would move it to the machine's default), cannot keep the session.
		// The launcher joins the model-only rule: a switch that names another launcher, or that omits the launcher an agent
		// runs under (the cutover would move it to the machine's default), cannot keep the session. The launchers are real
		// rows: launcher_id references machine_launcher.
		if _, err := tx.Exec(`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lch_other','mch_wake','codex','docker','codex',1),('lch_same','mch_wake','codex','docker2','codex',1)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE agent SET launcher_id='lch_other' WHERE id=?`, agent.ID); err != nil {
			return err
		}
		_, reason, err = tx.switchKeepDecision(agent.ID, "codex", "test", "mch_wake", "", "", "gpt-5-codex", false)
		if err != nil {
			return err
		}
		if reason != "only a model change keeps the session" {
			t.Errorf("an omitted launcher against a launcher'd agent reason %q", reason)
		}
		if _, err := tx.Exec(`UPDATE agent SET launcher_id=NULL WHERE id=?`, agent.ID); err != nil {
			return err
		}
		_, reason, err = tx.switchKeepDecision(agent.ID, "codex", "test", "mch_wake", "", "lch_other", "gpt-5-codex", false)
		if err != nil {
			return err
		}
		if reason != "only a model change keeps the session" {
			t.Errorf("a named launcher against a default agent reason %q", reason)
		}
		// The same launcher keeps: clear the report so the window rule stays out of the way, run the agent under a launcher
		// and ask for that launcher back.
		if _, err := tx.Exec(`DELETE FROM usage_record WHERE agent_id=?`, agent.ID); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE agent SET launcher_id='lch_same' WHERE id=?`, agent.ID); err != nil {
			return err
		}
		keep, reason, err := tx.switchKeepDecision(agent.ID, "codex", "test", "mch_wake", "", "lch_same", "gpt-5-codex", false)
		if err != nil {
			return err
		}
		if !keep || reason != "" {
			t.Errorf("the same launcher must keep the session: keep=%t reason=%q", keep, reason)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
