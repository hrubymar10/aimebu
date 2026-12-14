package server

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// agentListAnswer is the list_agents answer as the tool reads it.
type agentListAnswer struct {
	Agents     []store.ProjectAgent `json:"agents"`
	HasMore    bool                 `json:"has_more"`
	NextCursor string               `json:"next_cursor"`
}

func (f *fixture) listAgents(t *testing.T, key, query string) agentListAnswer {
	t.Helper()
	path := "/api/agent/agents"
	if query != "" {
		path += "?" + query
	}
	resp := f.toolRequest(t, path, key)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list_agents %q: %d", query, resp.StatusCode)
	}
	var out agentListAnswer
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("list_agents %q: %v", query, err)
	}
	return out
}

// list_agents is a page, not the whole project: a project's agent list once carried every agent it had (983 agents, ~174k characters,
// a body the client truncated into a file). The default page leaves out only the stopped agents (a paused, not-accepting agent still
// holds a slot against the live-agents limit and stays visible), include_stopped:true adds them back, and the cursor walks the rest in
// a stable creation order, so consecutive pages repeat no agent and skip none. No page of any project carries another project's agent.
func TestListAgentsHidesStoppedAgentsAndPagesStably(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgent(t, "role_leader_default")
	var workers []store.Agent
	for i := 0; i < 4; i++ {
		agent, _ := f.createToolAgentNamed(t, "role_worker_default", fmt.Sprintf("pager%d", i))
		workers = append(workers, agent)
	}
	paused, _ := f.createToolAgentNamed(t, "role_worker_default", "pauser")
	stopped, _ := f.createToolAgentNamed(t, "role_worker_default", "stopper")
	_, foreign := f.otherProjectAgent(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE agent SET desired='not_accepting',desired_rev=desired_rev+1 WHERE id=?`, paused.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE agent SET desired='stopped',desired_rev=desired_rev+1 WHERE id=?`, stopped.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ids := func(answer agentListAnswer) map[string]bool {
		out := map[string]bool{}
		for _, agent := range answer.Agents {
			out[agent.ID] = true
		}
		return out
	}

	// The default page: the stopped agent is gone, the paused one is not.
	plain := f.listAgents(t, key, "")
	seen := ids(plain)
	if seen[stopped.ID] {
		t.Fatalf("a stopped agent is in the default page: %+v", plain.Agents)
	}
	if !seen[paused.ID] {
		t.Fatalf("a paused agent is missing from the default page: %+v", plain.Agents)
	}
	for _, worker := range workers {
		if !seen[worker.ID] {
			t.Fatalf("agent %s is missing from the default page: %+v", worker.Slug, plain.Agents)
		}
	}
	if seen[foreign.ID] {
		t.Fatalf("another project's agent is in the page: %+v", plain.Agents)
	}
	if plain.HasMore || plain.NextCursor != "" {
		t.Fatalf("a short page says it has more: has_more=%t cursor=%q", plain.HasMore, plain.NextCursor)
	}

	// include_stopped:true is the only way back to the stopped agent.
	everything := f.listAgents(t, key, "include_stopped=true")
	if !ids(everything)[stopped.ID] {
		t.Fatalf("include_stopped left the stopped agent out: %+v", everything.Agents)
	}
	for _, agent := range everything.Agents {
		if agent.ID == foreign.ID {
			t.Fatalf("another project's agent is in the page: %+v", agent)
		}
	}

	// Walk the pages with a small limit: the pages together must be exactly the one-page answer, in order, each agent once.
	reference := f.listAgents(t, key, "include_stopped=true&limit=200")
	want := make([]string, 0, len(reference.Agents))
	for _, agent := range reference.Agents {
		want = append(want, agent.ID)
	}
	if len(want) < 6 {
		t.Fatalf("reference page too short to page through: %d agents", len(want))
	}
	var walked []string
	cursor, pages := "", 0
	for {
		query := "include_stopped=true&limit=2"
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		page := f.listAgents(t, key, query)
		pages++
		if pages > 50 {
			t.Fatal("paging never ended")
		}
		if len(page.Agents) > 2 {
			t.Fatalf("page %d holds %d agents, more than its limit", pages, len(page.Agents))
		}
		for _, agent := range page.Agents {
			walked = append(walked, agent.ID)
		}
		if !page.HasMore {
			if page.NextCursor != "" {
				t.Fatalf("the last page carries a cursor: %q", page.NextCursor)
			}
			break
		}
		if page.NextCursor == "" || len(page.Agents) != 2 {
			t.Fatalf("page %d says it has more but returned %d agents and cursor %q", pages, len(page.Agents), page.NextCursor)
		}
		cursor = page.NextCursor
	}
	if pages < 2 {
		t.Fatalf("the walk of %d agents took %d pages", len(want), pages)
	}
	if !slices.Equal(walked, want) {
		t.Fatalf("paged walk=%v\none page=%v", walked, want)
	}

	// A cursor this tool did not mint, and the two bounds a page must respect, are refused by name.
	for _, query := range []string{
		"cursor=" + url.QueryEscape("not a cursor"),
		"cursor=" + url.QueryEscape("YWJj"),
		"limit=0",
		"limit=201",
		"include_stopped=maybe",
	} {
		resp := f.toolRequest(t, "/api/agent/agents?"+query, key)
		var body struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || body.Error != "invalid_request" {
			t.Fatalf("%q answered %d %q, want 400 invalid_request", query, resp.StatusCode, body.Error)
		}
	}
}
