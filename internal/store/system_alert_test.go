package store

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type systemAlertFixture struct {
	s                              *Store
	project                        Project
	home                           Room
	owner, operator, admin, viewer string
}

func newSystemAlertFixture(t *testing.T) systemAlertFixture {
	t.Helper()
	s, project, _, _, _ := wakeFixture(t)
	for _, statement := range []string{
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner','hash','{}','1')`,
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at,admin) VALUES ('usr_admin','admin','hash','{}','3',1)`,
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_operator','operator','hash','{}','4')`,
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_viewer','viewer','hash','{}','5')`,
		`INSERT INTO membership(project_id,user_id,role) VALUES ('` + project.ID + `','usr_owner','owner')`,
		`INSERT INTO membership(project_id,user_id,role) VALUES ('` + project.ID + `','usr_admin','operator')`,
		`INSERT INTO membership(project_id,user_id,role) VALUES ('` + project.ID + `','usr_operator','operator')`,
		`INSERT INTO membership(project_id,user_id,role) VALUES ('` + project.ID + `','usr_viewer','viewer')`,
	} {
		if _, err := s.db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	home, err := s.CreateRoom(context.Background(), Room{ProjectID: project.ID, Kind: "home", Title: "Home", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	return systemAlertFixture{s: s, project: project, home: home, owner: "usr_owner", operator: "usr_operator", admin: "usr_admin", viewer: "usr_viewer"}
}

func (f systemAlertFixture) report(t *testing.T, free, total int64, volumes ...string) {
	t.Helper()
	if len(volumes) == 0 {
		volumes = []string{"/disk"}
	}
	items := make([]DiskWatchVolume, 0, len(volumes))
	for _, volume := range volumes {
		items = append(items, DiskWatchVolume{Volume: volume, Label: "Work", FreeBytes: free, TotalBytes: total, Roots: []string{f.project.Folder}})
	}
	if err := f.s.RecordMachineDiskReport(context.Background(), "mch_wake", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339), Volumes: items}); err != nil {
		t.Fatal(err)
	}
}

func (f systemAlertFixture) alerts(t *testing.T, user string) []InboxEntry {
	t.Helper()
	items, err := f.s.InboxForUser(context.Background(), user)
	if err != nil {
		t.Fatal(err)
	}
	var out []InboxEntry
	for _, item := range items {
		if item.Kind == "system_alert" {
			out = append(out, item)
		}
	}
	return out
}

func TestSystemAlertLowDiskCardIsOwnerAddressedAndReadOnly(t *testing.T) {
	t.Parallel()
	f := newSystemAlertFixture(t)
	ctx := context.Background()
	f.report(t, 5<<30, 100<<30)
	owner := f.alerts(t, f.owner)
	if len(owner) != 1 {
		t.Fatalf("owner system alerts=%+v", owner)
	}
	item := owner[0]
	if item.CanDecide || item.FreeText || len(item.Options) != 0 || item.RoomID != f.home.ID ||
		!strings.Contains(item.Question, "Work (/disk)") || !strings.Contains(item.Question, "Disk space is low") {
		t.Fatalf("system alert=%+v", item)
	}
	if len(f.alerts(t, f.admin)) != 1 {
		t.Fatal("the instance admin member must see the system alert")
	}
	if got := f.alerts(t, f.operator); len(got) != 0 {
		t.Fatalf("an operator saw the system alert: %+v", got)
	}
	if got := f.alerts(t, f.viewer); len(got) != 0 {
		t.Fatalf("a viewer saw the system alert: %+v", got)
	}
	var requesterKind, requesterID, state, subtype string
	if err := f.s.db.QueryRow(`SELECT requester_kind,requester_id,state,COALESCE(json_extract(options_json,'$.subtype'),'') FROM inbox_item WHERE id=?`, item.ID).
		Scan(&requesterKind, &requesterID, &state, &subtype); err != nil || requesterKind != "system" || requesterID != "disk_space_low:mch_wake:/disk" || state != "open" || subtype != "disk_space_low" {
		t.Fatalf("item row: %s %s %s %q err=%v", requesterKind, requesterID, state, subtype, err)
	}
	var messages int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM message WHERE room_id=? AND author_kind='system'`, f.home.ID).Scan(&messages); err != nil || messages != 1 {
		t.Fatalf("system room messages=%d err=%v, want the existing notice", messages, err)
	}
	if err := f.s.AuthorizeInboxDecision(ctx, item.ID, f.owner); !errors.Is(err, ErrForbidden) {
		t.Fatalf("authorize decision on read-only alert: %v", err)
	}
	if _, _, err := f.s.AnswerInbox(ctx, item.ID, f.owner, "alert-answer", "hello", int(item.Rev)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("answer on read-only alert: %v", err)
	}
	if err := f.s.DismissInboxItem(ctx, item.ID, f.owner, int(item.Rev)); !errors.Is(err, ErrForbidden) {
		t.Fatalf("dismiss on read-only alert: %v", err)
	}
	// A repeated low report neither stacks cards nor posts a second notice.
	f.report(t, 5<<30, 100<<30)
	if got := f.alerts(t, f.owner); len(got) != 1 || got[0].ID != item.ID {
		t.Fatalf("repeated low report changed the alert: %+v", got)
	}
	var created int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_created' AND json_extract(payload_json,'$.inbox_item_id')=? AND json_extract(payload_json,'$.kind')='system_alert' AND json_extract(payload_json,'$.subtype')='disk_space_low'`, item.ID).Scan(&created); err != nil || created != 1 {
		t.Fatalf("created events=%d err=%v", created, err)
	}
}

