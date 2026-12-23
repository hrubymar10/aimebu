package store

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestSwitchEffortAppliesOnlyAtCutover pins the handoff contract: the outgoing
// agent keeps its running effort preference while it drains, and the target
// preference lands only when the successor generation is confirmed.
func TestSwitchEffortAppliesOnlyAtCutover(t *testing.T) {
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude',variant='native',model='haiku',provider='anthropic',effort_preference='low' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	current, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	effort := "high"
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_cont", room.ID, "codex", "native", "gpt-6-sol", "openai", &effort, "", "", "", current.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got := func() string {
		var value string
		if err := s.db.QueryRow(`SELECT COALESCE(effort_preference,'') FROM agent WHERE id=?`, agent.ID).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	if got() != "low" {
		t.Fatalf("request rewrote outgoing effort to %q", got())
	}
	if _, err := s.db.Exec(`UPDATE switch_handoff SET status='ready',source='written',body_json='{}' WHERE agent_id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	if controls, err := s.AdvanceAgentSwitches(ctx); err != nil || len(controls) != 1 || controls[0].Desired != "not_accepting" {
		t.Fatalf("drain control %+v %v", controls, err)
	}
	if got() != "low" {
		t.Fatalf("drain rewrote outgoing effort to %q", got())
	}
	controls, err := s.AdvanceAgentSwitches(ctx)
	if err != nil || len(controls) != 1 || controls[0].Generation != 1 {
		t.Fatalf("successor start %+v %v", controls, err)
	}
	if got() != "low" {
		t.Fatalf("unconfirmed successor rewrote effort to %q", got())
	}
	if err := s.ConfirmSpawn(ctx, agent.ID, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatal(err)
	}
	if got() != "high" {
		t.Fatalf("cutover effort = %q, want high (card %+v)", got(), card)
	}
}

// TestSwitchCancelKeepsOutgoingEffort covers a cancelled handoff: a request
// targeting another effort must not leave that preference on the old agent.
func TestSwitchCancelKeepsOutgoingEffort(t *testing.T) {
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='claude',variant='native',model='haiku',provider='anthropic',effort_preference='low' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	current, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	effort := "high"
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitchWithContinuity(agent.ID, "usr_switch_cont", room.ID, "codex", "native", "gpt-6-sol", "openai", &effort, "", "", "", current.DesiredRev, true)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_cont", "cancel", card.DesiredRev); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := s.db.QueryRow(`SELECT COALESCE(effort_preference,'') FROM agent WHERE id=?`, agent.ID).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "low" {
		t.Fatalf("cancelled switch left effort %q on outgoing agent", value)
	}
}

// TestBoundarySwitchDenyClearsHandoff pins the shared cleanup contract: a
// denied boundary switch removes the pending handoff marker with the switch.
func TestBoundarySwitchDenyClearsHandoff(t *testing.T) {
	s, project, room, agent, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_boundary_cleanup','owner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_boundary_cleanup','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE checkout SET canonical_path='/other/worktree' WHERE id=?`, agent.CheckoutID); err != nil {
		t.Fatal(err)
	}
	var card AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		card, err = tx.BeginAgentSwitch(agent.ID, "usr_boundary_cleanup", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if card.BoundaryPending == "" {
		t.Fatalf("no boundary pending for outside checkout: %+v", card)
	}
	if _, err := s.db.Exec(`INSERT INTO switch_handoff(agent_id,room_id,status,requested_at,overall_deadline,prior_desired) VALUES (?,?,?,?,?,?)`, agent.ID, room.ID, "waiting", "2026-01-01T00:00:00.000000000Z", "2026-01-01T00:10:00.000000000Z", "active"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideBoundary(ctx, card.BoundaryPending, "usr_boundary_cleanup", "deny-switch-cleanup", "deny", 0); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM switch_handoff WHERE agent_id=?`, agent.ID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("denied switch left %d switch_handoff marker(s)", count)
	}
}

// TestBoundarySweepSkipsRevokedTarget keeps one bad switch target from
// aborting every other pending switch in the same advance transaction.
func TestBoundarySweepSkipsRevokedTarget(t *testing.T) {
	s, project, room, badAgent, sibling := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_sweep','owner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_sweep','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host,revoked_at) VALUES ('mch_revoked','revoked','hash',1,0,?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	var bad, healthy AgentCard
	if err := s.Tx(ctx, func(tx *Tx) error {
		var err error
		if bad, err = tx.BeginAgentSwitch(badAgent.ID, "usr_sweep", room.ID, "claude", "native", "haiku", "anthropic", nil, 0); err != nil {
			return err
		}
		healthy, err = tx.BeginAgentSwitch(sibling.ID, "usr_sweep", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if bad.Switch == nil || healthy.Switch == nil {
		t.Fatalf("switches not requested: bad=%+v healthy=%+v", bad.Switch, healthy.Switch)
	}
	if _, err := s.db.Exec(`UPDATE agent_switch SET machine_id='mch_revoked',checkout_path='/outside/revoked' WHERE agent_id=?`, badAgent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET desired='not_accepting' WHERE id IN (?,?)`, badAgent.ID, sibling.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AdvanceAgentSwitches(ctx); err != nil {
		t.Fatalf("one revoked target aborted the switch sweep: %v", err)
	}
	var state, switchError string
	if err := s.db.QueryRow(`SELECT state,COALESCE(error,'') FROM agent_switch WHERE agent_id=?`, badAgent.ID).Scan(&state, &switchError); err != nil {
		t.Fatal(err)
	}
	if state != "failed" || !strings.Contains(switchError, "machine") {
		t.Fatalf("revoked target state=%q error=%q", state, switchError)
	}
	var generation int
	var tool, model string
	if err := s.db.QueryRow(`SELECT generation,tool,model FROM agent WHERE id=?`, sibling.ID).Scan(&generation, &tool, &model); err != nil {
		t.Fatal(err)
	}
	if generation != 1 || tool != "claude" || model != "haiku" {
		t.Fatalf("healthy sibling did not advance: generation=%d tool=%s model=%s", generation, tool, model)
	}
	if err := s.db.QueryRow(`SELECT state FROM agent_switch WHERE agent_id=?`, sibling.ID).Scan(&state); err != nil || state != "starting" {
		t.Fatalf("healthy sibling switch state=%q err=%v", state, err)
	}
}

// TestOrdinaryProviderLimitDoesNotBlockSwitch covers the escalation path from a
// usage hold: a plain provider_limit row pauses dispatch but is not a genuine
// recovery block and must not refuse an otherwise eligible switch.
func TestOrdinaryProviderLimitDoesNotBlockSwitch(t *testing.T) {
	s, _, room, agent := switchReviewFixture(t)
	if _, err := s.db.Exec(`UPDATE agent SET tool='codex',variant='native',model='gpt-6-sol',provider='openai' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	turn, err := s.RecordTurn(context.Background(), Turn{AgentID: agent.ID, SessionID: "ses_one", Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := s.db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES (?,?,?,?,?)`,
		agent.ID, turn.ID, now.Format(timestampLayout), now.Add(time.Hour).Format(timestampLayout), "codex"); err != nil {
		t.Fatal(err)
	}
	var blocked int
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked != 0 {
		t.Fatalf("provider_limit set recovery_block=%d", blocked)
	}
	if err := s.Tx(context.Background(), func(tx *Tx) error {
		_, err := tx.BeginAgentSwitch(agent.ID, "usr_switch", room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatalf("ordinary provider limit refused switch: %v", err)
	}
}

// TestForceHandoffBypassesProviderLimitForOneTurn pins the split dispatch gate:
// a dedicated handoff turn waits under a provider limit until one-shot force is
// set, then dispatches once and consumes the flag.
func TestForceHandoffBypassesProviderLimitForOneTurn(t *testing.T) {
	s, _, room, agent := continuityFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE agent SET tool='codex',variant='native',model='gpt-6-sol',provider='openai' WHERE id=?`, agent.ID); err != nil {
		t.Fatal(err)
	}
	card := beginContinuity(t, s, room, agent)
	if card.Switch == nil || card.Switch.HandoffStatus != "waiting" {
		t.Fatalf("requested %+v", card)
	}
	turn, err := s.RecordTurn(ctx, Turn{AgentID: agent.ID, SessionID: "ses_one", Generation: 0, RoomID: room.ID, Attempt: 1, Mode: "normal", Exec: "exited"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE turn SET exec='exited',settle='settled',ended_at=? WHERE id=?`, timestamp(), turn.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if _, err := s.db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES (?,?,?,?,?)`,
		agent.ID, turn.ID, now.Format(timestampLayout), now.Add(time.Hour).Format(timestampLayout), "codex"); err != nil {
		t.Fatal(err)
	}
	if controls, err := s.AdvanceAgentSwitches(ctx); err != nil || len(controls) != 0 {
		t.Fatalf("handoff turn start %+v %v", controls, err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || ready {
		t.Fatalf("provider limit did not hold the handoff turn: ready=%t %v", ready, err)
	}
	pending, err := s.AgentCardByID(ctx, agent.ID)
	if err != nil || pending.Switch == nil || pending.Switch.HandoffStatus != "pending" || !pending.Switch.CanForceHandoff || pending.Switch.ForceHandoff {
		t.Fatalf("pending force card %+v %v", pending.Switch, err)
	}
	forced, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_cont", "force-handoff", pending.DesiredRev)
	if err != nil || forced.Switch == nil || !forced.Switch.ForceHandoff || forced.Switch.CanForceHandoff {
		t.Fatalf("forced card %+v %v", forced.Switch, err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, agent.ID, "")
	if err != nil || !ready || !strings.Contains(string(delivery.Context), "switch_handoff_request") {
		t.Fatalf("forced handoff dispatch ready=%t err=%v context=%s", ready, err, delivery.Context)
	}
	var force int
	if err := s.db.QueryRow(`SELECT force_handoff FROM agent_switch WHERE agent_id=?`, agent.ID).Scan(&force); err != nil {
		t.Fatal(err)
	}
	if force != 0 {
		t.Fatalf("force flag survived dispatch: %d", force)
	}
	if _, again, err := s.PrepareDispatch(ctx, agent.ID, ""); err != nil || again {
		t.Fatalf("forced handoff dispatched a second turn: ready=%t %v", again, err)
	}
}

// TestForceHandoffClearsOnContinueAndCancel covers the one-shot clearing paths
// for a waiting handoff.
func TestForceHandoffClearsOnContinueAndCancel(t *testing.T) {
	for _, action := range []string{"continue", "cancel"} {
		t.Run(action, func(t *testing.T) {
			s, _, room, agent := continuityFixture(t, false)
			ctx := context.Background()
			card := beginContinuity(t, s, room, agent)
			forced, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_cont", "force-handoff", card.DesiredRev)
			if err != nil || forced.Switch == nil || !forced.Switch.ForceHandoff {
				t.Fatalf("force waiting: %+v %v", forced.Switch, err)
			}
			done, err := s.SwitchContinuityAction(ctx, agent.ID, "usr_switch_cont", action, forced.DesiredRev)
			if err != nil {
				t.Fatal(err)
			}
			if action == "continue" {
				if done.Switch == nil || done.Switch.HandoffStatus != "automatic" || done.Switch.ForceHandoff {
					t.Fatalf("continue left %+v", done.Switch)
				}
				var force int
				if err := s.db.QueryRow(`SELECT force_handoff FROM agent_switch WHERE agent_id=?`, agent.ID).Scan(&force); err != nil || force != 0 {
					t.Fatalf("continue force=%d %v", force, err)
				}
			} else if done.Switch != nil {
				t.Fatalf("cancel left switch %+v", done.Switch)
			}
		})
	}
}
