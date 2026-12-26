package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

func TestProviderLimitKnownFailureGatesWithoutRecovery(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	future := time.Now().Add(24 * time.Hour).UTC().Truncate(time.Second)
	info := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf(`{"type":"turn.failed","message":"usage limit reached; resets at %s"}`, future.Format(time.RFC3339))}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	var outcome, settle, noteState string
	var blocked bool
	if err := s.db.QueryRow(`SELECT outcome,settle FROM turn WHERE id=?`, f.turn.ID).Scan(&outcome, &settle); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if outcome != "failed" || settle != "settled" || noteState != "queued" || blocked {
		t.Fatalf("turn=%s/%s note=%s recovery=%t", outcome, settle, noteState, blocked)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" || items[0].ProviderLimitResetAt != future.Format("2006-01-02T15:04:05.000000000Z") ||
		!strings.Contains(items[0].Question, "; it continues on its own when it lifts.") || strings.Contains(items[0].Question, "by hand") {
		t.Fatalf("inbox=%+v error=%v", items, err)
	}
	flags, err := s.AgentHealth(ctx, f.agent.ID, time.Now(), 10*time.Minute)
	if err != nil || len(flags) != 1 || flags[0].Code != "out_of_quota" || flags[0].ResetAt != future.Format("2006-01-02T15:04:05.000000000Z") {
		t.Fatalf("flags=%+v error=%v", flags, err)
	}
	_, err = s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: owner, Body: "new request"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("quota dispatch ready=%t error=%v", ready, err)
	}
	if _, err := s.db.Exec(`UPDATE provider_limit SET reset_at=? WHERE agent_id=?`, time.Now().Add(-time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z"), f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceProviderLimits(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("resolved inbox=%+v error=%v", items, err)
	}
	if delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || !ready || len(delivery.Notes) != 2 || delivery.Notes[0].RetryNotice != "" {
		t.Fatalf("reset dispatch=%+v ready=%t error=%v", delivery, ready, err)
	}
}

func TestProviderLimitAutomaticRetryStopsAfterQuickRepeat(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	limit := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf(`{"type":"turn.failed","message":"usage limit reached; resets at %s"}`, reset.Format(time.RFC3339))}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limit); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("held dispatch ready=%t error=%v", ready, err)
	}
	if n, err := s.ClearToolProviderLimits(ctx, f.agent.MachineID, "codex"); err != nil || n != 1 {
		t.Fatalf("switch cleared=%d error=%v", n, err)
	}
	retry, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || len(retry.Notes) != 1 || retry.Notes[0].NoteID != f.note.ID {
		t.Fatalf("automatic retry=%+v ready=%t error=%v", retry, ready, err)
	}
	if err := s.RecordProcessInfo(ctx, retry.TurnID, f.agent.ID, 0, limit); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "recovery" || !strings.Contains(items[0].Question, "automatic retry failed again within 3 min") {
		t.Fatalf("repeated limit inbox=%+v error=%v", items, err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("third dispatch ready=%t error=%v", ready, err)
	}
}

