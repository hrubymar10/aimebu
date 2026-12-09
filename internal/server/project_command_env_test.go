package server

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// The project's "Environment passed to commands" setting round-trips through the project-settings route, refuses a bad list with a message
// that names the name, and an agent token is refused at the route: choosing which of the supervisor's variables reach an agent's jobs is a
// person's decision (the setting round-trip is red on the parent, which silently ignored the unknown field).
func TestProjectCommandEnvSettingRoute(t *testing.T) {
	f := newFixture(t)
	f.seed()
	_, agentKey := f.createToolAgentNamed(t, "role_worker_default", "envworker")

	put := func(body map[string]any) (int, string) {
		t.Helper()
		resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/settings", body, true)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(data)
	}
	if code, body := put(map[string]any{"command_env_names": "GOPATH,GOCACHE,GOPROXY"}); code != 200 || !strings.Contains(body, `"command_env_names":"GOPATH,GOCACHE,GOPROXY"`) {
		t.Fatalf("save: %d %q", code, body)
	}
	resp := f.request(http.MethodGet, "/api/projects/"+f.project.ID+"/settings", nil, false)
	var settings struct {
		CommandEnvNames string `json:"command_env_names"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&settings); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if settings.CommandEnvNames != "GOPATH,GOCACHE,GOPROXY" {
		t.Fatalf("read back %q", settings.CommandEnvNames)
	}
	if code, body := put(map[string]any{"command_env_names": "GITHUB_TOKEN"}); code != 400 || !strings.Contains(body, "secret") {
		t.Fatalf("secret name: %d %q", code, body)
	}
	if code, body := put(map[string]any{"command_env_names": "GOPATH,GOPATH"}); code != 400 {
		t.Fatalf("duplicate: %d %q", code, body)
	}
	// An agent token, a real one, is refused at the auth layer: the route takes a person's session, and no cookie means 401 before anything
	// else runs.
	req, err := http.NewRequest(http.MethodPut, f.http.URL+"/api/projects/"+f.project.ID+"/settings", strings.NewReader(`{"command_env_names":"GOPATH"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+agentKey)
	resp2, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusUnauthorized {
		t.Fatalf("an agent token answered %d, want 401", resp2.StatusCode)
	}
}
