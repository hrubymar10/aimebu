package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestMigration209FreshInstallReplayAndBackfillAfter167(t *testing.T) {
	ctx := context.Background()
	for _, m := range migrations {
		if m.version < 209 && (strings.Contains(m.sql, "CREATE TABLE IF NOT EXISTS knowledge_revision") || strings.Contains(m.sql, "INTO knowledge_revision(") ||
			strings.Contains(m.sql, "knowledge_revision_scope") || strings.Contains(m.sql, "FROM knowledge_revision") || strings.Contains(m.sql, "DELETE FROM knowledge_revision")) {
			t.Fatalf("migration %d references knowledge_revision before migration 209", m.version)
		}
	}
	if LatestSchemaVersion() < 209 {
		t.Fatalf("latest schema version = %d, want at least 209", LatestSchemaVersion())
	}
	fresh := databaseAtVersion(t, filepath.Join(t.TempDir(), "fresh.sqlite"), 0)
	defer fresh.Close()
	var freshVersion, tableCount int
	if err := fresh.QueryRow(`SELECT MAX(version) FROM schema_version`).Scan(&freshVersion); err != nil || freshVersion != LatestSchemaVersion() {
		t.Fatalf("fresh version = %d, %v; want %d", freshVersion, err, LatestSchemaVersion())
	}
	if err := fresh.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='knowledge_revision'`).Scan(&tableCount); err != nil || tableCount != 1 {
		t.Fatalf("fresh knowledge_revision table count = %d, %v", tableCount, err)
	}

	path := filepath.Join(t.TempDir(), "upgrade.sqlite")
	db := databaseAtVersion(t, path, 166)
	defer db.Close()
	for _, statement := range []string{
		`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_209','owner209','hash','{}','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO project(id,name,folder,created_at) VALUES ('prj_209','history','/tmp/h209','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO room(id,project_id,depth,kind,title,created_by,created_at) VALUES ('rm_209','prj_209',0,'task','task 209','usr_209','2026-01-01T00:00:00.000000000Z')`,
		`INSERT INTO project_memory(id,project_id,body,rev,author_kind,author_id,created_at,updated_at,source_message_id) VALUES ('knw_p1','prj_209','project one',1,'user','usr_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z',NULL)`,
		`INSERT INTO task_note(id,room_id,body,rev,author_kind,author_id,created_at,updated_at) VALUES ('knw_t1','rm_209','task one',1,'agent','agt_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z')`,
		`INSERT INTO global_memory(id,scope,scope_key,body,rev,author_kind,author_id,created_at,updated_at,active) VALUES ('knw_u1','user_profile','usr_209','profile two',2,'user','usr_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z',1)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed pre-167 row: %v", err)
		}
	}
	if err := migrateUpTo(ctx, db, 167); err != nil {
		t.Fatalf("migration 167 before 209: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='knowledge_revision'`).Scan(&tableCount); err != nil || tableCount != 0 {
		t.Fatalf("knowledge_revision exists at migration 167: %d %v", tableCount, err)
	}
	if err := migrateUpTo(ctx, db, 208); err != nil {
		t.Fatalf("migrate to 208: %v", err)
	}
	for _, statement := range []string{
		`INSERT INTO project_memory(id,project_id,body,rev,author_kind,author_id,created_at,updated_at) VALUES ('knw_p2','prj_209','project three',3,'user','usr_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z')`,
		`INSERT INTO global_memory(id,scope,scope_key,body,approved_body,pending_action,rev,author_kind,author_id,created_at,updated_at,active) VALUES
			('knw_add','agent_shared_notes','global','waiting add',NULL,'add',1,'agent','agt_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z',0),
			('knw_upd','agent_shared_notes','global','proposed update','accepted update','update',4,'agent','agt_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z',1),
			('knw_rem','user_profile','usr_209','accepted remove','accepted remove','remove',2,'agent','agt_209','2026-01-01T00:00:01.000000000Z','2026-01-02T00:00:00.000000000Z',1)`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("seed pending row: %v", err)
		}
	}
	if err := migrateUpTo(ctx, db, 209); err != nil {
		t.Fatalf("migrate to 209: %v", err)
	}
	var total int
	if err := db.QueryRow(`SELECT COUNT(*) FROM knowledge_revision`).Scan(&total); err != nil || total != 7 {
		t.Fatalf("backfilled revisions = %d, %v; want 7", total, err)
	}
	read := func(scope, record string, rev int) KnowledgeRevision {
		t.Helper()
		var item KnowledgeRevision
		var approved, source sql.NullString
		if err := db.QueryRow(`SELECT scope,scope_id,record_id,rev,body,approved_body,pending_action,active,deleted,author_kind,author_id,created_at,source_message_id FROM knowledge_revision WHERE scope=? AND record_id=? AND rev=?`, scope, record, rev).
			Scan(&item.Scope, &item.ScopeID, &item.ID, &item.Rev, &item.Body, &approved, &item.PendingAction, &item.Active, &item.Deleted, &item.AuthorKind, &item.AuthorID, &item.CreatedAt, &source); err != nil {
			t.Fatalf("read %s/%s rev %d: %v", scope, record, rev, err)
		}
		item.ApprovedBody, item.SourceMessageID = approved.String, source.String
		return item
	}
	p1 := read("project", "knw_p1", 1)
	if p1.ScopeID != "prj_209" || p1.Body != "project one" || p1.ApprovedBody != "" || p1.PendingAction != "" || !p1.Active || p1.Deleted || p1.CreatedAt != "2026-01-02T00:00:00.000000000Z" {
		t.Fatalf("project backfill = %+v", p1)
	}
	if countRows(t, &Store{db: db}, `SELECT COUNT(*) FROM knowledge_revision WHERE scope='project' AND record_id='knw_p2'`) != 1 {
		t.Fatal("project rev 3 should be the only backfilled snapshots, not rev 1 or 2")
	}
	p2 := read("project", "knw_p2", 3)
	if p2.Body != "project three" || p2.Rev != 3 {
		t.Fatalf("project rev3 = %+v", p2)
	}
	task := read("task", "knw_t1", 1)
	if task.ScopeID != "rm_209" || task.Body != "task one" || !task.Active {
		t.Fatalf("task backfill = %+v", task)
	}
	profile := read("user_profile", "knw_u1", 2)
	if profile.Body != "profile two" || profile.ApprovedBody != "profile two" || profile.Active != true || profile.PendingAction != "" {
		t.Fatalf("active profile backfill = %+v", profile)
	}
	add := read("agent_shared_notes", "knw_add", 1)
	if add.Body != "waiting add" || add.ApprovedBody != "" || add.PendingAction != "add" || add.Active || add.Deleted {
		t.Fatalf("pending add backfill = %+v", add)
	}
	upd := read("agent_shared_notes", "knw_upd", 4)
	if upd.Body != "proposed update" || upd.ApprovedBody != "accepted update" || upd.PendingAction != "update" || !upd.Active {
		t.Fatalf("pending update backfill = %+v", upd)
	}
	rem := read("user_profile", "knw_rem", 2)
	if rem.Body != "accepted remove" || rem.ApprovedBody != "accepted remove" || rem.PendingAction != "remove" || !rem.Active {
		t.Fatalf("pending remove backfill = %+v", rem)
	}
	var earlier int
	if err := db.QueryRow(`SELECT COUNT(*) FROM knowledge_revision WHERE (scope='project' AND record_id='knw_p2' AND rev<>3) OR (scope='user_profile' AND record_id='knw_u1' AND rev<>2) OR (scope='agent_shared_notes' AND record_id='knw_upd' AND rev<>4) OR (scope='user_profile' AND record_id='knw_rem' AND rev<>2)`).Scan(&earlier); err != nil || earlier != 0 {
		t.Fatalf("backfill invented earlier revisions: %d %v", earlier, err)
	}
	if _, err := db.Exec(`DELETE FROM schema_version WHERE version=209`); err != nil {
		t.Fatal(err)
	}
	if err := migrateUpTo(ctx, db, 0); err != nil {
		t.Fatalf("replay migration 209: %v", err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM knowledge_revision`).Scan(&total); err != nil || total != 7 {
		t.Fatalf("replayed revisions = %d, %v; want 7", total, err)
	}
}

func TestKnowledgeRevisionsProjectAndTaskTransitions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, project, task, agent := knowledgeFixture(t)
	if _, err := s.SetProjectMemoryEnabled(ctx, project.ID, "usr_owner", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_outsider','outsider','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	fact, err := s.ManageKnowledge(ctx, "project", project.ID, "user", "usr_owner", "", 0, "project one", false)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := s.ManageKnowledge(ctx, "project", project.ID, "agent", agent.ID, fact.ID, fact.Rev, "project two", false)
	if err != nil || updated.Rev != 2 {
		t.Fatalf("updated=%+v err=%v", updated, err)
	}
	if _, err := s.ManageKnowledge(ctx, "project", project.ID, "user", "usr_owner", fact.ID, 1, "stale", false); !errors.Is(err, ErrStaleRev) {
		t.Fatalf("stale edit = %v", err)
	}
	history, err := s.KnowledgeRevisions(ctx, "project", project.ID, "user", "usr_owner", fact.ID)
	if err != nil || !history.Complete || len(history.Revisions) != 2 {
		t.Fatalf("history after update = %+v, %v", history, err)
	}
	if history.Revisions[0].Rev != 2 || history.Revisions[0].Body != "project two" || history.Revisions[0].AuthorID != agent.ID {
		t.Fatalf("newest revision = %+v", history.Revisions[0])
	}
	if history.Revisions[1].Rev != 1 || history.Revisions[1].Body != "project one" || history.Revisions[1].AuthorID != "usr_owner" {
		t.Fatalf("first revision = %+v", history.Revisions[1])
	}
	exact, err := s.KnowledgeRevisionAt(ctx, "project", project.ID, "user", "usr_owner", fact.ID, 1)
	if err != nil || exact.Body != "project one" || exact.Deleted {
		t.Fatalf("exact rev 1 = %+v, %v", exact, err)
	}
	if _, err := s.KnowledgeRevisionAt(ctx, "project", project.ID, "user", "usr_owner", fact.ID, 9); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing revision = %v", err)
	}
	// A viewer may read history, while someone outside the project is refused before a record is looked up.
	if _, err := s.KnowledgeRevisions(ctx, "project", project.ID, "user", "usr_viewer", fact.ID); err != nil {
		t.Fatalf("viewer history: %v", err)
	}
	if _, err := s.KnowledgeRevisions(ctx, "project", project.ID, "user", "usr_outsider", "knw_missing"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider history = %v", err)
	}
	// A duplicate snapshot key fails and rolls back rather than overwriting the immutable row.
	err = s.Tx(ctx, func(tx *Tx) error {
		return tx.recordKnowledgeRevision(KnowledgeRecord{Scope: "project", ScopeID: project.ID, ID: fact.ID, Rev: 1, Body: "conflicting", AuthorKind: "user", AuthorID: "usr_owner", Active: true, UpdatedAt: timestamp()}, false)
	})
	if err == nil {
		t.Fatal("duplicate revision key must fail")
	}
	history, err = s.KnowledgeRevisions(ctx, "project", project.ID, "user", "usr_owner", fact.ID)
	if err != nil || len(history.Revisions) != 2 || history.Revisions[1].Body != "project one" {
		t.Fatalf("duplicate changed history = %+v, %v", history, err)
	}
	deleted, err := s.ManageKnowledge(ctx, "project", project.ID, "user", "usr_owner", fact.ID, 2, "", true)
	if err != nil || deleted.Rev != 3 {
		t.Fatalf("deleted=%+v err=%v", deleted, err)
	}
	history, err = s.KnowledgeRevisions(ctx, "project", project.ID, "user", "usr_viewer", fact.ID)
	if err != nil || len(history.Revisions) != 3 || !history.Revisions[0].Deleted || history.Revisions[0].Active || history.Revisions[0].Body != "" {
		t.Fatalf("deleted history = %+v, %v", history, err)
	}
	if history.Revisions[1].Body != "project two" || history.Revisions[2].Body != "project one" {
		t.Fatalf("prior snapshots kept = %+v", history.Revisions)
	}
	if _, err := s.KnowledgeRevisionAt(ctx, "project", project.ID, "user", "usr_outsider", fact.ID, 1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider exact = %v", err)
	}

	note, err := s.ManageKnowledge(ctx, "task", task.ID, "user", "usr_owner", "", 0, "task one", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ManageKnowledge(ctx, "task", task.ID, "agent", agent.ID, note.ID, note.Rev, "task two", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ManageKnowledge(ctx, "task", task.ID, "user", "usr_owner", note.ID, 2, "", true); err != nil {
		t.Fatal(err)
	}
	taskHistory, err := s.KnowledgeRevisions(ctx, "task", task.ID, "user", "usr_owner", note.ID)
	if err != nil || len(taskHistory.Revisions) != 3 || !taskHistory.Revisions[0].Deleted || taskHistory.Revisions[2].Body != "task one" {
		t.Fatalf("task history = %+v, %v", taskHistory, err)
	}
	if _, err := s.KnowledgeRevisions(ctx, "task", task.ID, "user", "usr_outsider", note.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("outsider task history = %v", err)
	}
}

func TestKnowledgeRevisionsGlobalTransitionMatrix(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, project, _, agent := knowledgeFixture(t)
	if _, err := s.SetProjectMemoryEnabled(ctx, project.ID, "usr_owner", true); err != nil {
		t.Fatal(err)
	}
	revs := func(id string) KnowledgeHistory {
		t.Helper()
		history, err := s.GlobalKnowledgeRevisions(ctx, "agent_shared_notes", "global", "usr_owner", id)
		if err != nil {
			t.Fatalf("revisions %s: %v", id, err)
		}
		return history
	}
	note, err := s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "agent", agent.ID, "", 0, "v1", false)
	if err != nil || note.Rev != 1 || note.PendingAction != "add" || note.Active || note.ApprovedBody != "" {
		t.Fatalf("pending add = %+v, %v", note, err)
	}
	h := revs(note.ID)
	if len(h.Revisions) != 1 || h.Revisions[0].PendingAction != "add" || h.Revisions[0].Active || h.Revisions[0].ApprovedBody != "" || h.Revisions[0].Body != "v1" {
		t.Fatalf("pending add history = %+v", h)
	}
	// An agent update while the add is still pending writes a new pending snapshot.
	note, err = s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "agent", agent.ID, note.ID, note.Rev, "v1b", false)
	if err != nil || note.Rev != 2 || note.PendingAction != "add" {
		t.Fatalf("pending add update = %+v, %v", note, err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 2 || h.Revisions[0].Body != "v1b" || h.Revisions[0].PendingAction != "add" || h.Revisions[0].ApprovedBody != "" {
		t.Fatalf("updated pending add history = %+v", h)
	}
	// Approval of an add promotes the proposed body to both texts and activates the record.
	note, err = s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, note.Rev, true)
	if err != nil || note.Rev != 3 || !note.Active || note.ApprovedBody != "v1b" || note.PendingAction != "" {
		t.Fatalf("approve add = %+v, %v", note, err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 3 || !h.Revisions[0].Active || h.Revisions[0].ApprovedBody != "v1b" || h.Revisions[0].PendingAction != "" || h.Revisions[0].Body != "v1b" {
		t.Fatalf("approved add history = %+v", h)
	}
	// A no-op activation changes nothing and writes no snapshot.
	noop, err := s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, note.Rev, true)
	if err != nil || noop.Rev != note.Rev {
		t.Fatalf("no-op activation = %+v, %v", noop, err)
	}
	if h = revs(note.ID); len(h.Revisions) != 3 {
		t.Fatalf("no-op wrote a snapshot: %+v", h)
	}
	// Agent update waits with both the accepted and proposed bodies in the snapshot.
	note, err = s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "agent", agent.ID, note.ID, note.Rev, "v2 proposed", false)
	if err != nil || note.Rev != 4 || note.PendingAction != "update" || note.Body != "v2 proposed" || note.ApprovedBody != "v1b" {
		t.Fatalf("pending update = %+v, %v", note, err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 4 || h.Revisions[0].Body != "v2 proposed" || h.Revisions[0].ApprovedBody != "v1b" || h.Revisions[0].PendingAction != "update" || !h.Revisions[0].Active {
		t.Fatalf("pending update history = %+v", h.Revisions[0])
	}
	if _, err := s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, 3, true); !errors.Is(err, ErrStaleRev) {
		t.Fatalf("stale activation = %v", err)
	}
	if h = revs(note.ID); len(h.Revisions) != 4 {
		t.Fatalf("stale activation wrote a snapshot: %+v", h)
	}
	// Rejecting an update resets the proposed body to approved_body and clears pending.
	if err := s.RejectGlobalKnowledgeProposal(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, note.Rev); err != nil {
		t.Fatal(err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 5 || h.Revisions[0].Rev != 5 || h.Revisions[0].Body != "v1b" || h.Revisions[0].ApprovedBody != "v1b" || h.Revisions[0].PendingAction != "" || !h.Revisions[0].Active {
		t.Fatalf("rejected update history = %+v", h.Revisions[0])
	}
	// Agent removal waits, keeping the accepted body and a pending remove state.
	note, err = s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "agent", agent.ID, note.ID, 5, "", true)
	if err != nil || note.Rev != 6 || note.PendingAction != "remove" || note.Body != "v1b" || note.ApprovedBody != "v1b" || !note.Active {
		t.Fatalf("pending remove = %+v, %v", note, err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 6 || h.Revisions[0].PendingAction != "remove" || h.Revisions[0].Body != "v1b" || h.Revisions[0].ApprovedBody != "v1b" || !h.Revisions[0].Active {
		t.Fatalf("pending remove history = %+v", h.Revisions[0])
	}
	// Rejecting a remove also resets to approved_body and clears pending.
	if err := s.RejectGlobalKnowledgeProposal(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, note.Rev); err != nil {
		t.Fatal(err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 7 || h.Revisions[0].Rev != 7 || h.Revisions[0].Body != "v1b" || h.Revisions[0].PendingAction != "" || !h.Revisions[0].Active {
		t.Fatalf("rejected remove history = %+v", h.Revisions[0])
	}
	// Removing again and approving the removal writes a tombstone and deletes the live row.
	note, err = s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "agent", agent.ID, note.ID, 7, "", true)
	if err != nil || note.Rev != 8 || note.PendingAction != "remove" {
		t.Fatalf("second pending remove = %+v, %v", note, err)
	}
	note, err = s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, note.Rev, true)
	if err != nil || note.Rev != 9 || note.Active {
		t.Fatalf("approve remove = %+v, %v", note, err)
	}
	h = revs(note.ID)
	if len(h.Revisions) != 9 || !h.Complete || h.Revisions[0].Rev != 9 || !h.Revisions[0].Deleted || h.Revisions[0].Active || h.Revisions[0].Body != "" || h.Revisions[0].ApprovedBody != "" || h.Revisions[0].PendingAction != "" {
		t.Fatalf("removed history = %+v", h.Revisions[0])
	}
	if note, err := s.GlobalKnowledgeRevisionAt(ctx, "agent_shared_notes", "global", "usr_owner", note.ID, 8); err != nil || note.Body != "v1b" || note.PendingAction != "remove" {
		t.Fatalf("deleted record old revision = %+v, %v", note, err)
	}

	// Rejecting an add deletes the live row and writes a tombstone.
	pending, err := s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "agent", agent.ID, "", 0, "reject me", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RejectGlobalKnowledgeProposal(ctx, "agent_shared_notes", "global", "usr_owner", pending.ID, pending.Rev); err != nil {
		t.Fatal(err)
	}
	h = revs(pending.ID)
	if len(h.Revisions) != 2 || !h.Complete || !h.Revisions[0].Deleted || h.Revisions[0].Rev != 2 || h.Revisions[1].Body != "reject me" {
		t.Fatalf("rejected add history = %+v", h)
	}

	// Direct user add, deactivation, activation, no-op deactivation, update and delete.
	direct, err := s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "user", "usr_owner", "", 0, "d1", false)
	if err != nil || direct.Rev != 1 || !direct.Active || direct.ApprovedBody != "d1" {
		t.Fatalf("direct add = %+v, %v", direct, err)
	}
	direct, err = s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", direct.ID, direct.Rev, false)
	if err != nil || direct.Rev != 2 || direct.Active {
		t.Fatalf("deactivate = %+v, %v", direct, err)
	}
	noop, err = s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", direct.ID, direct.Rev, false)
	if err != nil || noop.Rev != 2 {
		t.Fatalf("no-op deactivate = %+v, %v", noop, err)
	}
	direct, err = s.SetGlobalKnowledgeActive(ctx, "agent_shared_notes", "global", "usr_owner", direct.ID, direct.Rev, true)
	if err != nil || direct.Rev != 3 || !direct.Active {
		t.Fatalf("reactivate = %+v, %v", direct, err)
	}
	direct, err = s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "user", "usr_owner", direct.ID, direct.Rev, "d2", false)
	if err != nil || direct.Rev != 4 {
		t.Fatalf("direct update = %+v, %v", direct, err)
	}
	if _, err := s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "user", "usr_owner", direct.ID, direct.Rev, "", true); err != nil {
		t.Fatal(err)
	}
	h = revs(direct.ID)
	if len(h.Revisions) != 5 || !h.Complete || h.Revisions[0].Rev != 5 || !h.Revisions[0].Deleted || h.Revisions[0].AuthorKind != "user" {
		t.Fatalf("direct delete history = %+v", h)
	}
	if h.Revisions[2].Rev != 3 || !h.Revisions[2].Active || h.Revisions[2].PendingAction != "" {
		t.Fatalf("reactivated snapshot = %+v", h.Revisions[2])
	}
	if h.Revisions[1].Rev != 4 || h.Revisions[1].Body != "d2" || h.Revisions[1].ApprovedBody != "d2" {
		t.Fatalf("updated direct snapshot = %+v", h.Revisions[1])
	}

	// Missing rev 1 leaves Complete false and exact fetch of rev 1 returns no rows.
	err = s.Tx(ctx, func(tx *Tx) error {
		return tx.recordKnowledgeRevision(KnowledgeRecord{Scope: "agent_shared_notes", ScopeID: "global", ID: "knw_gap", Rev: 3, Body: "third only", ApprovedBody: "third only", Active: true, AuthorKind: "user", AuthorID: "usr_owner", UpdatedAt: timestamp()}, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	gap, err := s.GlobalKnowledgeRevisions(ctx, "agent_shared_notes", "global", "usr_owner", "knw_gap")
	if err != nil || gap.Complete || len(gap.Revisions) != 1 || gap.Revisions[0].Rev != 3 {
		t.Fatalf("incomplete history = %+v, %v", gap, err)
	}
	if _, err := s.GlobalKnowledgeRevisionAt(ctx, "agent_shared_notes", "global", "usr_owner", "knw_gap", 1); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing earlier revision = %v", err)
	}
}

func TestKnowledgeRevisionGlobalAuthorizationAndProfilePeers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, project, _, _ := knowledgeFixture(t)
	for _, id := range []string{"usr_peer", "usr_loner"} {
		if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,?,'hash','{}',?)`, id, id, timestamp()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_peer','viewer')`, project.ID); err != nil {
		t.Fatal(err)
	}
	profile, err := s.ManageGlobalKnowledge(ctx, "user_profile", "usr_viewer", project.ID, "user", "usr_owner", "", 0, "viewer profile", false)
	if err != nil {
		t.Fatal(err)
	}
	shared, err := s.ManageGlobalKnowledge(ctx, "agent_shared_notes", "global", project.ID, "user", "usr_owner", "", 0, "shared", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.GlobalKnowledgeRevisions(ctx, "user_profile", "usr_viewer", "usr_viewer", profile.ID); err != nil {
		t.Fatalf("profile owner history: %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisions(ctx, "user_profile", "usr_viewer", "usr_owner", profile.ID); err != nil {
		t.Fatalf("admin profile history: %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisionAt(ctx, "user_profile", "usr_viewer", "usr_viewer", profile.ID, 1); err != nil {
		t.Fatalf("profile owner exact revision: %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisions(ctx, "user_profile", "usr_viewer", "usr_peer", profile.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("peer profile history = %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisionAt(ctx, "user_profile", "usr_viewer", "usr_peer", "knw_missing", 1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("peer missing profile revision = %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisions(ctx, "agent_shared_notes", "global", "usr_peer", shared.ID); err != nil {
		t.Fatalf("member shared history: %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisions(ctx, "agent_shared_notes", "global", "usr_loner", shared.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-member shared history = %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisionAt(ctx, "agent_shared_notes", "global", "usr_loner", "knw_missing", 1); !errors.Is(err, ErrForbidden) {
		t.Fatalf("non-member missing shared revision = %v", err)
	}
	if _, err := s.GlobalKnowledgeRevisions(ctx, "agent_shared_notes", "global", "usr_owner", "knw_missing"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing record history = %v", err)
	}
}

func TestKnowledgeRevisionCleanupWithRoomAndProjectDeletion(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, project, task, _ := knowledgeFixture(t)
	if _, err := s.SetProjectMemoryEnabled(ctx, project.ID, "usr_owner", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ManageKnowledge(ctx, "project", project.ID, "user", "usr_owner", "", 0, "kept fact", false); err != nil {
		t.Fatal(err)
	}
	note, err := s.ManageKnowledge(ctx, "task", task.ID, "user", "usr_owner", "", 0, "room note", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveRoom(ctx, task.ID); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM knowledge_revision WHERE scope='task' AND scope_id=?`, task.ID); got != 0 {
		t.Fatalf("task histories after room removal = %d, want 0", got)
	}
	if got := countRows(t, s, `SELECT COUNT(*) FROM knowledge_revision WHERE scope='project' AND scope_id=?`, project.ID); got != 1 {
		t.Fatalf("project histories after room removal = %d, want 1", got)
	}
	if _, err := s.KnowledgeRevisions(ctx, "task", task.ID, "user", "usr_owner", note.ID); !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, ErrForbidden) {
		t.Fatalf("removed task history = %v", err)
	}

	// DeleteProject removes project and task histories without touching global histories.
	s2, _ := testStore(t, Options{})
	seedWorld(t, s2)
	p := seedProject(t, s2, "hist")
	if _, err := s2.SetProjectMemoryEnabled(ctx, p.Project.ID, "usr_proj", true); err != nil {
		t.Fatal(err)
	}
	// The seeded project memory and task note are at rev 1; updating them writes rev 2 snapshots.
	if _, err := s2.ManageKnowledge(ctx, "project", p.Project.ID, "user", "usr_proj", "mem_hist", 1, "project history", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s2.ManageKnowledge(ctx, "task", p.Task.ID, "user", "usr_proj", "tn_hist", 1, "task history", false); err != nil {
		t.Fatal(err)
	}
	profile, err := s2.ManageGlobalKnowledge(ctx, "user_profile", "usr_proj", p.Project.ID, "user", "usr_proj", "", 0, "survives project deletion", false)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s2.ArchiveProject(ctx, p.Project.ID, "usr_proj"); err != nil {
		t.Fatal(err)
	}
	ackProjectStops(t, s2, p.Project.ID)
	if err := s2.DeleteProject(ctx, p.Project.ID, p.Project.Name, "usr_proj"); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, s2, `SELECT COUNT(*) FROM knowledge_revision WHERE (scope='project' AND scope_id=?) OR (scope='task' AND scope_id=?)`, p.Project.ID, p.Task.ID); got != 0 {
		t.Fatalf("histories after project deletion = %d, want 0", got)
	}
	if got := countRows(t, s2, `SELECT COUNT(*) FROM knowledge_revision WHERE scope='user_profile' AND scope_id='usr_proj' AND record_id=?`, profile.ID); got != 1 {
		t.Fatalf("global profile history after project deletion = %d, want 1", got)
	}
}

func TestV1ImporterRecordsSourceVersionSnapshotOnly(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	source, mapping := v1Fixture(t)
	s, _ := testStore(t, Options{})
	if _, err := s.db.Exec("INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_owner','owner','hash','{}',?)", timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportV1(ctx, source, mapping, false); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db.Query(`SELECT kr.scope,kr.scope_id,kr.record_id,kr.rev,kr.body,COALESCE(kr.approved_body,''),kr.active,kr.deleted,kr.source_message_id
		FROM knowledge_revision kr ORDER BY kr.scope,kr.rev,kr.body`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type row struct {
		scope, scopeID, id, body, approved string
		source                             sql.NullString
		rev                                int64
		active, deleted                    bool
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.scope, &r.scopeID, &r.id, &r.rev, &r.body, &r.approved, &r.active, &r.deleted, &r.source); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("imported history rows = %+v, want 3", got)
	}
	byBody := map[string]row{}
	for _, r := range got {
		byBody[r.body] = r
	}
	fact := byBody["fact"]
	if fact.scope != "project" || fact.rev != 2 || fact.approved != "" || !fact.active || fact.deleted || fact.source.String == "" {
		t.Fatalf("imported project snapshot = %+v", fact)
	}
	if count, err := s.KnowledgeRevisions(ctx, "project", fact.scopeID, "user", "usr_owner", fact.id); err != nil || count.Complete || len(count.Revisions) != 1 {
		t.Fatalf("imported rev 2 history = %+v, %v", count, err)
	}
	profile := byBody["preference"]
	if profile.scope != "user_profile" || profile.rev != 1 || profile.approved != "preference" || !profile.active || profile.deleted {
		t.Fatalf("imported profile snapshot = %+v", profile)
	}
	shared := byBody["shared"]
	if shared.scope != "agent_shared_notes" || shared.rev != 1 || shared.approved != "shared" || !shared.active || shared.deleted {
		t.Fatalf("imported shared snapshot = %+v", shared)
	}
}