func TestProviderLimitSuccessfulRetryAllowsLaterUnknownWindow(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	limit := adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit"}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, limit); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearToolProviderLimits(ctx, f.agent.MachineID, "codex"); err != nil || n != 1 {
		t.Fatalf("release=%d error=%v", n, err)
	}
	retry, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || len(retry.Notes) != 1 {
		t.Fatalf("retry=%+v ready=%t error=%v", retry, ready, err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: retry.TurnID, AgentID: f.agent.ID, MachineID: f.agent.MachineID,
		Generation: 0, DesiredRev: 0, NoteIDs: []string{f.note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, retry.TurnID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	answer, err := applyCandidate(t, s, Turn{ID: retry.TurnID, Generation: 0, Mode: "normal"}, f.agent.ID, 0,
		`{"messages":[{"room":"`+f.room.ID+`","body":"done"}]}`)
	if err != nil || answer.Result != "committed" {
		t.Fatalf("answer=%+v error=%v", answer, err)
	}
	if err := s.RecordProcessInfo(ctx, retry.TurnID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 0, TerminalEvent: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: f.room.ID, AuthorKind: "user", AuthorID: owner, Body: "new request"}); err != nil {
		t.Fatal(err)
	}
	later, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready {
		t.Fatalf("later=%+v ready=%t error=%v", later, ready, err)
	}
	if err := s.RecordProcessInfo(ctx, later.TurnID, f.agent.ID, 0, limit); err != nil {
		t.Fatal(err)
	}
	var blocked bool
	if err := s.db.QueryRow(`SELECT recovery_block FROM agent WHERE id=?`, f.agent.ID).Scan(&blocked); err != nil {
		t.Fatal(err)
	}
	if blocked {
		t.Fatal("an unrelated later limit must hold without recovery")
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
		t.Fatalf("items=%+v error=%v", items, err)
	}
}

func TestProviderLimitGroupsAccountNoticeAndRetriesFIFO(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	peer, err := s.CreateAgent(ctx, Agent{Slug: "peerlimit", ProjectID: f.project.ID, RoleID: f.agent.RoleID,
		Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: f.agent.MachineID,
		CheckoutID: f.agent.CheckoutID, KeyHash: "peer-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", peer.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_peerlimit',?,0,'fresh_with_history',?)`, peer.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	peerNote, err := s.InsertNote(ctx, Note{AgentID: peer.ID, MessageID: f.message.ID, RoomID: f.room.ID, WakeReason: "human_message"})
	if err != nil {
		t.Fatal(err)
	}
	peerTurn, err := s.RecordTurn(ctx, Turn{AgentID: peer.ID, SessionID: "ses_peerlimit", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, peerTurn.ID, peerNote.ID); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	limit := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf(`{"type":"turn.failed","message":"usage limit reached; resets at %s"}`, reset.Format(time.RFC3339))}
	for _, target := range []struct{ turn, agent string }{{f.turn.ID, f.agent.ID}, {peerTurn.ID, peer.ID}} {
		if err := s.RecordProcessInfo(ctx, target.turn, target.agent, 0, limit); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" || !strings.Contains(items[0].Question, "2 agents paused by the provider limit; they continue on their own when it lifts.") {
		t.Fatalf("grouped notice=%+v error=%v", items, err)
	}
	if _, err := s.db.Exec(`UPDATE note SET created_at=? WHERE id=?`, time.Now().Add(-time.Hour).UTC().Format(timestampLayout), peerNote.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := s.ClearToolProviderLimits(ctx, f.agent.MachineID, "codex"); err != nil || n != 2 {
		t.Fatalf("switch cleared=%d error=%v", n, err)
	}
	ids, err := s.QueuedAgentIDs(ctx)
	if err != nil || len(ids) != 2 || ids[0] != peer.ID || ids[1] != f.agent.ID {
		t.Fatalf("retry order=%v error=%v", ids, err)
	}
	items, err = s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("resolved notice=%+v error=%v", items, err)
	}
}

// One card per account (a machine's agents of a tool on one login), whatever
// reset time each paused agent met: every agent's own cool-down used to open
// its own card, because the notice was keyed by the exact reset time.
func TestProviderLimitNoticeGroupsAccountCardsAcrossResetTimes(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	peer, err := s.CreateAgent(ctx, Agent{Slug: "peerlimit", ProjectID: f.project.ID, RoleID: f.agent.RoleID,
		Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: f.agent.MachineID,
		CheckoutID: f.agent.CheckoutID, KeyHash: "peer-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", peer.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_peerlimit',?,0,'fresh_with_history',?)`, peer.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	peerNote, err := s.InsertNote(ctx, Note{AgentID: peer.ID, MessageID: f.message.ID, RoomID: f.room.ID, WakeReason: "human_message"})
	if err != nil {
		t.Fatal(err)
	}
	peerTurn, err := s.RecordTurn(ctx, Turn{AgentID: peer.ID, SessionID: "ses_peerlimit", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, peerTurn.ID, peerNote.ID); err != nil {
		t.Fatal(err)
	}
	earlier := time.Now().Add(30 * time.Minute).UTC().Truncate(time.Second)
	later := time.Now().Add(45 * time.Minute).UTC().Truncate(time.Second)
	for _, limit := range []struct {
		turn, agent string
		reset       time.Time
	}{
		{f.turn.ID, f.agent.ID, earlier},
		{peerTurn.ID, peer.ID, later},
	} {
		info := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf(`{"type":"turn.failed","message":"usage limit reached; resets at %s"}`, limit.reset.Format(time.RFC3339))}
		if err := s.RecordProcessInfo(ctx, limit.turn, limit.agent, 0, info); err != nil {
			t.Fatal(err)
		}
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
		t.Fatalf("one card per account, not per reset time: %+v error=%v", items, err)
	}
	card := items[0].ID
	if question := items[0].Question; !strings.Contains(question, "2 agents paused by the provider limit") ||
		items[0].ProviderLimitAgents != 2 || items[0].ProviderLimitAccount != "codex" ||
		items[0].ProviderLimitResetAt != later.Format(timestampLayout) ||
		strings.Contains(question, "by hand") {
		t.Fatalf("the card shows the account, the count and the latest reset in the payload, not each reset: %q %+v", question, items[0])
	}
	third, err := s.CreateAgent(ctx, Agent{Slug: "thirdlimit", ProjectID: f.project.ID, RoleID: f.agent.RoleID,
		Tool: "codex", Variant: "native", Model: "test", Provider: "test", MachineID: f.agent.MachineID,
		CheckoutID: f.agent.CheckoutID, KeyHash: "third-key", CreatedBy: owner})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", third.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_thirdlimit',?,0,'fresh_with_history',?)`, third.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	thirdNote, err := s.InsertNote(ctx, Note{AgentID: third.ID, MessageID: f.message.ID, RoomID: f.room.ID, WakeReason: "human_message"})
	if err != nil {
		t.Fatal(err)
	}
	thirdTurn, err := s.RecordTurn(ctx, Turn{AgentID: third.ID, SessionID: "ses_thirdlimit", Generation: 0, RoomID: f.room.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, thirdTurn.ID, thirdNote.ID); err != nil {
		t.Fatal(err)
	}
	thirdReset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	info := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf(`{"type":"turn.failed","message":"usage limit reached; resets at %s"}`, thirdReset.Format(time.RFC3339))}
	if err := s.RecordProcessInfo(ctx, thirdTurn.ID, third.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	items, err = s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].ID != card || !strings.Contains(items[0].Question, "3 agents paused by the provider limit; they continue on their own when it lifts.") ||
		items[0].ProviderLimitResetAt != thirdReset.Format(timestampLayout) {
		t.Fatalf("the card updates in place as agents join: %+v error=%v", items, err)
	}
	if n, err := s.ClearToolProviderLimits(ctx, f.agent.MachineID, "codex"); err != nil || n != 3 {
		t.Fatalf("switch cleared=%d error=%v", n, err)
	}
	items, err = s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("the card resolves when the last agent is released: %+v error=%v", items, err)
	}
}

// A card an older schema left open (one per exact reset time) folds into the
// account card on the next sync, instead of staying open forever.
func TestProviderLimitNoticeFoldsLegacyResetTimeCards(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_legacylimit',?,?,?,?,'system','provider_limit','usage_info',?)`, f.project.ID, f.room.ID, f.turn.ID, f.agent.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO provider_limit_notice(machine_id,tool,login,window_key,inbox_item_id) VALUES (?,?,?,?,?)`,
		f.agent.MachineID, "codex", "", "2026-12-13T18:11:50.013933000Z", "inb_legacylimit"); err != nil {
		t.Fatal(err)
	}
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	info := adapter.ExitInfo{ExitCode: 1, ErrorEvent: fmt.Sprintf(`{"type":"turn.failed","message":"usage limit reached; resets at %s"}`, reset.Format(time.RFC3339))}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, info); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].ID != "inb_legacylimit" {
		t.Fatalf("the legacy card is adopted as the account card, not left open beside a new one: %+v error=%v", items, err)
	}
	if !strings.Contains(items[0].Question, "1 agent paused by the provider limit; it continues on its own when it lifts.") || strings.Contains(items[0].Question, "by hand") {
		t.Fatalf("the adopted card is reworded: %q", items[0].Question)
	}
	var legacyState string
	if err := s.db.QueryRow(`SELECT state FROM inbox_item WHERE id='inb_legacylimit'`).Scan(&legacyState); err != nil || legacyState != "open" {
		t.Fatalf("the adopted legacy card stays open as the account card: state=%q error=%v", legacyState, err)
	}
}

func TestProviderLimitWaitsForFreshHeadroom(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	s.SetProviderLimitHeadroom(func(_, _, _, _ string) bool { return false })
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit; resets in 1 minute"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE provider_limit SET reset_at=? WHERE agent_id=?`, time.Now().Add(-time.Minute).UTC().Format(timestampLayout), f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdvanceProviderLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || ready {
		t.Fatalf("stale snapshot dispatch ready=%t error=%v", ready, err)
	}
	s.SetProviderLimitHeadroom(func(_, _, _, _ string) bool { return true })
	if err := s.AdvanceProviderLimits(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ready, err := s.PrepareDispatch(ctx, f.agent.ID, ""); err != nil || !ready {
		t.Fatalf("fresh snapshot dispatch ready=%t error=%v", ready, err)
	}
}

func TestMigration170AddsDurableLimitRetryAndNoticeKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "from-169.sqlite")
	db := databaseAtVersion(t, path, 169)
	before := reportMigrationTableCounts(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	after := reportMigrationTableCounts(t, s.db)
	// Opening applies every migration after 169: 170 here, plus every later
	// version the tree carries.
	appliedAbove := 0
	for _, migration := range migrations {
		if migration.version > 169 {
			appliedAbove++
		}
	}
	for table, count := range before {
		want := count
		if table == "schema_version" {
			want += appliedAbove
		}
		if after[table] != want {
			t.Errorf("%s rows changed: %d to %d, want %d", table, count, after[table], want)
		}
	}
	for table, count := range after {
		if _, existed := before[table]; !existed && table != "provider_limit_auto_retry" && table != "provider_limit_notice" && table != "agent_context_compact" && table != "machine_disk_volume" && table != "machine_disk_notice" && table != "machine_disk_threshold" && table != "dispatcher_round" && table != "knowledge_revision" && table != "command_cancel" && table != "compaction_setting" {
			t.Errorf("unexpected new table %s with %d rows", table, count)
		}
	}
	if after["compaction_setting"] != 1 {
		t.Errorf("compaction default rows = %d, want 1", after["compaction_setting"])
	}
	for _, table := range []string{"provider_limit_auto_retry", "provider_limit_notice"} {
		if after[table] != 0 {
			t.Errorf("new table %s has %d rows", table, after[table])
		}
		var found string
		if err := s.db.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&found); err != nil || found != table {
			t.Fatalf("migration 170 table %s=%q error=%v", table, found, err)
		}
	}
}

