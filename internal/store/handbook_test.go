package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

func TestHandbookRevisionHistoryAndAccess(t *testing.T) {
	t.Parallel()
	s, project, _, worker, lead := wakeFixture(t)
	ctx := context.Background()
	empty, err := s.GetHandbook(ctx, project.ID)
	if err != nil || empty.Rev != 0 || len(empty.Sections) != 5 {
		t.Fatalf("empty: %+v %v", empty, err)
	}
	state := "Working on handbook"
	first, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", &state, nil, nil, 0)
	if err != nil || first.Rev != 1 || first.UpdatedBy != lead.ID {
		t.Fatalf("first: %+v %v", first, err)
	}
	if _, err := s.UpdateHandbook(ctx, project.ID, worker.ID, "timeline", &state, nil, nil, 1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker update: %v", err)
	}
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "open_backlog", &state, nil, nil, 0); !errors.Is(err, ErrHandbookRevision) {
		t.Fatalf("stale: %v", err)
	}
	patch := "\nNext step"
	second, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", nil, &patch, nil, 1)
	if err != nil || second.Sections["current_state"] != state+patch {
		t.Fatalf("append: %+v %v", second, err)
	}
	history, err := s.HandbookRevisions(ctx, project.ID, 1, 0)
	if err != nil || len(history.Revisions) != 1 || history.Revisions[0].Rev != 2 || history.NextBeforeRev == nil || *history.NextBeforeRev != 2 {
		t.Fatalf("history: %+v %v", history, err)
	}
	older, err := s.HandbookRevisions(ctx, project.ID, 1, *history.NextBeforeRev)
	if err != nil || len(older.Revisions) != 1 || older.Revisions[0].Rev != 1 || older.NextBeforeRev != nil || !strings.Contains(older.Revisions[0].Diff, "+Working on handbook") {
		t.Fatalf("older: %+v %v", older, err)
	}
	snapshot, err := s.HandbookSnapshot(ctx, project.ID, 1)
	if err != nil || snapshot.Sections["current_state"] != state {
		t.Fatalf("snapshot: %+v %v", snapshot, err)
	}
	if _, err := s.HandbookSnapshot(ctx, project.ID, 3); !errors.Is(err, sql.ErrNoRows) && err == nil {
		t.Fatalf("missing snapshot: %v", err)
	}
	if access, err := s.HandbookAgentAccess(ctx, project.ID, lead.ID); err != nil || access != "full" {
		t.Fatalf("lead access: %q %v", access, err)
	}
	if _, err := s.HandbookAgentAccess(ctx, project.ID, worker.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("worker access: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET role_id='role_dispatcher_default' WHERE id=?`, worker.ID); err != nil {
		t.Fatal(err)
	}
	if access, err := s.HandbookAgentAccess(ctx, project.ID, worker.ID); err != nil || access != "limited" {
		t.Fatalf("dispatcher access: %q %v", access, err)
	}
	if err := s.PruneRuntime(ctx); err != nil {
		t.Fatal(err)
	}
	preserved, err := s.GetHandbook(ctx, project.ID)
	if err != nil || preserved.Rev != 2 {
		t.Fatalf("runtime prune lost handbook: %+v %v", preserved, err)
	}
}