func TestSystemAlertResolvesWhenDiskNoticeClearsAndReraisesOnANewEdge(t *testing.T) {
	t.Parallel()
	f := newSystemAlertFixture(t)
	f.report(t, 5<<30, 100<<30)
	first := f.alerts(t, f.owner)
	if len(first) != 1 {
		t.Fatalf("first alerts=%+v", first)
	}
	f.report(t, 60<<30, 100<<30)
	if got := f.alerts(t, f.owner); len(got) != 0 {
		t.Fatalf("alerts after clearing=%+v", got)
	}
	var state, resolvedBy, resolvedAt string
	if err := f.s.db.QueryRow(`SELECT state,COALESCE(resolved_by,''),COALESCE(resolved_at,'') FROM inbox_item WHERE id=?`, first[0].ID).
		Scan(&state, &resolvedBy, &resolvedAt); err != nil || state != "resolved" || resolvedBy != "system (below the notice level)" || resolvedAt == "" {
		t.Fatalf("cleared item: state=%s resolved_by=%q resolved_at=%q err=%v", state, resolvedBy, resolvedAt, err)
	}
	var resolved int
	if err := f.s.db.QueryRow(`SELECT COUNT(*) FROM event WHERE kind='inbox_item_resolved' AND json_extract(payload_json,'$.inbox_item_id')=?
		AND json_extract(payload_json,'$.resolution')='resolved' AND json_extract(payload_json,'$.reason')='below the notice level'
		AND json_extract(payload_json,'$.source')='system' AND json_extract(payload_json,'$.subtype')='disk_space_low'`, first[0].ID).Scan(&resolved); err != nil || resolved != 1 {
		t.Fatalf("resolved events=%d err=%v", resolved, err)
	}
	// A new low reading after the clear is a fresh edge and a fresh card.
	f.report(t, 5<<30, 100<<30)
	second := f.alerts(t, f.owner)
	if len(second) != 1 || second[0].ID == first[0].ID {
		t.Fatalf("alerts after a new low edge=%+v", second)
	}
}

func TestSystemAlertResolvesWhenVolumeLeavesTheReport(t *testing.T) {
	t.Parallel()
	f := newSystemAlertFixture(t)
	f.report(t, 5<<30, 100<<30, "/disk", "/other")
	alerts := f.alerts(t, f.owner)
	if len(alerts) != 2 {
		t.Fatalf("alerts=%+v", alerts)
	}
	f.report(t, 5<<30, 100<<30, "/disk")
	remaining := f.alerts(t, f.owner)
	if len(remaining) != 1 || remaining[0].Kind != "system_alert" {
		t.Fatalf("alerts after volume left=%+v", remaining)
	}
	var state, resolvedBy string
	if err := f.s.db.QueryRow(`SELECT state,COALESCE(resolved_by,'') FROM inbox_item WHERE requester_id='disk_space_low:mch_wake:/other'`).
		Scan(&state, &resolvedBy); err != nil || state != "resolved" || resolvedBy != "system (volume no longer reported)" {
		t.Fatalf("stale volume item: state=%s resolved_by=%q err=%v", state, resolvedBy, err)
	}
}

