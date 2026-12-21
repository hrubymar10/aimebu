package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

func deliveryRoleBody(t *testing.T, s *Store, agentID string) string {
	t.Helper()
	delivery, ready, err := s.PrepareDispatch(context.Background(), agentID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch %s: ready=%t err=%v", agentID, ready, err)
	}
	var data struct {
		RoleBody string `json:"role_body"`
	}
	if err := json.Unmarshal(delivery.Context, &data); err != nil {
		t.Fatalf("decode dispatch %s: %v", agentID, err)
	}
	return data.RoleBody
}

func TestDispatcherTrackFlowPromptsCoverBothDispatcherFlows(t *testing.T) {
	t.Parallel()
	if got := builtinRoles()["role_dispatcher_default"].Body; got != dispatcherCloseNoteRoleBody {
		t.Fatal("the shipped dispatcher body did not move to the own-track wording")
	}
	for _, want := range []string{
		"Take specifications from the leader in your own routing room.",
		"Work only in your own track.",
		"Report to the leader in your own routing room only:",
	} {
		if !strings.Contains(dispatcherTrackRoleBody, want) {
			t.Errorf("the shipped dispatcher body lacks %q", want)
		}
	}
	for _, key := range []string{"leader-dispatcher", "leader-advisor-dispatcher"} {
		flow, ok := teamFlowTemplate(key)
		if !ok {
			t.Fatalf("missing flow %s", key)
		}
		leader := flow.RoleTextOverrides["leader"]
		for _, want := range []string{
			"Hand each specification to the right track's routing room: one routing room per dispatcher, and a project may have several tracks (routing, routing-<name>).",
			dispatcherTrackLeaderRule,
			"open_dispatcher_track",
			"close_dispatcher_track",
			"from 1 to 8",
			"never close the last one",
			"works only in its own track and escalates",
			"specs go through the right track's routing room and task work stays in task rooms.",
		} {
			if !strings.Contains(leader, want) {
				t.Errorf("the %s leader text lacks %q", key, want)
			}
		}
		dispatcher := flow.RoleTextOverrides["dispatcher"]
		for _, want := range []string{
			dispatcherTrackRoleIntro + " " + dispatcherMultiTrackRule,
			dispatcherTrackRoleIntro,
			"ask the leader in your own routing room before spawning a reviewer",
			"specs go through the right track's routing room and task work stays in task rooms.",
		} {
			if !strings.Contains(dispatcher, want) {
				t.Errorf("the %s dispatcher text lacks %q", key, want)
			}
		}
		for _, old := range []string{
			"Hand each specification to the dispatcher in routing.",
			"ask the leader in routing",
			"specs go through routing",
		} {
			if strings.Contains(leader, old) || strings.Contains(dispatcher, old) {
				t.Errorf("the %s prompt still carries the old wording %q", key, old)
			}
		}
	}
}