func TestProviderLimitAbandonAbortsQueuedNotesAndLiftsHold(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0,
		adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit"}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
		t.Fatalf("items=%+v error=%v", items, err)
	}
	decision, reused, err := s.DecideProviderLimit(ctx, items[0].ID, owner, "abandon-key", "abandon", int(items[0].Rev))
	if err != nil || reused || decision.Choice != "abandon" {
		t.Fatalf("decision=%+v reused=%t error=%v", decision, reused, err)
	}
	var noteState string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if noteState != "aborted" {
		t.Fatalf("note state=%s, want aborted", noteState)
	}
	var held int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if held != 0 {
		t.Fatalf("provider limit remains: %d", held)
	}
	items, err = s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("resolved inbox=%+v error=%v", items, err)
	}
}

func TestProviderLimitUnknownResetClearsOnReactivate(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit"}); err != nil {
		t.Fatal(err)
	}
	// No reset time in the payload: the text still says the wait ends on its
	// own, on headroom rather than at a time (singular: one agent).
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || !strings.Contains(items[0].Question, "; it continues on its own once fresh usage shows headroom.") ||
		strings.Contains(items[0].Question, "by hand") || items[0].ProviderLimitResetAt != "" {
		t.Fatalf("unknown-window wording=%q error=%v", items[0].Question, err)
	}
	flags, err := s.AgentHealth(ctx, f.agent.ID, time.Now(), 10*time.Minute)
	if err != nil || len(flags) != 1 || flags[0].Code != "out_of_quota" || flags[0].ResetAt != "" {
		t.Fatalf("flags=%+v error=%v", flags, err)
	}
	if err := s.Tx(ctx, func(tx *Tx) error { _, err := tx.SetAgentDesired(f.agent.ID, "usr_recovery", "active", 0); return err }); err != nil {
		t.Fatal(err)
	}
	flags, err = s.AgentHealth(ctx, f.agent.ID, time.Now(), 10*time.Minute)
	if err != nil || len(flags) != 0 {
		t.Fatalf("cleared flags=%+v error=%v", flags, err)
	}
}

