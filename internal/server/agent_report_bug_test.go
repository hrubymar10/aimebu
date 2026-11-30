package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// mcpToolCall calls a tool through the agent MCP endpoint, as a harness does, and returns the result text.
func (f *fixture) mcpToolCall(t *testing.T, key, name string, arguments map[string]any) (string, bool) {
	t.Helper()
	args, _ := json.Marshal(arguments)
	payload := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + name + `","arguments":` + string(args) + `}}`
	req, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/agent/mcp", strings.NewReader(payload))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var decoded struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil || len(decoded.Result.Content) == 0 {
		t.Fatalf("mcp %s: %v %+v", name, err, decoded)
	}
	return decoded.Result.Content[0].Text, decoded.Result.IsError
}

type bugReportFixture struct {
	*fixture
	lead, worker       store.Agent
	leadKey, workerKey string
	home               string
}

func newBugReportFixture(t *testing.T) bugReportFixture {
	t.Helper()
	f := newFixture(t)
	f.seed()
	b := bugReportFixture{fixture: f}
	b.lead, b.leadKey = f.createToolAgentNamed(t, "role_leader_default", "buglead")
	b.worker, b.workerKey = f.createToolAgentNamed(t, "role_worker_default", "bugworker")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_bug',?,0,'fresh_with_history','2026-01-01T00:00:00.000000000Z')`, b.worker.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES ('trn_bug',?,'ses_bug',0,?,1,'normal','running','2026-01-01T00:00:00.000000000Z')`, b.worker.ID, f.room.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM room WHERE project_id=? AND kind='home'`, f.project.ID).Scan(&b.home); err != nil {
		t.Fatal(err)
	}
	return b
}

func (b bugReportFixture) messages(t *testing.T, where string, args ...any) []string {
	t.Helper()
	rows, err := b.db.DoctorReadDB().QueryContext(t.Context(), `SELECT body FROM message WHERE `+where+` ORDER BY seq`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body)
	}
	return out
}

func (b bugReportFixture) report(t *testing.T, key string, extra map[string]any) (string, bool) {
	t.Helper()
	args := map[string]any{"summary": "resume refused with advice nobody can follow", "call": "resume_agent agt_x", "actual": `HTTP 409: {"error":"team_flow_rule"}`, "expected": "the worker resumes"}
	for k, v := range extra {
		args[k] = v
	}
	return b.mcpToolCall(t, key, "report_bug", args)
}

// The hint reaches a real 4xx through the MCP endpoint, and a validation answer of the same server has none.
func TestReportBugHintOnARealToolError(t *testing.T) {
	t.Parallel()
	b := newBugReportFixture(t)
	text, failed := b.mcpToolCall(t, b.workerKey, "stop_agent", map[string]any{"agent_id": "agt_missing", "rev": 0, "request_key": "k1"})
	if !failed || !strings.HasPrefix(text, "HTTP 403: ") || !strings.HasSuffix(text, "\n"+answer.ReportBugHint) {
		t.Fatalf("403 failed=%v %q", failed, text)
	}
	text, failed = b.mcpToolCall(t, b.workerKey, "dm_agent", map[string]any{"target_agent_id": b.lead.ID, "body": strings.Repeat("x", store.MaxAgentDMBody+1), "request_key": "k2"})
	if !failed || !strings.HasPrefix(text, "HTTP 400: ") || strings.Contains(text, answer.ReportBugHint) {
		t.Fatalf("400 failed=%v %q", failed, text)
	}
}

// With no target configured, a report reaches the instance owner in a private chat with the reporter, never the reporter's own lead, and
// the people get a short notice in the home room.
func TestReportBugUnsetTargetGoesToTheInstanceOwnerNotTheLead(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	secret := "aak_" + strings.Repeat("A", 43)
	text, failed := b.report(t, b.workerKey, map[string]any{"actual": "HTTP 409: {\"error\":\"team_flow_rule\"} Authorization: Bearer " + secret, "tool": "resume_agent"})
	if failed || !strings.Contains(text, `"status":"reported"`) || !strings.Contains(text, `"delivered_to":"`+owner+`"`) || !strings.Contains(text, `"delivered_as":"owner"`) {
		t.Fatalf("failed=%v %s", failed, text)
	}
	dm := b.messages(t, `author_kind='agent' AND author_id=? AND body LIKE 'Bug report from agent %' AND room_id IN (SELECT id FROM room WHERE dm_key=?)`, b.worker.ID, "bugreport:"+b.worker.ID+":"+owner)
	if len(dm) != 1 {
		t.Fatalf("reports in the owner's chat: %q", dm)
	}
	for _, want := range []string{b.worker.ID, "project: " + b.project.ID, "tool: resume_agent", "error code: team_flow_rule", "summary: resume refused", "call that failed:\nresume_agent agt_x", "expected result:\nthe worker resumes", "turn: trn_bug", "room: " + b.room.ID} {
		if !strings.Contains(dm[0], want) {
			t.Fatalf("report lacks %q:\n%s", want, dm[0])
		}
	}
	if strings.Contains(dm[0], secret) || !strings.Contains(dm[0], "[redacted]") {
		t.Fatalf("secret not redacted:\n%s", dm[0])
	}
	if got := len(b.messages(t, `body LIKE 'Bug report from agent %' AND room_id IN (SELECT id FROM room WHERE dm_key LIKE '%'||?||'%')`, b.lead.ID)); got != 0 {
		t.Fatalf("the reporter's lead got %d reports", got)
	}
	notice := b.messages(t, `room_id=? AND author_kind='system' AND body LIKE 'Agent bugworker reported%'`, b.home)
	if len(notice) != 1 || strings.Contains(notice[0], "call that failed") || strings.Contains(notice[0], "HTTP 409") || len(notice[0]) > 250 {
		t.Fatalf("home notice: %q", notice)
	}
}

