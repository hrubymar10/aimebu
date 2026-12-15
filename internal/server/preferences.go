package server

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// validLocaleTag accepts the RFC 5646 langtag grammar: language, optional script, optional region, any number of
// variants and extensions, and an optional private-use part, capped at 64 bytes. Every accepted tag is structurally
// valid for the browser's Intl.
func validLocaleTag(tag string) bool {
	if tag == "" || len(tag) > 64 {
		return false
	}
	parts := strings.Split(tag, "-")
	for _, part := range parts {
		if part == "" {
			return false
		}
	}
	isAlpha := func(s string) bool { return allIn(s, isASCIIAlpha) }
	isDigit := func(s string) bool { return allIn(s, isASCIIDigit) }
	isAlnum := func(s string) bool { return allIn(s, isASCIIAlnum) }
	i := 0
	// The language subtag is alpha{2,3} or alpha{5,8} (UTS 35): Intl rejects a four-letter one.
	if i >= len(parts) || !isAlpha(parts[i]) || !validLocaleLanguageLength(len(parts[i])) {
		return false
	}
	i++
	if i < len(parts) && len(parts[i]) == 4 && isAlpha(parts[i]) {
		i++
	}
	if i < len(parts) && ((len(parts[i]) == 2 && isAlpha(parts[i])) || (len(parts[i]) == 3 && isDigit(parts[i]))) {
		i++
	}
	// Intl rejects a repeated variant and a repeated singleton, compared without case.
	seenVariants := map[string]bool{}
	for i < len(parts) && validLocaleVariant(parts[i], isAlnum) {
		variant := strings.ToLower(parts[i])
		if seenVariants[variant] {
			return false
		}
		seenVariants[variant] = true
		i++
	}
	seenSingletons := map[string]bool{}
	for i < len(parts) && len(parts[i]) == 1 && isAlnum(parts[i]) && parts[i] != "x" && parts[i] != "X" {
		singleton := strings.ToLower(parts[i])
		if seenSingletons[singleton] {
			return false
		}
		seenSingletons[singleton] = true
		i++
		start := i
		for i < len(parts) && len(parts[i]) >= 2 && len(parts[i]) <= 8 && isAlnum(parts[i]) {
			i++
		}
		if i == start {
			return false
		}
	}
	if i < len(parts) && (parts[i] == "x" || parts[i] == "X") {
		i++
		start := i
		for i < len(parts) && len(parts[i]) >= 1 && len(parts[i]) <= 8 && isAlnum(parts[i]) {
			i++
		}
		if i == start {
			return false
		}
	}
	return i == len(parts)
}

// validLocaleLanguageLength reports whether a language subtag of n letters is one Intl accepts: two or three, or five to eight.
func validLocaleLanguageLength(n int) bool {
	return n == 2 || n == 3 || (n >= 5 && n <= 8)
}

func validLocaleVariant(part string, isAlnum func(string) bool) bool {
	if !isAlnum(part) {
		return false
	}
	if len(part) >= 5 && len(part) <= 8 {
		return true
	}
	return len(part) == 4 && isASCIIDigit(part[0])
}

func allIn(s string, ok func(byte) bool) bool {
	for i := 0; i < len(s); i++ {
		if !ok(s[i]) {
			return false
		}
	}
	return true
}

func isASCIIAlpha(b byte) bool { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' }
func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }
func isASCIIAlnum(b byte) bool { return isASCIIAlpha(b) || isASCIIDigit(b) }

// userPrefNames are the personal interface preferences the server keeps per user. Layout state that belongs to one device
// (panel widths, collapsed rooms) stays in the browser.
var userPrefNames = map[string]bool{"theme": true, "winter_mode": true, "inbox_muted": true, "inbox_sound": true, "inbox_volume": true,
	"system_events": true, "debug_inspector": true, "markdown_mode": true, "long_code_lines": true, "composer_formatting": true, "sidebar_sort": true, "sidebar_project_order": true, "sidebar_dm_section": true,
	"harness_setup_skipped": true, "notification_banner_dismissed": true,
	"notification_text": true, "sidebar_preview": true, store.JoinAgentChatsPref: true, "onboarding_step": true,
	// How the person's dates and times render (web/js/time.js), and the zone their browser last reported (the agents'
	// fallback when no zone is chosen; app.js reports it at sign-in). An empty value means the browser's own choice.
	"time_zone": true, "time_format": true, "time_hour12": true, "browser_time_zone": true}