func TestDispatcherTrackPromptMultiTrackDeliveryNamesEveryRoomAndOwnTrack(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	f := newDispatcherTrackFixture(t, s)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.projectID); err != nil {
		t.Fatal(err)
	}
	for _, session := range [][2]string{{"ses_lead", f.lead}, {"ses_dispa", f.dispA}, {"ses_dispb", f.dispB}} {
		if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES (?,?,0,'fresh_with_history',?)`, session[0], session[1], timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.routeA, AuthorKind: "agent", AuthorID: f.dispA, Body: "@lead write the next specification"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.routeA, AuthorKind: "agent", AuthorID: f.lead, Body: "@dispa spec for track A"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.routeB, AuthorKind: "agent", AuthorID: f.lead, Body: "@dispb spec for track B"}); err != nil {
		t.Fatal(err)
	}

	leadBody := deliveryRoleBody(t, s, f.lead)
	for _, want := range []string{
		"Hand specifications over in routing-a (" + f.routeA + ").",
		"Hand specifications over in routing-b (" + f.routeB + ").",
		"Hand each specification to the right track's routing room: one routing room per dispatcher, and a project may have several tracks (routing, routing-<name>).",
		dispatcherTrackLeaderRule,
	} {
		if !strings.Contains(leadBody, want) {
			t.Errorf("leader delivery lacks %q:\n%s", want, leadBody)
		}
	}
	if got := strings.Count(leadBody, "Hand specifications over in "); got != 2 {
		t.Errorf("leader delivery has %d room lines, want 2:\n%s", got, leadBody)
	}

	aBody := deliveryRoleBody(t, s, f.dispA)
	if !strings.Contains(aBody, "Your routing room is routing-a ("+f.routeA+").") {
		t.Errorf("dispatcher A delivery lacks its own room line:\n%s", aBody)
	}
	if !strings.Contains(aBody, "Take specifications from the leader in your own routing room.") || !strings.Contains(aBody, "Work only in your own track.") {
		t.Errorf("dispatcher A delivery lacks the own-track wording:\n%s", aBody)
	}
	if !strings.Contains(aBody, dispatcherMultiTrackRule) {
		t.Errorf("dispatcher A delivery lacks the runtime multi-track rule:\n%s", aBody)
	}
	if strings.Contains(aBody, "Your routing room is routing-b") || strings.Contains(aBody, f.routeB) {
		t.Errorf("dispatcher A delivery names dispatcher B's room:\n%s", aBody)
	}

	bBody := deliveryRoleBody(t, s, f.dispB)
	if !strings.Contains(bBody, "Your routing room is routing-b ("+f.routeB+").") {
		t.Errorf("dispatcher B delivery lacks its own room line:\n%s", bBody)
	}
	if strings.Contains(bBody, "Your routing room is routing-a") || strings.Contains(bBody, f.routeA) {
		t.Errorf("dispatcher B delivery names dispatcher A's room:\n%s", bBody)
	}
}

func singleDispatcherTrackPromptFixture(t *testing.T) (*membersFixture, TeamSetupResult, Room) {
	t.Helper()
	f := newMembersFixture(t)
	ctx := context.Background()
	target := TeamSetupTarget{MachineID: "mch_members", Name: "leadbot", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	dispatcher := TeamSetupTarget{MachineID: "mch_members", Name: "dispatchbot", Path: f.project.Folder, Tool: "fake", Variant: "test", Model: "test", Provider: "fake"}
	var result TeamSetupResult
	if err := f.s.Tx(ctx, func(tx *Tx) error {
		var err error
		result, err = tx.CreateTeamSetup(f.project.ID, f.alice, TeamSetupInput{FlowKey: "leader-dispatcher", Leader: target, Dispatcher: &dispatcher})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var routing Room
	for _, room := range result.CreatedRooms {
		if room.TeamFlowRoomKey == "routing" {
			routing = room
		}
	}
	if routing.ID == "" {
		t.Fatalf("team setup created no routing room: %+v", result.CreatedRooms)
	}
	if _, err := f.s.db.Exec(`UPDATE settings_project SET reviewer_agents='on' WHERE project_id=?`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	return f, result, routing
}

func TestDispatcherTrackPromptSingleDispatcherParityAndPreview(t *testing.T) {
	t.Parallel()
	f, result, routing := singleDispatcherTrackPromptFixture(t)
	ctx := context.Background()
	leaderID, dispatcherID := result.Agents[0].AgentID, result.Agents[1].AgentID
	if _, err := f.s.SetRoleBodyExtension(ctx, f.alice, f.project.ID, "role_dispatcher_default", "project dispatcher rules", 0); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: f.home.ID, AuthorKind: "user", AuthorID: f.alice, Body: "@leadbot please plan"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.InsertMessage(ctx, Message{RoomID: routing.ID, AuthorKind: "user", AuthorID: f.alice, Body: "@dispatchbot take this specification"}); err != nil {
		t.Fatal(err)
	}
	line := "Hand specifications over in routing (" + routing.ID + ")."
	leadBody := deliveryRoleBody(t, f.s, leaderID)
	if !strings.Contains(leadBody, line) || strings.Count(leadBody, "Hand specifications over in ") != 1 {
		t.Errorf("single-dispatcher leader delivery should carry exactly one routing line %q:\n%s", line, leadBody)
	}
	ownLine := "Your routing room is routing (" + routing.ID + ")."
	dispatcherBody := deliveryRoleBody(t, f.s, dispatcherID)
	if !strings.Contains(dispatcherBody, ownLine) || strings.Count(dispatcherBody, "Your routing room is ") != 1 {
		t.Errorf("single-dispatcher delivery should carry exactly one own-room line %q:\n%s", ownLine, dispatcherBody)
	}
	if !strings.Contains(dispatcherBody, "project dispatcher rules") {
		t.Errorf("dispatcher dispatch lost its project extension:\n%s", dispatcherBody)
	}

	rows, err := f.s.RolePromptSettings(ctx, f.alice, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	var leaderRow, dispatcherRow *RolePromptSettings
	for i := range rows {
		switch rows[i].RoleKey {
		case "leader":
			leaderRow = &rows[i]
		case "dispatcher":
			dispatcherRow = &rows[i]
		}
	}
	if leaderRow == nil || dispatcherRow == nil {
		t.Fatal("role prompt settings missing the leader or dispatcher row")
	}
	if !dispatcherRow.FlowOverride || !strings.Contains(dispatcherRow.DeliveredBody, "project dispatcher rules") || !strings.Contains(dispatcherRow.DeliveredBody, "Take specifications from the leader in your own routing room.") {
		t.Errorf("dispatcher preview lacks the role text or extension: flow_override=%t body=%q", dispatcherRow.FlowOverride, dispatcherRow.DeliveredBody)
	}
	if strings.Contains(dispatcherRow.DeliveredBody, "Your routing room is ") || strings.Contains(dispatcherRow.DeliveredBody, routing.ID) {
		t.Errorf("dispatcher preview carries the dispatch-only own-room line:\n%s", dispatcherRow.DeliveredBody)
	}
	if !strings.Contains(leaderRow.DeliveredBody, line) {
		t.Errorf("leader preview lost its routing-room line %q:\n%s", line, leaderRow.DeliveredBody)
	}
}

func dispatcherTrackRoleMigrationVersion(t *testing.T) int {
	t.Helper()
	sql := roleDispatcherTrackMigration()
	for _, m := range migrations {
		if m.sql == sql {
			return m.version
		}
	}
	t.Fatal("roleDispatcherTrackMigration is not in the migrations list")
	return 0
}

func TestDispatcherTrackRoleMigrationRewritesOnlyUneditedBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version := dispatcherTrackRoleMigrationVersion(t)
	oldFingerprint := roleDefaultFingerprint("dispatcher", priorTrackDispatcherRoleBody)
	const olderArchiveBody = "older archived builtin dispatcher body"
	readRole := func(t *testing.T, db *sql.DB) (body, fingerprint, base string) {
		t.Helper()
		if err := db.QueryRow(`SELECT body,COALESCE(default_body_fingerprint,''),COALESCE(default_body_base,'') FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL`).
			Scan(&body, &fingerprint, &base); err != nil {
			t.Fatal(err)
		}
		return body, fingerprint, base
	}
	readArchive := func(t *testing.T, db *sql.DB) (body string, count int) {
		t.Helper()
		if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id='role_dispatcher_default'`).Scan(&body); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT COUNT(*) FROM builtin_role_body_archive WHERE role_id='role_dispatcher_default'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return body, count
	}
	for _, tc := range []struct {
		name   string
		body   string
		edited bool
	}{
		{"unedited stored body is rewritten", priorTrackDispatcherRoleBody, false},
		{"owner edited body stays and is flagged changed", priorTrackDispatcherRoleBody + " owner edit", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "dispatcher-track.sqlite"), version-1)
			defer db.Close()
			if _, err := db.Exec(`UPDATE role SET body=?,rev=1,default_body_fingerprint=?,default_body_base=? WHERE id='role_dispatcher_default' AND project_id IS NULL`,
				tc.body, oldFingerprint, priorTrackDispatcherRoleBody); err != nil {
				t.Fatal(err)
			}
			result, err := db.Exec(`UPDATE builtin_role_body_archive SET body=?,archived_at=? WHERE role_id='role_dispatcher_default'`, olderArchiveBody, timestamp())
			if err != nil {
				t.Fatal(err)
			}
			if rows, err := result.RowsAffected(); err != nil || rows != 1 {
				t.Fatalf("seed pre-existing archive row: rows=%d err=%v", rows, err)
			}
			if err := migrateUpTo(ctx, db, version); err != nil {
				t.Fatal(err)
			}
			body, fingerprint, base := readRole(t, db)
			if tc.edited {
				if body != tc.body || fingerprint != oldFingerprint || base != priorTrackDispatcherRoleBody {
					t.Fatalf("edited dispatcher body changed: body=%q fingerprint=%q base=%q", body, fingerprint, base)
				}
				archived, count := readArchive(t, db)
				if archived != olderArchiveBody || count != 1 {
					t.Fatalf("edited dispatcher migration changed pre-existing archive: body=%q count=%d", archived, count)
				}
				roles, err := (&Store{db: db}).ListRoles(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, role := range roles {
					if role.ID != "role_dispatcher_default" {
						continue
					}
					if !role.DefaultBodyChanged || role.DefaultBody != dispatcherCloseNoteRoleBody || role.DefaultBodyBase != priorTrackDispatcherRoleBody {
						t.Fatalf("edited dispatcher role is not flagged changed for the banner: changed=%t default=%q base=%q", role.DefaultBodyChanged, role.DefaultBody, role.DefaultBodyBase)
					}
				}
				if _, err := db.Exec(roleDispatcherTrackMigration()); err != nil {
					t.Fatalf("edited replay: %v", err)
				}
				body, fingerprint, base = readRole(t, db)
				if body != tc.body || fingerprint != oldFingerprint || base != priorTrackDispatcherRoleBody {
					t.Fatalf("edited replay changed dispatcher body: body=%q fingerprint=%q base=%q", body, fingerprint, base)
				}
				if archived, count := readArchive(t, db); archived != olderArchiveBody || count != 1 {
					t.Fatalf("edited replay changed archive: body=%q count=%d", archived, count)
				}
				return
			}
			if body != priorLeadChannelDispatcherRoleBody {
				t.Fatalf("unedited dispatcher body after migration = %q, want %q", body, priorLeadChannelDispatcherRoleBody)
			}
			// The pre-existing archive row (migration 139's copy, possibly the
			// only copy of an owner's edited body) is never overwritten: the
			// migration's replaced body is stored only when no row exists yet.
			if archived, count := readArchive(t, db); archived != olderArchiveBody || count != 1 {
				t.Fatalf("archived dispatcher body=%q count=%d, want the pre-existing archive row kept", archived, count)
			}
			if _, err := db.Exec(roleDispatcherTrackMigration()); err != nil {
				t.Fatalf("replay: %v", err)
			}
			if archived, count := readArchive(t, db); archived != olderArchiveBody || count != 1 {
				t.Fatalf("replay changed archive body=%q count=%d", archived, count)
			}
			if body, _, _ := readRole(t, db); body != priorLeadChannelDispatcherRoleBody {
				t.Fatalf("replay changed dispatcher body=%q", body)
			}
		})
	}
}

