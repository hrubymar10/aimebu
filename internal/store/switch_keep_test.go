package store

import (
	"context"
	"testing"
	"time"

	"github.com/goccy/go-json"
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
	t.Helper()
	var card AgentCard
	err := s.Tx(context.Background(), func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_keep", room.ID, agent.Tool, agent.Variant, "gpt-5-codex", "openai", nil, "", "", "", 0, freshSession)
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
// every agent's switch: the card's action flags, the preview flags and the
// continuity cancel action. The advance's status switch is covered by the
// dedicated handoff and kept-cutover tests.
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
			preview, err := s.AgentSwitchPreview(ctx, agent.ID, "usr_switch_keep", room.ID, agent.Tool, agent.Variant, "gpt-5-codex", agent.MachineID, "", true)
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
