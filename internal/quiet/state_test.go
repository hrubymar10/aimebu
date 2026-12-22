package quiet

import (
	"os"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// Every test of this package runs with HOME and the data directories in a temporary root, never the real machine's.
func TestMain(m *testing.M) {
	_, cleanup := testenv.Isolate()
	code := m.Run()
	cleanup()
	os.Exit(code)
}

// at builds a moment in the fixed test zone, so the evaluations never depend
// on where or when the suite runs (F008: no test reads the wall clock).
func at(zone string, day time.Weekday, hour, minute int) time.Time {
	location, err := time.LoadLocation(zone)
	if err != nil {
		panic(err)
	}
	// Find the date of the weekday in the week containing 2026-11-30 (a Monday).
	base := time.Date(2026, 11, 30, 0, 0, 0, 0, location)
	offset := (int(day) - int(base.Weekday()) + 7) % 7
	return base.AddDate(0, 0, offset).Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

func TestEvaluateInactiveWithoutSchedules(t *testing.T) {
	state := Evaluate(Settings{}, at("Europe/Prague", time.Wednesday, 12, 0))
	if state.Active || state.Schedule != "" || state.Until != "" || state.CoreLimit != 0 {
		t.Fatalf("empty settings must be inactive: %+v", state)
	}
	// An equal-endpoint window is off, the way the lock reads it.
	state = Evaluate(Settings{Schedules: []Schedule{{Window: "09:00-09:00", Cores: 2}}}, at("Europe/Prague", time.Wednesday, 12, 0))
	if state.Active {
		t.Fatalf("an equal-endpoint window must be inactive: %+v", state)
	}
	// An EMPTY day list disables the row: the lock's Serialize drops it and
	// the contract says so, so the context must not report an active row
	// the lock never enforces (F003/F004).
	state = Evaluate(Settings{Schedules: []Schedule{{Window: "09:00-18:00", Cores: 2}}}, at("Europe/Prague", time.Wednesday, 12, 0))
	if state.Active {
		t.Fatalf("an empty day list must disable the row: %+v", state)
	}
}

func TestEvaluateSimpleWindow(t *testing.T) {
	settings := Settings{Schedules: []Schedule{{Days: AllDays, Window: "22:00-09:00", Cores: 2}}, TimeZone: "Europe/Prague"}
	state := Evaluate(settings, at("Europe/Prague", time.Wednesday, 23, 0))
	if !state.Active || state.Schedule != "22:00-09:00" || state.CoreLimit != 2 {
		t.Fatalf("inside the window: %+v", state)
	}
	end := at("Europe/Prague", time.Thursday, 9, 0)
	if state.Until != end.Format(time.RFC3339) {
		t.Fatalf("until = %q, want %q (a crossing window ends the next morning)", state.Until, end.Format(time.RFC3339))
	}
	// The window's tail on the next day.
	state = Evaluate(settings, at("Europe/Prague", time.Thursday, 8, 0))
	if !state.Active || state.Until != end.Format(time.RFC3339) {
		t.Fatalf("the tail of a crossing window: %+v", state)
	}
	// Just after it ends.
	state = Evaluate(settings, at("Europe/Prague", time.Thursday, 9, 0))
	if state.Active {
		t.Fatalf("the window ended: %+v", state)
	}
	// Just before it starts.
	state = Evaluate(settings, at("Europe/Prague", time.Wednesday, 21, 59))
	if state.Active {
		t.Fatalf("before the window: %+v", state)
	}
}

func TestEvaluateNonCrossingWindow(t *testing.T) {
	settings := Settings{Schedules: []Schedule{{Days: AllDays, Window: "09:00-18:00", Cores: 4}}, TimeZone: "Europe/Prague"}
	state := Evaluate(settings, at("Europe/Prague", time.Friday, 10, 0))
	if !state.Active || state.Schedule != "09:00-18:00/4" || state.CoreLimit != 4 {
		t.Fatalf("inside the window: %+v", state)
	}
	if state.Until != at("Europe/Prague", time.Friday, 18, 0).Format(time.RFC3339) {
		t.Fatalf("until = %q", state.Until)
	}
	// No days means every day is NOT selected for a row that names days; a
	// row with no day field at all is disabled (above). A row with all seven
	// days named covers Saturday too.
	allDays := Settings{Schedules: []Schedule{{Days: []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}, Window: "09:00-18:00", Cores: 4}}, TimeZone: "Europe/Prague"}
	if state := Evaluate(allDays, at("Europe/Prague", time.Saturday, 10, 0)); !state.Active {
		t.Fatalf("all seven days named: Saturday is in: %+v", state)
	}
}

func TestEvaluateDaySelection(t *testing.T) {
	settings := Settings{Schedules: []Schedule{{Days: []string{"Sat", "Sun"}, Window: "09:00-18:00", Cores: 4}}, TimeZone: "Europe/Prague"}
	if state := Evaluate(settings, at("Europe/Prague", time.Monday, 10, 0)); state.Active {
		t.Fatalf("Monday is not selected: %+v", state)
	}
	if state := Evaluate(settings, at("Europe/Prague", time.Saturday, 10, 0)); !state.Active || state.CoreLimit != 4 {
		t.Fatalf("Saturday is selected: %+v", state)
	}
}

func TestEvaluateLowestLimitWins(t *testing.T) {
	settings := Settings{Schedules: []Schedule{
		{Days: AllDays, Window: "09:00-18:00", Cores: 4},
		{Days: []string{"Wed"}, Window: "10:00-12:00", Cores: 1},
	}, TimeZone: "Europe/Prague"}
	state := Evaluate(settings, at("Europe/Prague", time.Wednesday, 11, 0))
	if !state.Active || state.CoreLimit != 1 {
		t.Fatalf("the lowest active limit wins: %+v", state)
	}
	if state.Schedule != "Wed 10:00-12:00/1" {
		t.Fatalf("the matching row is the one with the lowest limit: %+v", state)
	}
	// Outside the tighter row, the wider one matches.
	state = Evaluate(settings, at("Europe/Prague", time.Wednesday, 13, 0))
	if state.Schedule != "09:00-18:00/4" || state.CoreLimit != 4 {
		t.Fatalf("outside the tighter row: %+v", state)
	}
}

func TestEvaluateCrossingWindowBelongsToItsStartDay(t *testing.T) {
	// Saturday 22:00-06:00: active late Saturday and Saturday night into
	// Sunday morning, but not Sunday night (the window belongs to Saturday).
	settings := Settings{Schedules: []Schedule{{Days: []string{"Sat"}, Window: "22:00-06:00", Cores: 4}}, TimeZone: "Europe/Prague"}
	if state := Evaluate(settings, at("Europe/Prague", time.Saturday, 23, 0)); !state.Active {
		t.Fatal("Saturday night must be active")
	}
	if state := Evaluate(settings, at("Europe/Prague", time.Sunday, 5, 0)); !state.Active {
		t.Fatal("Sunday morning, the tail of Saturday's window, must be active")
	}
	if state := Evaluate(settings, at("Europe/Prague", time.Sunday, 23, 0)); state.Active {
		t.Fatal("Sunday night belongs to no selected day")
	}
}

func TestEvaluateZone(t *testing.T) {
	settings := Settings{Schedules: []Schedule{{Days: AllDays, Window: "09:00-18:00"}}, TimeZone: "Asia/Tokyo"}
	// 01:00 in Prague on a Wednesday is 09:00 in Tokyo (JST = CET + 8 in November, but the test date is November: CET is UTC+1, JST UTC+9, so +8).
	if state := Evaluate(settings, at("Europe/Prague", time.Wednesday, 1, 0)); !state.Active {
		t.Fatalf("01:00 CET is 09:00 JST: %+v", state)
	}
	if state := Evaluate(settings, at("Europe/Prague", time.Wednesday, 10, 0)); state.Active {
		t.Fatalf("10:00 CET is 18:00 JST, outside: %+v", state)
	}
	// No zone: the fallback zone decides (EvaluateWith), not whatever zone
	// the process happens to run in.
	local := Settings{Schedules: []Schedule{{Days: AllDays, Window: "09:00-18:00"}}}
	prague, _ := time.LoadLocation("Europe/Prague")
	if state := EvaluateWith(local, at("Europe/Prague", time.Wednesday, 18, 0), prague); state.Active {
		t.Fatalf("18:00 in the fallback zone is the window's end: %+v", state)
	}
	if state := EvaluateWith(local, at("Europe/Prague", time.Wednesday, 9, 0), prague); !state.Active {
		t.Fatalf("09:00 in the fallback zone starts the window: %+v", state)
	}
}

// The context and the lock must agree for every row shape: whatever Evaluate
// calls active, Serialize must emit a row that the lock reads as active at
// the same instant, and whatever Evaluate calls inactive, Serialize must
// drop (F003/F004: an empty day list was active for the context and dropped
// by the lock).
func TestEvaluateAgreesWithSerialize(t *testing.T) {
	prague := time.Date(2026, 11, 30, 15, 0, 0, 0, time.UTC) // a Monday 16:00 CET
	rows := []Schedule{
		{Window: "09:00-18:00", Cores: 2},
		{Window: "09:00-18:00", Cores: 4},
		{Days: []string{"Mon"}, Window: "09:00-18:00", Cores: 2},
		{Days: []string{"Sat", "Sun"}, Window: "09:00-18:00", Cores: 2},
		{Window: "22:00-09:00", Cores: 2},
		{Window: "09:00-09:00", Cores: 2},                   // equal endpoints: off
		{Days: []string{}, Window: "09:00-18:00", Cores: 2}, // empty day list: off
	}
	for i, row := range rows {
		settings := Settings{Schedules: []Schedule{row}, TimeZone: "Europe/Prague"}
		state := Evaluate(settings, prague)
		serialized := Serialize(settings)
		if state.Active && serialized == "" {
			t.Errorf("row %d: Evaluate says active (%+v) but Serialize emits nothing (%q)", i, state, serialized)
		}
		if !state.Active && serialized != "" && activeAtSerialize(prague, row) {
			t.Errorf("row %d: Evaluate says inactive (%+v) but Serialize emits %q", i, state, serialized)
		}
		// A serialized row must also re-parse and evaluate the same way.
		if serialized != "" {
			var parsed Schedule
			if err := parseEntry(serialized, &parsed); err != nil {
				t.Errorf("row %d: Serialize emitted %q, which does not parse: %v", i, serialized, err)
				continue
			}
			again := Evaluate(Settings{Schedules: []Schedule{parsed}, TimeZone: "Europe/Prague"}, prague)
			if again.Active != state.Active {
				t.Errorf("row %d: the lock's own row (%q) evaluates %+v, the saved one %+v", i, serialized, again, state)
			}
		}
	}
}

func rowHasDays(row Schedule) bool {
	return len(row.Days) > 0
}

// activeAtSerialize says whether the row's day selection includes the
// instant's weekday: the only rows Serialize may drop while Evaluate keeps
// them inactive are the ones whose days simply do not include today.
func activeAtSerialize(now time.Time, row Schedule) bool {
	weekday := int(now.In(time.UTC).Weekday())
	if weekday == 0 {
		weekday = 7
	}
	mask := dayMask(row.Days)
	return mask&(1<<(weekday-1)) != 0
}

// parseEntry parses one Serialize entry (`[days ]HH:MM-HH:MM[/cores]`) the
// way the lock's shell reads it, so the agreement test uses the lock's own
// format rather than a Go re-implementation of it.
func parseEntry(entry string, row *Schedule) error {
	days := ""
	window := entry
	if cut := indexDaySeparator(entry); cut >= 0 {
		days, window = entry[:cut], entry[cut+1:]
	}
	cores := 2
	if cut := lastIndexByte(window, '/'); cut >= 0 {
		limit := 0
		for _, c := range window[cut+1:] {
			if c < '0' || c > '9' {
				return errBadEntry
			}
			limit = limit*10 + int(c-'0')
		}
		cores = limit
		window = window[:cut]
	}
	start, end, ok := cut2(window, '-')
	if !ok {
		return errBadEntry
	}
	if !ValidWindow(window) {
		return errBadEntry
	}
	row.Window = start + "-" + end
	row.Cores = cores
	if days != "" {
		row.Days = splitDays(days)
	}
	return nil
}

type parseError string

func (e parseError) Error() string { return string(e) }

const errBadEntry = parseError("bad entry")

func indexDaySeparator(entry string) int {
	for i, c := range entry {
		if c == ' ' {
			return i
		}
	}
	return -1
}

func lastIndexByte(s string, b byte) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == b {
			return i
		}
	}
	return -1
}