func TestProviderLimitRetryNowPreservesActionCaution(t *testing.T) {
	t.Parallel()
	s, f, owner := recoveryFixture(t, false)
	ctx := context.Background()
	if err := s.RecordTurnEvent(ctx, f.turn.ID, f.agent.ID, "tool-started", "activity", "item.started", []byte(`{"type":"activity"}`)); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, ErrorEvent: `{"type":"turn.failed","message":"usage limit reached"}`}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, owner)
	if err != nil || len(items) != 1 || len(items[0].Options) != 2 || items[0].Options[0] != "Retry now" || items[0].Options[1] != "Abandon" {
		t.Fatalf("retry item=%+v error=%v", items, err)
	}
	decision, reused, err := s.DecideProviderLimit(ctx, items[0].ID, owner, "retry-key", "retry", int(items[0].Rev))
	if err != nil || reused || decision.Choice != "retry" {
		t.Fatalf("decision=%+v reused=%t error=%v", decision, reused, err)
	}
	if replay, reused, err := s.DecideProviderLimit(ctx, items[0].ID, owner, "retry-key", "retry", int(items[0].Rev)); err != nil || !reused || replay.ItemID != decision.ItemID {
		t.Fatalf("decision replay=%+v reused=%t error=%v", replay, reused, err)
	}
	delivery, ready, err := s.PrepareDispatch(ctx, f.agent.ID, "")
	if err != nil || !ready || len(delivery.Notes) != 1 || !strings.Contains(delivery.Notes[0].RetryNotice, "Check the state before acting") {
		t.Fatalf("cautious retry=%+v ready=%t error=%v", delivery, ready, err)
	}
}

func TestProviderLimitRequiresProviderSpecificProcessEvidence(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		tool, stderr, event string
		limited             bool
	}{
		{"codex", "usage limit reached; resets in 3 hours", "", true},
		{"claude", "limit reached; reset_at: 2026-10-15T12:00:00Z", "", true},
		{"fake", "usage limit reached", "", false},
		{"codex", "rate limit from a tool", "", false},
		{"claude", "rate limit reached; retry soon", "", false},
		{"claude", "usage quota exceeded", "", false},
		{"pi", "", "Pi provider error: 429 you have reached your weekly usage limit; try again in 3 hours", true},
		{"pi", "", "Pi provider error: 429 rate limit exceeded, please slow down", false},
		{"pi", "", "Pi provider error: 503 service unavailable", false},
		{"pi", "usage limit reached", "", false},
		{"opencode", "", "OpenCode error: APIError (HTTP 429): you have reached your weekly usage limit; try again in 3 hours", true},
		{"opencode", "", "OpenCode error: APIError (HTTP 429): rate limit reached, slow down", false},
		{"opencode", "", "OpenCode error: UnknownError: Unexpected server error", false},
		{"opencode", "usage limit reached", "", false},
		{"vibe", "", "Vibe error: API error from mistral (HTTP 429): you have reached your weekly usage limit; try again in 3 hours", true},
		{"vibe", "", "Vibe error: API error from mistral (HTTP 429): rate limit reached, slow down", false},
		{"vibe", "", "Vibe stopped the turn: <vibe_stop_event>Turn limit of 2 reached</vibe_stop_event>", false},
		{"vibe", "usage limit reached", "", false},
	} {
		_, limited := providerLimitEvidence(test.tool, test.stderr, test.event, now)
		if limited != test.limited {
			t.Fatalf("tool=%s stderr=%q event=%q limited=%t", test.tool, test.stderr, test.event, limited)
		}
	}
	reset, limited := providerLimitEvidence("pi", "", "Pi provider error: usage limit reached, try again in 3 hours", now)
	if !limited || reset != "2026-10-14T15:00:00.000000000Z" {
		t.Fatalf("pi reset=%q limited=%t", reset, limited)
	}
}

