package server

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// TestSpawnUnknownRoleAnswersRoleKeys drives both spawn entries that take a
// role key — the person's room route and the spawn_agent tool — with a role
// key no live role has: both answer 400 unknown_role and name the keys that
// exist, instead of a bare 404.
func TestSpawnUnknownRoleAnswersRoleKeys(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	person := func(key string) (int, map[string]any) {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"role_key": "nope", "tool": "fake", "variant": "test", "model": "test"})
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", f.csrf)
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(f.cookie)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var raw map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&raw)
		return resp.StatusCode, raw
	}
	if status, raw := person("unknown-role-person"); status != http.StatusBadRequest || raw["error"] != "unknown_role" {
		t.Fatalf("person spawn with an unknown role: %d %+v", status, raw)
	} else if message, _ := raw["message"].(string); !strings.Contains(message, `unknown role "nope"`) ||
		!strings.Contains(message, "worker") || !strings.Contains(message, "leader") {
		t.Fatalf("the refusal must name the role keys that exist: %+v", raw)
	}
	// Without an explicit harness choice the role default lookup refuses the same way.
	body, _ := json.Marshal(map[string]string{"role_key": "nope"})
	req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", f.csrf)
	req.Header.Set("Idempotency-Key", "unknown-role-person-default")
	req.AddCookie(f.cookie)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&raw)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || raw["error"] != "unknown_role" {
		t.Fatalf("person spawn without a harness choice: %d %+v", resp.StatusCode, raw)
	}
	// The spawn_agent tool answers the same way, with and without an explicit choice.
	lead, key := f.createToolAgent(t, "role_leader_default")
	_ = lead
	args := func(requestKey string, extra map[string]any) map[string]any {
		out := map[string]any{"room_id": f.room.ID, "role_key": "nope", "request_key": requestKey}
		for name, value := range extra {
			out[name] = value
		}
		return out
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("unknown-role-tool", map[string]any{"tool": "fake", "variant": "test", "model": "test"})); !failed ||
		!strings.Contains(text, "HTTP 400") || !strings.Contains(text, "unknown_role") || !strings.Contains(text, "worker") {
		t.Fatalf("spawn_agent with an unknown role: failed=%v %s", failed, text)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("unknown-role-tool-default", nil)); !failed ||
		!strings.Contains(text, "HTTP 400") || !strings.Contains(text, "unknown_role") {
		t.Fatalf("spawn_agent without a harness choice: failed=%v %s", failed, text)
	}
}