// retiredPreferences are names an older page may still send (a cached tab, the bulk upload of a sign-in). They are accepted and
// dropped, so one stale name never makes the server refuse the other preferences sent with it. A value stored under one earlier is
// left alone and still read back.
var retiredPreferences = map[string]bool{"harness_layout": true, "thread_order": true, "message_layout": true, "sidebar_status_variant": true, "sidebar_layout": true}

// userPrefMax is how long a value may be; most are a word or a number, the manual project order is a list of ids.
const userPrefMaxDefault = 256

var userPrefMax = map[string]int{"sidebar_project_order": 32768}

func userPrefLimit(name string) int {
	if limit, ok := userPrefMax[name]; ok {
		return limit
	}
	return userPrefMaxDefault
}

// GET /api/me/preferences: the signed-in user's stored preferences.
func (s *Server) preferencesGet(w http.ResponseWriter, r *http.Request) {
	prefs, err := s.Store.UserPreferences(r.Context(), userID(r))
	if err != nil {
		fail(w, err)
		return
	}
	for _, name := range []string{"time_zone", "browser_time_zone"} {
		if prefs[name] != "" && !store.ValidTimeZone(prefs[name]) {
			prefs[name] = ""
		}
	}
	writeJSON(w, 200, map[string]any{"preferences": prefs})
}

// PUT /api/me/preferences {"preferences": {name: value}}: stores the given preferences and returns all of them. Unknown names and
// values over their limit (256 bytes; 32768 for the manual project order) are refused as a whole; retired names are dropped.
func (s *Server) preferencesPut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Preferences map[string]string `json:"preferences"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	retired := false
	for name := range req.Preferences {
		if retiredPreferences[name] {
			delete(req.Preferences, name)
			retired = true
		}
	}
	if retired && len(req.Preferences) == 0 {
		s.preferencesGet(w, r)
		return
	}
	if len(req.Preferences) == 0 || len(req.Preferences) > len(userPrefNames) {
		apiError(w, 400, "invalid_preferences", "send between one and "+strconv.Itoa(len(userPrefNames))+" preferences")
		return
	}
	for name, value := range req.Preferences {
		if !userPrefNames[name] {
			apiError(w, 400, "invalid_preferences", "not a known preference: "+name)
			return
		}
		if len(value) > userPrefLimit(name) {
			apiError(w, 400, "invalid_preferences", "the value of "+name+" is too long")
			return
		}
		if name == "sidebar_dm_section" && value != "0" && value != "1" {
			apiError(w, 400, "invalid_preferences", "sidebar_dm_section must be 0 or 1")
			return
		}
		if name == store.JoinAgentChatsPref && value != "0" && value != "1" {
			apiError(w, 400, "invalid_preferences", store.JoinAgentChatsPref+" must be 0 or 1")
			return
		}
		if name == "winter_mode" && value != "0" && value != "1" {
			apiError(w, 400, "invalid_preferences", "winter_mode must be 0 or 1")
			return
		}
		if name == "long_code_lines" && value != "scroll" && value != "wrap" {
			apiError(w, 400, "invalid_preferences", "long_code_lines must be scroll or wrap")
			return
		}
		if (name == "time_zone" || name == "browser_time_zone") && value != "" {
			if len(value) > 64 {
				apiError(w, 400, "invalid_preferences", name+" is too long for an IANA zone")
				return
			}
			if !store.ValidTimeZone(value) {
				apiError(w, 400, "invalid_preferences", name+" is not a browser IANA time zone")
				return
			}
		}
		if name == "time_format" && value != "" && !validLocaleTag(value) {
			apiError(w, 400, "invalid_preferences", "time_format is not a locale tag")
			return
		}
		if name == "time_hour12" && value != "" && value != "12" && value != "24" {
			apiError(w, 400, "invalid_preferences", "time_hour12 must be 12 or 24")
			return
		}
	}
	if err := s.Store.SetUserPreferences(r.Context(), userID(r), req.Preferences); err != nil {
		fail(w, err)
		return
	}
	s.preferencesGet(w, r)
}
