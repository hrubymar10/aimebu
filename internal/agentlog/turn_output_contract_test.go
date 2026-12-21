package agentlog

import (
	"errors"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// [compile-red / new-contract] ReadTurn returns only the exact turn across rotation, stops at its end and before a newer turn_start,
// and never attributes a newer file's content to it.
func TestReadTurnAcrossRotation(t *testing.T) {
	store, _ := newStore(t)
	store.maxConversation, store.backups = 420, 3
	log, err := store.OpenConversation("a")
	if err != nil {
		t.Fatal(err)
	}
	log.Record(adapter.ConversationTurnStart, "turn trn_target gen 0 normal claude/native test")
	log.Record(adapter.ConversationPrompt, "the target prompt")
	log.Record(adapter.ConversationAssistant, "target record one "+strings.Repeat("x", 90))
	log.Record(adapter.ConversationAssistant, "target record two "+strings.Repeat("y", 90))
	log.Record(adapter.ConversationAssistant, "target record three "+strings.Repeat("z", 90))
	log.Record(adapter.ConversationTurnEnd, "answered, exit 0")
	log.Record(adapter.ConversationTurnStart, "turn trn_newer gen 0 normal claude/native test")
	log.Record(adapter.ConversationAssistant, "the newer turn's answer")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	page, err := store.ReadTurn("a", "trn_target", 200, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.Turn != "trn_target" || !strings.Contains(page.Text, "the target prompt") || !strings.Contains(page.Text, "target record three") ||
		!strings.Contains(page.Text, "turn_end answered, exit 0") || strings.Contains(page.Text, "trn_newer") || strings.Contains(page.Text, "newer turn's answer") {
		t.Fatalf("exact turn: turn=%q\n%s", page.Turn, page.Text)
	}
	// A newer turn with no end record is bounded by the next turn_start.
	log, err = store.OpenConversation("b")
	if err != nil {
		t.Fatal(err)
	}
	log.Record(adapter.ConversationTurnStart, "turn trn_last gen 0 normal claude/native test")
	log.Record(adapter.ConversationAssistant, "last turn answer")
	log.Close()
	page, err = store.ReadTurn("b", "trn_last", 200, 0)
	if err != nil || page.Turn != "trn_last" || !strings.Contains(page.Text, "last turn answer") {
		t.Fatalf("unended last turn: %+v %v", page, err)
	}
}

// [compile-red / new-contract] A target whose turn_start is absent from every retained file is the typed not-found, with no text from
// another turn.
func TestReadTurnEvictedIsTurnNotFound(t *testing.T) {
	store, _ := newStore(t)
	store.maxConversation, store.backups = 220, 1
	log, err := store.OpenConversation("a")
	if err != nil {
		t.Fatal(err)
	}
	log.Record(adapter.ConversationTurnStart, "turn trn_gone gen 0 normal claude/native test")
	for i := 0; i < 5; i++ {
		log.Record(adapter.ConversationAssistant, "evicting record "+strings.Repeat("q", 70))
	}
	log.Record(adapter.ConversationTurnStart, "turn trn_later gen 0 normal claude/native test")
	log.Record(adapter.ConversationAssistant, "a later turn's answer")
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	page, err := store.ReadTurn("a", "trn_gone", 200, 0)
	if !errors.Is(err, ErrTurnNotFound) || page.Text != "" || page.Turn != "" {
		t.Fatalf("evicted target: page=%+v err=%v", page, err)
	}
}

// [compile-red / new-contract] RecordStart returns the writer's error, while Record keeps its never-fails contract.
func TestConversationRecordStartReturnsWriteError(t *testing.T) {
	store, _ := newStore(t)
	log, err := store.OpenConversation("a")
	if err != nil {
		t.Fatal(err)
	}
	shared := store.conversations[DirName("a")]
	if err := shared.writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := log.RecordStart(adapter.ConversationTurnStart, "turn t1 gen 0 normal"); err == nil {
		t.Fatal("RecordStart succeeded on a closed writer")
	}
	log.Record(adapter.ConversationAssistant, "record must not panic or return an error")
	_ = log.Close()
}