// The target is configuration: the instance owner names an agent, by ID or as slug@project, and the report goes there. A target that is the
// reporter itself or does not resolve falls back to the instance owner.
func TestReportBugTargetIsConfigurable(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	other, _ := b.createToolAgentNamed(t, "role_worker_default", "bugsink")
	t.Setenv(bugReportTargetEnvVar, other.ID)
	text, failed := b.report(t, b.workerKey, nil)
	if failed || !strings.Contains(text, `"delivered_to":"`+other.ID+`"`) || !strings.Contains(text, `"delivered_as":"agent"`) {
		t.Fatalf("failed=%v %s", failed, text)
	}
	var wakes int
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM note WHERE agent_id=?`, other.ID).Scan(&wakes); err != nil || wakes == 0 {
		t.Fatalf("target was not woken: %d %v", wakes, err)
	}
	t.Setenv(bugReportTargetEnvVar, "bugsink@"+b.project.ID)
	text, failed = b.report(t, b.workerKey, map[string]any{"summary": "a second, different problem", "tool": "dm_agent", "error_code": "other_code"})
	if failed || !strings.Contains(text, `"delivered_to":"`+other.ID+`"`) {
		t.Fatalf("failed=%v %s", failed, text)
	}
	for name, target := range map[string]string{"itself": b.worker.ID, "unknown": "nobody@" + b.project.ID, "the reporter by name": "bugworker@" + b.project.ID} {
		t.Setenv(bugReportTargetEnvVar, target)
		text, failed = b.report(t, b.workerKey, map[string]any{"summary": "problem " + name, "tool": "x", "error_code": "c_" + strings.ReplaceAll(name, " ", "_")})
		if failed || !strings.Contains(text, `"delivered_to":"`+owner+`"`) || !strings.Contains(text, `"delivered_as":"owner"`) || !strings.Contains(text, `"notice":true`) {
			t.Fatalf("%s: failed=%v %s", name, failed, text)
		}
	}
}

func (b bugReportFixture) ownerID(t *testing.T) string {
	t.Helper()
	var id string
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM user ORDER BY created_at,id LIMIT 1`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// The same tool and error code within the window is answered with the first report's number; a different code is a new report.
func TestReportBugDeduplicatesByToolAndCode(t *testing.T) {
	b := newBugReportFixture(t)
	first, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var firstAnswer store.BugReportResult
	if err := json.Unmarshal([]byte(first), &firstAnswer); err != nil || firstAnswer.Status != "reported" || firstAnswer.No == 0 {
		t.Fatalf("%v %s", err, first)
	}
	// Another agent, the same summary, same tool and code.
	again, failed := b.report(t, b.leadKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var dup store.BugReportResult
	if err := json.Unmarshal([]byte(again), &dup); failed || err != nil || dup.Status != "already_reported" || dup.No != firstAnswer.No || dup.MessageID != firstAnswer.MessageID {
		t.Fatalf("failed=%v %v %s", failed, err, again)
	}
	if got := len(b.messages(t, `body LIKE 'Bug report from agent %'`)); got != 1 {
		t.Fatalf("%d reports delivered, want 1", got)
	}
	// The code is read from the actual result when it is not given.
	again, _ = b.report(t, b.workerKey, map[string]any{"tool": "resume_agent"})
	if !strings.Contains(again, `"already_reported"`) {
		t.Fatalf("%s", again)
	}
	other, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "stale_rev"})
	if !strings.Contains(other, `"reported"`) {
		t.Fatalf("%s", other)
	}
}

// One agent files at most store.BugReportsPerAgentPerHour new reports an hour; a duplicate does not count and a limited agent is told so.
func TestReportBugIsRateLimitedPerAgent(t *testing.T) {
	b := newBugReportFixture(t)
	for i := range store.BugReportsPerAgentPerHour {
		code := "code_" + string(rune('a'+i))
		text, failed := b.report(t, b.workerKey, map[string]any{"tool": "t", "error_code": code})
		if failed || !strings.Contains(text, `"reported"`) {
			t.Fatalf("report %d: %v %s", i, failed, text)
		}
	}
	text, failed := b.report(t, b.workerKey, map[string]any{"tool": "t", "error_code": "code_z"})
	if !failed || !strings.HasPrefix(text, "HTTP 429: ") || strings.Contains(text, answer.ReportBugHint) {
		t.Fatalf("over the limit: %v %q", failed, text)
	}
	text, failed = b.report(t, b.workerKey, map[string]any{"tool": "t", "error_code": "code_a"})
	if failed || !strings.Contains(text, "already_reported") {
		t.Fatalf("a duplicate is answered before the limit: %v %q", failed, text)
	}
	// Another agent has its own allowance.
	text, failed = b.report(t, b.leadKey, map[string]any{"tool": "t", "error_code": "code_z"})
	if failed || !strings.Contains(text, `"reported"`) {
		t.Fatalf("%v %s", failed, text)
	}
}

// The instance owner must be able to READ the report even when they have no membership in the reporter's project: a report that is
// delivered as "owner" but that the owner cannot open would be answered as done, deduplicate every repeat and tell nobody.
func TestReportBugOwnerWithoutProjectMembershipCanReadTheReport(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM membership WHERE user_id=? AND project_id=?`, owner, b.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, b.workerKey, nil)
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.DeliveredAs != "owner" {
		t.Fatalf("failed=%v %v %s", failed, err, text)
	}
	var roomID string
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT room_id FROM message WHERE id=?`, got.MessageID).Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	if err := b.db.UserRoomAccess(t.Context(), owner, roomID); err != nil {
		t.Fatalf("the owner cannot read the room the report was delivered to: %v", err)
	}
	// A closed chat is reopened rather than losing the report.
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, roomID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text, failed = b.report(t, b.workerKey, map[string]any{"summary": "another", "tool": "x", "error_code": "other"})
	if failed || !strings.Contains(text, `"delivered_as":"owner"`) {
		t.Fatalf("closed chat: failed=%v %s", failed, text)
	}
}