func TestProviderLimitParsesClockResetFromHarnessError(t *testing.T) {
	now := time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC)
	for _, tool := range []string{"claude", "codex"} {
		reset, limited := providerLimitEvidence(tool, `api_error: usage_limit_reached: You've hit your 5-hour limit, resets 3pm (UTC)`, "", now)
		if !limited || reset != "2026-12-05T15:00:00.000000000Z" {
			t.Fatalf("tool=%s limited=%t reset=%q", tool, limited, reset)
		}
	}
}

func TestProviderLimitBoundsRelativeResetDelay(t *testing.T) {
	now := time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		message, reset string
	}{
		{"usage limit reached; resets in 24 hours", "2026-12-05T16:00:00.000000000Z"},
		{"usage limit reached; resets in 25 hours", ""},
		{"usage limit reached; retry in 1441 minutes", ""},
		{"usage limit reached; resets in 1440 hours", ""},
	} {
		reset, limited := providerLimitEvidence("codex", test.message, "", now)
		if !limited || reset != test.reset {
			t.Fatalf("message=%q limited=%t reset=%q want %q", test.message, limited, reset, test.reset)
		}
	}
}

func TestProviderLimitDoesNotGuessMonthlyClockReset(t *testing.T) {
	now := time.Date(2026, 12, 4, 16, 0, 0, 0, time.UTC)
	for _, tool := range []string{"claude", "codex"} {
		reset, limited := providerLimitEvidence(tool, `usage_limit_reached: You've hit your monthly limit, resets 3pm (UTC)`, "", now)
		if !limited || reset != "" {
			t.Fatalf("tool=%s limited=%t reset=%q", tool, limited, reset)
		}
	}
}

func TestAgentHealthStuckAndExistingInboxFlags(t *testing.T) {
	t.Parallel()
	s, f := answerFixture(t, false)
	ctx := context.Background()
	if _, err := s.db.Exec(`UPDATE turn SET exec='running',started_at=? WHERE id=?`, time.Now().Add(-11*time.Minute).UTC().Format("2006-01-02T15:04:05.000000000Z"), f.turn.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_health_recovery',?,?,?,?,? ,?,'recovery',?)`, f.project.ID, f.room.ID, f.turn.ID, f.agent.ID, "agent", f.agent.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO inbox_item(id,project_id,room_id,turn_id,agent_id,requester_kind,requester_id,kind,created_at)
		VALUES ('inb_health_held',?,?,?,?,? ,?,'delivery_failed',?)`, f.project.ID, f.room.ID, f.turn.ID, f.agent.ID, "agent", f.agent.ID, timestamp()); err != nil {
		t.Fatal(err)
	}
	flags, err := s.AgentHealth(ctx, f.agent.ID, time.Now(), 10*time.Minute)
	if err != nil || len(flags) != 3 || flags[0].Code != "stuck" || flags[1].Code != "held_answer" || flags[2].Code != "recovery_waiting" {
		t.Fatalf("flags=%+v error=%v", flags, err)
	}
	if _, err := s.db.Exec(`INSERT INTO event(seq,kind,project_id,room_id,agent_id,turn_id,payload_json,created_at)
		VALUES (99999,'supervisor_activity',?,?,?,?,?,?)`, f.project.ID, f.room.ID, f.agent.ID, f.turn.ID, `{}`, timestamp()); err != nil {
		t.Fatal(err)
	}
	flags, err = s.AgentHealth(ctx, f.agent.ID, time.Now(), 10*time.Minute)
	if err != nil || len(flags) != 2 || flags[0].Code == "stuck" {
		t.Fatalf("fresh activity flags=%+v error=%v", flags, err)
	}
}

// A usage limit from every tool that routes into the provider-limit path must
// be recordable: the table once admitted only claude and codex, so a Pi limit
// failed RecordProcessInfo with a CHECK violation and the exit was lost.
func TestProviderLimitIsRecordedForEveryToolWithLimitWording(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ tool, event string }{
		{"claude", `{"type":"result","is_error":true,"result":"limit reached; resets in 3 hours"}`},
		{"codex", `{"type":"turn.failed","message":"usage limit reached; resets in 3 hours"}`},
		{"pi", "Pi provider error: 429 you have reached your weekly usage limit; resets in 3 hours"},
		{"opencode", "OpenCode error: APIError (HTTP 429): you have reached your weekly usage limit; resets in 3 hours"},
	} {
		tc := tc
		t.Run(tc.tool, func(t *testing.T) {
			t.Parallel()
			s, f, owner := recoveryFixture(t, false)
			ctx := context.Background()
			if _, err := s.db.Exec(`UPDATE agent SET tool=? WHERE id=?`, tc.tool, f.agent.ID); err != nil {
				t.Fatal(err)
			}
			if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, ErrorEvent: tc.event}); err != nil {
				t.Fatalf("%s: a provider limit must be recorded, not rejected: %v", tc.tool, err)
			}
			var recorded string
			if err := s.db.QueryRow(`SELECT tool FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&recorded); err != nil || recorded != tc.tool {
				t.Fatalf("%s: provider_limit row %q: %v", tc.tool, recorded, err)
			}
			if items, err := s.InboxForUser(ctx, owner); err != nil || len(items) != 1 || items[0].Kind != "usage_info" {
				t.Fatalf("%s: expected the informational limit item and no recovery: %+v %v", tc.tool, items, err)
			}
		})
	}
}

