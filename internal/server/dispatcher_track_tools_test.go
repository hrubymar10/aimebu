package server

import (
	"net/http"
	"strings"
	"testing"
)

func TestAgentCreateRoomRefusesRoutingTitles(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.reassignAgent(t, "role_leader_default", "createroomlead")
	for i, title := range []string{"routing", "routing-alpha", " Routing-Beta "} {
		resp := f.toolPost(t, "/api/agent/rooms", leadKey, "routing-title-refusal-"+string(rune('a'+i)), map[string]any{"title": title})
		body := string(mustBody(t, resp))
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(body, `"invalid_request"`) {
			t.Fatalf("create_room title %q = %d %s; want 400 invalid_request", title, resp.StatusCode, body)
		}
	}
	resp := f.toolPost(t, "/api/agent/rooms", leadKey, "ordinary-title-allowed", map[string]any{"title": "ordinary task"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("ordinary create_room = %d %s; want 201", resp.StatusCode, mustBody(t, resp))
	}
	resp.Body.Close()
}
