package server

import (
	"net/http"
	"regexp"
	"strconv"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// localeTagPattern accepts a BCP 47-style regional tag the settings picker offers (cs-CZ, en-GB), not any Unicode locale.
var localeTagPattern = regexp.MustCompile(`^[a-zA-Z]{2,3}(-[A-Za-z0-9]{2,8}){0,3}$`)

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
			if _, err := time.LoadLocation(value); err != nil {
				apiError(w, 400, "invalid_preferences", name+" is not an IANA time zone")
				return
			}
		}
		if name == "time_format" && value != "" && !localeTagPattern.MatchString(value) {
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
