package store

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
)

// Migration 197 adds the column, defaulting every existing project to no pattern: nothing ships enabled.
func TestMigration197AddsTheProjectCommandGuardColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "from-195.sqlite")
	db := databaseAtVersion(t, path, 195)
	var present int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='command_guard_patterns'`).Scan(&present); err != nil || present != 0 {
		t.Fatalf("the column exists before migration 197: %d %v", present, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var def string
	var notNull int
	if err := s.db.QueryRow(`SELECT dflt_value,"notnull" FROM pragma_table_info('settings_project') WHERE name='command_guard_patterns'`).Scan(&def, &notNull); err != nil || def != "''" || notNull != 1 {
		t.Fatalf("migration 197 column: default %q notnull %d error %v", def, notNull, err)
	}
}

// The setting is the shared parser's text, refused on save when it is over the limit, and a refused save leaves what was stored alone.
func TestCommandGuardSettingValidatedOnSave(t *testing.T) {
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	const owner = "usr_guardowner"
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES (?,'guard-owner','hash','{}','now')`, owner); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, project.ID, owner); err != nil {
		t.Fatal(err)
	}
	set := func(text string) error {
		_, err := s.SetProjectRecoverySettings(ctx, project.ID, owner, ProjectSettingsUpdate{CommandGuardPatterns: &text})
		return err
	}
	if err := set("# the overnight hang\n*cargo test*\n"); err != nil {
		t.Fatalf("valid patterns refused: %v", err)
	}
	settings, err := s.GetProjectRecoverySettings(ctx, project.ID, owner)
	if err != nil || settings.CommandGuardPatterns != "# the overnight hang\n*cargo test*\n" {
		t.Fatalf("round trip: %q %v", settings.CommandGuardPatterns, err)
	}
	if err := set(strings.Repeat("x", commandguard.MaxSettingBytes+1)); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("an oversized setting answered %v, want ErrInvalidTransition", err)
	}
	settings, err = s.GetProjectRecoverySettings(ctx, project.ID, owner)
	if err != nil || settings.CommandGuardPatterns != "# the overnight hang\n*cargo test*\n" {
		t.Fatalf("the refused save changed the setting: %q %v", settings.CommandGuardPatterns, err)
	}
	// An empty list is the off switch, and it round-trips as one.
	if err := set(""); err != nil {
		t.Fatal(err)
	}
	if patterns, err := s.ProjectCommandGuardPatterns(ctx, project.ID); err != nil || len(patterns) != 0 {
		t.Fatalf("an emptied guard kept %q %v", patterns, err)
	}
}

// A normal turn carries its project's command guard to the supervisor, in the order the person wrote it and without the comments: the
// adapter has no project of its own to read the setting from.
func TestDispatchCarriesTheProjectCommandGuard(t *testing.T) {
	s, project, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_guard','owner','hash','{}','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_guard','owner')`, project.ID); err != nil {
		t.Fatal(err)
	}
	text := "# the overnight hang\n*cargo test*\n\n*cargo test*\ntimeout -k 10 300 *\n"
	if _, err := s.SetProjectRecoverySettings(ctx, project.ID, "usr_guard", ProjectSettingsUpdate{CommandGuardPatterns: &text}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_guard", Body: "run the tests"}); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, one.ID, "")
	if err != nil || !ready {
		t.Fatalf("dispatch ready=%t err=%v", ready, err)
	}
	if want := []string{"*cargo test*", "timeout -k 10 300 *"}; !reflect.DeepEqual(delivery.Agent.CommandGuardPatterns, want) {
		t.Fatalf("command guard = %q, want %q", delivery.Agent.CommandGuardPatterns, want)
	}
	// The setting is read through the same parser as the rest of the guard, so a row that a hand edit left unparseable contributes what it can.
	patterns, err := s.ProjectCommandGuardPatterns(ctx, project.ID)
	if err != nil || !reflect.DeepEqual(patterns, []string{"*cargo test*", "timeout -k 10 300 *"}) {
		t.Fatalf("project patterns = %q %v", patterns, err)
	}
}

// A correction turn never carries the guard: its harness denies bash altogether, so a generated guard there would only be a second rule that
// could disagree with the first (internal/commandguard).
func TestCorrectionDispatchCarriesNoCommandGuard(t *testing.T) {
	s, f := answerFixture(t, true)
	ctx := context.Background()
	text := "*cargo test*\n"
	if _, err := s.SetProjectRecoverySettings(ctx, f.project.ID, "usr_answers", ProjectSettingsUpdate{CommandGuardPatterns: &text}); err != nil {
		t.Fatal(err)
	}
	first, err := applyCandidate(t, s, f.turn, f.agent.ID, 0, `{"messages":[`)
	if err != nil || first.Result != "correction_requested" {
		t.Fatalf("correction request: %+v %v", first, err)
	}
	if err := s.RecordProcess(ctx, f.turn.ID, f.agent.ID, 0, 0, true, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CorrectionTurn(ctx, f.turn.ID); err != nil {
		t.Fatal(err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || delivery.Mode != "correction" {
		t.Fatalf("correction dispatch: ready=%t mode=%q err=%v", ready, delivery.Mode, err)
	}
	if len(delivery.Agent.CommandGuardPatterns) != 0 {
		t.Fatalf("a correction turn carried the command guard: %q", delivery.Agent.CommandGuardPatterns)
	}
	if _, err := commandguard.ParseSetting(text); err != nil {
		t.Fatal(err)
	}
}

// A comma pattern that reached the table anyway (a row an older build saved, or a hand edit) must not switch the whole guard off:
// the read skips the line the dialect refuses, names it in the log without the pattern text, and keeps the other patterns. The
// save path still refuses the whole text (the 400 tells the person which line to fix), so only the read needs the lenient parse.
func TestCommandGuardPatternsSkipAnUnsavableLine(t *testing.T) {
	s, project, _, _, _ := wakeFixture(t)
	ctx := context.Background()
	const text = "*cargo test*\n# a comment, whose comma is no pattern\ndeploy --flag,a\nrm -rf /tmp/build\n"
	if _, err := s.db.Exec(`UPDATE settings_project SET command_guard_patterns=? WHERE project_id=?`, text, project.ID); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	flags := log.Flags()
	out := log.Writer()
	log.SetOutput(&logs)
	log.SetFlags(0)
	defer func() { log.SetOutput(out); log.SetFlags(flags) }()
	patterns, err := s.ProjectCommandGuardPatterns(ctx, project.ID)
	if err != nil {
		t.Fatalf("a stored comma line refused the whole read: %v", err)
	}
	if want := []string{"*cargo test*", "rm -rf /tmp/build"}; !reflect.DeepEqual(patterns, want) {
		t.Fatalf("patterns = %q, want %q with the bad line skipped", patterns, want)
	}
	if !strings.Contains(logs.String(), "line 3") {
		t.Fatalf("the log does not name the skipped line: %q", logs.String())
	}
	if strings.Contains(logs.String(), "deploy") {
		t.Fatalf("the log carries pattern text the other guard logs do not: %q", logs.String())
	}
}