func TestLeadFirstDeliveryIncludesHandbook(t *testing.T) {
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
	// A resumed native session can already have a start timestamp copied from
	// its prior generation. Its first turn still needs the handbook.
	if _, err := s.db.Exec(`UPDATE session SET start_mode='native_resume',native_session_started_at=? WHERE agent_id=?`, timestamp(), lead.ID); err != nil {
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

func TestHandbookRoleMigrationPreservesEditedLeader(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	if _, err := s.db.Exec(`UPDATE role SET body=?,rev=1 WHERE id='role_leader_default'`, priorHandbookLeadRoleBody); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(roleHandbookMigration()); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&body); err != nil || body != leadRoleBody {
		t.Fatalf("unedited role: %q %v", body, err)
	}
	if _, err := s.db.Exec(`UPDATE role SET body='owner edit',rev=2 WHERE id='role_leader_default'`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(roleHandbookMigration()); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&body); err != nil || body != "owner edit" {
		t.Fatalf("edited role: %q %v", body, err)
	}
}

// A patch starts on a new line: the server separates it from a section whose last line has no trailing newline, keeps a patch that carries its own
// leading newline, and takes the patch as it is into an empty section.
func TestHandbookPatchStartsOnANewLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, old, patch, want string
	}{
		{"no trailing newline", "line one", "line two", "line one\nline two"},
		{"no trailing newline, leading newline in patch", "line one", "\nline two", "line one\nline two"},
		{"trailing newline", "line one\n", "line two", "line one\nline two"},
		{"trailing newline, leading newline in patch", "line one\n", "\nline two", "line one\n\nline two"},
		{"empty section", "", "line one", "line one"},
		{"empty section, leading newline in patch", "", "\nline one", "\nline one"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, project, _, _, lead := wakeFixture(t)
			ctx := context.Background()
			first, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "gotchas", &tc.old, nil, nil, 0)
			if err != nil {
				t.Fatalf("replace: %v", err)
			}
			second, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "gotchas", nil, &tc.patch, nil, first.Rev)
			if err != nil || second.Sections["gotchas"] != tc.want {
				t.Fatalf("append: section=%q want=%q err=%v", second.Sections["gotchas"], tc.want, err)
			}
			snapshot, err := s.HandbookSnapshot(ctx, project.ID, first.Rev)
			if err != nil || snapshot.Sections["gotchas"] != tc.old {
				t.Fatalf("snapshot kept the pre-patch section: %q %v", snapshot.Sections["gotchas"], err)
			}
		})
	}
}

func TestHandbookSoftLineBudget(t *testing.T) {
	t.Parallel()
	s, project, _, _, lead := wakeFixture(t)
	timeline := strings.Repeat("older entry\n", 1002)
	doc, err := s.UpdateHandbook(context.Background(), project.ID, lead.ID, "timeline", &timeline, nil, nil, 0)
	if err != nil || !doc.OverBudget || doc.LineCount <= 1000 || !strings.Contains(doc.Nudge, "compress") {
		t.Fatalf("soft budget: %+v %v", doc, err)
	}
}

func TestHandbookWarningThresholds(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	makeDoc := func(state, storedStamp string, age time.Duration, lines int) Handbook {
		backlog := ""
		if lines > 0 {
			backlog = strings.Repeat("item\n", lines)
		}
		doc := Handbook{Sections: map[string]string{"current_state": state, "open_backlog": backlog}, UpdatedAt: now.Add(-age).Format(time.RFC3339Nano)}
		if storedStamp != "" {
			doc.SectionUpdated = map[string]string{"current_state": storedStamp}
		}
		return doc
	}
	for _, tc := range []struct {
		name                   string
		doc                    Handbook
		wantState, wantBacklog bool
	}{
		{"below both", makeDoc("no stamp", now.Add(-47*time.Hour).Format(time.RFC3339Nano), 60*time.Hour, 60), false, false},
		{"at age threshold", makeDoc("no stamp", now.Add(-48*time.Hour).Format(time.RFC3339Nano), 60*time.Hour, 60), false, false},
		{"stale stored stamp", makeDoc("no stamp", now.Add(-49*time.Hour).Format(time.RFC3339Nano), time.Hour, 60), true, false},
		{"stale prose is not parsed", makeDoc("Updated 2026-11-25", "", time.Hour, 60), false, false},
		{"invalid stored stamp uses timestamp", makeDoc("no stamp", "not-a-time", 49*time.Hour, 60), true, false},
		{"fallback timestamp ignores prose", makeDoc("Updated 2026-11-25", "", 49*time.Hour, 60), true, false},
		{"over backlog", makeDoc("no stamp", now.Add(-time.Hour).Format(time.RFC3339Nano), time.Hour, 61), false, true},
		{"both", makeDoc("no stamp", now.Add(-49*time.Hour).Format(time.RFC3339Nano), time.Hour, 61), true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			warning := handbookWarning(tc.doc, now)
			if strings.Contains(warning, "Current state was last updated") != tc.wantState || strings.Contains(warning, "Open backlog has") != tc.wantBacklog {
				t.Fatalf("warning %q", warning)
			}
		})
	}
}

