package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter/prompt"
	"github.com/hrubymar10/aimebu/v2/internal/agenttools"
)

func TestReactionInstructionHasToolForEveryBuiltInRole(t *testing.T) {
	definitions := agenttools.Definitions(false, false)
	for _, role := range builtinRoles() {
		instructions := prompt.Build(prompt.Deltas{Opening: "turn", Attachments: "attachment_get", Output: "answer", Ack: prompt.AckByReaction, Closing: "end"}) + role.Body
		if !strings.Contains(instructions, "reaction") && !strings.Contains(instructions, "react") {
			continue
		}
		found := false
		for _, definition := range definitions {
			if definition.Name == "react" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("role %s asks for a reaction without a react tool", role.Key)
		}
	}
}

func roleBodies(t *testing.T, db *sql.DB) map[string]string {
	t.Helper()
	rows, err := db.Query(`SELECT role_key,body FROM role WHERE project_id IS NULL AND deleted_at IS NULL`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	result := map[string]string{}
	for rows.Next() {
		var key, body string
		if err := rows.Scan(&key, &body); err != nil {
			t.Fatal(err)
		}
		result[key] = body
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}

func resolvedRoleBodies(t *testing.T, s *Store) map[string]string {
	t.Helper()
	roles, err := s.ListRoles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	result := make(map[string]string, len(roles))
	for _, role := range roles {
		result[role.Key] = role.Body
	}
	return result
}

func priorRoleDatabase(t *testing.T) (*sql.DB, string) {
	return roleDatabaseBefore(t, 32)
}

func roleDatabaseBefore(t *testing.T, stop int) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "upgrade.sqlite")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE schema_version(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, step := range migrations {
		if step.version >= stop {
			continue
		}
		if _, err := db.Exec(step.sql); err != nil {
			t.Fatalf("migration %d: %v", step.version, err)
		}
		if _, err := db.Exec(`INSERT INTO schema_version(version,applied_at) VALUES (?,?)`, step.version, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	return db, path
}

// shippedPriorRoleSafety is the literal migration 32 installed; do not derive
// fixtures for migration 35 from the code that migration itself uses.
const shippedPriorRoleSafety = `Read the project instructions and relevant docs before editing. Work only in your assigned checkout or worktree; never modify another agent's worktree. Run tests with isolated temporary HOME, CODEX_HOME, CLAUDE_CONFIG_DIR, and AIMEBU2_CONFIG_DIR, preserving the Go cache paths. Hold the shared flock gate for the full test command so concurrent gates cannot interfere. Report the exact command, result, branch, commit SHA, and parent SHA; never invent a test result or source. Use a shell heredoc for a substantive commit message, with a conventional subject and a body explaining why. Check added lines and the commit message against the project's prohibited substring list before committing. Do not add dependencies without approval. Keep code and docs in the same commit when behavior or instructions change. Do not defer in-scope work just because it is difficult; state a concrete blocker or implement its mitigation.`

func TestRoleFollowupMigrationArchivesEarlierBodies(t *testing.T) {
	db, path := roleDatabaseBefore(t, 35)
	prior := func(body string) string { return strings.Replace(body, roleSafety, shippedPriorRoleSafety, 1) }
	oldReviewer := prior(strings.Replace(reviewerRoleBody, reviewerStart, priorReviewerStart, 1))
	oldBodies := map[string]string{
		"role_lead_default":     strings.Replace(priorLeadRoleBody, frozenRoleSafety, shippedPriorRoleSafety, 1),
		"role_worker_default":   prior(strings.Replace(workerRoleBody, workerStart, priorWorkerStart, 1)),
		"role_reviewer_default": oldReviewer,
	}
	for _, focus := range reviewerFocus {
		oldBodies["role_"+focus.key+"_default"] = oldReviewer + "\n\nAdditional focus: " + focus.body
	}
	for id, body := range oldBodies {
		if _, err := db.Exec(`UPDATE role SET body=? WHERE id=?`, body, id); err != nil {
			t.Fatal(err)
		}
	}
	for _, change := range []struct {
		id, body string
		rev      int
	}{
		{"role_lead_default", "owner lead edit", 1},
		{"role_reviewer_default", "owner reviewer edit", 1},
		{"role_sec-reviewer_default", oldBodies["role_sec-reviewer_default"], 1},
	} {
		if _, err := db.Exec(`UPDATE role SET body=?,rev=? WHERE id=?`, change.body, change.rev, change.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('proj_role','role','/tmp/role',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO role(id,key,label,body,project_id,role_key) VALUES ('role_scoped','reviewer@proj_role','Reviewer','scoped edit','proj_role','reviewer')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(roleFollowupMigration()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{
		"role_leader_default":       "owner lead edit",
		"role_reviewer_default":     "owner reviewer edit",
		"role_worker_default":       currentWorkerRoleBody,
		"role_sec-reviewer_default": oldBodies["role_sec-reviewer_default"],
	} {
		var archived, stored string
		if err := s.db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id=?`, id).Scan(&archived); err != nil || archived != want {
			t.Errorf("%s archived body differs: len=%d err=%v", id, len(archived), err)
		}
		if err := s.db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&stored); err != nil || stored != "" {
			t.Errorf("%s override=%q err=%v", id, stored, err)
		}
	}
	var scoped string
	if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_scoped'`).Scan(&scoped); err != nil || scoped != "scoped edit" {
		t.Errorf("project role body=%q err=%v", scoped, err)
	}
}

func TestRoleDefaultsFreshAndUpgradeMatch(t *testing.T) {
	fresh, _ := testStore(t, Options{})
	want := resolvedRoleBodies(t, fresh)
	if len(want) != 9 {
		t.Fatalf("fresh global role count = %d, want 9", len(want))
	}
	for key, body := range want {
		for _, local := range []string{"AIMEBU_CONFIG_DIR", "flock", "prohibited substring"} {
			if strings.Contains(body, local) {
				t.Errorf("global %s role contains local rule %q", key, local)
			}
		}
	}
	for key, needle := range map[string]string{
		"leader": "frame the problem", "dispatcher": "suite summary, not just the tail", "worker": "parent SHA", "reviewer": "ordered by severity",
		"sec-reviewer": "authorization boundaries", "test-reviewer": "regression coverage", "ux-reviewer": "accessibility",
		"researcher": "strictly read-only",
	} {
		if !strings.Contains(want[key], needle) {
			t.Errorf("%s missing %q", key, needle)
		}
	}
	for key, needle := range map[string]string{
		"leader":     "accept test evidence only for the exact commit being accepted",
		"dispatcher": "accept test evidence only for the exact commit being accepted",
		"worker":     "its exit code",
		"reviewer":   "propose simplifying instead of patching each finding",
	} {
		if !strings.Contains(want[key], needle) {
			t.Errorf("%s missing the council lesson %q", key, needle)
		}
	}
	db, path := priorRoleDatabase(t)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	got := resolvedRoleBodies(t, upgraded)
	for key, body := range want {
		if got[key] != body {
			t.Errorf("upgraded %s differs from fresh default", key)
		}
	}
}

func TestRoleDefaultsUpgradeKeepsProjectRoles(t *testing.T) {
	db, path := priorRoleDatabase(t)
	if _, err := db.Exec(`UPDATE role SET body='owner edit',rev=rev+1 WHERE id='role_worker_default'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO project(id,name,folder,created_at) VALUES ('proj_role','role','/tmp/role',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO role(id,key,label,body,project_id,role_key) VALUES ('role_scoped','reviewer@proj_role','Reviewer','scoped edit','proj_role','reviewer')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.db.Exec(roleDefaultsMigration()); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]string{"role_worker_default": "", "role_scoped": "scoped edit"} {
		var got string
		if err := s.db.QueryRow(`SELECT body FROM role WHERE id=?`, id).Scan(&got); err != nil || got != want {
			t.Errorf("%s body=%q err=%v", id, got, err)
		}
	}
	if got := len(roleBodies(t, s.db)); got != 9 {
		t.Errorf("idempotent migration role count = %d, want 9", got)
	}
}

func TestTeamlessLeadMigrationRewritesOnlyTheUneditedDefault(t *testing.T) {
	t.Parallel()
	s := &Store{db: leaderRoleDatabaseBefore(t)}
	defer s.db.Close()
	if strings.Contains(priorLeadRoleBody, "list_teams") || strings.Contains(leadRoleBody, "list_teams") {
		t.Fatal("the default lead body still sends the lead through saved teams")
	}
	prior := strings.Replace(priorLeadRoleBody, frozenLeadSpawnParagraph, priorLeadSpawnParagraph, 1)
	for name, test := range map[string]struct {
		body string
		rev  int
		want string
	}{"unedited": {prior, 0, priorLeadRoleBody}, "edited body": {prior + " edit", 0, prior + " edit"}, "bumped rev": {prior, 1, prior}} {
		if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_lead_default'`, test.body, test.rev); err != nil {
			t.Fatal(err)
		}
		if _, err := s.db.Exec(roleTeamlessLeadMigration()); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_lead_default'`).Scan(&got); err != nil || got != test.want {
			t.Errorf("%s: body=%q err=%v", name, got, err)
		}
	}
}

func TestLeadDefaultAllowsExplicitSmallTasks(t *testing.T) {
	t.Parallel()
	for _, want := range []string{
		"For ordinary requests, delegate implementation and independent review through a task room (create_room) and spawn_agent.",
		"When a human explicitly asks you to do a small, bounded task yourself, do it directly, including file changes.",
		"Read the project's AGENTS.md and relevant docs before editing.",
		"If no worker can be spawned",
		"ask the human how to proceed",
	} {
		if !strings.Contains(leadRoleBody, want) {
			t.Errorf("the lead body lacks %q", want)
		}
	}
	for _, body := range []string{workerRoleBody, reviewerRoleBody} {
		if !strings.Contains(body, "before editing") {
			t.Error("the worker and reviewer bodies must keep the read-before-editing sentence")
		}
	}
}

func TestLeadNoImplementMigrationRewritesOnlyTheUneditedDefault(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		body string
		rev  int
		want string
	}{
		"unedited":    {priorLeadRoleBody, 0, priorNoDirectLeadRoleBody},
		"edited body": {priorLeadRoleBody + " edit", 0, priorLeadRoleBody + " edit"},
		"bumped rev":  {priorLeadRoleBody, 1, priorLeadRoleBody},
		"already new": {priorNoDirectLeadRoleBody, 0, priorNoDirectLeadRoleBody},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Store{db: leaderRoleDatabaseBefore(t)}
			defer s.db.Close()
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_lead_default'`, test.body, test.rev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(roleLeadNoImplementMigration()); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_lead_default'`).Scan(&got); err != nil || got != test.want {
				t.Errorf("body=%q err=%v", got, err)
			}
		})
	}
}

func TestLeadDirectTaskMigrationPreservesEditedRoles(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		body string
		rev  int
		want string
	}{
		"unedited":    {priorNoDirectLeadRoleBody, 0, priorLeadDirectRoleBody},
		"edited body": {priorNoDirectLeadRoleBody + " edit", 0, priorNoDirectLeadRoleBody + " edit"},
		"bumped rev":  {priorNoDirectLeadRoleBody, 1, priorNoDirectLeadRoleBody},
		"already new": {priorLeadDirectRoleBody, 0, priorLeadDirectRoleBody},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Store{db: leaderRoleDatabaseBefore(t)}
			defer s.db.Close()
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id='role_lead_default'`, test.body, test.rev); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(roleLeadDirectTaskMigration()); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_lead_default'`).Scan(&got); err != nil || got != test.want {
				t.Errorf("body=%q err=%v", got, err)
			}
		})
	}
}

