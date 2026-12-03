package store

import (
	"context"
	"strings"
	"testing"
)

// The correction for an unknown room_<suffix> may say the suffix is a known agent or person only inside the caller's own project: an id of
// another project must not be confirmed to exist.
func TestUnknownRoomDetailConfirmsOnlyIDsOfTheCallersProject(t *testing.T) {
	f := newDMFixture(t)
	detail := func(target string) string {
		t.Helper()
		var out string
		if err := f.s.Tx(context.Background(), func(tx *Tx) (err error) {
			out, err = tx.unknownRoomDetail(f.lead1.ID, target, 0)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	const hint = "matches a known"
	if got := detail("room_" + strings.TrimPrefix(f.worker1.ID, "agt_")); !strings.Contains(got, hint+" agent") {
		t.Errorf("an agent of the caller's project loses its hint: %q", got)
	}
	if got := detail("room_" + strings.TrimPrefix(f.alice, "usr_")); !strings.Contains(got, hint+" person") {
		t.Errorf("a member of the caller's project loses its hint: %q", got)
	}
	if got := detail("room_" + strings.TrimPrefix(f.lead2.ID, "agt_")); strings.Contains(got, hint) {
		t.Errorf("an agent of another project is confirmed to exist: %q", got)
	}
	if got := detail("room_" + strings.TrimPrefix(f.bob, "usr_")); strings.Contains(got, hint) {
		t.Errorf("a person who is not in the caller's project is confirmed to exist: %q", got)
	}
}
