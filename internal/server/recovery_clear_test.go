package server

import (
	"context"
	"net/http"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func attachRecoveryClearMachine(t *testing.T, f *fixture) {
	t.Helper()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}}}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	t.Cleanup(func() {
		f.srv.machineMu.Lock()
		if f.srv.machines[f.machineID] == machine {
			delete(f.srv.machines, f.machineID)
		}
		f.srv.machineMu.Unlock()
	})
}

func (f *fixture) seedRecoveryClearWorker(t *testing.T, key string) store.AgentCard {
	t.Helper()
	attachRecoveryClearMachine(t, f)
	status, card, raw := f.spawnRequest(t, key, "worker")
	if status != http.StatusCreated || card.ID == "" {
		t.Fatalf("spawn=%d %+v %+v", status, card, raw)
	}
	if _, err := f.exec(`UPDATE agent SET desired='active',observed='idle',recovery_block=1 WHERE id=?`, card.ID); err != nil {
		t.Fatal(err)
	}
	return card
}

func (f *fixture) agentSessionForRecoveryClear(t *testing.T, agentID string) string {
	t.Helper()
	sessionID := ""
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT id FROM session WHERE agent_id=? ORDER BY generation LIMIT 1`, agentID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if rows.Next() {
			if err := rows.Scan(&sessionID); err != nil {
				return err
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if sessionID != "" {
			return nil
		}
		sessionID = "ses_clear_" + agentID
		_, err = tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, sessionID, agentID, "2026-01-01T00:00:00.000000000Z")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return sessionID
}

func (f *fixture) insertRecoveryClearTurn(t *testing.T, id, agentID, sessionID, roomID, parentID, mode, execValue, outcome, settle string) {
	t.Helper()
	var parent any
	if parentID != "" {
		parent = parentID
	}
	var outcomeArg any
	if outcome != "" {
		outcomeArg = outcome
	}
	var settleArg any
	if settle != "" {
		settleArg = settle
	}
	if _, err := f.exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,parent_turn_id,attempt,mode,exec,outcome,settle)
		VALUES (?,?,?,0,?,?,1,?,?,COALESCE(?, 'none'),COALESCE(?, 'pending'))`, id, agentID, sessionID, roomID, parent, mode, execValue, outcomeArg, settleArg); err != nil {
		t.Fatal(err)
	}
}

func TestAgentRecoveryClearRouteRefusesActiveHolds(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{
		"open-recovery", "open-delivery-failed",
		"pending-diagnostic", "running-diagnostic", "pending-continuation", "running-continuation",
		"pending-root-normal", "running-root-normal",
		"unresolved-lost", "provider-limit",
	} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			f := newFixture(t)
			f.seed()
			card := f.seedRecoveryClearWorker(t, "clear-"+hold)
			sessionID := f.agentSessionForRecoveryClear(t, card.ID)
			if _, err := f.exec(`UPDATE turn SET exec='exited' WHERE agent_id=? AND exec IN ('pending','running')`, card.ID); err != nil {
				t.Fatal(err)
			}
			switch hold {
			case "open-recovery", "open-delivery-failed":
				kind := "recovery"
				if hold == "open-delivery-failed" {
					kind = "delivery_failed"
				}
				if _, err := f.exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,state,created_at)
					VALUES (?,?,?,?,'agent',?,?,'open',?)`, "inb_clear_"+hold, f.project.ID, f.room.ID, card.ID, card.ID, kind, "2026-01-01T00:00:00.000000000Z"); err != nil {
					t.Fatal(err)
				}
			case "pending-diagnostic":
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "", "diagnostic", "pending", "", "")
			case "running-diagnostic":
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "", "diagnostic", "running", "", "")
			case "pending-continuation":
				f.insertRecoveryClearTurn(t, "trn_clear_parent", card.ID, sessionID, f.room.ID, "", "normal", "exited", "completed", "settled")
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "trn_clear_parent", "normal", "pending", "", "")
			case "running-continuation":
				f.insertRecoveryClearTurn(t, "trn_clear_parent", card.ID, sessionID, f.room.ID, "", "normal", "exited", "completed", "settled")
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "trn_clear_parent", "normal", "running", "", "")
			case "pending-root-normal":
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "", "normal", "pending", "", "")
			case "running-root-normal":
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "", "normal", "running", "", "")
			case "unresolved-lost":
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "", "normal", "lost", "unknown", "pending")
			case "provider-limit":
				f.insertRecoveryClearTurn(t, "trn_clear_hold", card.ID, sessionID, f.room.ID, "", "normal", "exited", "completed", "settled")
				if _, err := f.exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES (?,'trn_clear_hold',?,'2099-01-01T00:00:00Z','codex')`,
					card.ID, "2026-01-01T00:00:00.000000000Z"); err != nil {
					t.Fatal(err)
				}
			}
			resp := f.request(http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil, true)
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusConflict {
				t.Fatalf("clear with hold %s: status=%d, want 409", hold, resp.StatusCode)
			}
			var block int
			var desired, observed string
			if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
				rows, err := tx.QueryContextRows(`SELECT recovery_block,desired,observed FROM agent WHERE id=?`, card.ID)
				if err != nil {
					return err
				}
				defer rows.Close()
				if !rows.Next() {
					t.Fatal("agent row missing")
				}
				return rows.Scan(&block, &desired, &observed)
			}); err != nil {
				t.Fatal(err)
			}
			if block != 1 || desired != "active" || observed != "idle" {
				t.Fatalf("after refused clear with hold %s: block=%d desired=%q observed=%q, want 1/active/idle", hold, block, desired, observed)
			}
		})
	}
}

