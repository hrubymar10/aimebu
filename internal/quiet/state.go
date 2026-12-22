package quiet

import (
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/timezone"
)

// State is the quiet-hours state of one machine at one moment: whether any
// window is active, the matching row in its display form, when the current
// window ends (RFC 3339, empty when inactive), and the lowest core limit
// among the active rows (0 when inactive). It is what a turn context carries.
type State struct {
	Active    bool   `json:"active"`
	Schedule  string `json:"schedule"`
	Until     string `json:"until"`
	CoreLimit int    `json:"core_limit"`
}

// Evaluate computes the state of the settings at now. The zone is the
// settings' IANA zone, or the local zone when none is saved. The row
// semantics are the test lock's: a window belongs to the day it starts, so a
// crossing window (start at or after its end) is active from its start on a
// selected day and stays active into the next day until its end, whatever
// the next day's own selection; an empty day list disables the row; of
// several active rows the one with the lowest core limit is the matching row
// (the first wins a tie), and `until` is that row's end.
func Evaluate(s Settings, now time.Time) State {
	return EvaluateWith(s, now, time.Local)
}

// EvaluateWith is Evaluate with the fallback zone explicit: the zone used
// when the settings save none. The caller picks it (the supervisor host's
// zone, or the machine's reported one), so a remote machine is never
// evaluated in the server's own local zone by accident.
func EvaluateWith(s Settings, now time.Time, fallback *time.Location) State {
	location := fallback
	if location == nil {
		location = time.Local
	}
	if s.TimeZone != "" {
		if loaded, err := time.LoadLocation(s.TimeZone); err == nil {
			location = loaded
		}
	}
	local := now.In(location)
	// Weekday as the lock counts it: Monday 1 through Sunday 7.
	weekday := int(local.Weekday())
	if weekday == 0 {
		weekday = 7
	}
	previous := weekday - 1
	if previous == 0 {
		previous = 7
	}
	nowMinute := local.Hour()*60 + local.Minute()
	best := -1
	bestEnd := time.Time{}
	for i, row := range s.Schedules {
		start, okStart := Minute(cutWindow(row.Window, false))
		endMinute, okEnd := Minute(cutWindow(row.Window, true))
		if !okStart || !okEnd || start == endMinute {
			continue
		}
		mask := dayMask(row.Days)
		active := false
		var endTime time.Time
		if start < endMinute {
			if mask&(1<<(weekday-1)) != 0 && nowMinute >= start && nowMinute < endMinute {
				active = true
				endTime = atMinute(local, 0, endMinute)
			}
		} else {
			if mask&(1<<(weekday-1)) != 0 && nowMinute >= start {
				active = true
				endTime = atMinute(local, 1, endMinute)
			}
			if mask&(1<<(previous-1)) != 0 && nowMinute < endMinute {
				active = true
				endTime = atMinute(local, 0, endMinute)
			}
		}
		if !active {
			continue
		}
		if best < 0 || effCores(row) < effCores(s.Schedules[best]) {
			best, bestEnd = i, endTime
		}
	}
	if best < 0 {
		return State{}
	}
	row := s.Schedules[best]
	limit := effCores(row)
	return State{
		Active:    true,
		Schedule:  Display(row),
		Until:     bestEnd.Format(time.RFC3339),
		CoreLimit: limit,
	}
}

// effCores is a row's core limit, with the lock's two-core default for a
// row saved without one.
func effCores(row Schedule) int {
	if row.Cores < 1 {
		return 2
	}
	return row.Cores
}

// cutWindow splits a validated HH:MM-HH:MM window into its two halves.
func cutWindow(window string, end bool) string {
	start, suffix, ok := strings.Cut(window, "-")
	if !ok {
		return ""
	}
	if end {
		return suffix
	}
	return start
}

// dayMask turns a day list into the lock's bit mask (Monday is bit 0).
// An EMPTY day list is an all-disabled row: the lock's Serialize drops such
// a row (quiet.go), the contract says an empty day set disables it, and the
// Machines editor can save one, so Evaluate must never count it as active
// every day.
func dayMask(days []string) int {
	if len(days) == 0 {
		return 0
	}
	mask := 0
	for _, day := range days {
		for i, name := range Weekdays {
			if day == name {
				mask |= 1 << i
			}
		}
	}
	return mask
}

// atMinute is the local date offset days from local's date at the given minute past midnight, resolved to the first valid
// instant at or after that wall-clock time: the first occurrence on an overlap and the transition instant on a gap.
func atMinute(local time.Time, dayOffset, minute int) time.Time {
	date := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, dayOffset)
	y, m, d := date.Date()
	return timezone.At(local.Location(), y, m, d, minute/60, minute%60)
}

// Display renders one row the way the lock's schedule string writes it:
// `[days ]HH:MM-HH:MM[/cores]`, the days in weekday order with runs of three
// or more consecutive days compressed to a range (`Mon-Fri`), every day left
// unnamed, and the core limit left out when it is the two-core default.
func Display(row Schedule) string {
	window := row.Window
	// An every-day row (all seven days named) and a row with no day field
	// carry no day prefix, the way the lock's serializer writes them; a
	// partial day set is named, runs compressed to ranges.
	if len(row.Days) > 0 && len(row.Days) < 7 {
		window = displayDays(row.Days) + " " + window
	}
	limit := effCores(row)
	if limit != 2 {
		window += "/" + strconv.Itoa(limit)
	}
	return window
}

// displayDays renders a day set in weekday order, runs of three or more
// consecutive days compressed to inclusive ranges.
func displayDays(days []string) string {
	selected := map[string]bool{}
	for _, day := range days {
		selected[day] = true
	}
	var parts []string
	for i := 0; i < len(Weekdays); {
		if !selected[Weekdays[i]] {
			i++
			continue
		}
		j := i
		for j+1 < len(Weekdays) && selected[Weekdays[j+1]] {
			j++
		}
		switch {
		case j-i >= 2:
			parts = append(parts, Weekdays[i]+"-"+Weekdays[j])
		case j > i:
			parts = append(parts, Weekdays[i]+","+Weekdays[j])
		default:
			parts = append(parts, Weekdays[i])
		}
		i = j + 1
	}
	return strings.Join(parts, ",")
}
