package server

import (
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// list_agents carries, per agent, the context of its latest complete usage report: context_used, context_window and the
// compaction_threshold that report carried, so a lead or dispatcher sees how close an agent is to compaction without opening its
// card. Null, never 0, means the value is unknown; an agent of another project never appears at all.
func TestListAgentsCarriesTheContextOfTheLatestCompleteUsageReport(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_leader_default")
	reported, _ := f.createToolAgentNamed(t, "role_worker_default", "reported")
	unknown, _ := f.createToolAgentNamed(t, "role_worker_default", "unknown")
	windowOnly, _ := f.createToolAgentNamed(t, "role_worker_default", "windowonly")
	newest, _ := f.createToolAgentNamed(t, "role_worker_default", "newest")
	otherProject, foreign := f.otherProjectAgent(t)

	const old = "2026-01-01T00:00:00.000000000Z"
	const later = "2026-01-02T00:00:00.000000000Z"
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		agents := map[string]string{"reported": reported.ID, "windowonly": windowOnly.ID, "newest": newest.ID, "foreign": foreign.ID}
		for name, agentID := range agents {
			session, turn := "ses_ctx_"+name, "trn_ctx_"+name
			if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, session, agentID, old); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,?,0,?,1,'normal','exited',?)`, turn, agentID, session, f.room.ID, old); err != nil {
				return err
			}
		}
		for _, record := range []struct {
			id, turn, agent, project, createdAt string
			used, window, threshold             any
		}{
			// a complete report with the harness's own compaction threshold on it
			{"use_ctx_reported", "trn_ctx_reported", reported.ID, f.project.ID, old, 180000, 200000, 160000},
			// a report that names a window but no threshold
			{"use_ctx_windowonly", "trn_ctx_windowonly", windowOnly.ID, f.project.ID, old, 30000, 200000, nil},
			// two complete reports: the later one is the agent's context
			{"use_ctx_newest_old", "trn_ctx_newest", newest.ID, f.project.ID, old, 1000, 200000, nil},
			{"use_ctx_newest_new", "trn_ctx_newest", newest.ID, f.project.ID, later, 5000, 200000, nil},
			// another project's agent has a report too, and it stays out of this caller's list
			{"use_ctx_foreign", "trn_ctx_foreign", foreign.ID, otherProject.ID, old, 9000, 100000, nil},
		} {
			if _, err := tx.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,context_used,context_window,compaction_threshold,source,partial,created_at)
				VALUES (?,?,?,?,?,?,?,?,?,'measured',0,?)`,
				record.id, "evt_"+record.id, record.turn, record.agent, f.room.ID, record.project, record.used, record.window, record.threshold, record.createdAt); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	resp := f.toolRequest(t, "/api/agent/agents", key)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("list_agents: %d", resp.StatusCode)
	}
	var out struct {
		Agents []map[string]json.RawMessage `json:"agents"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	entry := func(agent store.Agent) map[string]json.RawMessage {
		t.Helper()
		for _, card := range out.Agents {
			var id string
			_ = json.Unmarshal(card["id"], &id)
			if id == agent.ID {
				return card
			}
		}
		t.Fatalf("agent %s is missing from list_agents", agent.Slug)
		return nil
	}
	// token reads one of the three fields: nil when the answer says null, fatal when the field is not in the answer at all.
	token := func(card map[string]json.RawMessage, field string, agent store.Agent) *int64 {
		t.Helper()
		raw, ok := card[field]
		if !ok {
			t.Fatalf("%s is missing from agent %s: %v", field, agent.Slug, card)
		}
		var value *int64
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatalf("%s of agent %s: %v (%s)", field, agent.Slug, err, raw)
		}
		return value
	}
	check := func(agent store.Agent, used, window, threshold *int64) {
		t.Helper()
		card := entry(agent)
		got := [3]*int64{token(card, "context_used", agent), token(card, "context_window", agent), token(card, "compaction_threshold", agent)}
		for i, want := range [3]*int64{used, window, threshold} {
			field := [...]string{"context_used", "context_window", "compaction_threshold"}[i]
			switch {
			case want == nil && got[i] != nil:
				t.Fatalf("agent %s: %s=%d, want null", agent.Slug, field, *got[i])
			case want != nil && (got[i] == nil || *got[i] != *want):
				t.Fatalf("agent %s: %s=%v, want %d", agent.Slug, field, got[i], *want)
			}
		}
	}
	n := func(value int64) *int64 { return &value }
	check(reported, n(180000), n(200000), n(160000))
	check(windowOnly, n(30000), n(200000), nil)
	check(newest, n(5000), n(200000), nil)
	// No complete report: unknown, and the fields say so with null rather than 0.
	check(unknown, nil, nil, nil)
	for _, card := range out.Agents {
		var id string
		_ = json.Unmarshal(card["id"], &id)
		if id == foreign.ID {
			t.Fatalf("list_agents shows another project's agent: %v", card)
		}
	}
}

// The older-supervisor notice replaces a harness's own configured threshold source only where the layered setting
// applies. Claude Code keeps its own threshold tooltip ("setting does not apply to this harness") on the same machine.
func TestRoomAgentsOlderSupervisorKeepsClaudeThresholdSource(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	claude, _ := f.createToolAgentNamed(t, "role_worker_default", "old-claude")
	codex, _ := f.createToolAgentNamed(t, "role_worker_default", "old-codex")
	const at = "2026-01-01T00:00:00.000000000Z"
	err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		for _, agent := range []struct {
			id, tool, variant, model string
		}{
			{claude.ID, "claude", "native", "haiku"},
			{codex.ID, "codex", "native", "gpt-6-sol"},
		} {
			if _, err := tx.Exec(`UPDATE agent SET tool=?,variant=?,model=? WHERE id=?`, agent.tool, agent.variant, agent.model, agent.id); err != nil {
				return err
			}
			session, turn := "ses_old_"+agent.tool, "trn_old_"+agent.tool
			if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, session, agent.id, at); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,?,0,?,1,'normal','exited',?)`, turn, agent.id, session, f.room.ID, at); err != nil {
				return err
			}
			record := "use_old_" + agent.tool
			if _, err := tx.Exec(`INSERT INTO usage_record(id,source_event_id,turn_id,agent_id,room_id,project_id,context_used,context_window,compaction_threshold,source,partial,created_at)
				VALUES (?,?,?,?,?,?,100000,1000000,400000,'measured',0,?)`, record, "evt_"+record, turn, agent.id, f.room.ID, f.project.ID, at); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	f.srv.machineMu.Lock()
	conn := &machineConn{id: f.machineID, supportsCompactionSetting: false}
	f.srv.machines[f.machineID] = conn
	f.srv.machineMu.Unlock()
	sources := func() map[string]string {
		t.Helper()
		resp := f.request("GET", "/api/rooms/"+f.room.ID+"/agents", nil, false)
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("room agents: %d", resp.StatusCode)
		}
		var cards []struct {
			ID          string            `json:"id"`
			LatestUsage *store.AgentUsage `json:"latest_usage"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&cards); err != nil {
			t.Fatal(err)
		}
		out := make(map[string]string)
		for _, card := range cards {
			if card.LatestUsage != nil {
				out[card.ID] = card.LatestUsage.CompactionThresholdSource
			}
		}
		return out
	}
	older := sources()
	if older[claude.ID] != "compaction_threshold" || older[codex.ID] != "needs_newer_supervisor" {
		t.Fatalf("older supervisor sources: claude=%q codex=%q", older[claude.ID], older[codex.ID])
	}
	f.srv.machineMu.Lock()
	conn.supportsCompactionSetting = true
	f.srv.machineMu.Unlock()
	newer := sources()
	if newer[claude.ID] != "compaction_threshold" || newer[codex.ID] != "compaction_threshold" {
		t.Fatalf("newer supervisor sources: claude=%q codex=%q", newer[claude.ID], newer[codex.ID])
	}
}
