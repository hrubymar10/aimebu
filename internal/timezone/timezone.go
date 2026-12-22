// Package timezone validates time zone names that browser Intl and Go time.LoadLocation both accept.
package timezone

import (
	"strings"
	"time"
)

// browserZoneNames are names time.LoadLocation resolves that the browser's Intl rejects: Go's Local alias and the tzdata
// helper files. They are refused so a stored value can always be passed to Intl.
var browserZoneNames = map[string]bool{"Local": true, "Factory": true, "posixrules": true}

// Valid reports whether value is a browser-compatible IANA zone: one time.LoadLocation resolves and the browser's Intl
// accepts, within the preference length limit. Empty means the browser's own zone and is not valid here.
func Valid(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	if browserZoneNames[value] || strings.HasPrefix(value, "posix/") || strings.HasPrefix(value, "right/") {
		return false
	}
	_, err := time.LoadLocation(value)
	return err == nil
}

// At resolves a wall-clock minute in loc. In an overlap it is the first occurrence; in a gap it is the first instant
// after the gap, so a date's midnight lands on the first valid instant of that local date.
func At(loc *time.Location, year int, month time.Month, day, hour, minute int) time.Time {
	wall := time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
	_, before := wall.Add(-26 * time.Hour).In(loc).Zone()
	_, after := wall.Add(26 * time.Hour).In(loc).Zone()
	_, here := time.Date(year, month, day, hour, minute, 0, 0, loc).Zone()
	var best time.Time
	for _, off := range []int{before, after, here} {
		candidate := wall.Add(-time.Duration(off) * time.Second)
		c := candidate.In(loc)
		if c.Year() != year || c.Month() != month || c.Day() != day || c.Hour() != hour || c.Minute() != minute {
			continue
		}
		if best.IsZero() || candidate.Before(best) {
			best = candidate
		}
	}
	if !best.IsZero() {
		return best.In(loc)
	}
	early := wall.Add(-time.Duration(max(before, after)) * time.Second)
	if _, end := early.In(loc).ZoneBounds(); !end.IsZero() {
		return end.In(loc)
	}
	return early.In(loc)
}