func TestRoomMentionMigrationUpdatesOnlyUneditedBuiltins(t *testing.T) {
	s := &Store{db: leaderRoleDatabaseBefore(t)}
	defer s.db.Close()
	for _, item := range []struct {
		id, body string
		rev      int
	}{
		{"role_lead_default", priorLeadDirectRoleBody, 0},
		{"role_worker_default", workerRoleBody, 0},
		{"role_reviewer_default", reviewerRoleBody + " owner edit", 0},
	} {
		if _, err := s.db.Exec(`UPDATE role SET body=?,rev=? WHERE id=?`, item.body, item.rev, item.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(roleRoomMentionMigration()); err != nil {
		t.Fatal(err)
	}
	for _, item := range []struct{ id, want string }{
		{"role_lead_default", priorHandbookLeadRoleBody},
		{"role_worker_default", currentWorkerRoleBody},
		{"role_reviewer_default", reviewerRoleBody + " owner edit"},
	} {
		var got string
		if err := s.db.QueryRow(`SELECT body FROM role WHERE id=?`, item.id).Scan(&got); err != nil || got != item.want {
			t.Fatalf("%s body changed unexpectedly: %v", item.id, err)
		}
	}
}

// TestCouncilDefaultsMigrationRewritesOnlyTheUneditedDefault pins the migration that moves the stored built-in bodies onto the
// ones with the council's lessons, through the real migration path: a body that still carries exactly the previously shipped
// default is rewritten during the upgrade, an owner's edit however small stays, and a body already carrying the new default is
// left alone (the rewrite condition does not match it again).
func TestCouncilDefaultsMigrationRewritesOnlyTheUneditedDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The full chain ends at migration 223, which moves the unedited stored reviewer and researcher bodies onto the
	// handoff-verdict and handoff-report wording after migration 222 adds the assigner-changed columns and migration 220
	// adds the dispatcher's post-the-closing-note line after migration 219 adds the note_message index after migration 217 adds the dispatcher's lead-routing-room channel after migration 216 moved the unedited stored dispatcher body onto the own-track and own-routing-room wording after migration 215 adds settings_project.dispatcher_worker_quota, migration 214 fills legacy routing room keys, migration 213 makes the built-in dispatcher role multi and migration 212 adds durable dispatcher ownership; migration 211 adds the label to machine_disk_volume and the per-volume threshold table after migration 210 repaired manager deadlines and 209 recorded memory revisions; migration 208 stores per-section handbook update times instead of reading prose stamps;
	// migration 206 moved the unedited dispatcher on to the body with the expects_replies stall rule (migration 204 moved it
	// to the silent-turn etiquette paragraph; migration 205 adds note.delivery_body); migration 200 moved the unedited
	// leader onto the approval-marker bodies and the unedited worker
	// on to the body with the needs_attention etiquette sentence.
	for name, role := range map[string]struct{ id, prior, current, final string }{
		"leader":     {"role_leader_default", reachLeadRoleBody, councilLeadRoleBody, markerLeadRoleBody},
		"dispatcher": {"role_dispatcher_default", reachDispatcherRoleBody, councilDispatcherRoleBody, dispatcherCloseNoteRoleBody},
		"worker":     {"role_worker_default", currentWorkerRoleBody, councilWorkerRoleBody, etiquetteWorkerRoleBody},
		"reviewer":   {"role_reviewer_default", currentReviewerRoleBody, councilReviewerRoleBody, handoffReviewerRoleBody},
	} {
		t.Run(name, func(t *testing.T) {
			for name, step := range map[string]struct {
				body string
				want string
			}{
				"unedited":    {role.prior, role.final},
				"edited body": {role.prior + " edit", role.prior + " edit"},
				"already new": {role.current, role.final},
			} {
				t.Run(name, func(t *testing.T) {
					db := databaseAtVersion(t, filepath.Join(t.TempDir(), "council.sqlite"), 179)
					defer db.Close()
					if _, err := db.Exec(`UPDATE role SET body=?,rev=1 WHERE id=?`, step.body, role.id); err != nil {
						t.Fatal(err)
					}
					if err := migrateUpTo(ctx, db, 0); err != nil {
						t.Fatal(err)
					}
					var got string
					if err := db.QueryRow(`SELECT body FROM role WHERE id=?`, role.id).Scan(&got); err != nil || got != step.want {
						t.Errorf("body=%q err=%v", got, err)
					}
				})
			}
		})
	}
}

// goldenLeadBodySHA256 is the SHA-256 of the lead body as it shipped through migration 78 (the output migration 62 left, until migration 79
// moved it on). It is recorded once, from the body those migrations built, so an edit to priorLeadRoleBody, or to anything it was once built
// from, cannot go unnoticed.
const goldenLeadBodySHA256 = "32f1e33a3ed607db94b3c1df2ca751fc138e78351ff8a0db1e2b47e75f5e4d7b"

func TestFrozenLeadBody(t *testing.T) {
	if priorRoleSafety != shippedPriorRoleSafety {
		t.Fatal("priorRoleSafety changed from the text shipped by migration 32")
	}
	t.Parallel()
	sum := sha256.Sum256([]byte(priorLeadRoleBody))
	if got := hex.EncodeToString(sum[:]); got != goldenLeadBodySHA256 {
		t.Fatalf("priorLeadRoleBody changed (sha256 %s, golden %s): it is what migrations 32, 35, 62 and 79 look for on an old database and must stay as it shipped", got, goldenLeadBodySHA256)
	}
	for name, piece := range map[string]string{"frozenRoleSafety": frozenRoleSafety, "frozenLeadSpawnParagraph": frozenLeadSpawnParagraph} {
		if strings.Count(priorLeadRoleBody, piece) != 1 {
			t.Errorf("%s is not found exactly once in priorLeadRoleBody", name)
		}
	}
}

// The steps that matched and wrote the lead body still find the frozen literal: the body each of them expects to find (built from the frozen
// pieces) is rewritten to it, and migration 79 then moves it on.
func TestFrozenLeadBodyIsWhatTheEarlierMigrationsWrite(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct {
		before, migration string
	}{
		"migration 35": {strings.Replace(priorLeadRoleBody, frozenRoleSafety, shippedPriorRoleSafety, 1), roleFollowupMigration()},
		"migration 62": {strings.Replace(priorLeadRoleBody, frozenLeadSpawnParagraph, priorLeadSpawnParagraph, 1), roleTeamlessLeadMigration()},
	} {
		t.Run(name, func(t *testing.T) {
			s := &Store{db: leaderRoleDatabaseBefore(t)}
			defer s.db.Close()
			if _, err := s.db.Exec(`UPDATE role SET body=?,rev=0 WHERE id='role_lead_default'`, test.before); err != nil {
				t.Fatal(err)
			}
			if _, err := s.db.Exec(test.migration); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_lead_default'`).Scan(&got); err != nil || got != priorLeadRoleBody {
				t.Errorf("body=%q err=%v", got, err)
			}
			if _, err := s.db.Exec(roleLeadNoImplementMigration()); err != nil {
				t.Fatal(err)
			}
			if err := s.db.QueryRow(`SELECT body FROM role WHERE id='role_lead_default'`).Scan(&got); err != nil || got != priorNoDirectLeadRoleBody {
				t.Errorf("after migration 79: body=%q err=%v", got, err)
			}
		})
	}
}