func TestAgentRecoveryClearRoutePermissionsAndIdempotency(t *testing.T) {
	t.Parallel()
	w := newAdminWorld(t)
	card := w.f.seedRecoveryClearWorker(t, "clear-auth")
	if _, err := w.f.exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,state,created_at)
		VALUES ('inb_clear_auth',?,?,?,'agent',?,'recovery','open',?)`, w.f.project.ID, w.f.room.ID, card.ID, card.ID, "2026-01-01T00:00:00.000000000Z"); err != nil {
		t.Fatal(err)
	}
	for _, who := range []adminActor{w.viewer, w.out} {
		if code := w.call(t, who, http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil); code != http.StatusForbidden {
			t.Fatalf("clear by %s with a hold: status=%d, want 403", who.name, code)
		}
	}
	if code := w.call(t, w.pOwner, http.MethodPost, "/api/agents/agt_unknown/recovery/clear", nil); code != http.StatusForbidden {
		t.Fatalf("clear unknown by project owner: status=%d, want 403", code)
	}
	if _, err := w.f.exec(`DELETE FROM inbox_item WHERE id='inb_clear_auth'`); err != nil {
		t.Fatal(err)
	}
	if code := w.call(t, w.viewer, http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil); code != http.StatusForbidden {
		t.Fatalf("clear by viewer: status=%d, want 403", code)
	}
	if code := w.call(t, w.pOwner, http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil); code != http.StatusNoContent {
		t.Fatalf("clear by project owner: status=%d, want 204", code)
	}
	var block int
	var desired, observed string
	if err := w.f.db.Tx(context.Background(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT recovery_block,desired,observed FROM agent WHERE id=?`, card.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatal("agent row missing")
		}
		return rows.Scan(&block, &desired, &observed)
	}); err != nil {
		t.Fatal(err)
	}
	if block != 0 || desired != "active" || observed != "idle" {
		t.Fatalf("after clear: block=%d desired=%q observed=%q, want 0/active/idle", block, desired, observed)
	}
	if code := w.call(t, w.oper, http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil); code != http.StatusNoContent {
		t.Fatalf("repeat clear by operator: status=%d, want 204", code)
	}
	if _, err := w.f.exec(`UPDATE agent SET recovery_block=1 WHERE id=?`, card.ID); err != nil {
		t.Fatal(err)
	}
	// A person who belongs only to another project cannot clear this project's agent.
	if _, err := w.f.exec(`INSERT INTO membership(project_id,user_id,role) SELECT ?,id,'owner' FROM user WHERE login='outsider'`, w.other); err != nil {
		t.Fatal(err)
	}
	if code := w.call(t, w.out, http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil); code != http.StatusForbidden {
		t.Fatalf("clear by another project's owner: status=%d, want 403", code)
	}
	if code := w.call(t, w.owner, http.MethodPost, "/api/agents/"+card.ID+"/recovery/clear", nil); code != http.StatusNoContent {
		t.Fatalf("clear by instance owner: status=%d, want 204", code)
	}
}