func TestHandbookPatchRefreshesSectionStampAndWarning(t *testing.T) {
	t.Parallel()
	s, project, _, _, lead := wakeFixture(t)
	ctx := context.Background()
	state := "plain state"
	first, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", &state, nil, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	firstStamp := first.SectionUpdated["current_state"]
	firstTime, err := time.Parse(time.RFC3339Nano, firstStamp)
	if err != nil || firstStamp == "" {
		t.Fatalf("replace without prose stamp=%q err=%v", firstStamp, err)
	}
	if warning := handbookWarning(first, firstTime.Add(47*time.Hour)); warning != "" {
		t.Fatalf("fresh replace warning=%q", warning)
	}
	snapshot, err := s.HandbookSnapshot(ctx, project.ID, first.Rev)
	if err != nil || snapshot.SectionUpdated["current_state"] != firstStamp {
		t.Fatalf("snapshot stamp=%q want=%q err=%v", snapshot.SectionUpdated["current_state"], firstStamp, err)
	}
	staleStamp := time.Now().UTC().Add(-49 * time.Hour).Format(timestampLayout)
	if _, err := s.db.Exec(`UPDATE project_handbook SET section_updated_json=? WHERE project_id=?`, `{"current_state":"`+staleStamp+`"}`, project.ID); err != nil {
		t.Fatal(err)
	}
	stale, err := s.GetHandbook(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if warning := handbookWarning(stale, time.Now().UTC()); !strings.Contains(warning, "Current state was last updated") {
		t.Fatalf("stale stored stamp warning=%q", warning)
	}
	time.Sleep(5 * time.Millisecond)
	appendPatch := "next line"
	patched, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", nil, &appendPatch, nil, stale.Rev)
	if err != nil {
		t.Fatal(err)
	}
	appendStamp := patched.SectionUpdated["current_state"]
	appendTime, err := time.Parse(time.RFC3339Nano, appendStamp)
	if err != nil || !appendTime.After(firstTime) || appendTime.Before(time.Now().UTC().Add(-time.Hour)) {
		t.Fatalf("append patch stamp=%q first=%q err=%v", appendStamp, firstStamp, err)
	}
	if warning := handbookWarning(patched, time.Now().UTC()); warning != "" {
		t.Fatalf("append patch stale warning=%q", warning)
	}
	time.Sleep(5 * time.Millisecond)
	topPatch := "top line"
	position := "top"
	topped, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", nil, &topPatch, &position, patched.Rev)
	if err != nil {
		t.Fatal(err)
	}
	topStamp := topped.SectionUpdated["current_state"]
	if topStamp == appendStamp {
		t.Fatalf("top patch did not refresh stamp %q", topStamp)
	}
	if warning := handbookWarning(topped, time.Now().UTC()); warning != "" {
		t.Fatalf("top patch stale warning=%q", warning)
	}
	backlog := "open item"
	other, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "open_backlog", &backlog, nil, nil, topped.Rev)
	if err != nil {
		t.Fatal(err)
	}
	if other.SectionUpdated["current_state"] != topStamp || other.SectionUpdated["open_backlog"] == "" {
		t.Fatalf("backlog replace touched current_state: %+v", other.SectionUpdated)
	}
	snapshot, err = s.HandbookSnapshot(ctx, project.ID, patched.Rev)
	if err != nil || snapshot.SectionUpdated["current_state"] != appendStamp || strings.Contains(snapshot.Sections["current_state"], topPatch) {
		t.Fatalf("patch snapshot=%+v err=%v", snapshot, err)
	}
}

func TestLeadTurnGetsOneHandbookWarning(t *testing.T) {
	t.Parallel()
	s, project, room, _, lead := wakeFixture(t)
	ctx := context.Background()
	state := "Updated 2020-01-01\nNeeds review"
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "current_state", &state, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE project_handbook SET section_updated_json=? WHERE project_id=?`, `{"current_state":"2020-01-01T00:00:00.000000000Z"}`, project.ID); err != nil {
		t.Fatal(err)
	}
	backlog := strings.Repeat("open\n", 61)
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "open_backlog", &backlog, nil, nil, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE agent SET observed='idle' WHERE id=?`, lead.ID); err != nil {
		t.Fatal(err)
	}
	note, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "owner", Body: "continue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.NoteForAgentMessage(ctx, lead.ID, note.ID); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, lead.ID, "")
	if err != nil || !ready {
		t.Fatalf("delivery %v %v", ready, err)
	}
	var data map[string]json.RawMessage
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatal(err)
	}
	var warning string
	if err := json.Unmarshal(data["project_handbook_warning"], &warning); err != nil {
		t.Fatal(err)
	}
	if strings.Count(warning, "Current state was last updated") != 1 || strings.Count(warning, "Open backlog has 61 lines") != 1 {
		t.Fatalf("warning %q", warning)
	}
}