// TestResearcherRoleMigrationIsFrozenAndKeepsOwnersRow pins migration 122: the shipped row matches the code default, and a row an owner
// already holds under the id is left alone.
func TestResearcherRoleMigrationIsFrozenAndKeepsOwnersRow(t *testing.T) {
	fresh, _ := testStore(t, Options{})
	var key, label, emoji, card, body string
	var lead, spawn, writer int
	if err := fresh.db.QueryRow(`SELECT key,label,emoji,cardinality,body,cap_is_lead,cap_can_spawn,cap_singleton_writer FROM role WHERE id='role_researcher_default' AND project_id IS NULL`).Scan(&key, &label, &emoji, &card, &body, &lead, &spawn, &writer); err != nil {
		t.Fatal(err)
	}
	if key != "researcher" || label != "Researcher" || emoji != "🔬" || card != "multi" || lead+spawn+writer != 0 {
		t.Fatalf("researcher row = %q %q %q %q caps %d/%d/%d", key, label, emoji, card, lead, spawn, writer)
	}
	if body != "" {
		t.Fatalf("researcher default stored an override: %q", body)
	}
	if err := fresh.db.QueryRow(`SELECT body FROM builtin_role_body_archive WHERE role_id='role_researcher_default'`).Scan(&body); err != nil {
		t.Fatal(err)
	}
	// The archive holds migration 122's frozen text, which carries the mention
	// guidance, the shared communication paragraph and the old config-homes
	// sentence as they were then; the shipped default carries the newer ones.
	frozen := strings.Replace(strings.Replace(researcherRoleBody, roomMentionGuidance, priorRoomMentionGuidance, 1), roleCommunication, priorRoleCommunication, 1)
	frozen = strings.Replace(frozen, researcherReadConfigSentence, researcherPriorReadConfigSentence, 1)
	if body != frozen || !strings.HasSuffix(body, priorRoomMentionGuidance) || !strings.HasSuffix(researcherRoleBody, roomMentionGuidance) || !strings.Contains(body, roleSafety) || !strings.Contains(body, priorRoleCommunication) {
		t.Fatal("researcher body differs from the code default or lacks the shared paragraphs")
	}
	for _, needle := range []string{"strictly read-only", "Never commit", "paid external APIs", "never touch real credential", "Cite every source", "verified", "infer", "handoff"} {
		if !strings.Contains(body, needle) {
			t.Errorf("researcher body missing %q", needle)
		}
	}
	// An owner's row under the id survives the insert: the migration's statement is INSERT OR IGNORE.
	if _, err := fresh.db.Exec(`UPDATE role SET label='Mine',body='owner text' WHERE id='role_researcher_default'`); err != nil {
		t.Fatal(err)
	}
	for _, step := range migrations {
		if step.version == 122 {
			if _, err := fresh.db.Exec(step.sql); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := fresh.db.QueryRow(`SELECT label,body FROM role WHERE id='role_researcher_default'`).Scan(&label, &body); err != nil || label != "Mine" || body != "owner text" {
		t.Fatalf("owner row = %q %q %v", label, body, err)
	}
}

// The council lessons ride into the shipped bodies through strings.Replace on
// anchor sentences. If an anchor drifts, the Replace silently matches nothing
// and the lesson vanishes without a compile error; these assertions pin both
// the delivered text and that every replace actually changed something.
func TestCouncilLessonsAreInTheShippedBodies(t *testing.T) {
	t.Parallel()
	// (1) every rule appears in the body it belongs to. A flow whose leader
	// does not spawn workers (leader-dispatcher, leader-advisor-dispatcher)
	// uses its own specification-focused leader body, not the shared lead
	// paragraphs, so the shared rules live only in flows where the leader
	// spawns workers and in the leader default.
	for _, flow := range TeamFlowTemplates() {
		leader, ok := flow.RoleTextOverrides["leader"]
		leaderSpawnsWorkers := false
		for _, rule := range flow.SpawnRules {
			if rule.ActorRole == "leader" && flowAllows(rule.AllowedRoles, "worker") {
				leaderSpawnsWorkers = true
			}
		}
		if !ok || !leaderSpawnsWorkers || flow.Key == "custom" {
			continue
		}
		for _, rule := range []string{councilExistingFixRule, councilIntegrationRule, councilUnverifiedRule} {
			if !strings.Contains(leader, rule) {
				t.Errorf("the %s flow lead text lacks %q", flow.Key, rule)
			}
		}
		if !strings.Contains(leader, councilAcceptEvidenceRule) {
			t.Errorf("the %s flow lead text lacks the acceptance rule", flow.Key)
		}
	}
	if !strings.Contains(councilLeadRoleBody, councilExistingFixRule) || !strings.Contains(councilLeadRoleBody, councilIntegrationRule) ||
		!strings.Contains(councilLeadRoleBody, councilUnverifiedRule) || !strings.Contains(councilLeadRoleBody, councilAcceptEvidenceRule) {
		t.Error("the leader default lacks a council rule")
	}
	if !strings.Contains(councilFinalLeadRoleBody, councilExistingFixRule) || !strings.Contains(councilFinalLeadRoleBody, councilIntegrationRule) ||
		!strings.Contains(councilFinalLeadRoleBody, councilUnverifiedRule) || !strings.Contains(councilFinalLeadRoleBody, councilAcceptEvidenceRule) {
		t.Error("the close-out leader body lacks a council rule")
	}
	if !strings.Contains(councilDispatcherRoleBody, councilAcceptEvidenceRule) || !strings.Contains(councilDispatcherRoleBody, councilPinCheckRule) {
		t.Error("the dispatcher default lacks the acceptance or pin-check rule")
	}
	if flow, ok := teamFlowTemplate("leader-dispatcher"); ok {
		dispatcher := flow.RoleTextOverrides["dispatcher"]
		if !strings.Contains(dispatcher, councilAcceptEvidenceRule) || !strings.Contains(dispatcher, councilPinCheckRule) {
			t.Error("the leader-dispatcher flow dispatcher text lacks the acceptance or pin-check rule")
		}
	}
	if !strings.Contains(councilWorkerRoleBody, councilEvidenceRule) || !strings.Contains(councilWorkerRoleBody, councilRegressionRule) ||
		!strings.Contains(councilWorkerRoleBody, councilFinalRecheckRule) {
		t.Error("the worker default lacks a council rule")
	}
	if !strings.Contains(councilReviewerRoleBody, councilSimplifyRule) {
		t.Error("the reviewer default lacks the simplification rule")
	}
	// (2) each replace changed the text: a drifted anchor leaves the body untouched.
	if got := councilLeadParagraphEdits(reachLeadRoleBody); got == reachLeadRoleBody {
		t.Error("councilLeadParagraphEdits changed nothing on the leader body: an anchor no longer matches")
	}
	if got := strings.Replace(reachDispatcherRoleBody, dispatcherRuleDuties, councilDispatcherDuties, 1); got == reachDispatcherRoleBody {
		t.Error("the dispatcher duties replace changed nothing: an anchor no longer matches")
	}
	if got := strings.Replace(currentWorkerRoleBody,
		"Keep the change and tests focused on the failure mode. ",
		"Keep the change and tests focused on the failure mode. "+councilRegressionRule+" ", 1); got == currentWorkerRoleBody {
		t.Error("the worker regression replace changed nothing: an anchor no longer matches")
	}
	if got := strings.Replace(currentReviewerRoleBody,
		"Check correctness, regressions, tests, docs, integration, and the approved approach. ",
		"Check correctness, regressions, tests, docs, integration, and the approved approach. "+councilSimplifyRule+" ", 1); got == currentReviewerRoleBody {
		t.Error("the reviewer simplification replace changed nothing: an anchor no longer matches")
	}
	if got := strings.Replace(dispatcherRuleDuties,
		"open the cited lines, and say in your relay to the leader when a citation does not hold.",
		"open the cited lines, and say in your relay to the leader when a citation does not hold. Never claim a gate passed on a worker's assertion alone when evidence is missing; "+councilAcceptEvidenceRule+". "+councilPinCheckRule, 1); got == dispatcherRuleDuties {
		t.Error("councilDispatcherDuties' replace changed nothing: an anchor no longer matches")
	}
	if got := strings.Replace(currentWorkerRoleBody,
		"actual test commands and results, and any remaining risk. ",
		"actual test commands and results, and any remaining risk. "+councilEvidenceRule+" ", 1); got == currentWorkerRoleBody {
		t.Error("the worker evidence replace changed nothing: an anchor no longer matches")
	}
	if got := strings.Replace(currentWorkerRoleBody,
		"rerun affected gates before a final handoff. ",
		"rerun affected gates before a final handoff. "+councilFinalRecheckRule+" ", 1); got == currentWorkerRoleBody {
		t.Error("the worker recheck replace changed nothing: an anchor no longer matches")
	}
}
