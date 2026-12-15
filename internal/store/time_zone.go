package store

import (
	"strings"
	"time"
)

// browserZoneNames are names time.LoadLocation resolves that the browser's Intl rejects: Go's Local alias and the tzdata
// helper files. They are refused so a stored value can always be passed to Intl.
var browserZoneNames = map[string]bool{"Local": true, "Factory": true, "posixrules": true}

// ValidTimeZone reports whether value is a browser-compatible IANA zone: one time.LoadLocation resolves and the
// browser's Intl accepts, within the preference length limit. Empty means the browser's own zone and is not valid here.
func ValidTimeZone(value string) bool {
	if value == "" || len(value) > 64 {
		return false
	}
	if browserZoneNames[value] || strings.HasPrefix(value, "posix/") || strings.HasPrefix(value, "right/") {
		return false
	}
	_, err := time.LoadLocation(value)
	return err == nil
}
