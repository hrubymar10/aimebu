package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func (f dmFixture) dmForce(t *testing.T, from, to Agent, body string, force bool) (AgentDMResult, error) {
	t.Helper()
	var result AgentDMResult
	err := f.s.Tx(context.Background(), func(tx *Tx) (err error) {
		result, err = tx.DMAgentAsTool(from.ID, to.ID, body, force)
		return err
	})
	return result, err
}

func (f dmFixture) chatCount(t *testing.T) int {
	t.Helper()
	var n int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM room WHERE dm_key IS NOT NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// dm_agent to an agent of the caller's own project that shares an open non-DM room is refused naming the room, and nothing is created.
func TestDMAgentRefusedWhenARoomIsShared(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	f.leadTurn(t, f.lead1)
	before := f.chatCount(t)
	_, err := f.dmForce(t, f.lead1, f.worker1, "hello", false)
	var shared *SharedRoomExistsError
	if !errors.As(err, &shared) {
		t.Fatalf("err=%v, want SharedRoomExistsError", err)
	}
	if len(shared.Rooms) != 1 || shared.Rooms[0].ID != f.task1.ID || shared.Rooms[0].Title != "task" {
		t.Fatalf("rooms=%+v, want the task room %s", shared.Rooms, f.task1.ID)
	}
	if msg := shared.Error(); !strings.Contains(msg, f.task1.ID) || !strings.Contains(msg, "(task)") || !strings.Contains(msg, "post there") {
		t.Errorf("message does not name the room and say to post there: %q", msg)
	}
	if got := f.chatCount(t); got != before {
		t.Errorf("a refused dm_agent created a chat: %d -> %d", before, got)
	}
}

// force:true bypasses the refusal, and a chat that already exists still receives a forced message (and refuses an unforced one).
func TestDMAgentForceBypassesTheSharedRoomRefusal(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	f.leadTurn(t, f.lead1)
	first, err := f.dmForce(t, f.lead1, f.worker1, "private", true)
	if err != nil || !first.Created {
		t.Fatalf("forced first message: %+v err=%v", first, err)
	}
	second, err := f.dmForce(t, f.lead1, f.worker1, "again", true)
	if err != nil || second.Created || second.RoomID != first.RoomID {
		t.Fatalf("forced message into the existing chat: %+v err=%v, want room %s", second, err, first.RoomID)
	}
	var shared *SharedRoomExistsError
	if _, err := f.dmForce(t, f.lead1, f.worker1, "unforced", false); !errors.As(err, &shared) {
		t.Fatalf("an unforced message with a shared room and an existing chat: %v", err)
	}
}

// Without a shared open non-DM room (the room is closed, or the target left it) dm_agent works as before.
func TestDMAgentWithoutASharedRoomIsNotRefused(t *testing.T) {
	t.Parallel()
	for name, closeSharing := range map[string]string{
		"room closed": `UPDATE room SET lifecycle='closed' WHERE id=?`,
		"target left": `UPDATE room_member SET left_at='2026-01-01T00:00:00.000000000Z' WHERE room_id=? AND member_kind='agent' AND member_id=(SELECT id FROM agent WHERE slug='one')`,
		"caller left": `UPDATE room_member SET left_at='2026-01-01T00:00:00.000000000Z' WHERE room_id=? AND member_kind='agent' AND member_id=(SELECT id FROM agent WHERE slug='lead')`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newDMFixture(t)
			f.leadTurn(t, f.lead1)
			if _, err := f.s.db.Exec(closeSharing, f.task1.ID); err != nil {
				t.Fatal(err)
			}
			if got, err := f.dmForce(t, f.lead1, f.worker1, "hello", false); err != nil || !got.Created {
				t.Fatalf("no shared room: %+v err=%v", got, err)
			}
		})
	}
}

// The refusal is for agents of the caller's own project: a lead's chat with another project's lead goes through even when both are in a room.
func TestDMAgentCrossProjectLeadIgnoresSharedRooms(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	f.leadTurn(t, f.lead1, f.bob)
	if _, err := f.s.db.Exec(`INSERT INTO room_member(room_id,member_kind,member_id,joined_at) VALUES (?,'agent',?,?)`, f.task1.ID, f.lead2.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if got, err := f.dmForce(t, f.lead1, f.lead2, "hello", false); err != nil || !got.Created {
		t.Fatalf("cross-project lead chat: %+v err=%v", got, err)
	}
}

// A refusal for authorization comes before the shared-room refusal, so the rooms named are only those of an agent the caller may reach.
func TestDMAgentSharedRoomRefusalFollowsTheGate(t *testing.T) {
	t.Parallel()
	f := newDMFixture(t)
	// Nobody woke the lead and its own project's owners cannot reach project two: forbidden, never the shared-room refusal.
	f.leadTurn(t, f.lead1)
	if _, err := f.dmForce(t, f.lead1, f.worker2, "hello", false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("err=%v, want forbidden", err)
	}
}

// Migration 175 rewrites only the exact unedited stored leader and dispatcher bodies of migration 174. The migration that
// follows it on the current stack rewrites the same unedited body again onto the shipped default with the council's lessons,
// so the full-stack upgrade ends there; the replays of 175 alone must not move the body back.
func TestMigration175UpdatesOnlyUneditedSpawningRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, id, old, want string
		rev                 int
	}{
		{"leader", "role_leader_default", structuredApprovalLeadRoleBody, markerLeadRoleBody, 1},
		{"dispatcher", "role_dispatcher_default", structuredApprovalDispatcherRoleBody, silentTurnDispatcherRoleBody, 1},
		{"edited leader", "role_leader_default", structuredApprovalLeadRoleBody + " owner edit", structuredApprovalLeadRoleBody + " owner edit", 2},
		{"edited dispatcher", "role_dispatcher_default", structuredApprovalDispatcherRoleBody + " owner edit", structuredApprovalDispatcherRoleBody + " owner edit", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "shared-room-role.sqlite")))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			ctx := context.Background()
			if err := migrateUpTo(ctx, db, 174); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`UPDATE role SET body=?,rev=? WHERE id=?`, tc.old, tc.rev, tc.id); err != nil {
				t.Fatal(err)
			}
			if err := migrate(ctx, db); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if _, err := db.Exec(`DELETE FROM schema_version WHERE version=175`); err != nil {
					t.Fatal(err)
				}
				if err := migrate(ctx, db); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, tc.id).Scan(&got); err != nil || got != tc.want {
				t.Fatalf("body=%q, want %q; error=%v", got, tc.want, err)
			}
		})
	}
	if strings.Contains(reachLeadRoleBody, "task room or dm_agent") || !strings.Contains(reachLeadRoleBody, "use dm_agent only when you share none") {
		t.Error("the shipped leader body lacks the shared-room wording")
	}
}
