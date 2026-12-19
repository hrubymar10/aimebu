package server

import (
	"bytes"
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

const wantWorktreeGoneMessage = "the room's worktree was removed; reopen the room and start a worktree again before resuming the agent"

func seedRemovedRoomWorktreeInServer(t *testing.T, f *fixture, roomID, agentID, treePath string) {
	t.Helper()
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id=(SELECT checkout_id FROM agent WHERE id=?)`, treePath, agentID); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO room_worktree(room_id,base_ref,branch_name,relative_path,state,created_at,updated_at)
			VALUES (?,'abc123def456abc123def456abc123def456abc1','gone-branch','gone','removed',?,?)`, roomID, ts, ts); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO room_worktree_instance(room_id,machine_id,canonical_path,state,updated_at)
			SELECT ?,(SELECT machine_id FROM agent WHERE id=?),?,'removed',?`, roomID, agentID, treePath, ts)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func postWorktreeInboxDecision(t *testing.T, f *fixture, itemID, key string, body map[string]any) (int, map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", f.http.URL+"/api/inbox/"+itemID+"/decision", bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", key)
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var result map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&result); err != nil {
		t.Fatalf("decision body: %v", err)
	}
	return resp.StatusCode, result
}

func worktreeInboxState(t *testing.T, f *fixture, itemID string) (string, int64) {
	t.Helper()
	var state string
	var rev int64
	if err := f.db.Tx(context.Background(), func(tx *store.Tx) error {
		rows, err := tx.QueryContextRows(`SELECT state,rev FROM inbox_item WHERE id=?`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		if !rows.Next() {
			return nil
		}
		return rows.Scan(&state, &rev)
	}); err != nil {
		t.Fatal(err)
	}
	return state, rev
}

func TestInboxBoundaryApproveRefusesRemovedRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	ctx := context.Background()
	treePath := filepath.Join(t.TempDir(), "removed-tree")
	seedRemovedRoomWorktreeInServer(t, f, f.room.ID, agent.ID, treePath)
	allowed, err := f.db.EnsureSpawnBoundary(ctx, agent.ID)
	if err != nil || allowed {
		t.Fatalf("held spawn allowed=%t err=%v", allowed, err)
	}
	card, err := f.db.AgentCardByID(ctx, agent.ID)
	if err != nil || card.BoundaryPending == "" || card.Desired != "not_accepting" {
		t.Fatalf("pending card=%+v err=%v", card, err)
	}
	status, body := postWorktreeInboxDecision(t, f, card.BoundaryPending, "boundary-approve-gone", map[string]any{"choice": "approve", "rev": 0})
	if status != http.StatusConflict || body["error"] != "worktree_gone" || body["message"] != wantWorktreeGoneMessage {
		t.Fatalf("boundary approval status=%d body=%v", status, body)
	}
	if state, rev := worktreeInboxState(t, f, card.BoundaryPending); state != "open" || rev != 0 {
		t.Fatalf("refused approval changed item state=%q rev=%d", state, rev)
	}
	after, err := f.db.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" || after.BoundaryPending != card.BoundaryPending {
		t.Fatalf("refused approval changed agent: %+v err=%v", after, err)
	}
}

func TestInboxBoundaryDenyRefusesRemovedRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	ctx := context.Background()
	treePath := filepath.Join(t.TempDir(), "other-worktree")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE checkout SET canonical_path=? WHERE id=?`, treePath, agent.CheckoutID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ownerID := f.ownerUserID(t)
	var card store.AgentCard
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		var err error
		card, err = tx.BeginAgentSwitch(agent.ID, ownerID, f.room.ID, "claude", "native", "haiku", "anthropic", nil, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if card.BoundaryPending == "" || card.Desired != "not_accepting" {
		t.Fatalf("switch pending: %+v", card)
	}
	seedRemovedRoomWorktreeInServer(t, f, f.room.ID, agent.ID, treePath)
	status, body := postWorktreeInboxDecision(t, f, card.BoundaryPending, "boundary-deny-gone", map[string]any{"choice": "deny", "rev": 0})
	if status != http.StatusConflict || body["error"] != "worktree_gone" || body["message"] != wantWorktreeGoneMessage {
		t.Fatalf("boundary denial status=%d body=%v", status, body)
	}
	if state, rev := worktreeInboxState(t, f, card.BoundaryPending); state != "open" || rev != 0 {
		t.Fatalf("refused denial changed item state=%q rev=%d", state, rev)
	}
	after, err := f.db.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" || after.BoundaryPending != card.BoundaryPending || after.Switch == nil {
		t.Fatalf("refused denial changed agent: %+v err=%v", after, err)
	}
}

func TestInboxRecoveryContinueRefusesRemovedRoomWorktree(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	agent, _, _, _ := f.execution(t)
	ctx := context.Background()
	treePath := filepath.Join(t.TempDir(), "removed-recovery-tree")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=?`, agent.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,created_at)
			VALUES (?,?,?,?,'agent',?,'recovery',?)`, "inb_worktree_continue", f.project.ID, f.room.ID, agent.ID, agent.ID, time.Now().UTC().Format(time.RFC3339Nano))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	seedRemovedRoomWorktreeInServer(t, f, f.room.ID, agent.ID, treePath)
	status, body := postWorktreeInboxDecision(t, f, "inb_worktree_continue", "recovery-continue-gone", map[string]any{"choice": "continue", "rev": 0})
	if status != http.StatusConflict || body["error"] != "worktree_gone" || body["message"] != wantWorktreeGoneMessage {
		t.Fatalf("recovery continue status=%d body=%v", status, body)
	}
	if state, rev := worktreeInboxState(t, f, "inb_worktree_continue"); state != "open" || rev != 0 {
		t.Fatalf("refused continue changed item state=%q rev=%d", state, rev)
	}
	after, err := f.db.AgentCardByID(ctx, agent.ID)
	if err != nil || after.Desired != "not_accepting" {
		t.Fatalf("refused continue changed agent: %+v err=%v", after, err)
	}
}
