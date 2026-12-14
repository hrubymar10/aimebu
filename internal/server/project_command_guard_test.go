package server

import (
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/commandguard"
)

// The project's command guard is saved, read back, and refused when it is over the limit, leaving what was stored alone. The setting is a
// project setting like the commit guard's, so it goes through the same route (docs/api.md).
func TestProjectCommandGuardSetting(t *testing.T) {
	b := newCommitGuardFixture(t)
	text := "# the overnight hang\n*cargo test*\n"
	resp := b.request("PUT", "/api/projects/"+b.project.ID+"/settings", map[string]string{"command_guard_patterns": text}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("save: %d", resp.StatusCode)
	}
	var saved struct {
		CommandGuardPatterns string `json:"command_guard_patterns"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.CommandGuardPatterns != text {
		t.Fatalf("saved %q %v", saved.CommandGuardPatterns, err)
	}
	resp.Body.Close()

	resp = b.request("GET", "/api/projects/"+b.project.ID+"/settings", nil, false)
	saved.CommandGuardPatterns = ""
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.CommandGuardPatterns != text {
		t.Fatalf("reload %q %v", saved.CommandGuardPatterns, err)
	}
	resp.Body.Close()

	resp = b.request("PUT", "/api/projects/"+b.project.ID+"/settings", map[string]string{"command_guard_patterns": strings.Repeat("x", commandguard.MaxSettingBytes+1)}, true)
	var refusal struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&refusal); resp.StatusCode != 400 || err != nil || refusal.Error != "invalid_request" || !strings.Contains(refusal.Message, "command_guard_patterns") {
		t.Fatalf("oversized setting: %d %+v %v", resp.StatusCode, refusal, err)
	}
	resp.Body.Close()

	resp = b.request("GET", "/api/projects/"+b.project.ID+"/settings", nil, false)
	saved.CommandGuardPatterns = ""
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.CommandGuardPatterns != text {
		t.Fatalf("the refused save changed the setting: %q %v", saved.CommandGuardPatterns, err)
	}
	resp.Body.Close()
}

// A pattern may not contain a comma: Claude carries the patterns as one comma-joined --disallowedTools value, so a comma inside a pattern
// would end that entry there and deny something the person did not write. The save answers 400 naming the line, and stores nothing.
func TestProjectCommandGuardSettingRefusesAComma(t *testing.T) {
	b := newCommitGuardFixture(t)
	resp := b.request("PUT", "/api/projects/"+b.project.ID+"/settings", map[string]string{"command_guard_patterns": "*cargo test*\ngo test,a\n"}, true)
	var refusal struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&refusal); resp.StatusCode != 400 || err != nil || refusal.Error != "invalid_request" ||
		!strings.Contains(refusal.Message, "command_guard_patterns") || !strings.Contains(refusal.Message, "comma") || !strings.Contains(refusal.Message, "line 2") {
		t.Fatalf("comma pattern: %d %+v %v", resp.StatusCode, refusal, err)
	}
	resp.Body.Close()

	resp = b.request("GET", "/api/projects/"+b.project.ID+"/settings", nil, false)
	var saved struct {
		CommandGuardPatterns string `json:"command_guard_patterns"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&saved); err != nil || saved.CommandGuardPatterns != "" {
		t.Fatalf("the refused save changed the setting: %q %v", saved.CommandGuardPatterns, err)
	}
	resp.Body.Close()
}
