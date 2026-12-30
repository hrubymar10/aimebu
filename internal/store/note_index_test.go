package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Every handoff-note probe reads note by (message_id, wake_reason); without an index starting with message_id
// SQLite scans the whole note table once per candidate message. Migration 219 adds note_message for that shape.
// Each probe embeds the query text verbatim from its source file, and the test fails when the source no longer
// contains that literal, so a rewritten query cannot drift away from the plan check.
type noteProbe struct {
	name   string
	source string
	query  string
	args   []any
}

const (
	noteProbeExplicitReplies = `SELECT m.id,m.no,m.seq,COALESCE(m.outcome,''),
		EXISTS(SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff')
		FROM message m WHERE m.room_id=? AND m.author_kind='agent' AND m.author_id=? AND m.reply_to=? ORDER BY m.seq`
	noteProbeMentionOnly = `SELECT DISTINCT m.id,m.no,m.seq,m.targets_json,m.body,COALESCE(m.outcome,''),
		EXISTS(SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff')
		FROM message m
		JOIN outbox o ON o.id=m.source_out_id
		JOIN turn_note tn ON tn.turn_id=o.turn_id
		JOIN note n ON n.id=tn.note_id
		WHERE m.room_id=? AND m.author_kind='agent' AND m.author_id=? AND m.seq>? AND COALESCE(m.reply_to,'')=''
		AND n.message_id=? AND n.agent_id=? AND n.room_id=?
		AND NOT EXISTS (SELECT 1 FROM turn_note tn2
			JOIN note n2 ON n2.id=tn2.note_id
			JOIN message am2 ON am2.id=n2.message_id
			JOIN dispatcher_round dr2 ON dr2.assignment_message_id=am2.id
			WHERE tn2.turn_id=o.turn_id AND am2.id<>? AND am2.room_id=?)
		ORDER BY m.seq`
	noteProbeAdvancedAfter = `SELECT m.id,m.seq,m.room_id,COALESCE(m.reply_to,''),COALESCE(m.source_out_id,''),
			m.targets_json,m.body,COALESCE(m.outcome,''),
			EXISTS(SELECT 1 FROM note hn WHERE hn.message_id=m.id AND hn.wake_reason='handoff')
			FROM message m WHERE m.author_kind='agent' AND m.author_id=? AND m.seq>? ORDER BY m.seq LIMIT ?`
	noteProbeMessageHandoff = `SELECT EXISTS(SELECT 1 FROM note WHERE message_id=? AND wake_reason='handoff')`
	noteProbeIdleNote       = `SELECT COALESCE(m.outcome,''),m.no,o.turn_id,m.created_at,m.seq FROM message m
	CROSS JOIN outbox o ON o.id=m.source_out_id
	CROSS JOIN note n ON n.message_id=m.id AND n.wake_reason='handoff'
	WHERE m.author_kind='agent' AND m.author_id=? AND o.agent_id=? AND o.state='committed'
	ORDER BY m.created_at DESC,m.seq DESC LIMIT 1`
	noteProbeSilentTurn = `SELECT COALESCE((SELECT MAX(m.created_at) FROM message m
		WHERE m.author_kind='agent' AND m.author_id=? AND (m.outcome<>''
		OR EXISTS(SELECT 1 FROM note n WHERE n.message_id=m.id AND n.wake_reason='handoff'))),(SELECT created_at FROM agent WHERE id=?))`
)

func noteProbes() []noteProbe {
	return []noteProbe{
		{
			name:   "dispatcher_stall.go responderRoundReplies explicit replies",
			source: "dispatcher_stall.go",
			query:  noteProbeExplicitReplies,
			args:   []any{"room", "agent", "message"},
		},
		{
			name:   "dispatcher_stall.go responderRoundReplies mention-only replies",
			source: "dispatcher_stall.go",
			query:  noteProbeMentionOnly,
			args:   []any{"room", "agent", int64(1), "assignment", "agent", "room", "assignment", "room"},
		},
		{
			name:   "dispatcher_stall.go dispatcherAdvancedAfter candidate",
			source: "dispatcher_stall.go",
			query:  noteProbeAdvancedAfter,
			args:   []any{"dispatcher", int64(1), int64(10)},
		},
		{
			name:   "dispatcher_stall.go messageHasHandoffNote",
			source: "dispatcher_stall.go",
			query:  noteProbeMessageHandoff,
			args:   []any{"message"},
		},
		{
			name:   "idle_worker.go idleHandoffNoteSQL handoff-note arm",
			source: "idle_worker.go",
			query:  noteProbeIdleNote,
			args:   []any{"agent", "agent"},
		},
		{
			name:   "silent_turn.go last committed handoff",
			source: "silent_turn.go",
			query:  noteProbeSilentTurn,
			args:   []any{"agent", "agent"},
		},
	}
}

// A full table scan of note, under any alias SQLite prints for it (note, note AS hn, hn, n, n2).
var noteScanPattern = regexp.MustCompile(`(?i)^SCAN (?:note(?:\s+(?:AS\s+)?[a-z0-9_]+)?|hn|n|n2)(?:\s|$)`)

