package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/quiet"
)

// dispatchContextQuiet reads the quiet_hours block of one dispatched turn's
// context ("" when the context carries none).
func dispatchContextQuiet(t *testing.T, s *Store, roomID, agentID string) string {
	t.Helper()
	ctx := context.Background()
	if _, err := s.InsertMessage(ctx, Message{RoomID: roomID, AuthorKind: "user", AuthorID: "owner", Body: "@one go"}); err != nil {
		t.Fatal(err)
	}
	got, ready, err := s.PrepareDispatch(ctx, agentID, "")
	if err != nil || !ready {
		t.Fatalf("prepare ready=%t err=%v", ready, err)
	}
	if err := s.CancelPreparedDispatch(ctx, got.TurnID); err != nil {
		t.Fatal(err)
	}
	raw := string(got.Context)
	i := strings.Index(raw, `"quiet_hours"`)
	if i < 0 {
		return ""
	}
	return raw[i:]
}

// pinQuietNow pins the clock the context's quiet-hours state is evaluated at,
// so no test reads the wall clock (F008: a wall-clock test goes red at
// weekends, at window edges and during DST).
func pinQuietNow(t *testing.T, at time.Time) {
	t.Helper()
	real := quietNow
	quietNow = func() time.Time { return at }
	t.Cleanup(func() { quietNow = real })
}

// A machine with no saved schedules carries no quiet_hours block.
func TestDispatchContextHasNoQuietHoursWithoutSchedules(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	pinQuietNow(t, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)) // a Monday
	if got := dispatchContextQuiet(t, s, room.ID, one.ID); got != "" {
		t.Fatalf("no schedules saved, but the context carries quiet_hours: %s", got)
	}
}

// A machine whose every row is disabled (an empty day list) carries nothing:
// the context must not report an active row the lock never enforces.
func TestDispatchContextHasNoQuietHoursForADisabledRow(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	pinQuietNow(t, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC))
	ctx := context.Background()
	if err := s.SetMachineQuietHours(ctx, one.MachineID, quiet.Settings{
		Schedules: []quiet.Schedule{{Window: "09:00-18:00", Cores: 2}}, // no days: disabled
		TimeZone:  "Europe/Prague",
	}); err != nil {
		t.Fatal(err)
	}
	if got := dispatchContextQuiet(t, s, room.ID, one.ID); got != "" {
		t.Fatalf("a disabled row must carry no quiet_hours block: %s", got)
	}
}

