package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func prefsOf(t *testing.T, resp interface {
	Close() error
}, decode func(any) error) map[string]string {
	t.Helper()
	var out struct {
		Preferences map[string]string `json:"preferences"`
	}
	if err := decode(&out); err != nil {
		t.Fatal(err)
	}
	_ = resp.Close()
	return out.Preferences
}

func TestUserPreferencesArePerUserAndValidated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"theme": "light", "inbox_volume": "30", "markdown_mode": "raw"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d", resp.StatusCode)
	}
	got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
	if got["theme"] != "light" || got["inbox_volume"] != "30" || got["markdown_mode"] != "raw" {
		t.Fatalf("put result: %v", got)
	}
	// A later write replaces a value and keeps the others.
	f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"theme": "dark"}}, true).Body.Close()
	resp = f.request("GET", "/api/me/preferences", nil, false)
	got = prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
	if got["theme"] != "dark" || got["inbox_volume"] != "30" || got["markdown_mode"] != "raw" {
		t.Fatalf("after replace: %v", got)
	}
	// Another user sees none of it.
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if p := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); len(p) != 0 {
		t.Fatalf("preferences leaked to another user: %v", p)
	}
	for name, body := range map[string]map[string]string{"unknown name": {"nope": "x"}, "long value": {"theme": strings.Repeat("x", 257)}, "empty": {}} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": body}, true)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("%s: %d", name, resp.StatusCode)
		}
	}
	resp = f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"theme": "light"}}, false)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("missing CSRF: %d", resp.StatusCode)
	}
}

func TestDirectMessageSectionPreferenceIsPerUser(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_dm_section": "0"}}, true)
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); resp.StatusCode != 200 || got["sidebar_dm_section"] != "0" {
		t.Fatalf("saved preference: status=%d value=%v", resp.StatusCode, got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["sidebar_dm_section"] != "" {
		t.Fatalf("other person's preference: %v", got)
	}
	bad := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_dm_section": "sometimes"}}, true)
	bad.Body.Close()
	if bad.StatusCode != 400 {
		t.Fatalf("invalid value status=%d", bad.StatusCode)
	}
}

func TestWinterModePreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	for _, value := range []string{"1", "0"} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"winter_mode": value}}, true)
		got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
		if resp.StatusCode != 200 || got["winter_mode"] != value {
			t.Fatalf("save %q: status=%d preferences=%v", value, resp.StatusCode, got)
		}
	}
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"winter_mode": "yes"}}, true)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("invalid value: %d", resp.StatusCode)
	}
}

func TestLongCodeLinesPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	for _, value := range []string{"scroll", "wrap"} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"long_code_lines": value}}, true)
		got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
		if resp.StatusCode != 200 || got["long_code_lines"] != value {
			t.Fatalf("save %q: status=%d preferences=%v", value, resp.StatusCode, got)
		}
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["long_code_lines"] != "" {
		t.Fatalf("other person's preference: %v", got)
	}
	for _, value := range []string{"", "sideways", "WRAP"} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"long_code_lines": value}}, true)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("invalid %q: status=%d", value, resp.StatusCode)
		}
	}
}

func TestTheManualProjectOrderMayBeLongerThanOtherPreferences(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	order := strings.Repeat("prj_01ABCDEFGHJKMNPQRSTVWXYZ00,", 500) // 15000 bytes: 500 project ids
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_sort": "manual", "sidebar_project_order": order}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("a long project order: %d", resp.StatusCode)
	}
	got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
	if got["sidebar_sort"] != "manual" || got["sidebar_project_order"] != order {
		t.Fatalf("stored: %v", got)
	}
	for name, body := range map[string]map[string]string{
		"an over-long order": {"sidebar_project_order": strings.Repeat("x", 32769)},
		"an over-long sort":  {"sidebar_sort": strings.Repeat("x", 257)},
	} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": body}, true)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("%s: %d", name, resp.StatusCode)
		}
	}
}

