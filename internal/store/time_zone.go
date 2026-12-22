package store

import "github.com/hrubymar10/aimebu/v2/internal/timezone"

// ValidTimeZone reports whether value is a browser-compatible IANA zone: one time.LoadLocation resolves and the
// browser's Intl accepts, within the preference length limit. Empty means the browser's own zone and is not valid here.
func ValidTimeZone(value string) bool {
	return timezone.Valid(value)
}
