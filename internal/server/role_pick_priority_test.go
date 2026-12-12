package server

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A worker pool in priority mode always starts at its first entry that is not skipped: every spawn asks the first entry, no cursor
// moves, and the first entry wins again as soon as its login is healthy. Only a skip moves the pick down the list, and the spawn
// names what it passed over.
func TestRolePriorityPickStartsAtFirstHealthyEntry(t *testing.T) {
	f := roleDefaultPoolFixture(t, "claude", "codex")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE role SET spawn_pick_mode='priority' WHERE role_key='worker'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		status, card := spawnRoleDefault(t, f, fmt.Sprintf("priority-first-%d", i))
		if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" || len(card.Skipped) != 0 {
			t.Fatalf("priority pick %d must start at the first entry: %d %+v", i, status, card)
		}
	}
	setUsageProfile(t, f, "claude-code", "auth_missing")
	status, card := spawnRoleDefault(t, f, "priority-skip")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "codex" || card.Model != "gpt-6-sol" ||
		len(card.Skipped) != 1 || card.Skipped[0].Tool != "claude" || card.Skipped[0].Reason != "login_rejected" || card.AllUnhealthy {
		t.Fatalf("a rejected first entry must fall through to the next one: %d %+v", status, card)
	}
	setUsageProfile(t, f, "claude-code", "ok")
	status, card = spawnRoleDefault(t, f, "priority-healthy-again")
	if status != http.StatusCreated || !card.DefaultUsed || card.Tool != "claude" || card.Model != "haiku" || len(card.Skipped) != 0 {
		t.Fatalf("the first entry must win again once healthy: %d %+v", status, card)
	}
	defaults, err := f.db.RoleSpawnDefaults(t.Context(), f.project.ID, "worker")
	if err != nil || defaults.PickMode != "priority" || defaults.NextPosition != 0 {
		t.Fatalf("priority must not advance the in-turn cursor: %+v %v", defaults, err)
	}
}
