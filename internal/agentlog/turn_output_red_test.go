package agentlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// [behavior-red] A tail whose newest file alone meets the line budget still names the open turn started in an older backup, and
// appends none of that older file's text.
func TestTailStreamFindsOpenTurnStartInOlderBackup(t *testing.T) {
	store, _ := newStore(t)
	store.maxConversation, store.backups = 600, 3
	log, err := store.OpenConversation("a")
	if err != nil {
		t.Fatal(err)
	}
	log.Record(adapter.ConversationTurnStart, "turn trn_open gen 0 normal claude/native test")
	backup := filepath.Join(store.dir, DirName("a"), ConversationFileName+".1")
	for i := 0; ; i++ {
		log.Record(adapter.ConversationAssistant, "older record "+strings.Repeat("x", 45))
		if _, err := os.Stat(backup); err == nil {
			break
		}
		if i > 100 {
			t.Fatal("the conversation never rotated")
		}
	}
	log.Record(adapter.ConversationAssistant, "newest one")
	log.Record(adapter.ConversationAssistant, "newest two")
	log.Record(adapter.ConversationAssistant, "newest three")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	page, err := store.TailStream("a", StreamConversation, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(page.Text, "\n"), "\n")
	if page.Turn != "trn_open" || len(page.Text) > MaxTailBytes || len(lines) > 2 ||
		!strings.Contains(page.Text, "newest two") || !strings.Contains(page.Text, "newest three") || strings.Contains(page.Text, "older record") {
		t.Fatalf("tail: turn=%q bytes=%d lines=%d\ntext:\n%s", page.Turn, len(page.Text), len(lines), page.Text)
	}
}

// [behavior-red] A turn boundary that ends before the cut never names the ended turn: records after the end with no start of their
// own are unplaceable (Page.Turn empty), not the earlier turn's. Before this change turnBefore returned the ended turn.
func TestTailStreamNeverNamesAnEndedTurn(t *testing.T) {
	store, _ := newStore(t)
	dir := filepath.Join(store.dir, DirName("a"))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	text := "2026-10-22T12:00:00Z turn_start turn trn_ended gen 0 normal claude/native test\n" +
		"2026-10-22T12:00:01Z assistant the ended turn\n" +
		"2026-10-22T12:00:02Z turn_end answered, exit 0\n" +
		"2026-10-22T12:00:03Z assistant newer one with no start kept\n" +
		"2026-10-22T12:00:04Z assistant newer two with no start kept\n"
	if err := os.WriteFile(filepath.Join(dir, ConversationFileName), []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
	page, err := store.TailStream("a", StreamConversation, 2, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Turn != "" || !strings.Contains(page.Text, "newer one") {
		t.Fatalf("tail: turn=%q (must not be trn_ended)\n%s", page.Turn, page.Text)
	}
}