// Skipping the offer to set up a harness is the account's choice, kept on the server: it is stored, changed back to 0 once a harness
// exists, read back on the next sign-in, and never seen by another person.
func TestHarnessSetupSkipIsAPerAccountPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	for _, value := range []string{"1", "0"} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"harness_setup_skipped": value}}, true)
		if resp.StatusCode != 200 {
			t.Fatalf("store %q: %d", value, resp.StatusCode)
		}
		if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["harness_setup_skipped"] != value {
			t.Fatalf("stored %q, read back %v", value, got)
		}
	}
	f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"harness_setup_skipped": "1"}}, true).Body.Close()
	resp := f.request("GET", "/api/me/preferences", nil, false)
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["harness_setup_skipped"] != "1" {
		t.Fatalf("the skip is not there on the next read: %v", got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["harness_setup_skipped"] != "" {
		t.Fatalf("the skip leaked to another person: %v", got)
	}
}

// Dismissing the bar that offers browser notifications is the account's choice, kept on the server and never seen by another person.
func TestNotificationBannerDismissalIsAPerAccountPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"notification_banner_dismissed": "1"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("store: %d", resp.StatusCode)
	}
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["notification_banner_dismissed"] != "1" {
		t.Fatalf("stored, read back %v", got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["notification_banner_dismissed"] != "" {
		t.Fatalf("the dismissal leaked to another person: %v", got)
	}
}

// The harness layout choice is gone, but a value stored while it existed stays in the database: reading must keep working. An older
// page may still send the name; it is accepted and dropped without losing the valid preferences sent with it.
func TestRetiredHarnessLayoutPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := f.request("GET", "/api/me", nil, false)
	var user struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&user); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if err := f.db.SetUserPreferences(context.Background(), user.ID, map[string]string{"harness_layout": "b", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	resp := f.request("GET", "/api/me/preferences", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("get with a stored retired value: %d", resp.StatusCode)
	}
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["theme"] != "dark" || got["harness_layout"] != "b" {
		t.Fatalf("read back %v", got)
	}
	// Sent with a valid name: 200, the valid one is stored, the retired one is dropped (the stored "b" is not replaced).
	put := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"harness_layout": "c", "theme": "light"}}, true)
	if put.StatusCode != 200 {
		t.Fatalf("a retired name next to a valid one: %d", put.StatusCode)
	}
	if got := prefsOf(t, put.Body, json.NewDecoder(put.Body).Decode); got["theme"] != "light" || got["harness_layout"] != "b" {
		t.Fatalf("after put %v", got)
	}
	// Sent alone: still 200, nothing changes.
	alone := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"harness_layout": "a"}}, true)
	if alone.StatusCode != 200 {
		t.Fatalf("a retired name alone: %d", alone.StatusCode)
	}
	if got := prefsOf(t, alone.Body, json.NewDecoder(alone.Body).Decode); got["theme"] != "light" || got["harness_layout"] != "b" {
		t.Fatalf("after put alone %v", got)
	}
	// An unknown name is still refused.
	bad := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"nonsense": "x"}}, true)
	defer bad.Body.Close()
	if bad.StatusCode != 400 {
		t.Fatalf("an unknown name: %d", bad.StatusCode)
	}
}

// Whether desktop notifications show the start of a message is a personal preference kept on the server, never seen by another person.
func TestNotificationTextIsAPerAccountPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"notification_text": "1"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("store: %d", resp.StatusCode)
	}
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["notification_text"] != "1" {
		t.Fatalf("stored, read back %v", got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["notification_text"] != "" {
		t.Fatalf("the choice leaked to another person: %v", got)
	}
}

// Whether the room list previews the last message under every room is a personal preference kept on the server, never seen by another person.
func TestSidebarPreviewIsAPerAccountPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_preview": "1"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("store: %d", resp.StatusCode)
	}
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["sidebar_preview"] != "1" {
		t.Fatalf("stored, read back %v", got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["sidebar_preview"] != "" {
		t.Fatalf("the choice leaked to another person: %v", got)
	}
}

// The room list had A/B/C layouts behind a setting; the current list is the only one. A value stored while the choice existed stays in
// the database and is read back, and a page that still sends the name (even with a value the choice never allowed) has it accepted and
// dropped without losing the valid preferences sent with it.
func TestRetiredSidebarLayoutPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := f.request("GET", "/api/me", nil, false)
	var user struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&user); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if err := f.db.SetUserPreferences(context.Background(), user.ID, map[string]string{"sidebar_layout": "b", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"c", "unknown"} {
		put := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_layout": value, "theme": "light"}}, true)
		if put.StatusCode != 200 {
			t.Fatalf("a stale page sending sidebar_layout=%s is refused: %d", value, put.StatusCode)
		}
		if got := prefsOf(t, put.Body, json.NewDecoder(put.Body).Decode); got["theme"] != "light" || got["sidebar_layout"] != "b" {
			t.Fatalf("sidebar_layout=%s: the valid preference is lost or the retired value changed: %v", value, got)
		}
	}
}