func TestMigrationFortySixKeepsExistingProviderLimits(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	if err := s.RecordProcessInfo(context.Background(), f.turn.ID, f.agent.ID, 0, adapter.ExitInfo{ExitCode: 1, ErrorEvent: `{"type":"turn.failed","message":"usage limit reached; resets in 3 hours"}`}); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("limit row: %d %v", rows, err)
	}
	if _, err := s.db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES (?,?,?,'opencode')
		ON CONFLICT(agent_id) DO UPDATE SET tool=excluded.tool`, f.agent.ID, f.turn.ID, timestamp()); err != nil {
		t.Fatalf("opencode must be an accepted limit tool: %v", err)
	}
	if _, err := s.db.Exec(`UPDATE provider_limit SET tool='fake' WHERE agent_id=?`, f.agent.ID); err == nil {
		t.Fatal("an unknown tool must still be rejected")
	}
}

// Unlike the test above, this one starts from a real version 45 table, so it
// fails if the table rebuild loses or mangles a row.
func TestMigrationFortySixRebuildKeepsRowsAndWidensTool(t *testing.T) {
	t.Parallel()
	db, err := sql.Open("sqlite", sqliteDSN(filepath.Join(t.TempDir(), "from-45.sqlite")))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`CREATE TABLE schema_version(version INTEGER PRIMARY KEY,applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations[:45] {
		if _, err := db.Exec(migration.sql); err != nil {
			t.Fatalf("migration %d: %v", migration.version, err)
		}
	}
	// The rows reference an agent and turn that this bare schema does not
	// need; foreign keys stay off so the test pins only the table rebuild.
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES ('agt_old','turn_old','2026-10-16T00:00:00Z','2026-10-17T00:00:00Z','codex')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES ('agt_pi','turn_pi','2026-10-16T00:00:00Z','pi')`); err == nil {
		t.Fatal("before migration 46 a Pi limit should be rejected")
	}
	if _, err := db.Exec(migrations[45].sql); err != nil {
		t.Fatalf("migration 46: %v", err)
	}
	var tool, reset string
	if err := db.QueryRow(`SELECT tool,reset_at FROM provider_limit WHERE agent_id='agt_old'`).Scan(&tool, &reset); err != nil || tool != "codex" || reset != "2026-10-17T00:00:00Z" {
		t.Fatalf("existing limit lost: tool=%q reset=%q err=%v", tool, reset, err)
	}
	for _, name := range []string{"pi", "opencode", "claude"} {
		if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES (?, 'turn', 'now', ?)`, "agt_"+name, name); err != nil {
			t.Fatalf("tool %s after migration: %v", name, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES ('agt_bad','turn','now','fake')`); err == nil {
		t.Fatal("an unknown tool must still be rejected")
	}
}

// Migration 83 lets a usage-limit hold be recorded for a Vibe agent, and keeps the holds that exist.
func TestMigrationEightyThreeAddsVibeToTheProviderLimitTools(t *testing.T) {
	t.Parallel()
	db := databaseAtVersion(t, filepath.Join(t.TempDir(), "from-82.sqlite"), 82)
	defer db.Close()
	db.SetMaxOpenConns(1)                                         // one connection, so the pragma below holds for every statement
	if _, err := db.Exec(`PRAGMA foreign_keys=OFF`); err != nil { // the rows name an agent and a turn that do not exist
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES ('agt_old','turn_old','2026-10-16T00:00:00Z','2026-10-17T00:00:00Z','opencode')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES ('agt_vibe','turn_vibe','2026-10-16T00:00:00Z','vibe')`); err == nil {
		t.Fatal("before migration 83 a Vibe limit should be rejected")
	}
	if err := migrateUpTo(context.Background(), db, 0); err != nil {
		t.Fatal(err)
	}
	var tool, reset string
	if err := db.QueryRow(`SELECT tool,reset_at FROM provider_limit WHERE agent_id='agt_old'`).Scan(&tool, &reset); err != nil || tool != "opencode" || reset != "2026-10-17T00:00:00Z" {
		t.Fatalf("existing limit lost: tool=%q reset=%q err=%v", tool, reset, err)
	}
	for _, name := range []string{"vibe", "pi", "claude"} {
		if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES (?, 'turn', 'now', ?)`, "agt_"+name, name); err != nil {
			t.Fatalf("tool %s after migration: %v", name, err)
		}
	}
	if _, err := db.Exec(`INSERT INTO provider_limit(agent_id,turn_id,detected_at,tool) VALUES ('agt_bad','turn','now','fake')`); err == nil {
		t.Fatal("an unknown tool must still be rejected")
	}
}

// The agents at a provider limit now are listed for their machine (a cache ping would only meet the limit): one with a reset time in the future, or
// none yet, is; one whose reset has passed, and one on another machine, are not.
func TestProviderLimitedAgentsListsOnlyLimitsInForce(t *testing.T) {
	t.Parallel()
	s, f, _ := recoveryFixture(t, false)
	ctx := context.Background()
	var machine string
	if err := s.db.QueryRow(`SELECT machine_id FROM agent WHERE id=?`, f.agent.ID).Scan(&machine); err != nil {
		t.Fatal(err)
	}
	var tool string
	if err := s.db.QueryRow(`SELECT tool FROM agent WHERE id=?`, f.agent.ID).Scan(&tool); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ProviderLimitedAgents(ctx, machine); err != nil || len(got) != 0 {
		t.Fatalf("no limit: %v %v", got, err)
	}
	stamp := func(d time.Duration) string { return time.Now().Add(d).UTC().Format("2006-01-02T15:04:05.000000000Z") }
	insert := func(reset any) {
		t.Helper()
		if _, err := s.db.Exec(`INSERT OR REPLACE INTO provider_limit(agent_id,turn_id,detected_at,reset_at,tool) VALUES (?,?,?,?,?)`, f.agent.ID, f.turn.ID, stamp(-time.Hour), reset, tool); err != nil {
			t.Fatal(err)
		}
	}
	for name, reset := range map[string]any{"a reset in the future": stamp(time.Hour), "no reset time yet": nil} {
		insert(reset)
		if got, err := s.ProviderLimitedAgents(ctx, machine); err != nil || len(got) != 1 || got[0] != f.agent.ID {
			t.Fatalf("%s: %v %v", name, got, err)
		}
	}
	insert(stamp(-time.Minute))
	if got, err := s.ProviderLimitedAgents(ctx, machine); err != nil || len(got) != 0 {
		t.Fatalf("a limit that has reset: %v %v", got, err)
	}
	insert(stamp(time.Hour))
	if got, err := s.ProviderLimitedAgents(ctx, "mch_elsewhere"); err != nil || len(got) != 0 {
		t.Fatalf("another machine: %v %v", got, err)
	}
}

func TestMigration171AddsTheProjectCommitGuardColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "from-170.sqlite")
	db := databaseAtVersion(t, path, 170)
	var present int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('settings_project') WHERE name='commit_guard_patterns'`).Scan(&present); err != nil || present != 0 {
		t.Fatalf("the column exists before migration 171: %d %v", present, err)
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
	if err := s.db.QueryRow(`SELECT dflt_value,"notnull" FROM pragma_table_info('settings_project') WHERE name='commit_guard_patterns'`).Scan(&def, &notNull); err != nil || def != "''" || notNull != 1 {
		t.Fatalf("migration 171 column: default %q notnull %d error %v", def, notNull, err)
	}
	var nonEmpty int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM settings_project WHERE commit_guard_patterns<>''`).Scan(&nonEmpty); err != nil || nonEmpty != 0 {
		t.Fatalf("existing projects start with patterns: %d %v", nonEmpty, err)
	}
}

// An abandon decides one project's card: the agents it touches are the ones of the card's project, even when another project's agent
// shares the machine, the tool and the login — that project keeps its queued notes, its hold and its own open card.
func TestProviderLimitAbandonStaysInTheCardsProject(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	f := seedExecution(t, s)
	// A second project whose agent runs on the same machine with the same tool and login.
	projectB, err := s.CreateProject(ctx, Project{Name: "other", Folder: "/tmp/other"})
	if err != nil {
		t.Fatal(err)
	}
	roomB, err := s.CreateRoom(ctx, Room{ProjectID: projectB.ID, Kind: "home", Title: "Home", CreatedBy: "usr_test"})
	if err != nil {
		t.Fatal(err)
	}
	messageB, err := s.InsertMessage(ctx, Message{RoomID: roomB.ID, AuthorKind: "system", AuthorID: "system", Body: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path)
		VALUES ('chk_other',?, 'mch_test',?)`, projectB.ID, filepath.Join(projectB.Folder, "checkout")); err != nil {
		t.Fatal(err)
	}
	agentB, err := s.CreateAgent(ctx, Agent{
		Slug: "other-worker", ProjectID: projectB.ID, RoleID: "role_test", Tool: "codex",
		Variant: "native", Model: "test", Provider: "test", MachineID: "mch_test",
		CheckoutID: "chk_other", KeyHash: "hash-other", CreatedBy: "usr_test",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at)
		VALUES ('ses_other',?,0,'fresh_with_history','now')`, agentB.ID); err != nil {
		t.Fatal(err)
	}
	noteB, err := s.InsertNote(ctx, Note{AgentID: agentB.ID, MessageID: messageB.ID,
		RoomID: roomB.ID, WakeReason: "human_message"})
	if err != nil {
		t.Fatal(err)
	}
	turnB, err := s.RecordTurn(ctx, Turn{AgentID: agentB.ID, SessionID: "ses_other",
		Generation: 0, RoomID: roomB.ID, Attempt: 1, Mode: "normal", Exec: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, roomB.ID, "agent", agentB.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_recovery','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	for _, projectID := range []string{f.project.ID, projectB.ID} {
		if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_recovery','owner')`, projectID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, f.turn.ID, f.note.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, turnB.ID, noteB.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: f.turn.ID, AgentID: f.agent.ID, MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{f.note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, f.turn.ID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: turnB.ID, AgentID: agentB.ID, MachineID: agentB.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{noteB.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, turnB.ID, agentB.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	// Both agents hit the limit on the shared account: one open card per account, raised in the project whose agent was noticed first.
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0,
		adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, turnB.ID, agentB.ID, 0,
		adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit"}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, "usr_recovery")
	if err != nil || len(items) != 1 || items[0].AgentID != f.agent.ID || items[0].ProjectID != f.project.ID {
		t.Fatalf("items=%+v error=%v", items, err)
	}
	cardRev := items[0].Rev
	decision, reused, err := s.DecideProviderLimit(ctx, items[0].ID, "usr_recovery", "abandon-key-a", "abandon", int(items[0].Rev))
	if err != nil || reused || decision.Choice != "abandon" {
		t.Fatalf("decision=%+v reused=%t error=%v", decision, reused, err)
	}
	// Project A: the note is aborted and the hold is lifted.
	var noteState string
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, f.note.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if noteState != "aborted" {
		t.Fatalf("project A's note state=%s, want aborted", noteState)
	}
	var heldA int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, f.agent.ID).Scan(&heldA); err != nil {
		t.Fatal(err)
	}
	if heldA != 0 {
		t.Fatalf("project A's provider limit remains: %d", heldA)
	}
	// Project B: untouched — its note stays queued and its hold stands, and the account's card re-folds to B's remaining agents.
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, noteB.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if noteState != "queued" {
		t.Fatalf("project B's note state=%s, want queued", noteState)
	}
	var heldB int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM provider_limit WHERE agent_id=?`, agentB.ID).Scan(&heldB); err != nil {
		t.Fatal(err)
	}
	if heldB != 1 {
		t.Fatalf("project B's provider limit: %d, want 1", heldB)
	}
	// The card is re-bound to the project that still has paused agents, so B's people hold the actionable card and A's stale
	// press (the revision it read before deciding) is refused instead of answered.
	var cardProject, cardRoom, cardAgent, cardState string
	if err := s.db.QueryRow(`SELECT project_id,room_id,agent_id,state FROM inbox_item WHERE id=?`, items[0].ID).
		Scan(&cardProject, &cardRoom, &cardAgent, &cardState); err != nil {
		t.Fatal(err)
	}
	if cardProject != projectB.ID || cardRoom != roomB.ID || cardAgent != agentB.ID || cardState != "open" {
		t.Fatalf("the account card stayed at project %s room %s agent %s state %s, want it re-bound to B's open card", cardProject, cardRoom, cardAgent, cardState)
	}
	if _, _, err := s.DecideProviderLimit(ctx, items[0].ID, "usr_recovery", "abandon-key-a-again", "abandon", int(cardRev)); !errors.Is(err, ErrStaleInboxRev) {
		t.Fatalf("A's stale press answered %v, want ErrStaleInboxRev", err)
	}
	// B's press (the revision the re-bound card carries) works: B's note is aborted, B's hold is lifted, and with no paused
	// agent left on the account the card closes instead of staying open with dead buttons.
	items, err = s.InboxForUser(ctx, "usr_recovery")
	if err != nil || len(items) != 1 {
		t.Fatalf("the re-bound card: items=%+v error=%v", items, err)
	}
	if _, reused, err := s.DecideProviderLimit(ctx, items[0].ID, "usr_recovery", "abandon-key-b", "abandon", int(items[0].Rev)); err != nil || reused {
		t.Fatalf("B's decide: reused=%t error=%v", reused, err)
	}
	if err := s.db.QueryRow(`SELECT state FROM note WHERE id=?`, noteB.ID).Scan(&noteState); err != nil {
		t.Fatal(err)
	}
	if noteState != "aborted" {
		t.Fatalf("project B's note state=%s, want aborted by the re-bound card's decide", noteState)
	}
	items, err = s.InboxForUser(ctx, "usr_recovery")
	if err != nil || len(items) != 0 {
		t.Fatalf("the card stays open with no paused agent left: items=%+v error=%v", items, err)
	}
}

// A press on a card whose project has no paused agents is refused with an explanation, never a silent no-op decision: the
// account's other paused agents have their own card, and answering 201 here would leave the press looking decided.
func TestProviderLimitDecideWithoutPausedAgentsIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := testStore(t, Options{})
	ctx := context.Background()
	f := seedExecution(t, s)
	if _, err := s.db.Exec(`INSERT INTO user(id,login,pw_hash,pw_params,created_at) VALUES ('usr_recovery','owner','hash','{}',?)`, timestamp()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,'usr_recovery','owner')`, f.project.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`INSERT INTO turn_note(turn_id,note_id) VALUES (?,?)`, f.turn.ID, f.note.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(ctx, f.room.ID, "agent", f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.AdmitTurn(ctx, Admission{TurnID: f.turn.ID, AgentID: f.agent.ID, MachineID: f.agent.MachineID, Generation: 0, DesiredRev: 0, NoteIDs: []string{f.note.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckTurn(ctx, f.turn.ID, f.agent.ID, 0, "accepted"); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordProcessInfo(ctx, f.turn.ID, f.agent.ID, 0,
		adapter.ExitInfo{ExitCode: 1, StderrTail: "Codex usage limit"}); err != nil {
		t.Fatal(err)
	}
	items, err := s.InboxForUser(ctx, "usr_recovery")
	if err != nil || len(items) != 1 {
		t.Fatalf("items=%+v error=%v", items, err)
	}
	// The limit is gone without the sync noticing (a hand-cleared row, an older build): the card's project has no paused agents.
	if _, err := s.db.Exec(`DELETE FROM provider_limit WHERE agent_id=?`, f.agent.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.DecideProviderLimit(ctx, items[0].ID, "usr_recovery", "abandon-key-dead", "abandon", int(items[0].Rev)); !errors.Is(err, ErrNoPausedAgents) {
		t.Fatalf("a decide on a card with no paused agents in its project answered %v, want ErrNoPausedAgents", err)
	}
}
