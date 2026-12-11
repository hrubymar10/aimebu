package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
)

// A database rolled back (or restored from an older copy) after the seq counter
// had already moved on would hand out sequence numbers the stored event and
// message rows already use, so clients reading past them would lose events and
// wake-ups. Open must refuse such a database instead of starting.

func TestOpenRefusesSeqCounterBehindStoredEvents(t *testing.T) {
	t.Parallel()
	s, path := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "seq invariant"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "Home", CreatedBy: "usr_1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_1", Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// The rollback: the counter goes back behind the highest stored seq.
	var counter, maxSeq int64
	table := "event"
	func() {
		db, err := sql.Open("sqlite", fixtureDSN(path))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow(`SELECT MAX(seq) FROM message`).Scan(&maxSeq); err != nil {
			t.Fatal(err)
		}
		var eventSeq sql.NullInt64
		if err := db.QueryRow(`SELECT MAX(seq) FROM event`).Scan(&eventSeq); err != nil {
			t.Fatal(err)
		}
		if eventSeq.Valid && eventSeq.Int64 > maxSeq {
			maxSeq, table = eventSeq.Int64, "event"
		}
		if _, err := db.Exec(`UPDATE seq_counter SET value=? WHERE id=1`, maxSeq-1); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT value FROM seq_counter WHERE id=1`).Scan(&counter); err != nil {
			t.Fatal(err)
		}
	}()
	if counter >= maxSeq {
		t.Fatalf("fixture: counter %d is not behind the stored seq %d", counter, maxSeq)
	}

	s2, err := Open(context.Background(), path, Options{})
	if err == nil {
		_ = s2.Close()
		t.Fatal("Open started on a store whose seq counter is behind the stored events")
	}
	for _, want := range []string{fmt.Sprint(counter), fmt.Sprint(maxSeq), table} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal %q does not name %q", err, want)
		}
	}
}

func TestOpenAcceptsSeqCounterAtOrAheadOfStoredEvents(t *testing.T) {
	t.Parallel()
	s, path := testStore(t, Options{})
	ctx := context.Background()
	project, err := s.CreateProject(ctx, Project{Name: "seq invariant"})
	if err != nil {
		t.Fatal(err)
	}
	room, err := s.CreateRoom(ctx, Room{ProjectID: project.ID, Kind: "home", Title: "Home", CreatedBy: "usr_1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertMessage(ctx, Message{RoomID: room.ID, AuthorKind: "user", AuthorID: "usr_1", Body: "hello"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// Equal: the store opens untouched.
	if _, err := Open(context.Background(), path, Options{}); err != nil {
		t.Fatalf("Open refused a consistent store: %v", err)
	}

	// Ahead: a counter above the stored seq also opens (a trimmed or imported
	// database may hold a counter past its rows).
	raw, err := sql.Open("sqlite", fixtureDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE seq_counter SET value=10000 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	s2, err := Open(context.Background(), path, Options{})
	if err != nil {
		t.Fatalf("Open refused a counter ahead of the stored events: %v", err)
	}
	if err := s2.Close(); err != nil {
		t.Fatal(err)
	}
}