// The delivery is deduplicated instance-wide, but the people of a second project are told once, with the first report's number, and a repeat in
// a project that was told gets no second notice.
func TestReportBugSecondProjectGetsOneNoticeWithTheFirstNumber(t *testing.T) {
	b := newBugReportFixture(t)
	first, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var firstAnswer store.BugReportResult
	if err := json.Unmarshal([]byte(first), &firstAnswer); err != nil || firstAnswer.No == 0 {
		t.Fatalf("%v %s", err, first)
	}
	firstProject, firstRoom := b.project, b.room
	resp := b.request("POST", "/api/projects", map[string]string{"name": "second", "folder": t.TempDir()}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("project: %d", resp.StatusCode)
	}
	json.NewDecoder(resp.Body).Decode(&b.project)
	resp.Body.Close()
	resp = b.request("POST", "/api/projects/"+b.project.ID+"/rooms", map[string]string{"title": "task"}, true)
	json.NewDecoder(resp.Body).Decode(&b.room)
	resp.Body.Close()
	var other store.Agent
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_bug2',?,?,'/tmp/toolbox2')`, b.project.ID, b.machineID); err != nil {
			return err
		}
		var err error
		other, err = tx.CreateAgent(store.Agent{Slug: "bugother", ProjectID: b.project.ID, RoleID: "role_worker_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: b.machineID, CheckoutID: "chk_bug2", KeyHash: "placeholder", CreatedBy: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	otherKey, err := b.srv.Auth.IssueAgentKey(t.Context(), other.ID)
	if err != nil {
		t.Fatal(err)
	}
	var otherHome string
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM room WHERE project_id=? AND kind='home'`, b.project.ID).Scan(&otherHome); err != nil {
		t.Fatal(err)
	}
	b.project, b.room = firstProject, firstRoom
	for i := range 2 {
		text, failed := b.report(t, otherKey, map[string]any{"summary": "resume refused with advice nobody can follow", "tool": "resume_agent", "error_code": "team_flow_rule"})
		var got store.BugReportResult
		if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.Status != "already_reported" || got.No != firstAnswer.No || got.Notice != (i == 0) {
			t.Fatalf("report %d: failed=%v %v %s", i, failed, err, text)
		}
	}
	notices := b.messages(t, `room_id=? AND author_kind='system' AND body LIKE 'Agent bugother hit a known aimebu bug%'`, otherHome)
	if len(notices) != 1 || !strings.Contains(notices[0], "(report #"+bugNo(firstAnswer.No)+")") {
		t.Fatalf("second project's notices: %q", notices)
	}
	if got := len(b.messages(t, `body LIKE 'Bug report from agent %'`)); got != 1 {
		t.Fatalf("%d reports delivered, want 1", got)
	}
	// A repeat in the first project was told by its own report and gets no notice either.
	again, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	if strings.Contains(again, `"notice":true`) {
		t.Fatalf("%s", again)
	}
}

func bugNo(n int64) string { return fmt.Sprint(n) }

// The owner's report chat is for the owner and the reporter only: a member of the reporter's project (a viewer included) is not offered the room,
// cannot join it and cannot read it, while the owner reads it without any membership.
func TestReportBugOwnerChatIsNotOfferedToProjectMembers(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	registerSecondUser(t, b.fixture, "viewer")
	viewer, err := b.db.UserByLogin(t.Context(), "viewer")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer')`, b.project.ID, viewer.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, b.workerKey, nil)
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.DeliveredAs != "owner" {
		t.Fatalf("failed=%v %v %s", failed, err, text)
	}
	var roomID string
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT room_id FROM message WHERE id=?`, got.MessageID).Scan(&roomID); err != nil {
		t.Fatal(err)
	}
	offers, err := b.db.AgentDMOffers(t.Context(), viewer.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, offer := range offers {
		if offer.ID == roomID {
			t.Fatalf("the viewer is offered the owner's report chat: %+v", offer)
		}
	}
	if err := b.db.JoinAgentDM(t.Context(), viewer.ID, roomID); !errors.Is(err, store.ErrForbidden) {
		t.Fatalf("the viewer joined the owner's report chat: %v", err)
	}
	if err := b.db.UserRoomAccess(t.Context(), viewer.ID, roomID); err == nil {
		t.Fatal("the viewer can read the owner's report chat")
	}
	if err := b.db.UserRoomAccess(t.Context(), owner, roomID); err != nil {
		t.Fatalf("the owner cannot read it: %v", err)
	}
	offers, err = b.db.AgentDMOffers(t.Context(), owner)
	if err != nil {
		t.Fatal(err)
	}
	_ = offers
}

// A report with a known tool and error code but another summary, even from the same project, is a new report in its own chat (new row, counted,
// delivered as usual), and nothing of it is written into the first reporter's chat. The same summary is a duplicate and posts nothing.
func TestReportBugSameProjectDifferentSummaryIsANewReportInItsOwnChat(t *testing.T) {
	b := newBugReportFixture(t)
	first, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var firstAnswer store.BugReportResult
	if err := json.Unmarshal([]byte(first), &firstAnswer); err != nil || firstAnswer.No == 0 {
		t.Fatalf("%v %s", err, first)
	}
	firstChat := b.chatRoom(t, firstAnswer.MessageID)
	reports := func() int { return len(b.messages(t, `body LIKE 'Bug report from agent %'`)) }
	// Same summary (case and spacing aside): nothing is posted.
	same, _ := b.report(t, b.leadKey, map[string]any{"summary": "  RESUME refused   with advice nobody can follow", "tool": "resume_agent", "error_code": "team_flow_rule"})
	if !strings.Contains(same, `"already_reported"`) || reports() != 1 {
		t.Fatalf("same summary: %s (%d reports)", same, reports())
	}
	// Another summary: a new report in the second reporter's own chat.
	text, failed := b.report(t, b.leadKey, map[string]any{"summary": "a different symptom of it", "actual": "SECOND-REPORT-TEXT", "tool": "resume_agent", "error_code": "team_flow_rule"})
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.Status != "reported" || got.No == firstAnswer.No || got.DeliveredAs != "owner" {
		t.Fatalf("failed=%v %v %s", failed, err, text)
	}
	secondChat := b.chatRoom(t, got.MessageID)
	if secondChat == firstChat {
		t.Fatal("the second report went into the first reporter's chat")
	}
	if n := len(b.messages(t, `room_id=? AND body LIKE '%SECOND-REPORT-TEXT%'`, firstChat)); n != 0 {
		t.Fatalf("the first chat carries the second report's text: %d messages", n)
	}
	page, err := b.db.AgentRoomHistory(t.Context(), b.worker.ID, b.worker.ProjectID, firstChat, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	if encoded, _ := json.Marshal(page); strings.Contains(string(encoded), "SECOND-REPORT-TEXT") || strings.Contains(string(encoded), "a different symptom") {
		t.Fatalf("the first reporter reads the second report's text: %s", encoded)
	}
	if n := len(b.messages(t, `room_id=? AND body LIKE '%SECOND-REPORT-TEXT%'`, secondChat)); n != 1 {
		t.Fatalf("the second report is missing from its own chat: %d", n)
	}
	// The new report counts against the limit: 4 more distinct reports make 5 rows for the lead's agent, so another new summary is refused.
	for i := range store.BugReportsPerAgentPerHour - 1 {
		b.report(t, b.leadKey, map[string]any{"summary": "own report " + bugNo(int64(i)), "tool": "t", "error_code": "c_" + bugNo(int64(i))})
	}
	text, failed = b.report(t, b.leadKey, map[string]any{"summary": "yet another symptom", "tool": "resume_agent", "error_code": "team_flow_rule"})
	if !failed || !strings.HasPrefix(text, "HTTP 429: ") {
		t.Fatalf("a new report over the limit: %v %q", failed, text)
	}
}

// secondProjectReporter creates a project besides the fixture's, with one worker whose key it returns; the fixture's project and room are unchanged.
func (b bugReportFixture) secondProjectReporter(t *testing.T, slug string) (store.Agent, string) {
	t.Helper()
	firstProject, firstRoom := b.project, b.room
	defer func() { b.project, b.room = firstProject, firstRoom }()
	resp := b.request("POST", "/api/projects", map[string]string{"name": "second-" + slug, "folder": t.TempDir()}, true)
	if resp.StatusCode != 201 {
		t.Fatalf("project: %d", resp.StatusCode)
	}
	var project struct{ ID string }
	json.NewDecoder(resp.Body).Decode(&project)
	resp.Body.Close()
	var agent store.Agent
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO checkout(id,project_id,machine_id,canonical_path) VALUES ('chk_'||?,?,?,'/tmp/toolbox-'||?)`, slug, project.ID, b.machineID, slug); err != nil {
			return err
		}
		var err error
		agent, err = tx.CreateAgent(store.Agent{Slug: slug, ProjectID: project.ID, RoleID: "role_worker_default", Tool: "fake", Variant: "test", Model: "test", Provider: "fake", MachineID: b.machineID, CheckoutID: "chk_" + slug, KeyHash: "placeholder", CreatedBy: "test"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	key, err := b.srv.Auth.IssueAgentKey(t.Context(), agent.ID)
	if err != nil {
		t.Fatal(err)
	}
	return agent, key
}

func (b bugReportFixture) chatRoom(t *testing.T, messageID string) string {
	t.Helper()
	var id string
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT room_id FROM message WHERE id=?`, messageID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

// A different summary from ANOTHER project is a new report in its own chat, never written into the first reporter's chat: an agent of one
// project must not be able to read another project's report text, with the owner fallback and with a configured agent target alike.
func TestReportBugOtherProjectsDifferentSummaryIsANewReportInItsOwnChat(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner fallback"
		if configured {
			name = "configured agent target"
		}
		t.Run(name, func(t *testing.T) {
			b := newBugReportFixture(t)
			if configured {
				sink, _ := b.createToolAgentNamed(t, "role_worker_default", "bugsink")
				t.Setenv(bugReportTargetEnvVar, sink.ID)
			}
			other, otherKey := b.secondProjectReporter(t, "bugother")
			first, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule", "actual": "FIRST-PROJECT-SECRET-TEXT"})
			var firstAnswer store.BugReportResult
			if err := json.Unmarshal([]byte(first), &firstAnswer); err != nil || firstAnswer.Status != "reported" {
				t.Fatalf("%v %s", err, first)
			}
			second, failed := b.report(t, otherKey, map[string]any{"summary": "a different symptom in another project", "tool": "resume_agent", "error_code": "team_flow_rule", "actual": "SECOND-PROJECT-SECRET-TEXT"})
			var secondAnswer store.BugReportResult
			if err := json.Unmarshal([]byte(second), &secondAnswer); failed || err != nil || secondAnswer.Status != "reported" || secondAnswer.No == firstAnswer.No {
				t.Fatalf("a report from another project with another summary must be a new report: failed=%v %v %s", failed, err, second)
			}
			firstChat, secondChat := b.chatRoom(t, firstAnswer.MessageID), b.chatRoom(t, secondAnswer.MessageID)
			if firstChat == secondChat {
				t.Fatal("the second project's report went into the first reporter's chat")
			}
			if got := b.messages(t, `room_id=? AND body LIKE '%SECOND-PROJECT-SECRET-TEXT%'`, firstChat); len(got) != 0 {
				t.Fatalf("the first chat carries the other project's text: %q", got)
			}
			if _, err := b.db.AgentRoomHistory(t.Context(), other.ID, other.ProjectID, firstChat, 0, 50); !errors.Is(err, store.ErrForbidden) {
				t.Fatalf("an agent of project X reads project Y's report chat: %v", err)
			}
			if got := b.messages(t, `room_id=? AND body LIKE '%SECOND-PROJECT-SECRET-TEXT%'`, secondChat); len(got) != 1 {
				t.Fatalf("the second report is missing from its own chat: %q", got)
			}
		})
	}
}

// A report with another summary under a known key is a new report in every case (new row, counted, normal delivery), also when the first chat is
// closed or its recipient is no longer who a report would go to.
func TestReportBugDifferentSummaryIsANewReportWhateverBecameOfTheFirstChat(t *testing.T) {
	b := newBugReportFixture(t)
	first, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var firstAnswer store.BugReportResult
	if err := json.Unmarshal([]byte(first), &firstAnswer); err != nil || firstAnswer.Status != "reported" {
		t.Fatalf("%v %s", err, first)
	}
	// 1. The first chat is closed.
	chat := b.chatRoom(t, firstAnswer.MessageID)
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, chat)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, b.leadKey, map[string]any{"summary": "after the chat was archived", "tool": "resume_agent", "error_code": "team_flow_rule"})
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.Status != "reported" || got.No == firstAnswer.No {
		t.Fatalf("closed chat: failed=%v %v %s", failed, err, text)
	}
	// 2. The recipient changed: a configured target now takes reports.
	sink, _ := b.createToolAgentNamed(t, "role_worker_default", "bugsink")
	t.Setenv(bugReportTargetEnvVar, sink.ID)
	text, failed = b.report(t, b.leadKey, map[string]any{"summary": "after the recipient changed", "tool": "resume_agent", "error_code": "team_flow_rule"})
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.Status != "reported" || got.DeliveredTo != sink.ID {
		t.Fatalf("changed recipient: failed=%v %v %s", failed, err, text)
	}
}

// Only the instance owner may remove (or close for removal) the owner's report chat: an owner of the reporter's project, who may remove a chat
// between agents of their project, may not remove this one.
func TestReportBugOwnerChatCannotBeRemovedByAProjectOwner(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	registerSecondUser(t, b.fixture, "projowner")
	projOwner, err := b.db.UserByLogin(t.Context(), "projowner")
	if err != nil {
		t.Fatal(err)
	}
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, b.project.ID, projOwner.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, b.workerKey, nil)
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.DeliveredAs != "owner" {
		t.Fatalf("failed=%v %v %s", failed, err, text)
	}
	roomID := b.chatRoom(t, got.MessageID)
	if allowed, err := b.db.DMRemovalAllowed(t.Context(), roomID, projOwner.ID); err != nil || allowed {
		t.Fatalf("an owner of the reporter's project may remove the owner's report chat: allowed=%v err=%v", allowed, err)
	}
	if allowed, err := b.db.DMRemovalAllowed(t.Context(), roomID, owner); err != nil || !allowed {
		t.Fatalf("the instance owner may not remove their own report chat: allowed=%v err=%v", allowed, err)
	}
	// The instance owner may remove it without any membership in the reporter's project.
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM membership WHERE user_id=? AND project_id=?`, owner, b.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if allowed, err := b.db.DMRemovalAllowed(t.Context(), roomID, owner); err != nil || !allowed {
		t.Fatalf("the instance owner without a project membership may not remove the report chat: allowed=%v err=%v", allowed, err)
	}
	// An ordinary chat between two agents of that project is still removable by the project owner.
	other, _ := b.createToolAgentNamed(t, "role_worker_default", "bugpeer")
	var plain string
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		room, _, err := tx.OpenAgentDM(b.worker.ID, other.ID, b.worker.ID)
		plain = room.ID
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if allowed, err := b.db.DMRemovalAllowed(t.Context(), plain, projOwner.ID); err != nil || !allowed {
		t.Fatalf("the exclusion reached an ordinary agent chat: allowed=%v err=%v", allowed, err)
	}
}

// A retry with the same summary is answered already_reported only while the first delivery is alive: its chat open and its recipient still the
// target. When the chat was archived or deleted, or the target stopped, the report is delivered again as a new report.
func TestReportBugSameSummaryRetryRedeliversWhenTheFirstDeliveryIsGone(t *testing.T) {
	type scenario struct {
		name   string
		break_ func(t *testing.T, b bugReportFixture, first store.BugReportResult, sink store.Agent)
		agent  bool // the first delivery goes to a configured target agent
	}
	for _, sc := range []scenario{
		{"archived owner chat", func(t *testing.T, b bugReportFixture, first store.BugReportResult, _ store.Agent) {
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, b.chatRoom(t, first.MessageID))
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"deleted owner chat", func(t *testing.T, b bugReportFixture, first store.BugReportResult, _ store.Agent) {
			room := b.chatRoom(t, first.MessageID)
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := b.db.RemoveRoom(t.Context(), room); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"closing owner chat", func(t *testing.T, b bugReportFixture, first store.BugReportResult, _ store.Agent) {
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE room SET lifecycle='closing' WHERE id=?`, b.chatRoom(t, first.MessageID))
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"stopped target", func(t *testing.T, b bugReportFixture, _ store.BugReportResult, sink store.Agent) {
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE agent SET desired='stopped' WHERE id=?`, sink.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}, true},
	} {
		t.Run(sc.name, func(t *testing.T) {
			b := newBugReportFixture(t)
			sink, _ := b.createToolAgentNamed(t, "role_worker_default", "bugsink")
			if sc.agent {
				t.Setenv(bugReportTargetEnvVar, sink.ID)
			}
			text, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
			var first store.BugReportResult
			if err := json.Unmarshal([]byte(text), &first); err != nil || first.Status != "reported" {
				t.Fatalf("%v %s", err, text)
			}
			// While the delivery is alive the same summary is a duplicate.
			text, _ = b.report(t, b.leadKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
			if !strings.Contains(text, `"already_reported"`) {
				t.Fatalf("a live delivery: %s", text)
			}
			sc.break_(t, b, first, sink)
			text, failed := b.report(t, b.leadKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
			var again store.BugReportResult
			if err := json.Unmarshal([]byte(text), &again); failed || err != nil || again.Status != "reported" || again.DeliveredTo == "" || again.No == first.No {
				t.Fatalf("the report was not delivered again: failed=%v %v %s", failed, err, text)
			}
		})
	}
}

// When nobody can take a report, the home room gets one notice per dedup key, not one per call.
func TestReportBugUndeliverableNoticesOncePerKey(t *testing.T) {
	b := newBugReportFixture(t)
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE user SET disabled_at='2026-01-01T00:00:00.000Z' WHERE id=?`, b.ownerID(t))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	notices := func() int {
		return len(b.messages(t, `room_id=? AND author_kind='system' AND body LIKE '%nobody could take the report%'`, b.home))
	}
	for i := range 3 {
		text, failed := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
		if failed || strings.Contains(text, "delivered_to") {
			t.Fatalf("call %d: %v %s", i, failed, text)
		}
		if got := notices(); got != 1 {
			t.Fatalf("after call %d: %d notices, want 1", i, got)
		}
	}
	// Another key is another notice.
	b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "stale_rev", "summary": "another"})
	if got := notices(); got != 2 {
		t.Fatalf("a second key: %d notices, want 2", got)
	}
}

// If the owner left their open bug chat, the delivery no longer counts as alive: a same-summary retry is delivered again and the owner is back in
// the chat.
func TestReportBugRetryRedeliversWhenTheOwnerLeftTheChat(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	text, _ := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var first store.BugReportResult
	if err := json.Unmarshal([]byte(text), &first); err != nil || first.Status != "reported" {
		t.Fatalf("%v %s", err, text)
	}
	room := b.chatRoom(t, first.MessageID)
	if err := b.db.LeaveAgentDM(t.Context(), owner, room); err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	var again store.BugReportResult
	if err := json.Unmarshal([]byte(text), &again); failed || err != nil || again.Status != "reported" || again.DeliveredAs != "owner" || again.No == first.No {
		t.Fatalf("the owner left and the report was not delivered again: failed=%v %v %s", failed, err, text)
	}
	var in int
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM room_member WHERE room_id=? AND member_kind='user' AND member_id=? AND left_at IS NULL`, room, owner).Scan(&in); err != nil || in != 1 {
		t.Fatalf("the owner is not back in the chat: %d %v", in, err)
	}
}

// A bug chat does not count against the reporter's 10 new chats an hour with dm_agent, whether it is the owner's chat or a chat with a configured
// target agent.
func TestReportBugChatsDoNotCountAgainstTheNewChatLimit(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner chat"
		if configured {
			name = "configured target chat"
		}
		t.Run(name, func(t *testing.T) {
			b := newBugReportFixture(t)
			if configured {
				sink, _ := b.createToolAgentNamed(t, "role_worker_default", "bugsink")
				t.Setenv(bugReportTargetEnvVar, sink.ID)
			}
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_lead',?,0,'fresh_with_history','2026-01-01T00:00:00.000000000Z')`, b.lead.ID); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES ('trn_lead',?,'ses_lead',0,?,1,'normal','running','2026-01-01T00:00:00.000000000Z')`, b.lead.ID, b.room.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if text, failed := b.report(t, b.leadKey, nil); failed || !strings.Contains(text, `"reported"`) {
				t.Fatalf("%v %s", failed, text)
			}
			for i := range store.AgentDMNewChatsPerHour {
				peer, _ := b.createToolAgentNamed(t, "role_worker_default", "peer"+bugNo(int64(i)))
				if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
					_, err := tx.DMAgentAsTool(b.lead.ID, peer.ID, "hello")
					return err
				}); err != nil {
					t.Fatalf("ordinary chat %d of %d refused after a bug report: %v", i+1, store.AgentDMNewChatsPerHour, err)
				}
			}
		})
	}
}

