package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// dropPoolProvenance undoes migration 143's tables and columns (the inbox_item rebuild replays as it is), for a test that replays it.
func dropPoolProvenance(t *testing.T, s *Store) {
	t.Helper()
	for _, statement := range []string{`DROP TABLE pool_respawn`, `ALTER TABLE agent DROP COLUMN pool_origin`, `ALTER TABLE agent DROP COLUMN pool_launcher_id`,
		`ALTER TABLE agent DROP COLUMN pool_model`, `ALTER TABLE agent DROP COLUMN pool_kept_sig`} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

// dropSupervisorInstances undoes migration 140 (the instance table, the owner columns and their indexes), migration 176 (the full
// journal reference indexes) and, with dropPoolProvenance, migration 143's tables and columns and migration 145's answer-tool column,
// for a test that replays them.
func dropSupervisorInstances(t *testing.T, s *Store) {
	t.Helper()
	dropPoolProvenance(t, s)
	for _, statement := range []string{`DROP INDEX turn_open_journal`, `DROP INDEX command_job_open_journal`,
		`DROP INDEX turn_journal`, `DROP INDEX command_job_machine_journal`,
		`ALTER TABLE turn DROP COLUMN journal_id`, `ALTER TABLE command_job DROP COLUMN journal_id`, `DROP TABLE supervisor_instance`,
		`ALTER TABLE turn DROP COLUMN answer_tool`} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

// rewindWorkerRecoveryMigration (also drops room.purpose, the login columns, message.outcome and turn.handoff_outcome_required, which later migrations add) restores the pre-120 schema for tests that
// construct an older database from a current fixture before replaying upgrades.
func rewindWorkerRecoveryMigration(t *testing.T, s *Store) {
	t.Helper()
	dropSupervisorInstances(t, s)
	for _, statement := range []string{
		`ALTER TABLE room DROP COLUMN purpose`,
		`ALTER TABLE turn DROP COLUMN login`,
		`ALTER TABLE provider_limit DROP COLUMN login`,
		`ALTER TABLE message DROP COLUMN outcome`,
		`ALTER TABLE turn DROP COLUMN handoff_outcome_required`,
		`DROP INDEX inbox_lead_recovery_due`,
		`DROP INDEX inbox_ask_manager_due`,
		`ALTER TABLE inbox_item DROP COLUMN lead_due_at`,
		`ALTER TABLE inbox_item DROP COLUMN recovery_lead_id`,
		`ALTER TABLE settings_project DROP COLUMN worker_recovery_to_lead`,
		`ALTER TABLE settings_project DROP COLUMN worker_recovery_escalate_minutes`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

// dropColumnsSince130 drops the columns migrations 130 (the login columns), 131 (message.outcome) and 132 (turn.handoff_outcome_required) add, for a test that replays them by
// deleting version rows.
func dropColumnsSince130(t *testing.T, s *Store) {
	t.Helper()
	dropSupervisorInstances(t, s)
	for _, statement := range []string{`ALTER TABLE turn DROP COLUMN login`, `ALTER TABLE provider_limit DROP COLUMN login`, `ALTER TABLE message DROP COLUMN outcome`, `ALTER TABLE turn DROP COLUMN handoff_outcome_required`, `ALTER TABLE agent DROP COLUMN approved_by`} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
}

// inboxOpenAgentKindIndexVersion is the migration that adds the partial
// open-Inbox (agent_id, kind) index, found by its index name so the stacker can
// renumber migrations without touching these tests.
func inboxOpenAgentKindIndexVersion() int {
	for _, m := range migrations {
		if strings.Contains(m.sql, "inbox_open_agent_kind") {
			return m.version
		}
	}
	panic("the open-inbox agent index migration is missing")
}

const inboxOpenAgentKindIndexSQL = "CREATE INDEX inbox_open_agent_kind ON inbox_item(agent_id,kind) WHERE state='open'"

// checkInboxOpenAgentKindIndex asserts the migration created exactly one index
// with the expected name, non-unique partial definition and column order.
func checkInboxOpenAgentKindIndex(t *testing.T, db *sql.DB) {
	t.Helper()
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='inbox_item' AND name='inbox_open_agent_kind'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("inbox_open_agent_kind indexes = %d, want 1", count)
	}
	var indexSQL string
	if err := db.QueryRow(`SELECT sql FROM sqlite_master WHERE type='index' AND name='inbox_open_agent_kind'`).Scan(&indexSQL); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(indexSQL) != inboxOpenAgentKindIndexSQL {
		t.Fatalf("index definition = %q, want %q", indexSQL, inboxOpenAgentKindIndexSQL)
	}
	rows, err := db.Query(`PRAGMA index_list(inbox_item)`)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for rows.Next() {
		var seq, unique, partial int
		var name, origin string
		if err := rows.Scan(&seq, &name, &unique, &origin, &partial); err != nil {
			t.Fatal(err)
		}
		if name != "inbox_open_agent_kind" {
			continue
		}
		if unique != 0 || origin != "c" || partial != 1 {
			t.Fatalf("index_list = unique %d origin %q partial %d, want 0, c, 1", unique, origin, partial)
		}
		found = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if !found {
		t.Fatal("inbox_open_agent_kind missing from PRAGMA index_list(inbox_item)")
	}
	cols, err := db.Query(`PRAGMA index_info(inbox_open_agent_kind)`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for cols.Next() {
		var seqno, cid int
		var name string
		if err := cols.Scan(&seqno, &cid, &name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if err := cols.Err(); err != nil {
		t.Fatal(err)
	}
	cols.Close()
	if !reflect.DeepEqual(names, []string{"agent_id", "kind"}) {
		t.Fatalf("index columns = %v, want [agent_id kind]", names)
	}
}

func seedInboxIndexRows(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_idx','index','/tmp/idx','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES ('room_idx','prj_idx',0,'home','index','usr_idx','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO inbox_item(id,project_id,room_id,requester_kind,requester_id,kind,state,created_at) VALUES
			('inb_idx_resolved','prj_idx','room_idx','system','system','recovery','resolved','2026-01-01T00:00:01.000000000Z'),
			('inb_idx_open_recovery','prj_idx','room_idx','system','system','recovery','open','2026-01-01T00:00:02.000000000Z'),
			('inb_idx_open_failed','prj_idx','room_idx','system','system','delivery_failed','open','2026-01-01T00:00:03.000000000Z'),
			('inb_idx_open_question','prj_idx','room_idx','system','system','question','open','2026-01-01T00:00:04.000000000Z'),
			('inb_idx_withdrawn','prj_idx','room_idx','system','system','recovery','withdrawn','2026-01-01T00:00:05.000000000Z'),
			('inb_idx_superseded','prj_idx','room_idx','system','system','delivery_failed','superseded','2026-01-01T00:00:06.000000000Z')`,
		`UPDATE inbox_item SET lead_due_at='2026-01-02T00:00:00.000000000Z' WHERE id='inb_idx_open_failed'`,
		`UPDATE inbox_item SET resolved_by='usr_idx', resolved_at='2026-01-01T00:00:07.000000000Z' WHERE id='inb_idx_resolved'`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed inbox index rows: %v", err)
		}
	}
}

func inboxItemSnapshot(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT id||'|'||project_id||'|'||room_id||'|'||COALESCE(agent_id,'')||'|'||requester_kind||'|'||requester_id||'|'||kind||'|'||state||'|'||created_at||'|'||COALESCE(lead_due_at,'')||'|'||COALESCE(recovery_lead_id,'')
		FROM inbox_item ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var snapshot []string
	for rows.Next() {
		var row string
		if err := rows.Scan(&row); err != nil {
			t.Fatal(err)
		}
		snapshot = append(snapshot, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return snapshot
}

// Migration 207 (or its renumbered successor) creates the partial
// inbox_open_agent_kind index on a fresh database, upgrades a populated
// pre-index database without touching its rows, and replays harmlessly when
// the index is already present.
func TestMigrationInboxOpenAgentKindIndexFreshUpgradeAndReplay(t *testing.T) {
	ctx := context.Background()
	version := inboxOpenAgentKindIndexVersion()
	fresh := databaseAtVersion(t, filepath.Join(t.TempDir(), "fresh.sqlite"), 0)
	defer fresh.Close()
	checkInboxOpenAgentKindIndex(t, fresh)
	var freshVersion int
	if err := fresh.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&freshVersion); err != nil || freshVersion != LatestSchemaVersion() {
		t.Fatalf("fresh version = %d, %v; want %d", freshVersion, err, LatestSchemaVersion())
	}

	path := filepath.Join(t.TempDir(), "upgrade.sqlite")
	pending := databaseAtVersion(t, path, version-1)
	defer pending.Close()
	seedInboxIndexRows(t, pending)
	before := inboxItemSnapshot(t, pending)
	if len(before) != 6 {
		t.Fatalf("seeded inbox items = %d, want 6", len(before))
	}
	var count int
	if err := pending.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='inbox_open_agent_kind'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("index present before migration %d: count=%d err=%v", version, count, err)
	}
	if err := migrateUpTo(ctx, pending, version); err != nil {
		t.Fatalf("migrate %d: %v", version, err)
	}
	checkInboxOpenAgentKindIndex(t, pending)
	var upgraded int
	if err := pending.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&upgraded); err != nil || upgraded != version {
		t.Fatalf("upgraded version = %d, %v; want %d", upgraded, err, version)
	}
	if after := inboxItemSnapshot(t, pending); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed by migration %d:\nbefore %v\nafter  %v", version, before, after)
	}

	if _, err := pending.Exec(`DELETE FROM schema_version WHERE version=?`, version); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, pending, 0); err != nil {
		t.Fatalf("replay of migration %d with the index present: %v", version, err)
	}
	checkInboxOpenAgentKindIndex(t, pending)
	if after := inboxItemSnapshot(t, pending); !reflect.DeepEqual(before, after) {
		t.Fatalf("rows changed by replayed migration %d:\nbefore %v\nafter  %v", version, before, after)
	}
	var replayed int
	if err := pending.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&replayed); err != nil || replayed != LatestSchemaVersion() {
		t.Fatalf("replayed version = %d, %v; want %d", replayed, err, LatestSchemaVersion())
	}
}