// The project status pill had A/B/C/D display variants; A is now the only one. A value stored while the choice existed stays in the
// database and is read back, and a page that still sends the name has it accepted and dropped without losing the valid preferences
// sent with it.
func TestRetiredSidebarStatusVariantPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := f.request("GET", "/api/me", nil, false)
	var user struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&user); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if err := f.db.SetUserPreferences(context.Background(), user.ID, map[string]string{"sidebar_status_variant": "d", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	resp := f.request("GET", "/api/me/preferences", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("get with a stored retired value: %d", resp.StatusCode)
	}
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["theme"] != "dark" || got["sidebar_status_variant"] != "d" {
		t.Fatalf("read back %v", got)
	}
	// Sent with a valid name: 200, the valid one is stored, the retired one is dropped (the stored "d" is not replaced).
	put := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_status_variant": "b", "theme": "light"}}, true)
	if put.StatusCode != 200 {
		t.Fatalf("a retired name next to a valid one: %d", put.StatusCode)
	}
	if got := prefsOf(t, put.Body, json.NewDecoder(put.Body).Decode); got["theme"] != "light" || got["sidebar_status_variant"] != "d" {
		t.Fatalf("after put %v", got)
	}
	// Sent alone: still 200, nothing changes.
	alone := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"sidebar_status_variant": "a"}}, true)
	if alone.StatusCode != 200 {
		t.Fatalf("a retired name alone: %d", alone.StatusCode)
	}
	if got := prefsOf(t, alone.Body, json.NewDecoder(alone.Body).Decode); got["theme"] != "light" || got["sidebar_status_variant"] != "d" {
		t.Fatalf("after put alone %v", got)
	}
}

// The thread panel's order choice (tree or time) is gone, the tree being the only look, but a value stored while it existed stays in the database and is read back, and a page that
// still sends the name has it accepted and dropped without losing the valid preferences sent with it.
func TestRetiredThreadOrderPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := f.request("GET", "/api/me", nil, false)
	var user struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&user); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if err := f.db.SetUserPreferences(context.Background(), user.ID, map[string]string{"thread_order": "time", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	put := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"thread_order": "tree", "theme": "light"}}, true)
	if put.StatusCode != 200 {
		t.Fatalf("a retired name next to a valid one: %d", put.StatusCode)
	}
	if got := prefsOf(t, put.Body, json.NewDecoder(put.Body).Decode); got["theme"] != "light" || got["thread_order"] != "time" {
		t.Fatalf("the valid one is stored, the retired one is dropped (the stored value is not replaced): %v", got)
	}
}

// The message layout preference is retired with layout A (every message now sits on the left): an older page may still send the name, and a
// value stored while the choice existed stays in the database and is ignored harmlessly.
func TestMessageLayoutIsRetired(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	me := f.request("GET", "/api/me", nil, false)
	var user struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&user); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if err := f.db.SetUserPreferences(context.Background(), user.ID, map[string]string{"message_layout": "a", "theme": "dark"}); err != nil {
		t.Fatal(err)
	}
	// Sent with a valid name: 200, the valid one is stored, the retired one is dropped (the stored "a" is not replaced).
	put := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"message_layout": "b", "theme": "light"}}, true)
	if put.StatusCode != 200 {
		t.Fatalf("a retired name next to a valid one: %d", put.StatusCode)
	}
	if got := prefsOf(t, put.Body, json.NewDecoder(put.Body).Decode); got["theme"] != "light" || got["message_layout"] != "a" {
		t.Fatalf("the valid one is stored, the retired one is dropped (the stored value is not replaced): %v", got)
	}
}

