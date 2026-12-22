package timezone

import (
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// Every test of this package runs with HOME and the data directories in a temporary root, never the real machine's.
func TestMain(m *testing.M) { testenv.Main(m) }

func TestValidAcceptsBrowserCompatibleNamesOnly(t *testing.T) {
	for _, zone := range []string{"Europe/Prague", "UTC", "America/New_York"} {
		if !Valid(zone) {
			t.Errorf("Valid(%q) = false", zone)
		}
	}
	for _, zone := range []string{"", "Local", "Factory", "posixrules", "posix/UTC", "right/UTC", "Nowhere/Zone",
		"Europe/Prague/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"} {
		if Valid(zone) {
			t.Errorf("Valid(%q) = true", zone)
		}
	}
}

func TestAtResolvesOverlapsAndGaps(t *testing.T) {
	havana, err := time.LoadLocation("America/Havana")
	if err != nil {
		t.Fatal(err)
	}
	prague, err := time.LoadLocation("Europe/Prague")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		loc      *time.Location
		y        int
		m        time.Month
		d, h, mi int
		want     string
	}{
		{havana, 2026, time.March, 8, 0, 0, "2026-03-08T01:00:00-04:00"},
		{havana, 2026, time.March, 9, 0, 0, "2026-03-09T00:00:00-04:00"},
		{prague, 2026, time.March, 29, 2, 30, "2026-03-29T03:00:00+02:00"},
		{prague, 2026, time.October, 25, 2, 30, "2026-10-25T02:30:00+02:00"},
	}
	for _, c := range cases {
		if got := At(c.loc, c.y, c.m, c.d, c.h, c.mi).Format(time.RFC3339); got != c.want {
			t.Errorf("At(%s, %d-%d-%d %02d:%02d) = %s, want %s", c.loc, c.y, c.m, c.d, c.h, c.mi, got, c.want)
		}
	}
}