func TestMigrationCloseoutUpdatesUnchangedLeader(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "before-closeout.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateUpTo(context.Background(), db, 147); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id='role_leader_default'`, currentLeadRoleBody); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 148); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&body); err != nil || body != shippedLeadRoleBody {
		t.Fatalf("leader body mismatch: %v", err)
	}
}

func TestMigrationCloseoutPreservesEditedLeader(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "before-closeout.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateUpTo(context.Background(), db, 147); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE role SET body='owner edit',rev=2 WHERE id='role_leader_default'`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(context.Background(), db, 148); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := db.QueryRow(`SELECT body FROM role WHERE id='role_leader_default'`).Scan(&body); err != nil || body != "owner edit" {
		t.Fatalf("edited leader body=%q: %v", body, err)
	}
}

func TestFreshLeaderGetsCloseoutRule(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	bodies := resolvedRoleBodies(t, s)
	if bodies["leader"] != markerLeadRoleBody || !strings.Contains(bodies["leader"], "At close-out and after each release") {
		t.Fatalf("fresh leader body lacks close-out rule")
	}
}

func TestHandbookPatchPosition(t *testing.T) {
	t.Parallel()
	s, project, _, _, lead := wakeFixture(t)
	ctx := context.Background()
	positionEnd, positionTop := "end", "top"
	state := "older"
	first, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", &state, nil, nil, 0)
	if err != nil || first.Rev != 1 {
		t.Fatalf("seed: %+v %v", first, err)
	}
	patch := "newer"
	second, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", nil, &patch, nil, 1)
	if err != nil || second.Sections["timeline"] != "older\nnewer" {
		t.Fatalf("omitted position must append: %+v %v", second, err)
	}
	end := "newest"
	third, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", nil, &end, &positionEnd, 2)
	if err != nil || third.Sections["timeline"] != "older\nnewer\nnewest" {
		t.Fatalf("position end: %+v %v", third, err)
	}
	top := "first"
	fourth, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", nil, &top, &positionTop, 3)
	if err != nil || fourth.Sections["timeline"] != "first\nolder\nnewer\nnewest" {
		t.Fatalf("position top: %+v %v", fourth, err)
	}
	topTrailing := "newest of all\n"
	fifth, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", nil, &topTrailing, &positionTop, 4)
	if err != nil || fifth.Sections["timeline"] != "newest of all\nfirst\nolder\nnewer\nnewest" {
		t.Fatalf("position top with trailing newline: %+v %v", fifth, err)
	}
	snapshot, err := s.HandbookSnapshot(ctx, project.ID, 4)
	if err != nil || snapshot.Sections["timeline"] != "first\nolder\nnewer\nnewest" {
		t.Fatalf("snapshot kept the pre-patch section: %+v %v", snapshot, err)
	}
	diff := "@@ -1,0 +1,1 @@\n+entry"
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", nil, &diff, &positionTop, 5); !errors.As(err, new(HandbookPatchDiffError)) {
		t.Fatalf("diff patch: %v", err)
	}
	if doc, err := s.GetHandbook(ctx, project.ID); err != nil || doc.Sections["timeline"] != "newest of all\nfirst\nolder\nnewer\nnewest" || doc.Rev != 5 {
		t.Fatalf("refused diff changed the section or rev: %+v %v", doc, err)
	}
	middle := "middle"
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", nil, &middle, &middle, 5); !errors.Is(err, ErrHandbookPatchPosition) {
		t.Fatalf("bad position: %v", err)
	}
	hunk := "@@ -1 +1 @@"
	if _, err := s.UpdateHandbook(ctx, project.ID, lead.ID, "timeline", &hunk, nil, nil, 5); err != nil {
		t.Fatalf("content replacement may hold diff text: %v", err)
	}
}