func TestSystemAlertResolvesWhenTheMachineIsRevoked(t *testing.T) {
	t.Parallel()
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner','hash','{}','1')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_owner','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "Home", CreatedBy: "usr_owner"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO machine(id,name,key_hash,approved,is_host) VALUES ('mch_rev','rev','hash',1,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO project_machine_folder(project_id,machine_id,folder) VALUES (?,'mch_rev',?)`, project.ID, project.Folder); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordMachineDiskReport(ctx, "mch_rev", DiskWatchReport{ObservedAt: time.Now().UTC().Format(time.RFC3339),
		Volumes: []DiskWatchVolume{{Volume: "/remote", Label: "Remote", FreeBytes: 5 << 30, TotalBytes: 100 << 30, Roots: []string{project.Folder}}}}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, "usr_owner")
	if err != nil || len(items) != 1 || items[0].Kind != "system_alert" {
		t.Fatalf("inbox=%+v err=%v", items, err)
	}
	if err := s.RevokeMachine(ctx, "mch_rev"); err != nil {
		t.Fatal(err)
	}
	var state, resolvedBy string
	if err := s.db.QueryRow(`SELECT state,COALESCE(resolved_by,'') FROM inbox_item WHERE id=?`, items[0].ID).Scan(&state, &resolvedBy); err != nil || state != "resolved" || resolvedBy != "system (machine revoked)" {
		t.Fatalf("revoked machine item: state=%s resolved_by=%q err=%v", state, resolvedBy, err)
	}
}

func systemAlertKindMigrationVersion() int {
	for _, migration := range migrations {
		if strings.Contains(migration.sql, "'pool_change','system_alert'") {
			return migration.version
		}
	}
	panic("the system_alert kind migration is missing")
}

func TestMigrationSystemAlertRebuildPreservesRowsIndexesAndForeignKeys(t *testing.T) {
	ctx := context.Background()
	version := systemAlertKindMigrationVersion()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "pre-alert.sqlite"), version-1)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_alert','alert','/tmp/alert','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_alert','alert','hash','{}','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES ('room_alert','prj_alert',0,'home','alert','usr_alert','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO inbox_item(id,project_id,room_id,requester_kind,requester_id,kind,state,created_at) VALUES ('inb_alert','prj_alert','room_alert','system','system','question','open','2026-01-01T00:00:01.000000000Z')`,
		`INSERT INTO inbox_item_seen(item_id,user_id,seen_at) VALUES ('inb_alert','usr_alert','2026-01-01T00:00:02.000000000Z')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed pre-migration database: %v", err)
		}
	}
	indexNames := func(t *testing.T) string {
		t.Helper()
		rows, err := db.Query(`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name='inbox_item' AND sql IS NOT NULL ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var names []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			names = append(names, name)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return strings.Join(names, ",")
	}
	beforeIndexes := indexNames(t)
	for _, name := range []string{"inbox_lead_recovery_due", "inbox_ask_manager_due", "inbox_open_agent_kind"} {
		if !strings.Contains(","+beforeIndexes+",", ","+name+",") {
			t.Fatalf("pre-migration inbox indexes %q missing %s", beforeIndexes, name)
		}
	}
	if err := migrateUpTo(ctx, db, version); err != nil {
		t.Fatalf("migrate %d: %v", version, err)
	}
	if afterIndexes := indexNames(t); afterIndexes != beforeIndexes {
		t.Fatalf("rebuilt inbox indexes = %q, want %q", afterIndexes, beforeIndexes)
	}
	var violations int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil || violations != 0 {
		t.Fatalf("foreign key violations after rebuild = %d, err=%v", violations, err)
	}
	var seen int
	if err := db.QueryRow(`SELECT COUNT(*) FROM inbox_item_seen WHERE item_id='inb_alert'`).Scan(&seen); err != nil || seen != 1 {
		t.Fatalf("alert rows after rebuild: seen=%d err=%v", seen, err)
	}
	if _, err := db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,requester_kind,requester_id,kind,state,created_at) VALUES ('inb_alert_new','prj_alert','room_alert','system','disk_space_low:m:/v','system_alert','open','2026-01-01T00:00:03.000000000Z')`); err != nil {
		t.Fatalf("insert system_alert after rebuild: %v", err)
	}
	var migrated int
	if err := db.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&migrated); err != nil || migrated != version {
		t.Fatalf("schema version = %d, err=%v, want %d", migrated, err, version)
	}
}

func TestSystemAlertWithdrawsWhenTheProjectIsArchived(t *testing.T) {
	t.Parallel()
	f := newSystemAlertFixture(t)
	ctx := context.Background()
	f.report(t, 5<<30, 100<<30)
	alerts := f.alerts(t, f.owner)
	if len(alerts) != 1 {
		t.Fatalf("alerts=%+v", alerts)
	}
	if _, _, err := f.s.ArchiveProject(ctx, f.project.ID, f.owner); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.s.db.QueryRow(`SELECT state FROM inbox_item WHERE id=?`, alerts[0].ID).Scan(&state); err != nil || state != "withdrawn" {
		t.Fatalf("archived project item state=%s err=%v", state, err)
	}
	if got, err := f.s.InboxForUser(ctx, f.owner); err != nil || len(got) != 0 {
		t.Fatalf("archived project inbox=%+v err=%v", got, err)
	}
}