// With a configured target agent, a report written into a chat that is over the hourly agent-turn limit is stored but wakes nobody. It is recorded
// as such (wake_skipped) and is not a live delivery: a retry before the limit resets is delivered again (and skipped again, counted), and a retry
// after it resets is delivered and wakes the target; then the same summary is a duplicate.
func TestReportBugRetryRedeliversWhenTheTargetWasNotWoken(t *testing.T) {
	b := newBugReportFixture(t)
	sink, _ := b.createToolAgentNamed(t, "role_worker_default", "bugsink")
	t.Setenv(bugReportTargetEnvVar, sink.ID)
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO session(id,agent_id,generation,start_mode,started_at) VALUES ('ses_sink',?,0,'fresh_with_history','2026-01-01T00:00:00.000000000Z')`, sink.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	woken := func(messageID string) bool {
		var n int
		if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM note WHERE agent_id=? AND message_id=?`, sink.ID, messageID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	report := func(key map[string]any) store.BugReportResult {
		t.Helper()
		text, failed := b.report(t, b.workerKey, key)
		var got store.BugReportResult
		if err := json.Unmarshal([]byte(text), &got); failed || err != nil {
			t.Fatalf("failed=%v %v %s", failed, err, text)
		}
		return got
	}
	// A primer report creates the chat and wakes the target.
	primer := report(map[string]any{"summary": "primer", "tool": "t", "error_code": "primer"})
	if primer.Status != "reported" || !woken(primer.MessageID) {
		t.Fatalf("primer: %+v woken=%v", primer, woken(primer.MessageID))
	}
	chat := b.chatRoom(t, primer.MessageID)
	setTurns := func(startedAt string) {
		t.Helper()
		if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
			if _, err := tx.Exec(`DELETE FROM turn WHERE id LIKE 'trn_cap_%'`); err != nil {
				return err
			}
			for i := range store.AgentDMTurnsPerHour {
				if _, err := tx.Exec(`INSERT INTO turn(id,agent_id,session_id,generation,room_id,attempt,mode,exec,started_at) VALUES (?,?,'ses_sink',0,?,1,'normal','exited',?)`,
					"trn_cap_"+bugNo(int64(i)), sink.ID, chat, startedAt); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	setTurns(time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z"))
	// Over the limit: the report is stored, the target is not woken.
	first := report(map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	if first.Status != "reported" || woken(first.MessageID) {
		t.Fatalf("capped first report: %+v woken=%v", first, woken(first.MessageID))
	}
	// A retry before the limit resets is not a duplicate of a delivery nobody was told about: delivered again, skipped again, counted.
	again := report(map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	if again.Status != "reported" || again.No == first.No || woken(again.MessageID) {
		t.Fatalf("retry while capped: %+v woken=%v", again, woken(again.MessageID))
	}
	// The limit resets (the turns are older than an hour): the retry is delivered and wakes the target.
	setTurns(time.Now().UTC().Add(-2 * time.Hour).Format("2006-01-02T15:04:05.000000000Z"))
	redelivered := report(map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	if redelivered.Status != "reported" || redelivered.No == again.No || !woken(redelivered.MessageID) {
		t.Fatalf("retry after the reset: %+v woken=%v", redelivered, woken(redelivered.MessageID))
	}
	// Now the delivery is alive: the same summary is a duplicate.
	if dup := report(map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"}); dup.Status != "already_reported" || dup.No != redelivered.No {
		t.Fatalf("after a woken delivery: %+v", dup)
	}
	// The skipped wakes are recorded on their rows; the woken ones are not.
	var skipped, notSkipped int
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COALESCE(SUM(wake_skipped),0),COALESCE(SUM(1-wake_skipped),0) FROM bug_report WHERE kind='report' AND code='team_flow_rule'`).Scan(&skipped, &notSkipped); err != nil || skipped != 2 || notSkipped != 1 {
		t.Fatalf("wake_skipped rows: skipped=%d woken=%d err=%v", skipped, notSkipped, err)
	}
}

// The owner is a person and needs no wake: an owner delivery is never recorded as skipped.
func TestReportBugOwnerDeliveryIsNeverWakeSkipped(t *testing.T) {
	b := newBugReportFixture(t)
	if text, failed := b.report(t, b.workerKey, nil); failed || !strings.Contains(text, `"delivered_as":"owner"`) {
		t.Fatalf("%v %s", failed, text)
	}
	var skipped int
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COALESCE(SUM(wake_skipped),0) FROM bug_report`).Scan(&skipped); err != nil || skipped != 0 {
		t.Fatalf("wake_skipped=%d err=%v", skipped, err)
	}
	if text, _ := b.report(t, b.leadKey, nil); !strings.Contains(text, `"already_reported"`) {
		t.Fatalf("an owner delivery is a live delivery: %s", text)
	}
}

// Every bug-report chat follows one visibility rule, whoever the recipient is: with a configured target agent too, a viewer of the target's project
// or of the reporter's project is not offered the chat, cannot join it and cannot read it, while the reporter, the target and the instance owner can.
func TestReportBugConfiguredTargetChatIsNotOfferedToProjectMembers(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	target, _ := b.secondProjectReporter(t, "bugtarget")
	t.Setenv(bugReportTargetEnvVar, target.ID)
	viewers := map[string]string{}
	for login, project := range map[string]string{"viewer1": b.project.ID, "viewer2": target.ProjectID} {
		registerSecondUser(t, b.fixture, login)
		user, err := b.db.UserByLogin(t.Context(), login)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'viewer')`, project, user.ID)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		viewers[login] = user.ID
	}
	text, failed := b.report(t, b.workerKey, nil)
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.DeliveredAs != "agent" || got.DeliveredTo != target.ID {
		t.Fatalf("failed=%v %v %s", failed, err, text)
	}
	room := b.chatRoom(t, got.MessageID)
	for login, id := range viewers {
		offers, err := b.db.AgentDMOffers(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		for _, offer := range offers {
			if offer.ID == room {
				t.Fatalf("%s is offered the configured-target bug chat", login)
			}
		}
		if err := b.db.JoinAgentDM(t.Context(), id, room); !errors.Is(err, store.ErrForbidden) {
			t.Fatalf("%s joined the configured-target bug chat: %v", login, err)
		}
		if err := b.db.UserRoomAccess(t.Context(), id, room); err == nil {
			t.Fatalf("%s can read the configured-target bug chat", login)
		}
	}
	if err := b.db.UserRoomAccess(t.Context(), owner, room); err != nil {
		t.Fatalf("the instance owner cannot read it: %v", err)
	}
	if _, err := b.db.AgentRoomHistory(t.Context(), b.worker.ID, b.worker.ProjectID, room, 0, 10); err != nil {
		t.Fatalf("the reporter cannot read it: %v", err)
	}
	if _, err := b.db.AgentRoomHistory(t.Context(), target.ID, target.ProjectID, room, 0, 10); err != nil {
		t.Fatalf("the target cannot read it: %v", err)
	}
}

// A viewer of the reporter's project and a viewer of the target's project get nothing of a bug chat through any reader a person has: archive
// search, the Inbox, the room's export, an attachment download, a message by number, the room itself and its history, and the event feed. The
// instance owner reads it. Checked with the owner fallback and with a configured target agent in another project.
func TestReportBugChatReachesNoProjectViewerThroughAnyReader(t *testing.T) {
	for _, configured := range []bool{false, true} {
		name := "owner fallback"
		if configured {
			name = "configured target"
		}
		t.Run(name, func(t *testing.T) {
			b := newBugReportFixture(t)
			// viewerB belongs to a SECOND project: the target's, or, with the owner fallback, one the reporter has nothing to do with.
			target, _ := b.secondProjectReporter(t, "bugtarget")
			targetProject := target.ProjectID
			if configured {
				t.Setenv(bugReportTargetEnvVar, target.ID)
			}
			type viewer struct {
				login, id, csrf string
				cookie          *http.Cookie
			}
			var viewers []viewer
			var viewerA viewer // the viewer of the reporter's project; the map below is walked in no fixed order
			for login, project := range map[string]string{"viewerA": b.project.ID, "viewerB": targetProject} {
				cookie, csrf := registerSecondUser(t, b.fixture, login)
				user, err := b.db.UserByLogin(t.Context(), login)
				if err != nil {
					t.Fatal(err)
				}
				if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
					_, err := tx.Exec(`INSERT OR IGNORE INTO membership(project_id,user_id,role) VALUES (?,?,'viewer')`, project, user.ID)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				viewers = append(viewers, viewer{login, user.ID, csrf, cookie})
				if login == "viewerA" {
					viewerA = viewers[len(viewers)-1]
				}
			}
			text, failed := b.report(t, b.workerKey, map[string]any{"actual": "BUG-CHAT-SECRET-TEXT"})
			var got store.BugReportResult
			if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.Status != "reported" {
				t.Fatalf("failed=%v %v %s", failed, err, text)
			}
			room := b.chatRoom(t, got.MessageID)
			// The owner puts an attachment into the chat, which a viewer must not be able to download.
			resp, attachment := uploadFile(t, b.fixture, room, "note.txt", []byte("BUG-CHAT-ATTACHMENT"))
			if resp.StatusCode != http.StatusCreated {
				t.Fatalf("the owner could not attach to the bug chat: %d", resp.StatusCode)
			}
			// Close the chat so archive search could see it if it were scoped to it.
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, room)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var message store.Message
			if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT no FROM message WHERE id=?`, got.MessageID).Scan(&message.No); err != nil {
				t.Fatal(err)
			}
			get := func(v viewer, path string) (int, string) {
				t.Helper()
				resp := b.requestAs(t, v.cookie, v.csrf, http.MethodGet, path, nil)
				defer resp.Body.Close()
				data, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, string(data)
			}
			for _, v := range viewers {
				readers := map[string]string{
					"archive search of the reporter's project": "/api/projects/" + b.project.ID + "/archive/search?q=BUG-CHAT-SECRET-TEXT",
					"archive search of the target's project":   "/api/projects/" + targetProject + "/archive/search?q=BUG-CHAT-SECRET-TEXT",
					"the Inbox":                                "/api/inbox",
					"export json":                              "/api/rooms/" + room + "/export?format=json",
					"export markdown":                          "/api/rooms/" + room + "/export?format=markdown",
					"attachment download":                      "/api/attachments/" + attachment.ID,
					"message by number":                        "/api/message-numbers/" + bugNo(message.No),
					"the room":                                 "/api/rooms/" + room,
					"room history":                             "/api/rooms/" + room + "/messages",
					"members":                                  "/api/rooms/" + room + "/members",
					"read receipts":                            "/api/rooms/" + room + "/read-receipts",
				}
				for reader, path := range readers {
					status, body := get(v, path)
					if strings.Contains(body, "BUG-CHAT-SECRET-TEXT") || strings.Contains(body, "BUG-CHAT-ATTACHMENT") || strings.Contains(body, room) && !strings.HasPrefix(reader, "the Inbox") {
						t.Errorf("%s: %s leaks the bug chat through %s (%d): %.200s", name, v.login, reader, status, body)
					}
					if (strings.HasPrefix(reader, "export") || reader == "attachment download" || reader == "message by number" || reader == "the room" || reader == "room history" || reader == "members" || reader == "read receipts") && status == http.StatusOK {
						t.Errorf("%s: %s got 200 from %s", name, v.login, reader)
					}
				}
				events, err := b.db.EventsAfter(t.Context(), v.id, 0, 1<<40)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if event.RoomID == room || strings.Contains(event.PayloadJSON, room) {
						t.Errorf("%s: %s's event feed carries the bug chat: %s %s", name, v.login, event.Kind, event.PayloadJSON)
					}
				}
			}
			// Positive controls: a reader that returns nothing for everyone would pass the checks above, so each reader is shown to work. The owner
			// downloads the attachment and reads the chat; the archive search finds the marker in an ordinary closed room of the reporter's project
			// for the owner and for a viewer (a bug chat belongs to no project, so no project search reaches it, for anybody).
			if resp := b.request(http.MethodGet, "/api/attachments/"+attachment.ID, nil, true); resp.StatusCode != http.StatusOK {
				t.Errorf("%s: the owner cannot download the attachment: %d", name, resp.StatusCode)
			} else if data, _ := io.ReadAll(resp.Body); !strings.Contains(string(data), "BUG-CHAT-ATTACHMENT") {
				t.Errorf("%s: the attachment came back without its content: %q", name, data)
			}
			if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
				if _, err := tx.InsertMessage(store.Message{RoomID: b.room.ID, AuthorKind: "user", AuthorID: b.ownerID(t), Body: "BUG-CHAT-SECRET-TEXT in an ordinary room"}); err != nil {
					return err
				}
				_, err := tx.Exec(`UPDATE room SET lifecycle='closed' WHERE id=?`, b.room.ID)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for who, status := range map[string]func() (int, string){
				"owner": func() (int, string) {
					r := b.request(http.MethodGet, "/api/projects/"+b.project.ID+"/archive/search?q=BUG-CHAT-SECRET-TEXT", nil, true)
					d, _ := io.ReadAll(r.Body)
					r.Body.Close()
					return r.StatusCode, string(d)
				},
				"viewerA": func() (int, string) {
					return get(viewerA, "/api/projects/"+b.project.ID+"/archive/search?q=BUG-CHAT-SECRET-TEXT")
				},
			} {
				if code, body := status(); code != http.StatusOK || !strings.Contains(body, b.room.ID) || strings.Contains(body, room) {
					t.Errorf("%s: archive search control for %s: %d %.200s", name, who, code, body)
				}
			}
			// The instance owner reads it.
			for reader, path := range map[string]string{"export": "/api/rooms/" + room + "/export?format=json", "room history": "/api/rooms/" + room + "/messages", "message by number": "/api/message-numbers/" + bugNo(message.No)} {
				resp := b.request(http.MethodGet, path, nil, true)
				data, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					t.Errorf("%s: the owner cannot read the bug chat through %s: %d %.200s", name, reader, resp.StatusCode, data)
				}
			}
			// Deletion: the owner removes the closed chat. No viewer's event feed carries the room, nor the user ids the removal used to list
			// (the people of the reporter's and the target's projects); the owner's feed does carry the removal.
			if err := b.db.RemoveRoom(t.Context(), room); err != nil {
				t.Fatal(err)
			}
			viewerIDs := map[string]bool{}
			for _, v := range viewers {
				viewerIDs[v.id] = true
			}
			for _, v := range viewers {
				events, err := b.db.EventsAfter(t.Context(), v.id, 0, 1<<40)
				if err != nil {
					t.Fatal(err)
				}
				for _, event := range events {
					if strings.Contains(event.PayloadJSON, room) || event.RoomID == room || event.Kind == "room_removed" {
						t.Errorf("%s: after the removal %s's feed carries it: %s %s", name, v.login, event.Kind, event.PayloadJSON)
					}
					for other := range viewerIDs {
						if other != v.id && event.Kind == "room_removed" && strings.Contains(event.PayloadJSON, other) {
							t.Errorf("%s: %s learns another project's user id from %s", name, v.login, event.Kind)
						}
					}
				}
			}
			if events, err := b.db.EventsAfter(t.Context(), b.ownerID(t), 0, 1<<40); err != nil {
				t.Fatal(err)
			} else {
				seen := false
				for _, event := range events {
					seen = seen || event.Kind == "room_removed" && strings.Contains(event.PayloadJSON, room)
				}
				if !seen {
					t.Errorf("%s: the owner's feed lacks the removal", name)
				}
			}
		})
	}
}