func TestHandbookSectionUpdatedMigrationBackfillsAndReplays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "handbook-stamps.sqlite"), 207)
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES (?,?,?,?)`, "prj_hb_mig", "Handbook Migration", "/tmp/hb-mig", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES (?,?,?,?)`, "prj_hb_empty", "Handbook Empty", "/tmp/hb-empty", "2026-01-01T00:00:00Z"); err != nil {
		t.Fatal(err)
	}
	sections := `{"current_state":"state","open_backlog":"","conventions":"","gotchas":"","timeline":"old"}`
	if _, err := db.Exec(`INSERT INTO project_handbook(project_id,rev,sections_json,updated_at,updated_by) VALUES (?,?,?,?,?)`, "prj_hb_mig", 2, sections, "2026-02-03T04:05:06.000000000Z", "agt_lead"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_handbook(project_id,rev,sections_json,updated_at,updated_by) VALUES (?,?,?,?,?)`, "prj_hb_empty", 1, sections, "2026-02-04T00:00:00.000000000Z", "agt_lead"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_handbook_revision(project_id,rev,sections_json,section,operation,diff,updated_at,updated_by) VALUES (?,?,?,?,?,?,?,?)`, "prj_hb_mig", 1, `{"current_state":"state","open_backlog":"","conventions":"","gotchas":"","timeline":""}`, "current_state", "replace", "--- previous\n+++ current\n+state\n", "2026-02-01T01:02:03.000000004Z", "agt_lead"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project_handbook_revision(project_id,rev,sections_json,section,operation,diff,updated_at,updated_by) VALUES (?,?,?,?,?,?,?,?)`, "prj_hb_mig", 2, sections, "timeline", "append", "--- previous\n+++ current\n+old\n", "2026-02-03T04:05:06.000000000Z", "agt_lead"); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	readStamps := func(table, where string, args ...any) map[string]string {
		t.Helper()
		var raw string
		if err := db.QueryRow(`SELECT section_updated_json FROM `+table+` WHERE `+where, args...).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		stamps := map[string]string{}
		if err := json.Unmarshal([]byte(raw), &stamps); err != nil {
			t.Fatalf("stamps %q: %v", raw, err)
		}
		return stamps
	}
	wantCurrent := map[string]string{"current_state": "2026-02-01T01:02:03.000000004Z", "timeline": "2026-02-03T04:05:06.000000000Z"}
	current := readStamps("project_handbook", "project_id=?", "prj_hb_mig")
	rev1 := readStamps("project_handbook_revision", "project_id=? AND rev=?", "prj_hb_mig", 1)
	rev2 := readStamps("project_handbook_revision", "project_id=? AND rev=?", "prj_hb_mig", 2)
	if len(current) != len(wantCurrent) || current["current_state"] != wantCurrent["current_state"] || current["timeline"] != wantCurrent["timeline"] {
		t.Fatalf("current stamps=%v want=%v", current, wantCurrent)
	}
	if len(rev1) != 1 || rev1["current_state"] != wantCurrent["current_state"] {
		t.Fatalf("rev1 stamps=%v", rev1)
	}
	if len(rev2) != len(wantCurrent) || rev2["current_state"] != wantCurrent["current_state"] || rev2["timeline"] != wantCurrent["timeline"] {
		t.Fatalf("rev2 stamps=%v", rev2)
	}
	if empty := readStamps("project_handbook", "project_id=?", "prj_hb_empty"); len(empty) != 0 {
		t.Fatalf("handbook without revisions stamps=%v", empty)
	}
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version>=208`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatal(err)
	}
	if replayed := readStamps("project_handbook", "project_id=?", "prj_hb_mig"); len(replayed) != len(wantCurrent) || replayed["current_state"] != wantCurrent["current_state"] || replayed["timeline"] != wantCurrent["timeline"] {
		t.Fatalf("replayed stamps=%v want=%v", replayed, wantCurrent)
	}
	if version := LatestSchemaVersion(); version != 230 {
		t.Fatalf("latest schema version=%d want 230", version)
	}
}
