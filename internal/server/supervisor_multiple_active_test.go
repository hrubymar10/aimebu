package server

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// A machine can end up with two active instances when an older one dropped its connection before the server recorded it retiring. The leftover
// is invisible until a sweep reports it, once per instance and machine; a fresh instance is not a leftover yet.
func TestSweepMakesALeftoverActiveInstanceVisibleOnce(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	for _, journal := range []string{"old", "new"} {
		if err := f.db.RecordSupervisorInstance(ctx, f.machineID, journal, "build", "env"); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().UTC().Add(-SupervisorDisconnectLimit - time.Minute).Format("2006-01-02T15:04:05.000000000Z")
	if err := f.db.Tx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE supervisor_instance SET last_seen_at=? WHERE machine_id=? AND journal_id='old'`, old, f.machineID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.srv.sweepMultipleActiveInstances(ctx); err != nil {
		t.Fatal(err)
	}
	if n := multipleActiveEvents(t, f, "old"); n != 1 {
		t.Fatalf("leftover events=%d, want one", n)
	}
	if n := multipleActiveEvents(t, f, "new"); n != 0 {
		t.Fatalf("the freshly seen instance was reported: %d", n)
	}
	if err := f.srv.sweepMultipleActiveInstances(ctx); err != nil {
		t.Fatal(err)
	}
	if n := multipleActiveEvents(t, f, "old"); n != 1 {
		t.Fatalf("the event repeated in the same episode: %d", n)
	}
}

func multipleActiveEvents(t *testing.T, f *fixture, journal string) int {
	t.Helper()
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.db.RecentSystemEvents(t.Context(), owner.ID, 100)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, event := range events {
		if event.Kind == "supervisor_multiple_active" && strings.Contains(event.PayloadJSON, `"journal_id":"`+journal+`"`) {
			count++
		}
	}
	return count
}