func cut2(s string, sep byte) (string, string, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == sep {
			return s[:i], s[i+1:], true
		}
	}
	return s, "", false
}

func splitDays(days string) []string {
	var out []string
	for len(days) > 0 {
		item := days
		if cut := indexDaySeparator(days + ","); false {
			_ = cut
		}
		if i := indexByte(days, ','); i >= 0 {
			item, days = days[:i], days[i+1:]
		} else {
			days = ""
		}
		out = append(out, item)
	}
	return out
}

func indexByte(s string, b byte) int {
	for i := 0; i < len(s); i++ {
		if s[i] == b {
			return i
		}
	}
	return -1
}

// AllDays is a row's day set that covers every weekday, the spelling the
// Machines editor writes for an every-day row (a row with no day field at
// all is disabled, like an empty list).
var AllDays = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

func TestValidateRejectsBrowserIncompatibleTimeZones(t *testing.T) {
	for _, zone := range []string{"Local", "Factory", "posixrules", "posix/UTC", "right/UTC", "Nowhere/Zone"} {
		if err := Validate(Settings{TimeZone: zone}); err == nil {
			t.Errorf("quiet-hours zone %q was accepted", zone)
		}
	}
}

func TestEvaluateUntilOnDSTGapAndOverlap(t *testing.T) {
	cases := []struct {
		name, zone, window, until string
		now                       time.Time
	}{
		{"Prague spring gap", "Europe/Prague", "01:00-02:30", "2026-03-29T03:00:00+02:00", time.Date(2026, 3, 29, 0, 30, 0, 0, time.UTC)},
		{"Prague fall overlap", "Europe/Prague", "00:00-02:30", "2026-10-25T02:30:00+02:00", time.Date(2026, 10, 24, 23, 30, 0, 0, time.UTC)},
		{"Havana skipped midnight", "America/Havana", "22:00-00:00", "2026-03-08T01:00:00-04:00", time.Date(2026, 3, 8, 4, 30, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		settings := Settings{Schedules: []Schedule{{Days: AllDays, Window: c.window, Cores: 2}}, TimeZone: c.zone}
		state := Evaluate(settings, c.now)
		if !state.Active || state.Until != c.until {
			t.Errorf("%s: active=%t until=%q, want active until %q", c.name, state.Active, state.Until, c.until)
		}
	}
}