// A machine with a saved, enabled row carries the evaluated state at a fixed
// instant: a weekday inside the window, in CET (the instant's own offset is
// compared, never a hard-coded 3600 — F008).
func TestDispatchContextCarriesQuietHours(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	// Wednesday 2026-12-02 10:00 UTC = 11:00 CET, inside 09:00-18:00.
	pinQuietNow(t, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	ctx := context.Background()
	if err := s.SetMachineQuietHours(ctx, one.MachineID, quiet.Settings{
		Schedules: []quiet.Schedule{{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri"}, Window: "09:00-18:00", Cores: 2}},
		TimeZone:  "Europe/Prague",
	}); err != nil {
		t.Fatal(err)
	}
	raw := dispatchContextQuiet(t, s, room.ID, one.ID)
	if raw == "" {
		t.Fatal("the context carries no quiet_hours block")
	}
	end := raw[strings.Index(raw, "{"):]
	end = end[:strings.Index(end, "}")+1]
	var state quiet.State
	if err := json.Unmarshal([]byte(end), &state); err != nil {
		t.Fatalf("the block is not the state object: %s", raw)
	}
	if !state.Active || state.Schedule != "Mon-Fri 09:00-18:00" || state.CoreLimit != 2 || state.Until == "" {
		t.Fatalf("the active window's state: %+v", state)
	}
	until, err := time.Parse(time.RFC3339, state.Until)
	if err != nil {
		t.Fatalf("until is not RFC 3339: %q", state.Until)
	}
	prague, _ := time.LoadLocation("Europe/Prague")
	if !until.Equal(time.Date(2026, 12, 2, 18, 0, 0, 0, prague)) {
		t.Fatalf("until = %q, want the window's end that day", state.Until)
	}
	// The instant's own offset, whatever DST says: CET here, CEST in June.
	if _, offset := until.Zone(); offset != 3600 {
		t.Fatalf("until's offset is %d, want the CET 3600 of the pinned instant", offset)
	}
}

// The same row during CEST: the evaluation follows the machine's zone across
// DST, at a pinned summer instant.
func TestDispatchContextQuietHoursFollowsDST(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	// Wednesday 2026-06-10 07:00 UTC = 09:00 CEST, the window's start edge.
	pinQuietNow(t, time.Date(2026, 6, 10, 7, 0, 0, 0, time.UTC))
	ctx := context.Background()
	if err := s.SetMachineQuietHours(ctx, one.MachineID, quiet.Settings{
		Schedules: []quiet.Schedule{{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri"}, Window: "09:00-18:00", Cores: 2}},
		TimeZone:  "Europe/Prague",
	}); err != nil {
		t.Fatal(err)
	}
	raw := dispatchContextQuiet(t, s, room.ID, one.ID)
	if raw == "" {
		t.Fatal("the context carries no quiet_hours block at the CEST start edge")
	}
	end := raw[strings.Index(raw, "{"):]
	end = end[:strings.Index(end, "}")+1]
	var state quiet.State
	if err := json.Unmarshal([]byte(end), &state); err != nil {
		t.Fatalf("the block is not the state object: %s", raw)
	}
	until, err := time.Parse(time.RFC3339, state.Until)
	if err != nil {
		t.Fatalf("until is not RFC 3339: %q", state.Until)
	}
	if _, offset := until.Zone(); offset != 2*3600 {
		t.Fatalf("until's offset is %d, want the CEST 7200 of the pinned instant", offset)
	}
}

// The window's edges and the weekend at pinned instants: just before, just
// after, and on a Saturday the context carries nothing.
func TestDispatchContextQuietHoursEdges(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	if err := s.SetMachineQuietHours(ctx, one.MachineID, quiet.Settings{
		Schedules: []quiet.Schedule{{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri"}, Window: "09:00-18:00", Cores: 2}},
		TimeZone:  "Europe/Prague",
	}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		when    time.Time
		want    bool
		because string
	}{
		{time.Date(2026, 12, 2, 7, 59, 0, 0, time.UTC), false, "08:59 CET: before the window"},
		{time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC), true, "09:00 CET: the start edge"},
		{time.Date(2026, 12, 2, 16, 59, 0, 0, time.UTC), true, "17:59 CET: inside"},
		{time.Date(2026, 12, 2, 17, 0, 0, 0, time.UTC), false, "18:00 CET: the end edge"},
		{time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC), false, "Saturday: not selected"},
		{time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC), false, "Sunday: not selected"},
	}
	for _, tc := range cases {
		pinQuietNow(t, tc.when)
		raw := dispatchContextQuiet(t, s, room.ID, one.ID)
		if got := raw != ""; got != tc.want {
			t.Fatalf("%s (%s): quiet_hours present=%t, want %t", tc.because, tc.when, got, tc.want)
		}
	}
}

// A machine that saves no zone carries the field only when it is the host
// machine (whose zone the server knows as its own); a remote machine without
// a saved zone gets no field, because the server cannot know which zone its
// lock enforces in (F001: the doc must not promise a supervisor-reported
// fallback the store does not implement).
func TestDispatchContextHostWithoutZoneCarriesQuietHours(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	pinQuietNow(t, time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC))
	ctx := context.Background()
	// wakeFixture's machine is the host (is_host=1), and it saves no zone.
	if err := s.SetMachineQuietHours(ctx, one.MachineID, quiet.Settings{
		Schedules: []quiet.Schedule{{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri"}, Window: "00:01-23:59", Cores: 2}},
	}); err != nil {
		t.Fatal(err)
	}
	raw := dispatchContextQuiet(t, s, room.ID, one.ID)
	if raw == "" {
		t.Fatal("the host machine's context carries quiet_hours even without a saved zone")
	}
	end := raw[strings.Index(raw, "{"):]
	end = end[:strings.Index(end, "}")+1]
	var state quiet.State
	if err := json.Unmarshal([]byte(end), &state); err != nil {
		t.Fatalf("the block is not the state object: %s", raw)
	}
	if !state.Active || state.Until == "" {
		t.Fatalf("the host's active window: %+v", state)
	}
}

func TestDispatchContextQuietHoursUntilOnDSTTransitions(t *testing.T) {
	s, _, room, one, _ := wakeFixture(t)
	ctx := context.Background()
	cases := []struct {
		zone, window, until string
		when                time.Time
	}{
		{"Europe/Prague", "01:00-02:30", "2026-03-29T03:00:00+02:00", time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)},
		{"Europe/Prague", "00:00-02:30", "2026-10-25T02:30:00+02:00", time.Date(2026, 10, 24, 23, 30, 0, 0, time.UTC)},
		{"America/Havana", "22:00-00:00", "2026-03-08T01:00:00-04:00", time.Date(2026, 3, 8, 4, 30, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		pinQuietNow(t, c.when)
		if err := s.SetMachineQuietHours(ctx, one.MachineID, quiet.Settings{
			Schedules: []quiet.Schedule{{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}, Window: c.window, Cores: 2}},
			TimeZone:  c.zone,
		}); err != nil {
			t.Fatal(err)
		}
		raw := dispatchContextQuiet(t, s, room.ID, one.ID)
		i := strings.Index(raw, "{")
		if i < 0 {
			t.Fatalf("%s %s: no quiet_hours state in %s", c.zone, c.window, raw)
		}
		end := raw[i:]
		end = end[:strings.Index(end, "}")+1]
		var state quiet.State
		if err := json.Unmarshal([]byte(end), &state); err != nil {
			t.Fatalf("the block is not the state object: %s", raw)
		}
		if !state.Active || state.Until != c.until {
			t.Fatalf("%s %s: active=%t until=%q, want active until %q", c.zone, c.window, state.Active, state.Until, c.until)
		}
	}
}
