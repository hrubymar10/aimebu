package quiet

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

var Weekdays = []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

type Schedule struct {
	Days   []string `json:"days"`
	Window string   `json:"window"`
	Cores  int      `json:"cores"`
}

type Settings struct {
	Schedules []Schedule `json:"schedules"`
	TimeZone  string     `json:"time_zone"`
}

func Minute(s string) (int, bool) {
	if len(s) != 4 && len(s) != 5 {
		return 0, false
	}
	hour, minute, ok := strings.Cut(s, ":")
	if !ok || len(minute) != 2 || len(hour) < 1 || len(hour) > 2 {
		return 0, false
	}
	for _, c := range hour + minute {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	h := int(hour[len(hour)-1] - '0')
	if len(hour) == 2 {
		h += 10 * int(hour[0]-'0')
	}
	m := 10*int(minute[0]-'0') + int(minute[1]-'0')
	return h*60 + m, h < 24 && m < 60
}

func ValidWindow(window string) bool {
	start, end, ok := strings.Cut(window, "-")
	_, a := Minute(start)
	_, b := Minute(end)
	return ok && a && b
}

func Validate(s Settings) error {
	if s.TimeZone != "" {
		if s.TimeZone == "Local" {
			return fmt.Errorf("unknown IANA time zone %q", s.TimeZone)
		}
		if _, err := time.LoadLocation(s.TimeZone); err != nil {
			return fmt.Errorf("unknown IANA time zone %q", s.TimeZone)
		}
	}
	for i, row := range s.Schedules {
		if !ValidWindow(row.Window) {
			return fmt.Errorf("quiet hours row %d: window must be HH:MM-HH:MM", i+1)
		}
		if row.Cores < 1 {
			return fmt.Errorf("quiet hours row %d: cores must be at least 1", i+1)
		}
		seen := map[string]bool{}
		for _, day := range row.Days {
			valid := false
			for _, name := range Weekdays {
				if day == name {
					valid = true
					break
				}
			}
			if !valid || seen[day] {
				return fmt.Errorf("quiet hours row %d: invalid or repeated day %q", i+1, day)
			}
			seen[day] = true
		}
	}
	return nil
}

// Serialize uses the legacy HH:MM-HH:MM form whenever the policy has one
// effective all-day, two-core row. Older checkout scripts accept that form.
// The caller validates first; an empty day set and an equal-endpoint window are off.
func Serialize(s Settings) string {
	var entries []string
	for _, row := range s.Schedules {
		if len(row.Days) == 0 || !ValidWindow(row.Window) {
			continue
		}
		start, end, _ := strings.Cut(row.Window, "-")
		a, _ := Minute(start)
		b, _ := Minute(end)
		if a == b {
			continue
		}
		selected := map[string]bool{}
		for _, day := range row.Days {
			selected[day] = true
		}
		var days []string
		for _, day := range Weekdays {
			if selected[day] {
				days = append(days, day)
			}
		}
		if len(days) == 0 {
			continue
		}
		entry := row.Window
		if len(days) < 7 {
			entry = strings.Join(days, ",") + " " + entry
		}
		if row.Cores != 2 {
			entry += "/" + strconv.Itoa(row.Cores)
		}
		entries = append(entries, entry)
	}
	return strings.Join(entries, ";")
}