func TestDispatcherTrackRoleMigrationArchivesReplacedBodyWithoutARow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version := dispatcherTrackRoleMigrationVersion(t)
	oldFingerprint := roleDefaultFingerprint("dispatcher", priorTrackDispatcherRoleBody)
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "dispatcher-track-noarchive.sqlite"), version-1)
	defer db.Close()
	// A database whose archive row is absent (migration 139 archived nothing
	// for the role) and whose stored body was later written to the pre-216
	// shipped default: the replaced body is archived now, for the first time.
	if _, err := db.Exec(`DELETE FROM builtin_role_body_archive WHERE role_id='role_dispatcher_default'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE role SET body=?,rev=1,default_body_fingerprint=?,default_body_base=? WHERE id='role_dispatcher_default' AND project_id IS NULL`,
		priorTrackDispatcherRoleBody, oldFingerprint, priorTrackDispatcherRoleBody); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT COUNT(*) FROM builtin_role_body_archive WHERE role_id='role_dispatcher_default'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("seed archive rows = %d, %v; want 0", count, err)
	}
	if err := migrateUpTo(ctx, db, version); err != nil {
		t.Fatal(err)
	}
	var body string
	if err := db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id='role_dispatcher_default'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != priorTrackDispatcherRoleBody {
		t.Fatalf("archived body=%q, want the replaced prior body", body)
	}
	if err := db.QueryRow(`SELECT body FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	if body != priorLeadChannelDispatcherRoleBody {
		t.Fatalf("dispatcher body after migration = %q, want %q", body, priorLeadChannelDispatcherRoleBody)
	}
}

func dispatcherLeadChannelMigrationVersion(t *testing.T) int {
	t.Helper()
	sql := roleDispatcherLeadChannelMigration()
	for _, m := range migrations {
		if m.sql == sql {
			return m.version
		}
	}
	t.Fatal("roleDispatcherLeadChannelMigration is not in the migrations list")
	return 0
}

func TestDispatcherLeadChannelMigrationRewritesOnlyUneditedBody(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	version := dispatcherLeadChannelMigrationVersion(t)
	oldFingerprint := roleDefaultFingerprint("dispatcher", priorLeadChannelDispatcherRoleBody)
	readRole := func(t *testing.T, db *sql.DB) (body, fingerprint, base string) {
		t.Helper()
		if err := db.QueryRow(`SELECT body,COALESCE(default_body_fingerprint,''),COALESCE(default_body_base,'') FROM role WHERE id='role_dispatcher_default' AND project_id IS NULL`).
			Scan(&body, &fingerprint, &base); err != nil {
			t.Fatal(err)
		}
		return body, fingerprint, base
	}
	for _, tc := range []struct {
		name   string
		body   string
		edited bool
	}{
		{"unedited 216 body is rewritten", priorLeadChannelDispatcherRoleBody, false},
		{"owner edited body stays and is flagged changed", priorLeadChannelDispatcherRoleBody + " owner edit", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := databaseAtVersion(t, filepath.Join(t.TempDir(), "dispatcher-lead-channel.sqlite"), version-1)
			defer db.Close()
			if _, err := db.Exec(`UPDATE role SET body=?,rev=1,default_body_fingerprint=?,default_body_base=? WHERE id='role_dispatcher_default' AND project_id IS NULL`,
				tc.body, oldFingerprint, priorLeadChannelDispatcherRoleBody); err != nil {
				t.Fatal(err)
			}
			if err := migrateUpTo(ctx, db, version); err != nil {
				t.Fatal(err)
			}
			body, fingerprint, base := readRole(t, db)
			if tc.edited {
				if body != tc.body || fingerprint != oldFingerprint || base != priorLeadChannelDispatcherRoleBody {
					t.Fatalf("edited dispatcher body changed: body=%q fingerprint=%q base=%q", body, fingerprint, base)
				}
				return
			}
			if body != dispatcherTrackRoleBody {
				t.Fatalf("unedited dispatcher body after migration = %q, want %q", body, dispatcherTrackRoleBody)
			}
			if _, err := db.Exec(roleDispatcherLeadChannelMigration()); err != nil {
				t.Fatal(err)
			}
			if body, _, _ := readRole(t, db); body != dispatcherTrackRoleBody {
				t.Fatalf("replay changed dispatcher body=%q", body)
			}
		})
	}
}