// With nobody to take a report only a notice is posted, and an agent cannot vary the summary to post notices without limit: notices count against the
// same 5-per-hour limit as reports.
func TestReportBugUndeliverableNoticesCountAgainstTheLimit(t *testing.T) {
	b := newBugReportFixture(t)
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE user SET disabled_at='2026-01-01T00:00:00.000Z' WHERE id=?`, b.ownerID(t))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for i := range store.BugReportsPerAgentPerHour {
		text, failed := b.report(t, b.workerKey, map[string]any{"summary": "summary " + bugNo(int64(i)), "tool": "t", "error_code": "c_" + bugNo(int64(i))})
		if failed || strings.Contains(text, "delivered_to") || !strings.Contains(text, `"notice":true`) {
			t.Fatalf("notice %d: %v %s", i, failed, text)
		}
	}
	text, failed := b.report(t, b.workerKey, map[string]any{"summary": "one more", "tool": "t", "error_code": "c_more"})
	if !failed || !strings.HasPrefix(text, "HTTP 429: ") || !strings.Contains(text, "bug_report_rate_limit") {
		t.Fatalf("the sixth notice was not refused: %v %q", failed, text)
	}
	if n := len(b.messages(t, `room_id=? AND author_kind='system' AND body LIKE '%nobody could take the report%'`, b.home)); n != store.BugReportsPerAgentPerHour {
		t.Fatalf("%d notices, want %d", n, store.BugReportsPerAgentPerHour)
	}
}

// The home-room notice of a known bug goes through the same hourly limit as every other row, and the check runs before anything is written: an agent
// at its limit that repeats a bug another project reported gets 429 and no notice.
func TestReportBugKnownBugNoticeIsRateLimitedBeforeItIsWritten(t *testing.T) {
	b := newBugReportFixture(t)
	other, otherKey := b.secondProjectReporter(t, "bugother")
	if text, failed := b.report(t, b.workerKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"}); failed || !strings.Contains(text, `"reported"`) {
		t.Fatalf("%v %s", failed, text)
	}
	for i := range store.BugReportsPerAgentPerHour {
		if text, failed := b.report(t, otherKey, map[string]any{"summary": "own " + bugNo(int64(i)), "tool": "t", "error_code": "o_" + bugNo(int64(i))}); failed || !strings.Contains(text, `"reported"`) {
			t.Fatalf("own report %d: %v %s", i, failed, text)
		}
	}
	var otherHome string
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT id FROM room WHERE project_id=? AND kind='home'`, other.ProjectID).Scan(&otherHome); err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, otherKey, map[string]any{"tool": "resume_agent", "error_code": "team_flow_rule"})
	if !failed || !strings.HasPrefix(text, "HTTP 429: ") {
		t.Fatalf("a known-bug notice over the limit: %v %q", failed, text)
	}
	if n := len(b.messages(t, `room_id=? AND author_kind='system' AND body LIKE '%hit a known aimebu bug%'`, otherHome)); n != 0 {
		t.Fatalf("a notice was written past the limit: %d", n)
	}
}