func checkNoteProbePlans(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, p := range noteProbes() {
		src, err := os.ReadFile(p.source)
		if err != nil {
			t.Fatalf("%s: read source for guard: %v", p.name, err)
		}
		if !strings.Contains(string(src), p.query) {
			t.Errorf("%s: embedded query is no longer in %s verbatim; update the probe copy", p.name, p.source)
			continue
		}
		rows, err := db.Query(`EXPLAIN QUERY PLAN `+p.query, p.args...)
		if err != nil {
			t.Errorf("%s: EXPLAIN QUERY PLAN: %v", p.name, err)
			continue
		}
		var plan []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatalf("%s: scan plan: %v", p.name, err)
			}
			plan = append(plan, detail)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			t.Errorf("%s: read plan: %v", p.name, err)
			continue
		}
		rows.Close()
		indexed := 0
		for _, detail := range plan {
			if noteScanPattern.MatchString(detail) && !strings.Contains(detail, " USING ") {
				t.Errorf("%s scans note: %q\nplan: %q", p.name, detail, plan)
			}
			if strings.HasPrefix(detail, "SEARCH ") && strings.Contains(detail, "INDEX note_message") {
				indexed++
			}
		}
		if indexed == 0 {
			t.Errorf("%s has no note_message search for the correlated handoff probe\nplan: %q", p.name, plan)
		}
	}
}

func TestNoteMessageIndexServesDispatcherNoteProbes(t *testing.T) {
	s, _ := testStore(t, Options{})
	checkNoteProbePlans(t, s.db)
}

var liveDataRootPath = regexp.MustCompile(`(?i)(?:^|/)\.aimebu[^/]*/server(?:/|$)`)

// TestNoteMessageIndexTimingOnCopy times migration 219 on a production-sized database copy. It is skipped unless
// AIMEBU_NOTE_INDEX_TIMING_DB names an absolute copy made with scripts/live-db-copy.sh; it never creates the copy
// and refuses any path under a live ~/.aimebu*/server/ tree.
//
//	scripts/live-db-copy.sh
//	AIMEBU_NOTE_INDEX_TIMING_DB=<printed copy path> go test -run TestNoteMessageIndexTimingOnCopy -v ./internal/store
//
// Delete the copy directory after the run.
func TestNoteMessageIndexTimingOnCopy(t *testing.T) {
	copyPath := os.Getenv("AIMEBU_NOTE_INDEX_TIMING_DB")
	if copyPath == "" {
		t.Skip("set AIMEBU_NOTE_INDEX_TIMING_DB to a copy made by scripts/live-db-copy.sh")
	}
	if !filepath.IsAbs(copyPath) {
		t.Fatalf("AIMEBU_NOTE_INDEX_TIMING_DB must be an absolute path, got %q", copyPath)
	}
	cleaned := filepath.Clean(copyPath)
	if liveDataRootPath.MatchString(filepath.ToSlash(cleaned)) {
		t.Fatalf("refusing %q: it is under a live data root (.aimebu*/server/); pass only a copy made by scripts/live-db-copy.sh", cleaned)
	}
	db, err := sql.Open("sqlite", sqliteDSN(cleaned))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	var current int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&current); err != nil {
		t.Fatalf("read schema version of copy %q: %v", cleaned, err)
	}
	const noteIndexVersion = 219
	latest := LatestSchemaVersion()
	if current > latest {
		t.Fatalf("copy %q is at schema version %d, newer than this tree supports (%d); make a fresh copy", cleaned, current, latest)
	}
	if current >= noteIndexVersion {
		t.Fatalf("copy %q is already at schema version %d; make a fresh copy before timing migration %d", cleaned, current, noteIndexVersion)
	}
	if current < 217 {
		preStart := time.Now()
		if err := migrateUpTo(ctx, db, 217); err != nil {
			t.Fatalf("bringing copy %q from schema %d to 217 before timing migration %d failed: %v", cleaned, current, noteIndexVersion, err)
		}
		var base int
		if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&base); err != nil {
			t.Fatal(err)
		}
		if base != 217 {
			t.Fatalf("copy %q is at schema version %d after migrateUpTo(217), want 217", cleaned, base)
		}
		t.Logf("copy %q started at schema %d; applied migrations through 217 untimed in %s", cleaned, current, time.Since(preStart))
		current = base
	}
	start := time.Now()
	err = migrateUpTo(ctx, db, noteIndexVersion)
	elapsed := time.Since(start)
	if err != nil {
		if strings.Contains(err.Error(), "newer than supported") {
			t.Fatalf("copy %q is newer than this tree supports: %v", cleaned, err)
		}
		t.Fatalf("migration %d on copy %q failed after %s: %v", noteIndexVersion, cleaned, elapsed, err)
	}
	var version int
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM schema_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != noteIndexVersion {
		t.Fatalf("copy %q schema version %d after migrateUpTo(%d), want %d", cleaned, version, noteIndexVersion, noteIndexVersion)
	}
	var indexCount int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='note_message'`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 1 {
		t.Fatalf("copy %q has no note_message index after migration %d", cleaned, noteIndexVersion)
	}
	t.Logf("migration %d on copy %q: %s (schema %d -> %d)", noteIndexVersion, cleaned, elapsed, current, noteIndexVersion)
	checkNoteProbePlans(t, db)
	if elapsed > time.Minute {
		t.Errorf("migration %d took %s on the copy, over the one-minute bound", noteIndexVersion, elapsed)
	}
}
