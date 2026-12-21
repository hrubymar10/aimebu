package adapter

import (
	"errors"
	"testing"
)

type failingStartSink struct {
	records []string
	fail    error
}

func (s *failingStartSink) Record(kind ConversationKind, text string) {
	s.records = append(s.records, string(kind)+"|"+text)
}

func (s *failingStartSink) RecordStart(kind ConversationKind, text string) error {
	s.Record(kind, text)
	return s.fail
}

// [compile-red / new-contract] TurnStart returns a start-writer's error, while a sink that only implements Record still gets the
// record and a nil error from TurnStart.
func TestConversationTurnStartReturnsStartWriterError(t *testing.T) {
	fail := errors.New("disk full")
	sink := &failingStartSink{fail: fail}
	conv := NewConversation(sink)
	if err := conv.TurnStart("turn t1"); !errors.Is(err, fail) {
		t.Fatalf("TurnStart error=%v, want %v", err, fail)
	}
	if len(sink.records) != 1 || sink.records[0] != "turn_start|turn t1" {
		t.Fatalf("records=%v", sink.records)
	}
	plain := &conversationRecords{}
	if err := NewConversation(plain).TurnStart("turn t2"); err != nil {
		t.Fatalf("plain sink TurnStart error=%v", err)
	}
	if len(plain.got) != 1 || plain.got[0] != "turn_start|turn t2" {
		t.Fatalf("plain records=%v", plain.got)
	}
	var none *Conversation
	if err := none.TurnStart("t"); err != nil {
		t.Fatalf("nil conversation TurnStart error=%v", err)
	}
}