// An Inbox item raised in a bug chat (a recovery of the target's turn there, for instance) reaches the instance owner only: an operator of the
// reporter's project, who sees such an item of any other room of the project, does not see this one. A control item of an ordinary room shows the
// Inbox reader works for that operator.
func TestReportBugChatInboxItemsReachTheOwnerOnly(t *testing.T) {
	b := newBugReportFixture(t)
	owner := b.ownerID(t)
	cookie, csrf := registerSecondUser(t, b.fixture, "operatorA")
	op, err := b.db.UserByLogin(t.Context(), "operatorA")
	if err != nil {
		t.Fatal(err)
	}
	text, failed := b.report(t, b.workerKey, nil)
	var got store.BugReportResult
	if err := json.Unmarshal([]byte(text), &got); failed || err != nil || got.DeliveredAs != "owner" {
		t.Fatalf("failed=%v %v %s", failed, err, text)
	}
	room := b.chatRoom(t, got.MessageID)
	if err := b.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'operator')`, b.project.ID, op.ID); err != nil {
			return err
		}
		for id, roomID := range map[string]string{"inb_bugchat": room, "inb_control": b.room.ID} {
			if _, err := tx.Exec(`INSERT INTO inbox_item(id,project_id,room_id,agent_id,requester_kind,requester_id,kind,options_json,created_at) VALUES (?,?,?,?,'agent',?,'recovery','{"text":"recovery","options":[]}','2026-01-01T00:00:00.000000000Z')`,
				id, b.project.ID, roomID, b.worker.ID, b.worker.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ids := func(userID string) map[string]bool {
		items, err := b.db.InboxForUser(t.Context(), userID)
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]bool{}
		for _, item := range items {
			out[item.ID] = true
		}
		return out
	}
	if seen := ids(op.ID); !seen["inb_control"] || seen["inb_bugchat"] {
		t.Fatalf("the operator's Inbox: %v", seen)
	}
	if seen := ids(owner); !seen["inb_control"] || !seen["inb_bugchat"] {
		t.Fatalf("the owner's Inbox: %v", seen)
	}
	resp := b.requestAs(t, cookie, csrf, http.MethodGet, "/api/inbox", nil)
	data, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(data), "inb_bugchat") || !strings.Contains(string(data), "inb_control") {
		t.Fatalf("GET /api/inbox for the operator: %.300s", data)
	}
}

// The dedup key is the same tool, error code and summary, each part empty when a report lacks it: reports with no tool and the same summary but
// different codes are two reports, and the same summary with the same code is a duplicate.
func TestReportBugDedupKeyIsToolCodeAndSummary(t *testing.T) {
	b := newBugReportFixture(t)
	file := func(key string, extra map[string]any) store.BugReportResult {
		t.Helper()
		args := map[string]any{"summary": "the same words", "error_code": key}
		for k, v := range extra {
			args[k] = v
		}
		text, failed := b.report(t, b.workerKey, args)
		var got store.BugReportResult
		if err := json.Unmarshal([]byte(text), &got); failed || err != nil {
			t.Fatalf("failed=%v %v %s", failed, err, text)
		}
		return got
	}
	first := file("code_one", map[string]any{"call": "first call"})
	second := file("code_two", map[string]any{"call": "second call"})
	if first.Status != "reported" || second.Status != "reported" || first.No == second.No {
		t.Fatalf("two codes with one summary are two reports: %+v %+v", first, second)
	}
	if got := len(b.messages(t, `body LIKE 'Bug report from agent %'`)); got != 2 {
		t.Fatalf("%d reports delivered, want 2", got)
	}
	if again := file("code_one", nil); again.Status != "already_reported" || again.No != first.No {
		t.Fatalf("the same code and summary: %+v", again)
	}
	// A tool makes a third key; the same words with another tool are another report too.
	if tooled := file("code_one", map[string]any{"tool": "dm_agent"}); tooled.Status != "reported" {
		t.Fatalf("another tool: %+v", tooled)
	}
}

// A summary of only whitespace is as empty as no summary: rejected with 400 invalid_request, nothing stored.
func TestReportBugWhitespaceSummaryIsRejected(t *testing.T) {
	b := newBugReportFixture(t)
	for _, summary := range []string{"   ", "\n\t "} {
		resp := b.toolPost(t, "/api/agent/bug-reports", b.workerKey, "ws", map[string]any{"summary": summary, "call": "c", "actual": "a", "expected": "e"})
		data, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(data), "invalid_request") {
			t.Fatalf("summary %q: %d %s", summary, resp.StatusCode, data)
		}
	}
	text, failed := b.mcpToolCall(t, b.workerKey, "report_bug", map[string]any{"summary": "  ", "call": "c", "actual": "a", "expected": "e"})
	if !failed || strings.Contains(text, answer.ReportBugHint) {
		t.Fatalf("through the toolbox: %v %q", failed, text)
	}
	var rows int
	if err := b.db.DoctorReadDB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM bug_report`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rows=%d err=%v", rows, err)
	}
}
