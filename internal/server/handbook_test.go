package server

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

func handbookToolPut(t *testing.T, f *fixture, key string, body any) *http.Response {
	t.Helper()
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPut, f.http.URL+"/api/agent/handbook", bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestHandbookAgentAndHumanAPI(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "leader")
	_, workerKey := f.createToolAgentNamed(t, "role_worker_default", "worker")
	path := "/api/projects/" + f.project.ID + "/handbook"
	resp := f.request("GET", path, nil, false)
	var initial store.Handbook
	if err := json.NewDecoder(resp.Body).Decode(&initial); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || initial.Rev != 0 {
		t.Fatalf("initial %d %+v", resp.StatusCode, initial)
	}
	resp = f.toolRequest(t, "/api/agent/handbook", workerKey)
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker get %d", resp.StatusCode)
	}
	resp = handbookToolPut(t, f, workerKey, map[string]any{"section": "current_state", "content": "state", "rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("worker put %d", resp.StatusCode)
	}
	resp = handbookToolPut(t, f, leadKey, map[string]any{"section": "current_state", "content": "state", "rev": 0})
	var updated map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || updated["rev"] != float64(1) || updated["line_count"] == nil || updated["sections"] != nil {
		t.Fatalf("lead update %d %+v", resp.StatusCode, updated)
	}
	resp = handbookToolPut(t, f, leadKey, map[string]any{"section": "timeline", "patch": "entry", "rev": 0})
	var conflict struct {
		Error      string `json:"error"`
		CurrentRev int64  `json:"current_rev"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&conflict); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 409 || conflict.CurrentRev != 1 {
		t.Fatalf("stale %d %+v", resp.StatusCode, conflict)
	}
	resp = f.request("GET", path+"/history?limit=1", nil, false)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("history %d", resp.StatusCode)
	}
	resp = f.request("GET", path+"/history/1", nil, false)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("snapshot %d", resp.StatusCode)
	}
	resp = f.request("PUT", path, map[string]any{"section": "timeline", "content": "human edit", "rev": 1}, true)
	resp.Body.Close()
	if resp.StatusCode != 405 {
		t.Fatalf("human write %d", resp.StatusCode)
	}
}

func TestHandbookGetShowsStoredSectionStamp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	content := "Updated 2020-01-01\nstored stamp"
	resp := handbookToolPut(t, f, key, map[string]any{"section": "current_state", "content": content, "rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("put status=%d", resp.StatusCode)
	}
	doc, err := f.db.GetHandbook(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := "Updated " + doc.SectionUpdatedAt("current_state").UTC().Format("2006-01-02")
	if want == "Updated 2020-01-01" {
		t.Fatalf("stored stamp fell back to prose: %q", want)
	}
	resp = f.toolRequest(t, "/api/agent/handbook", key)
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != 200 {
		t.Fatalf("get status=%d body=%s", resp.StatusCode, body)
	}
	var view handbookView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	seen := map[string]string{}
	for _, section := range view.Sections {
		seen[section.Section] = section.Updated
	}
	if len(view.Sections) != 5 || seen["current_state"] != want || seen["timeline"] != want {
		t.Fatalf("section stamps=%v want=%q", seen, want)
	}
}

func TestHandbookUserAPIHasNoSectionUpdatedField(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	resp := handbookToolPut(t, f, key, map[string]any{"section": "current_state", "content": "state", "rev": 0})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("put status=%d", resp.StatusCode)
	}
	doc, err := f.db.GetHandbook(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if doc.SectionUpdated["current_state"] == "" {
		t.Fatal("store handbook lacks stored section stamp")
	}
	for _, path := range []string{
		"/api/projects/" + f.project.ID + "/handbook",
		"/api/projects/" + f.project.ID + "/handbook/history/1",
	} {
		resp := f.request("GET", path, nil, false)
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != 200 {
			t.Fatalf("%s status=%d body=%s", path, resp.StatusCode, body)
		}
		if strings.Contains(string(body), "section_updated") || strings.Contains(string(body), "SectionUpdated") {
			t.Fatalf("%s leaked section stamps: %s", path, body)
		}
	}
}

func TestHandbookReadModesAndCap(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	state := "Updated 2026-11-20\nneedle\nfollowing\n" + strings.Repeat("line\n", 60)
	resp := handbookToolPut(t, f, key, map[string]any{"section": "current_state", "content": state, "rev": 0})
	var update map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&update); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || update["rev"] != float64(1) || update["sections"] != nil || update["markdown"] != nil || update["line_count"] == nil {
		t.Fatalf("update leaked content: %#v", update)
	}
	get := func(query string) handbookView {
		t.Helper()
		response := f.toolRequest(t, "/api/agent/handbook"+query, key)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != 200 || len(body) > handbookAnswerCap {
			t.Fatalf("response %d bytes %d: %s", response.StatusCode, len(body), body)
		}
		var view handbookView
		if err := json.Unmarshal(body, &view); err != nil {
			t.Fatal(err)
		}
		return view
	}
	index := get("")
	if len(index.Sections) != 5 || len(index.Lines) != 50 || !index.HasMore || index.NextOffset == nil || *index.NextOffset != 51 {
		t.Fatalf("index: %+v", index)
	}
	section := get("?section=current_state")
	if len(section.Lines) != 50 || !section.HasMore || section.TotalLines != 63 {
		t.Fatalf("section: %+v", section)
	}
	page := get("?section=current_state&offset=51&limit=2")
	if len(page.Lines) != 2 || page.Lines[0].Line != 51 || page.NextOffset == nil || *page.NextOffset != 53 {
		t.Fatalf("page: %+v", page)
	}
	match := get("?grep=NEEDLE")
	if len(match.Lines) != 3 || match.Lines[1].Text != "needle" || match.Lines[0].Section != "current_state" {
		t.Fatalf("grep: %+v", match)
	}
	large := strings.Repeat("line of substantial handbook content\n", 61000)
	if _, err := f.db.UpdateHandbook(context.Background(), f.project.ID, lead.ID, "timeline", &large, nil, nil, 1); err != nil {
		t.Fatal(err)
	}
	capped := get("?section=timeline&limit=61000")
	if !capped.HasMore || capped.NextOffset == nil || len(capped.Lines) == 0 {
		t.Fatalf("cap: %+v", capped)
	}
}

func TestHandbookLineLimit(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	// A content edit replaces the section, so its over-long line is line 1. The patch case seeds "prefix" first and a patch
	// starts on a new line (the handbook append separator), so the patch's over-long line is line 2.
	for _, edit := range []struct {
		name, wantLine string
		body           map[string]any
	}{
		{"content", "line 1 of section current_state is longer than 8 KiB; split it into shorter lines", map[string]any{"section": "current_state", "content": strings.Repeat("x", 8<<10+1), "rev": 0}},
		{"patch", "line 2 of section current_state is longer than 8 KiB; split it into shorter lines", map[string]any{"section": "current_state", "patch": strings.Repeat("x", 8<<10+1), "rev": 1}},
	} {
		if edit.name == "patch" {
			resp := handbookToolPut(t, f, key, map[string]any{"section": "current_state", "content": "prefix", "rev": 0})
			resp.Body.Close()
			if resp.StatusCode != 200 {
				t.Fatalf("seed status=%d", resp.StatusCode)
			}
		}
		resp := handbookToolPut(t, f, key, edit.body)
		var got struct{ Error, Message string }
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 400 || got.Error != "invalid_request" || got.Message != edit.wantLine {
			t.Fatalf("%s: status=%d body=%+v", edit.name, resp.StatusCode, got)
		}
	}
	resp := handbookToolPut(t, f, key, map[string]any{"section": "current_state", "content": strings.Repeat("x", 8<<10), "rev": 1})
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("exact-limit status=%d", resp.StatusCode)
	}
	legacy := strings.Repeat("y", handbookAnswerCap)
	doc, err := f.db.GetHandbook(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	doc.Sections["timeline"] = legacy
	encoded, err := json.Marshal(doc.Sections)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE project_handbook SET sections_json=? WHERE project_id=?`, string(encoded), f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp = f.toolRequest(t, "/api/agent/handbook?section=timeline", key)
	var view handbookView
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || !view.HasMore || view.NextOffset == nil || *view.NextOffset != 2 {
		t.Fatalf("legacy line: status=%d view=%+v", resp.StatusCode, view)
	}
	for _, want := range []string{"exceeds the answer cap", "Line 1 of section timeline", "16384 bytes", "user API", "replacing the section"} {
		if !strings.Contains(view.Continue, want) {
			t.Fatalf("legacy line notice lacks %q: %q", want, view.Continue)
		}
	}
}

// The lead's one way out of a section holding a legacy line the agent answer
// cap refuses: a content edit that keeps every line inside the update limit
// replaces the section and the section reads back without the line. An
// append over the stored line is still refused, and so is a new over-long
// line introduced by a later edit.
func TestHandbookContentEditReplacesSectionWithLegacyLongLine(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	seed := handbookToolPut(t, f, key, map[string]any{"section": "current_state", "content": "state", "rev": 0})
	seed.Body.Close()
	if seed.StatusCode != 200 {
		t.Fatalf("seed status=%d", seed.StatusCode)
	}
	doc, err := f.db.GetHandbook(t.Context(), f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	doc.Sections["timeline"] = strings.Repeat("y", handbookAnswerCap)
	encoded, err := json.Marshal(doc.Sections)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE project_handbook SET sections_json=? WHERE project_id=?`, string(encoded), f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	appendResp := handbookToolPut(t, f, key, map[string]any{"section": "timeline", "patch": "more", "rev": doc.Rev})
	var refused struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(appendResp.Body).Decode(&refused); err != nil {
		t.Fatal(err)
	}
	appendResp.Body.Close()
	if appendResp.StatusCode != 400 || refused.Error != "invalid_request" || refused.Message != "line 1 of section timeline is longer than 8 KiB; split it into shorter lines" {
		t.Fatalf("append over legacy line: %d %+v", appendResp.StatusCode, refused)
	}
	resp := handbookToolPut(t, f, key, map[string]any{"section": "timeline", "content": "replaced\n", "rev": doc.Rev})
	var updated map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&updated); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 || updated["rev"] != float64(doc.Rev+1) {
		t.Fatalf("replace with legacy long line: %d %+v", resp.StatusCode, updated)
	}
	readResp := f.toolRequest(t, "/api/agent/handbook?section=timeline", key)
	var view handbookView
	if err := json.NewDecoder(readResp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	readResp.Body.Close()
	if readResp.StatusCode != 200 || view.TotalLines != 1 || len(view.Lines) != 1 || view.Lines[0].Text != "replaced" {
		t.Fatalf("readback after replace: %d %+v", readResp.StatusCode, view)
	}
	after := handbookToolPut(t, f, key, map[string]any{"section": "timeline", "content": strings.Repeat("z", 8<<10+1), "rev": int(doc.Rev) + 1})
	after.Body.Close()
	if after.StatusCode != 400 {
		t.Fatalf("new long line accepted: %d", after.StatusCode)
	}
}

func TestHandbookCapContinuationKeepsFilters(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	large := strings.Repeat("needle "+strings.Repeat("x", 400)+"\n", 100)
	if _, err := f.db.UpdateHandbook(context.Background(), f.project.ID, lead.ID, "current_state", &large, nil, nil, 0); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"?grep=needle&limit=100", "?limit=100"} {
		resp := f.toolRequest(t, "/api/agent/handbook"+query, key)
		var view handbookView
		if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || !view.HasMore || view.NextOffset == nil || !strings.Contains(view.Continue, "same filters") {
			t.Fatalf("%s: status=%d continue=%q", query, resp.StatusCode, view.Continue)
		}
	}
}

func TestHandbookDispatcherReadScope(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, leadKey := f.createToolAgentNamed(t, "role_leader_default", "leader")
	_, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "dispatcher")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE project SET team_flow_key='leader-dispatcher' WHERE id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []struct {
		section, value string
		rev            int
	}{
		{"current_state", "state", 0}, {"open_backlog", "backlog", 1}, {"timeline", "secret timeline", 2},
	} {
		response := handbookToolPut(t, f, leadKey, map[string]any{"section": edit.section, "content": edit.value, "rev": edit.rev})
		response.Body.Close()
		if response.StatusCode != 200 {
			t.Fatalf("edit %s: %d", edit.section, response.StatusCode)
		}
	}
	response := f.toolRequest(t, "/api/agent/handbook", dispatcherKey)
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var view handbookView
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != 200 || len(view.Sections) != 2 || len(view.Lines) != 2 || strings.Contains(string(body), "secret timeline") {
		t.Fatalf("dispatcher read: %d %s", response.StatusCode, body)
	}
	response = f.toolRequest(t, "/api/agent/handbook?section=timeline", dispatcherKey)
	response.Body.Close()
	if response.StatusCode != 400 {
		t.Fatalf("restricted section: %d", response.StatusCode)
	}
	response = handbookToolPut(t, f, dispatcherKey, map[string]any{"section": "current_state", "content": "bad", "rev": 3})
	response.Body.Close()
	if response.StatusCode != 403 {
		t.Fatalf("dispatcher write: %d", response.StatusCode)
	}
}

func TestHandbookPatchPositionAndDiffRefusal(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	_, key := f.createToolAgentNamed(t, "role_leader_default", "leader")
	put := func(body map[string]any) (int, struct {
		Error, Message string
	}) {
		t.Helper()
		resp := handbookToolPut(t, f, key, body)
		defer resp.Body.Close()
		var out struct {
			Error, Message string
		}
		if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, out
	}
	content := func() string {
		t.Helper()
		doc, err := f.db.GetHandbook(t.Context(), f.project.ID)
		if err != nil {
			t.Fatal(err)
		}
		return doc.Sections["timeline"]
	}
	if status, _ := put(map[string]any{"section": "timeline", "patch": "older", "rev": 0}); status != 200 {
		t.Fatalf("seed status=%d", status)
	}
	if status, _ := put(map[string]any{"section": "timeline", "patch": "newer", "rev": 1}); status != 200 {
		t.Fatalf("end default status=%d", status)
	}
	if got := content(); got != "older\nnewer" {
		t.Fatalf("default placement: %q", got)
	}
	if status, _ := put(map[string]any{"section": "timeline", "patch": "first", "position": "top", "rev": 2}); status != 200 {
		t.Fatalf("top status=%d", status)
	}
	if got := content(); got != "first\nolder\nnewer" {
		t.Fatalf("top placement: %q", got)
	}
	if status, _ := put(map[string]any{"section": "timeline", "patch": "newest\n", "position": "top", "rev": 3}); status != 200 {
		t.Fatalf("top with trailing newline status=%d", status)
	}
	if got := content(); got != "newest\nfirst\nolder\nnewer" {
		t.Fatalf("top placement with trailing newline: %q", got)
	}
	for _, patch := range []string{"@@ -1,0 +1,1 @@\n+entry", "@@ -1 +1 @@\n-entry"} {
		status, out := put(map[string]any{"section": "timeline", "patch": patch, "position": "top", "rev": 4})
		if status != 400 || out.Error != "invalid_request" ||
			!strings.Contains(out.Message, "send the plain lines") || !strings.Contains(out.Message, `position:"top"`) {
			t.Fatalf("diff refusal status=%d body=%+v", status, out)
		}
	}
	if status, _ := put(map[string]any{"section": "timeline", "patch": "x", "position": "middle", "rev": 4}); status != 400 {
		t.Fatalf("bad position status=%d", status)
	}
	if got := content(); !strings.HasPrefix(got, "newest\n") {
		t.Fatalf("refused patches changed the section: %q", got)
	}
}