// Whether a person joins every chat between agents they may join is a personal preference kept on the server, never seen by another person.
func TestJoinAgentChatsIsAPerAccountPreference(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "second")
	bad := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"join_agent_chats": "yes"}}, true)
	defer bad.Body.Close()
	if bad.StatusCode != 400 {
		t.Fatalf("a value that is not 0 or 1: %d", bad.StatusCode)
	}
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"join_agent_chats": "1"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("store: %d", resp.StatusCode)
	}
	if got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode); got["join_agent_chats"] != "1" {
		t.Fatalf("stored, read back %v", got)
	}
	other := f.requestAs(t, cookie, csrf, "GET", "/api/me/preferences", nil)
	if got := prefsOf(t, other.Body, json.NewDecoder(other.Body).Decode); got["join_agent_chats"] != "" {
		t.Fatalf("the choice leaked to another person: %v", got)
	}
}

func TestTimePreferenceRoundTrip(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	// The date and time settings save and read back: the zone, the format and the hour override, each validated.
	resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{
		"time_zone": "Europe/Prague", "time_format": "cs-CZ", "time_hour12": "24", "browser_time_zone": "America/New_York"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("put: %d", resp.StatusCode)
	}
	got := prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
	if got["time_zone"] != "Europe/Prague" || got["time_format"] != "cs-CZ" || got["time_hour12"] != "24" || got["browser_time_zone"] != "America/New_York" {
		t.Fatalf("put result: %v", got)
	}
	// The browser default is the empty string, and it reads back as stored.
	resp = f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{
		"time_zone": "", "time_format": "", "time_hour12": ""}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("put empty: %d", resp.StatusCode)
	}
	resp.Body.Close()
	for name, value := range map[string]string{
		"unknown zone":    "Mars/Olympus",
		"zone too long":   "Europe/" + strings.Repeat("x", 60),
		"bad locale":      "cs_CZ!!",
		"bad hour choice": "13",
		"locale too long": strings.Repeat("c", 40),
	} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"time_zone": value, "time_format": value, "time_hour12": value}}, true)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("%s (%q): %d, want 400", name, value, resp.StatusCode)
		}
	}
	// The zone choices the agents fall back to keep their own validations: a browser zone is held to the same IANA check.
	resp = f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"browser_time_zone": "Not/AZone"}}, true)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("bad browser zone: %d", resp.StatusCode)
	}
	// Zones time.LoadLocation accepts but the browser's Intl rejects are refused, for both the display zone and the reported one.
	for _, zone := range []string{"Local", "Factory", "posixrules", "posix/UTC", "right/UTC"} {
		for _, name := range []string{"time_zone", "browser_time_zone"} {
			resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{name: zone}}, true)
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Fatalf("%s %q: %d, want 400", name, zone, resp.StatusCode)
			}
		}
	}
	// time_format takes RFC 5646 langtag values: variants, extensions and private use are allowed, malformed tags are not.
	// Intl also refuses a four-letter language subtag, a repeated singleton and a repeated variant, so those are malformed here too.
	for _, tag := range []string{"en-US-Latn", "abc-def", "ab-cd-ef", "en-GB-oed", "en_US", "en--US", "en-abcdefghi", "en-" + strings.Repeat("a", 62),
		"abcd", "abcd-US", "en-u-ca-gregory-U-nu-latn", "sl-rozaj-ROZAJ"} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"time_format": tag}}, true)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Fatalf("time_format %q: %d, want 400", tag, resp.StatusCode)
		}
	}
	for _, tag := range []string{"cs-CZ", "en-GB", "en-US", "en", "zh-Hans-CN", "de-419", "ca-ES-valencia", "de-DE-u-nu-latn"} {
		resp := f.request("PUT", "/api/me/preferences", map[string]any{"preferences": map[string]string{"time_format": tag}}, true)
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("time_format %q: %d, want 200", tag, resp.StatusCode)
		}
	}
	// A previously stored invalid zone reads back as unset rather than breaking the page.
	me := f.request("GET", "/api/me", nil, false)
	var user struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(me.Body).Decode(&user); err != nil {
		t.Fatal(err)
	}
	me.Body.Close()
	if err := f.db.SetUserPreferences(context.Background(), user.ID, map[string]string{"time_zone": "Local", "browser_time_zone": "Local"}); err != nil {
		t.Fatal(err)
	}
	resp = f.request("GET", "/api/me/preferences", nil, false)
	got = prefsOf(t, resp.Body, json.NewDecoder(resp.Body).Decode)
	if got["time_zone"] != "" || got["browser_time_zone"] != "" {
		t.Fatalf("stored invalid zones should read back unset: %v", got)
	}
}
