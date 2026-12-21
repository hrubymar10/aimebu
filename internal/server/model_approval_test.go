package server

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/answer"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// seedFakePool configures a role's default pool with the fake harness of the
// fixture machine, so the model-approval gate has a pool to judge against: the
// fake/test/test choice is in it, model-b is not. Safe to call for several roles.
func seedFakePool(t *testing.T, f *fixture, role string) {
	t.Helper()
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT OR IGNORE INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lnch_fake',?,'fake','test','fake',1),('lnch_other',?,'fake','alternate','fake',1)`, f.machineID, f.machineID); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR IGNORE INTO harness_model(launcher_id,slug,label,is_default,position) VALUES ('lnch_fake','test','Test',1,0),('lnch_fake','model-b','Model Bee',0,1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/role-spawn-defaults/"+role,
		map[string]any{"inherit": false, "default_agents": []map[string]string{{"launcher_id": "lnch_fake", "model": "test"}}, "pick_mode": "in_turn"}, true)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set %s pool: %d", role, resp.StatusCode)
	}
}

// personMessage posts a message as the owner and returns its id and number.
func personMessage(t *testing.T, f *fixture, roomID, body string) (string, int64) {
	t.Helper()
	resp := f.request(http.MethodPost, "/api/rooms/"+roomID+"/messages", map[string]string{"body": body}, true)
	defer resp.Body.Close()
	var message store.Message
	if err := json.NewDecoder(resp.Body).Decode(&message); err != nil || resp.StatusCode/100 != 2 || message.ID == "" {
		t.Fatalf("post message: %d %v", resp.StatusCode, err)
	}
	return message.ID, message.No
}

func TestModelApprovalRejectsNegatedFreeText(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	id, _ := personMessage(t, f, f.room.ID, "no, don't use fake test model-b")
	choice := map[string]any{"room_id": f.room.ID, "role_key": "worker", "tool": "fake", "variant": "test", "model": "model-b", "reason": "the task asked for it", "approved_by": id, "request_key": "reject-negation"}
	text, failed := mcpToolCall(t, f, key, "spawn_agent", choice)
	if !failed || !strings.Contains(text, "model_not_approved") || !strings.Contains(text, "approve-model tool=fake variant=test model=model-b") {
		t.Fatalf("negated free text opened the gate or lacked the paste-ready marker: failed=%v %s", failed, text)
	}
}

func TestModelApprovalMarkerCases(t *testing.T) {
	request := agentSpawnRequest{Tool: "claude", Variant: "harness-docker", Model: "claude-opus-5-5"}
	labels := []string{"Opus 5.5"}
	cases := []struct {
		name, body, want string
		standing         bool
	}{
		{"negation", "no, don't use claude docker claude-opus-5-5", "has no approve-model marker line", false},
		{"exact", "approve-model tool=claude variant=harness-docker model=claude-opus-5-5", "", false},
		{"code block", "```\napprove-model tool=claude variant=harness-docker model=claude-opus-5-5\n```", "", false},
		{"case", "APPROVE-MODEL TOOL=CLAUDE VARIANT=HARNESS-DOCKER MODEL=CLAUDE-OPUS-5-5", "", false},
		{"docker alias", "approve-model tool=claude variant=docker model=claude-opus-5-5", "", false},
		{"label", "approve-model tool=claude variant=docker model=\"Opus 5.5\"", "", false},
		{"wrong tool", "approve-model tool=codex variant=docker model=claude-opus-5-5", "marker has a different tool", false},
		{"wrong variant", "approve-model tool=claude variant=native model=claude-opus-5-5", "marker has a different variant", false},
		{"wrong model", "approve-model tool=claude variant=docker model=sonnet", "marker has a different model", false},
		{"missing tool", "approve-model variant=docker model=claude-opus-5-5", "marker is missing tool", false},
		{"missing variant", "approve-model tool=claude model=claude-opus-5-5", "marker is missing variant", false},
		{"missing model", "approve-model tool=claude variant=docker", "marker is missing model", false},
		{"malformed", "approve-model tool claude variant=docker model=claude-opus-5-5", "marker must use key=value fields", false},
		{"duplicate key", "approve-model tool=claude tool=codex variant=docker model=claude-opus-5-5", "marker repeats key tool", false},
		{"two markers", "approve-model tool=codex variant=docker model=sonnet\napprove-model tool=claude variant=docker model=claude-opus-5-5", "", false},
		{"one leading mention", "@agt_01M97SQZ3M4MTBSZCNNFTC77TQ approve-model tool=claude variant=docker model=claude-opus-5-5", "", false},
		{"two leading mentions", "@agt_01M97SQZ3M4MTBSZCNNFTC77TQ @usr_01M7Q3EMS7WGJDSYQ4XWV5XZ6F\tapprove-model tool=claude variant=docker model=claude-opus-5-5", "", false},
		{"slug and login mentions", "  @zeno @alice approve-model tool=claude variant=docker model=claude-opus-5-5", "", false},
		{"mention then prose", "@zeno please approve-model tool=claude variant=docker model=claude-opus-5-5", "has no approve-model marker line", false},
		{"prose before marker", "please approve-model tool=claude variant=docker model=claude-opus-5-5", "has no approve-model marker line", false},
		{"mention only", "@zeno", "has no approve-model marker line", false},
		{"standing", "approve-model tool=claude variant=docker model=claude-opus-5-5 standing=true", "", true},
		{"standing mismatch", "approve-model tool=claude variant=docker model=claude-opus-5-5 standing=true", "marker standing value differs from the message scope", false},
		{"standing false mismatch", "approve-model tool=claude variant=docker model=claude-opus-5-5 standing=false", "marker standing value differs from the message scope", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := modelApprovalMarkerMismatch(tc.body, request, labels, tc.standing)
			if got != tc.want {
				t.Fatalf("mismatch=%q, want %q", got, tc.want)
			}
		})
	}
	if got := modelApprovalMarkerMismatch("approve-model tool=claude model=claude-opus-5-5", agentSpawnRequest{Tool: "claude", Model: "claude-opus-5-5"}, labels, false); got != "" {
		t.Fatalf("omitted unset variant: %s", got)
	}
}

// TestAgentSpawnModelApproval drives the model-approval gate through the
// spawn_agent tool: a harness choice outside the role's pool is refused with
// 409 model_not_approved unless a person's message approves it, an in-pool
// choice never needs one, and a person's own spawn is never gated. The fake
// test harness only starts fake/test/test, so an approved out-of-pool model
// gets past the gate and is then refused by the harness's own model list: the
// test asserts that later refusal to show the gate opened.
func TestAgentSpawnModelApproval(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})

	args := func(requestKey string, choice map[string]string, approvedBy string) map[string]any {
		out := map[string]any{"room_id": f.room.ID, "role_key": "worker", "reason": "the task asked for it", "request_key": requestKey}
		for name, value := range choice {
			out[name] = value
		}
		if approvedBy != "" {
			out["approved_by"] = approvedBy
		}
		return out
	}
	inPool := map[string]string{"tool": "fake", "variant": "test", "model": "test"}
	outOfPool := map[string]string{"tool": "fake", "variant": "test", "model": "model-b"}
	// A harness the fixture machine lists as a launcher, so the choice resolves and the gate is what refuses it.
	otherTool := map[string]string{"tool": "codex", "variant": "native", "model": "gpt-6-sol"}

	// A model outside the pool without an approval is refused, reason or not.
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-refused", outOfPool, "")); !failed ||
		!strings.HasPrefix(text, "HTTP 409") || !strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn outside the pool without approval: failed=%v %s", failed, text)
	}
	// So is a choice outside the pool by its tool. A tool and variant the machine has no launcher for never reaches
	// this gate: it is refused with 409 launcher_unavailable first (TestSpawnApprovalValidatesTheChoiceFirst).
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-tool", otherTool, "")); !failed ||
		!strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn of a tool outside the pool: failed=%v %s", failed, text)
	}
	if _, err := f.exec(`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled)
		VALUES ('lnch_docker',?,'fake','harness-docker','fake',1)`, f.machineID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`INSERT INTO harness_model(launcher_id,slug,label,is_default,position)
		VALUES ('lnch_docker','model-b','Model Bee',1,0)`); err != nil {
		t.Fatal(err)
	}
	_, nativeApproval := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=native model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-docker-mismatch", map[string]string{
		"tool": "fake", "variant": "native", "launcher_id": "lnch_docker", "model": "model-b"}, strconv.Itoa(int(nativeApproval)))); !failed ||
		!strings.Contains(text, "launcher_unavailable") {
		t.Fatalf("docker launcher accepted native variant: failed=%v %s", failed, text)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-docker-missing-variant", map[string]string{
		"tool": "fake", "launcher_id": "lnch_docker", "model": "model-b"}, strconv.Itoa(int(nativeApproval)))); !failed ||
		!strings.Contains(text, "model_not_approved") {
		t.Fatalf("docker launcher accepted native-only approval without variant: failed=%v %s", failed, text)
	}

	// An agent's message approves nothing, and neither does a system message,
	// an unknown message, or a message of another project.
	agentMessage, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "agent", AuthorID: lead.ID, Body: "take model-b"})
	if err != nil {
		t.Fatal(err)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-agent", outOfPool, agentMessage.ID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "person") {
		t.Fatalf("spawn approved by an agent's message: failed=%v %s", failed, text)
	}
	systemMessage, err := f.db.InsertMessage(t.Context(), store.Message{RoomID: f.room.ID, AuthorKind: "system", AuthorID: "system", Body: "notice"})
	if err != nil {
		t.Fatal(err)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-system", outOfPool, systemMessage.ID)); !failed ||
		!strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn approved by a system message: failed=%v %s", failed, text)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-unknown", outOfPool, "msg_missing")); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "no message") {
		t.Fatalf("spawn approved by an unknown message: failed=%v %s", failed, text)
	}
	resp := f.request(http.MethodPost, "/api/projects", map[string]string{"name": "other", "folder": f.t.TempDir()}, true)
	var other store.Project
	if err := json.NewDecoder(resp.Body).Decode(&other); err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("other project: %d %v", resp.StatusCode, err)
	}
	resp.Body.Close()
	resp = f.request(http.MethodGet, "/api/projects/"+other.ID+"/rooms", nil, false)
	var otherRooms []store.Room
	if err := json.NewDecoder(resp.Body).Decode(&otherRooms); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var otherHome string
	for _, room := range otherRooms {
		if room.Kind == "home" {
			otherHome = room.ID
			break
		}
	}
	otherID, _ := personMessage(t, f, otherHome, "approve model-b over there")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-other", outOfPool, otherID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "another project") {
		t.Fatalf("spawn approved by another project's message: failed=%v %s", failed, text)
	}

	// A person's unrelated, expired, or unreadable message cannot authorize
	// the model, even though each is a valid message reference.
	unrelatedID, _ := personMessage(t, f, f.room.ID, "Please finish the review")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-unrelated", outOfPool, unrelatedID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "marker line") ||
		!strings.Contains(text, "'approve-model tool=fake variant=test model=model-b'") {
		t.Fatalf("unrelated approval: failed=%v %s", failed, text)
	}
	toolOnlyID, _ := personMessage(t, f, f.room.ID, "approve-model tool=FAKE")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-tool-only", outOfPool, toolOnlyID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "missing variant") {
		t.Fatalf("tool-only approval: failed=%v %s", failed, text)
	}
	wrongToolID, _ := personMessage(t, f, f.room.ID, "approve-model tool=codex variant=test model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-wrong-tool", outOfPool, wrongToolID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "different tool") {
		t.Fatalf("wrong-tool approval: failed=%v %s", failed, text)
	}
	wrongVariantID, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=alternate model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-wrong-variant", outOfPool, wrongVariantID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "different variant") {
		t.Fatalf("wrong-variant approval: failed=%v %s", failed, text)
	}
	// The message must name the exact choice: the model alone, or the model
	// with only one of the tool and variant, is refused with what is missing.
	modelOnlyID, _ := personMessage(t, f, f.room.ID, "approve-model model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-model-only", outOfPool, modelOnlyID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "missing tool") ||
		!strings.Contains(text, "'approve-model tool=fake variant=test model=model-b'") {
		t.Fatalf("model-only approval: failed=%v %s", failed, text)
	}
	noVariantID, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-no-variant", outOfPool, noVariantID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "missing variant") {
		t.Fatalf("approval without the variant: failed=%v %s", failed, text)
	}
	noToolID, _ := personMessage(t, f, f.room.ID, "approve-model variant=test model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-no-tool", outOfPool, noToolID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "missing tool") {
		t.Fatalf("approval without the tool: failed=%v %s", failed, text)
	}
	oldID, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=MODEL-B")
	if _, err := f.exec(`UPDATE message SET created_at=? WHERE id=?`, time.Now().UTC().Add(-25*time.Hour).Format(time.RFC3339Nano), oldID); err != nil {
		t.Fatal(err)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-old", outOfPool, oldID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "expired after 24 hours") || !strings.Contains(text, "new approval message") || !strings.Contains(text, "Make standing approval") {
		t.Fatalf("expired approval: failed=%v %s", failed, text)
	}
	hidden, err := f.db.CreateRoom(t.Context(), store.Room{ProjectID: f.project.ID, Kind: "task", Title: "private approval", CreatedBy: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE room SET restricted=1 WHERE id=?`, hidden.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`DELETE FROM room_member WHERE room_id=? AND member_kind='agent' AND member_id=?`, hidden.ID, lead.ID); err != nil {
		t.Fatal(err)
	}
	hiddenID, _ := personMessage(t, f, hidden.ID, "approve-model tool=fake variant=test model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-hidden", outOfPool, hiddenID)); !failed ||
		!strings.Contains(text, "model_not_approved") || !strings.Contains(text, "cannot read") {
		t.Fatalf("unreadable approval: failed=%v %s", failed, text)
	}

	// A person's message opens the gate: the out-of-pool model is no longer
	// refused with model_not_approved (the fake harness's own model list
	// refuses it later, which is not this gate's answer).
	approvedID, approvedNo := personMessage(t, f, f.room.ID, "approve-model tool=FAKE variant=Test model=MODEL-B")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-opened", outOfPool, approvedID)); !failed ||
		!strings.Contains(text, "adapter_unlisted") || strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn approved by a person's message: failed=%v %s", failed, text)
	}
	labelID, _ := personMessage(t, f, f.room.ID, "Approve-Model tool=fake variant=test model=\"MODEL BEE\"")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-label", outOfPool, labelID)); !failed ||
		!strings.Contains(text, "adapter_unlisted") || strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn approved by model label: failed=%v %s", failed, text)
	}

	// The example the refusals give (approvalRuleText) must itself pass the
	// gate: a message made of exactly the marker line the refusal suggests opens it,
	// so the example never leads to a second refusal.
	exampleID, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-example", outOfPool, exampleID)); !failed ||
		!strings.Contains(text, "adapter_unlisted") || strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn approved by the refusal's own marker line: failed=%v %s", failed, text)
	}

	// The approval is recorded on the agent: on the answered card, on the
	// stored card the API view serves, and on the spawn event. The message may
	// be named by its number as well as by its id.
	spawned := spawnViaTool(t, f, key, args("ma-recorded", inPool, approvedID))
	if spawned.ApprovedBy != approvedID {
		t.Fatalf("card approved_by=%q, want %q", spawned.ApprovedBy, approvedID)
	}
	byNumber := spawnViaTool(t, f, key, args("ma-number", inPool, "#"+strconv.Itoa(int(approvedNo))))
	if byNumber.ApprovedBy != approvedID {
		t.Fatalf("number approval recorded %q, want the message id %q", byNumber.ApprovedBy, approvedID)
	}
	card, err := f.db.AgentCardByID(t.Context(), spawned.ID)
	if err != nil || card.ApprovedBy != approvedID {
		t.Fatalf("stored card approved_by=%q err=%v", card.ApprovedBy, err)
	}
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.db.EventsAfter(t.Context(), owner.ID, 0, 1<<62)
	if err != nil {
		t.Fatal(err)
	}
	spawnEvent := false
	for _, event := range events {
		if event.Kind == "agent_spawn_requested" && event.AgentID == spawned.ID && strings.Contains(event.PayloadJSON, approvedID) {
			spawnEvent = true
			break
		}
	}
	if !spawnEvent {
		t.Fatal("the spawn event does not carry the approving message")
	}

	// A pool choice never needs an approval.
	spawnViaTool(t, f, key, args("ma-pool", inPool, ""))
}

func TestStandingModelApprovalCanBeGrantedAndRevoked(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	approvedID, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=model-b")
	legacyID, _ := personMessage(t, f, f.room.ID, "fake test model-b is approved")
	legacyGrant := f.request(http.MethodPost, "/api/messages/"+legacyID+"/standing-approval", map[string]any{}, true)
	legacyGrant.Body.Close()
	if legacyGrant.StatusCode != 200 {
		t.Fatalf("legacy standing grant: %d", legacyGrant.StatusCode)
	}
	legacyChoice := map[string]any{"room_id": f.room.ID, "role_key": "worker", "tool": "fake", "variant": "test", "model": "model-b", "reason": "old approval", "approved_by": legacyID, "request_key": "legacy-standing"}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", legacyChoice); !failed || !strings.Contains(text, "model_not_approved") || !strings.Contains(text, "approve-model tool=fake variant=test model=model-b") {
		t.Fatalf("legacy free-text standing approval remained valid: failed=%v %s", failed, text)
	}
	if _, err := f.exec(`UPDATE message SET created_at=? WHERE id=?`, time.Now().UTC().Add(-48*time.Hour).Format(time.RFC3339Nano), approvedID); err != nil {
		t.Fatal(err)
	}
	choice := func(requestKey string) map[string]any {
		return map[string]any{"room_id": f.room.ID, "role_key": "worker", "tool": "fake", "variant": "test", "model": "model-b", "reason": "approved choice", "approved_by": approvedID, "request_key": requestKey}
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", choice("standing-before")); !failed || !strings.Contains(text, "expired after 24 hours") || !strings.Contains(text, "Make standing approval") {
		t.Fatalf("old ordinary approval: failed=%v %s", failed, text)
	}
	grant := f.request(http.MethodPost, "/api/messages/"+approvedID+"/standing-approval", map[string]any{}, true)
	grant.Body.Close()
	if grant.StatusCode != 200 {
		t.Fatalf("grant status=%d", grant.StatusCode)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", choice("standing-after")); !failed || !strings.Contains(text, "adapter_unlisted") || strings.Contains(text, "model_not_approved") {
		t.Fatalf("standing approval did not open gate: failed=%v %s", failed, text)
	}
	inPool := map[string]any{"room_id": f.room.ID, "role_key": "worker", "tool": "fake", "variant": "test", "model": "test", "approved_by": approvedID, "request_key": "standing-card"}
	card := spawnViaTool(t, f, key, inPool)
	if card.ApprovedByScope != "standing" {
		t.Fatalf("spawn card scope=%q", card.ApprovedByScope)
	}
	stored, err := f.db.AgentCardByID(t.Context(), card.ID)
	if err != nil || stored.ApprovedByScope != "standing" {
		t.Fatalf("stored card scope=%q err=%v", stored.ApprovedByScope, err)
	}
	message, _, _, err := f.db.SpawnApprovalMessage(t.Context(), approvedID, lead.ID, f.project.ID)
	if err != nil || message.ApprovalScope != "standing" {
		t.Fatalf("message scope=%q err=%v", message.ApprovalScope, err)
	}
	revoke := f.request(http.MethodPost, "/api/messages/"+approvedID+"/revoke-approval", map[string]any{}, true)
	revoke.Body.Close()
	if revoke.StatusCode != 200 {
		t.Fatalf("revoke status=%d", revoke.StatusCode)
	}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", choice("standing-revoked")); !failed || !strings.Contains(text, "revoked") {
		t.Fatalf("revoked approval opened gate: failed=%v %s", failed, text)
	}
	stored, err = f.db.AgentCardByID(t.Context(), card.ID)
	if err != nil || stored.ApprovedByScope != "standing" {
		t.Fatalf("past card lost scope=%q err=%v", stored.ApprovedByScope, err)
	}
	regain := f.request(http.MethodPost, "/api/messages/"+approvedID+"/standing-approval", map[string]any{}, true)
	regain.Body.Close()
	if regain.StatusCode != 409 {
		t.Fatalf("revoked message regained scope: %d", regain.StatusCode)
	}
	posted := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]any{
		"body": "approve-model tool=fake variant=test model=model-b", "approval_scope": "standing"}, true)
	defer posted.Body.Close()
	var created map[string]any
	if err := json.NewDecoder(posted.Body).Decode(&created); err != nil || posted.StatusCode != 201 || created["approval_scope"] != "standing" {
		t.Fatalf("standing API field: status=%d body=%v err=%v", posted.StatusCode, created, err)
	}
}

func TestStandingGrantRequiresMessageAuthor(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	cookie, csrf := registerSecondUser(t, f, "coowner")
	member, err := f.db.UserByLogin(t.Context(), "coowner")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO membership(project_id,user_id,role) VALUES (?,?,'owner')`, f.project.ID, member.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	posted := f.request(http.MethodPost, "/api/rooms/"+f.room.ID+"/messages", map[string]any{"body": "approve-model tool=fake variant=test model=model-b"}, true)
	var message struct {
		ID string `json:"id"`
	}
	if err := json.NewDecoder(posted.Body).Decode(&message); err != nil || posted.StatusCode != 201 {
		t.Fatalf("post: status=%d id=%q err=%v", posted.StatusCode, message.ID, err)
	}
	posted.Body.Close()
	path := "/api/messages/" + message.ID
	grant := f.requestAs(t, cookie, csrf, http.MethodPost, path+"/standing-approval", map[string]any{})
	grant.Body.Close()
	if grant.StatusCode != 403 {
		t.Fatalf("other project owner granted standing approval: %d", grant.StatusCode)
	}
	grant = f.request(http.MethodPost, path+"/standing-approval", map[string]any{}, true)
	grant.Body.Close()
	if grant.StatusCode != 200 {
		t.Fatalf("author grant: %d", grant.StatusCode)
	}
	revoke := f.requestAs(t, cookie, csrf, http.MethodPost, path+"/revoke-approval", map[string]any{})
	revoke.Body.Close()
	if revoke.StatusCode != 200 {
		t.Fatalf("other project owner revoke: %d", revoke.StatusCode)
	}
}

// TestSpawnApprovalValidatesTheChoiceFirst: the approve-model marker used to be printed before the variant and the model slug were
// validated, so a person had to approve twice (the first marker named no variant, then the marker had to name the canonical slug). Every
// input error that needs no person is refused first, with the spawn's own answer and no marker; once the choice is complete the refusal
// prints the canonical marker, which one approval opens.
func TestSpawnApprovalValidatesTheChoiceFirst(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	codex := f.harness(t, "codex", "native")
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE machine_launcher SET enabled=1 WHERE id=?`, codex.ID); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE role SET spawn_defaults_json=? WHERE role_key='worker'`,
			`[{"launcher_id":"`+codex.ID+`","model":"gpt-6-sol"}]`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	launcherMachine(t, f, codex)
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})

	args := func(requestKey string, choice map[string]any) map[string]any {
		out := map[string]any{"room_id": f.room.ID, "role_key": "worker", "reason": "the task asked for it", "request_key": requestKey}
		for name, value := range choice {
			out[name] = value
		}
		return out
	}
	// The model is a label the harness lists: the gate judges the slug it resolves to.
	choice := map[string]any{"tool": "codex", "model": "GPT-6 Luna"}

	// No variant: the spawn's own 400, and no marker to take to a person.
	text, failed := mcpToolCall(t, f, key, "spawn_agent", args("rc3-no-variant", choice))
	if !failed || !strings.Contains(text, "add variant (e.g. docker)") || strings.Contains(text, "approve-model") {
		t.Fatalf("a spawn without a variant asked for an approval: failed=%v %s", failed, text)
	}
	// A model the harness does not list: the harness's own 400, no marker.
	unlisted := map[string]any{"tool": "codex", "variant": "native", "model": "gpt-6-missing"}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("rc3-unlisted", unlisted)); !failed ||
		!strings.Contains(text, "model_unlisted") || strings.Contains(text, "approve-model") {
		t.Fatalf("an unlisted model asked for an approval: failed=%v %s", failed, text)
	}
	// A launcher that belongs to another machine: 409 launcher_unavailable before the gate, no marker.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO machine(id,name,key_hash,approved) VALUES ('mch_rc3_other','other','hash',1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO machine_launcher(id,machine_id,tool,name,command,enabled) VALUES ('lnch_rc3_other','mch_rc3_other','codex','native','codex',1)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	elsewhere := map[string]any{"tool": "codex", "variant": "native", "model": "GPT-6 Luna", "launcher_id": "lnch_rc3_other"}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("rc3-launcher", elsewhere)); !failed ||
		!strings.Contains(text, "launcher_unavailable") || strings.Contains(text, "approve-model") {
		t.Fatalf("a launcher of another machine asked for an approval: failed=%v %s", failed, text)
	}
	// A tool and variant no launcher on this machine runs: 409 launcher_unavailable before the gate, no marker.
	unknownHarness := map[string]any{"tool": "opencode", "variant": "docker", "model": "gpt-6-sol"}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("rc3-unknown-harness", unknownHarness)); !failed ||
		!strings.Contains(text, "launcher_unavailable") || strings.Contains(text, "approve-model") {
		t.Fatalf("a harness no launcher here runs asked for an approval: failed=%v %s", failed, text)
	}

	// The complete choice outside the pool: one 409 whose marker names the canonical slug, then one approval that opens it.
	outOfPool := map[string]any{"tool": "codex", "variant": "native", "model": "GPT-6 Luna"}
	text, failed = mcpToolCall(t, f, key, "spawn_agent", args("rc3-gated", outOfPool))
	if !failed || !strings.Contains(text, "model_not_approved") ||
		!strings.Contains(text, "approve-model tool=codex variant=native model=gpt-6-luna") {
		t.Fatalf("the gate did not print the canonical marker: failed=%v %s", failed, text)
	}
	approvedID, _ := personMessage(t, f, f.room.ID, "approve-model tool=codex variant=native model=gpt-6-luna")
	card := spawnViaTool(t, f, key, args("rc3-approved", map[string]any{"tool": "codex", "variant": "native",
		"model": "GPT-6 Luna", "approved_by": approvedID}))
	if card.Model != "gpt-6-luna" || card.ApprovedBy != approvedID {
		t.Fatalf("spawn approved in one step: %+v", card)
	}
}

// TestPersonSpawnIsNeverGated shows the model-approval gate is an agent-tool
// rule: a person's own spawn of the same role answers as it always did, and
// never with model_not_approved.
func TestPersonSpawnIsNeverGated(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{})

	personSpawn := func(key string, choice map[string]string) (int, store.AgentCard, map[string]string) {
		t.Helper()
		body := map[string]any{"role_key": "worker", "reason": "owner choice"}
		for name, value := range choice {
			body[name] = value
		}
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, _ := http.NewRequest(http.MethodPost, f.http.URL+"/api/rooms/"+f.room.ID+"/agents", strings.NewReader(string(data)))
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
		if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
			t.Fatal(err)
		}
		var card store.AgentCard
		encoded, _ := json.Marshal(raw)
		_ = json.Unmarshal(encoded, &card)
		refusal := map[string]string{}
		for name, value := range raw {
			if text, ok := value.(string); ok {
				refusal[name] = text
			}
		}
		return resp.StatusCode, card, refusal
	}

	status, personCard, _ := personSpawn("ma-person-1", map[string]string{"tool": "fake", "variant": "test", "model": "test"})
	if status != http.StatusCreated {
		t.Fatalf("person spawn from the pool: %d", status)
	}
	if personCard.ApprovedBy != "" {
		t.Fatalf("a person's spawn recorded an approval: %q", personCard.ApprovedBy)
	}

	// The same route with a model outside the pool is judged by the harness's
	// model list, not by the approval gate.
	status, _, refusal := personSpawn("ma-person-2", map[string]string{"tool": "fake", "variant": "test", "model": "model-b"})
	if status == http.StatusConflict && refusal["error"] == "model_not_approved" {
		t.Fatalf("a person's spawn was gated: %d %v", status, refusal)
	}
}

// TestLeadSpawnsResearcherInDispatcherFlow covers the who-spawns-researcher
// rules in the leader-dispatcher flow: the leader spawns a researcher itself
// (from the role's pool, so no approval is needed), is still refused a worker,
// and its own out-of-pool researcher spawn needs a person's approved_by just
// like any other agent's.
func TestLeadSpawnsResearcherInDispatcherFlow(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	// The flow-rule refusal of the lead's worker spawn must not be preempted by the model gate: put the fake/test choice in the worker pool.
	seedFakePool(t, f, "worker")
	// The lead joins the seeded task room before the flow is applied: the
	// flow's join rules keep a leader out of a plain task room, so an agent
	// created afterwards could not be added to one.
	lead, key := f.createToolAgent(t, "role_leader_default")
	resp := f.request(http.MethodPut, "/api/projects/"+f.project.ID+"/team-flow", map[string]any{"key": "leader-dispatcher", "rev": 0}, true)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("apply leader-dispatcher flow: %d", resp.StatusCode)
	}
	resp.Body.Close()
	seedFakePool(t, f, "researcher")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	general := generalRoom(t, f)

	args := func(requestKey, role, model, approvedBy string) map[string]any {
		out := map[string]any{"room_id": general.ID, "role_key": role, "tool": "fake", "variant": "test",
			"model": model, "reason": "the leader's own researcher", "request_key": requestKey}
		if approvedBy != "" {
			out["approved_by"] = approvedBy
		}
		return out
	}

	// Lead -> researcher from the pool: allowed, no approval needed.
	spawned := spawnViaTool(t, f, key, args("ma-lead-researcher", "researcher", "test", ""))
	if spawned.RoleKey != "researcher" {
		t.Fatalf("researcher spawn: %+v", spawned)
	}

	// Lead -> worker in this flow: refused by the flow's spawn rules, as before.
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-lead-worker", "worker", "test", "")); !failed ||
		!strings.Contains(text, "team_flow_rule") {
		t.Fatalf("lead spawned a worker in the dispatcher flow: failed=%v %s", failed, text)
	}

	// The lead's own out-of-pool researcher spawn is gated like any other:
	// refused without a person's approval, past the gate with one (the fake
	// harness's adapter list refuses the model later, which is not this gate's
	// answer).
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-lead-gated", "researcher", "model-b", "")); !failed ||
		!strings.Contains(text, "model_not_approved") {
		t.Fatalf("lead's out-of-pool researcher spawn without approval: failed=%v %s", failed, text)
	}
	approvedID, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=model-b")
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args("ma-lead-approved", "researcher", "model-b", approvedID)); !failed ||
		!strings.Contains(text, "adapter_unlisted") || strings.Contains(text, "model_not_approved") {
		t.Fatalf("lead's out-of-pool researcher spawn with approval: failed=%v %s", failed, text)
	}

	// The dispatcher's spawns are unchanged: a pool choice needs no approval.
	// A key the supervisor has not re-registered can race the agent key's
	// reissue, so the spawn is retried: a machine that dropped between
	// connections answers 503 machine_unavailable with a retry invitation.
	dispatcher, dispatcherKey := f.createToolAgentNamed(t, "role_dispatcher_default", "mapdispatcher")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key, dispatcher.ID: dispatcherKey})
	spawnArgs := map[string]any{"room_id": general.ID, "role_key": "worker",
		"tool": "fake", "variant": "test", "model": "test", "reason": "the specification asked for it", "request_key": "ma-disp-worker"}
	text, failed := mcpToolCall(t, f, dispatcherKey, "spawn_agent", spawnArgs)
	if failed && strings.Contains(text, "machine_unavailable") {
		text, failed = mcpToolCall(t, f, dispatcherKey, "spawn_agent", spawnArgs)
	}
	if failed {
		t.Fatalf("dispatcher spawn from the pool: %s", text)
	}
	var dispCard store.AgentCard
	if err := json.Unmarshal([]byte(text), &dispCard); err != nil || dispCard.ID == "" {
		t.Fatalf("dispatcher spawn answer %s: %v", text, err)
	}
	if dispCard.ApprovedBy != "" {
		t.Fatalf("dispatcher pool spawn recorded an approval: %q", dispCard.ApprovedBy)
	}
}

// TestModelApprovalThroughAnAskOptionAnswer: a person answering an ask with
// the option button posts "@<asker> <option>"; when the option is the marker,
// that reply approves, because the leading mention is ignored.
func TestModelApprovalThroughAnAskOptionAnswer(t *testing.T) {
	f := newFixture(t)
	f.seed()
	asker, turn, _, _ := f.execution(t)
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	// Keep the ask with the people: the person's option answer is what this
	// test drives.
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE settings_project SET worker_recovery_to_lead=0 WHERE project_id=?`, f.project.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	marker := "approve-model tool=fake variant=test model=model-b"
	raw := `{"messages":[{"room":"` + f.room.ID + `","body":"May I use model-b?","ask":{"kind":"question","text":"Approve model-b?","options":["` + marker + `"]}}]}`
	parsed, err := answer.Parse([]byte(raw), false)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte(raw))
	if receipt, err := f.db.ApplyAnswer(t.Context(), store.AnswerInput{TurnID: turn.ID, AgentID: asker.ID, Generation: turn.Generation, Digest: hex.EncodeToString(digest[:]), Candidate: []byte(raw), Parsed: &parsed}); err != nil || receipt.Result != "committed" {
		t.Fatalf("ask=%+v err=%v", receipt, err)
	}
	list := f.request(http.MethodGet, "/api/inbox", nil, false)
	defer list.Body.Close()
	var items []store.InboxEntry
	if err := json.NewDecoder(list.Body).Decode(&items); err != nil || len(items) != 1 || len(items[0].Options) != 1 || items[0].Options[0] != marker {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	answerBody, _ := json.Marshal(map[string]any{"body": "@" + asker.ID + " " + items[0].Options[0], "rev": items[0].Rev})
	answerReq, err := http.NewRequest(http.MethodPost, f.http.URL+"/api/inbox/"+items[0].ID+"/answer", strings.NewReader(string(answerBody)))
	if err != nil {
		t.Fatal(err)
	}
	answerReq.Header.Set("Content-Type", "application/json")
	answerReq.Header.Set("X-CSRF-Token", f.csrf)
	answerReq.Header.Set("Idempotency-Key", "ask-option-answer")
	answerReq.AddCookie(f.cookie)
	reply, err := f.http.Client().Do(answerReq)
	if err != nil {
		t.Fatal(err)
	}
	defer reply.Body.Close()
	var message store.Message
	if err := json.NewDecoder(reply.Body).Decode(&message); err != nil || reply.StatusCode != 201 || message.ID == "" {
		t.Fatalf("answer: status=%d err=%v", reply.StatusCode, err)
	}

	args := map[string]any{"room_id": f.room.ID, "role_key": "worker", "reason": "the task asked for it", "request_key": "ma-ask",
		"tool": "fake", "variant": "test", "model": "model-b", "approved_by": message.ID}
	if text, failed := mcpToolCall(t, f, key, "spawn_agent", args); !failed ||
		!strings.Contains(text, "adapter_unlisted") || strings.Contains(text, "model_not_approved") {
		t.Fatalf("spawn approved by an option answer: failed=%v %s", failed, text)
	}
}

// TestModelApprovalStandingMarkerOnOrdinaryMessage: a marker with
// standing=true on a message of 24 hour scope stays refused (only the message
// action sets the scope), and the refusal says how to fix it and suggests a
// marker that keeps the standing value the message used.
func TestModelApprovalStandingMarkerOnOrdinaryMessage(t *testing.T) {
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	id, _ := personMessage(t, f, f.room.ID, "approve-model tool=fake variant=test model=model-b standing=true")
	args := map[string]any{"room_id": f.room.ID, "role_key": "worker", "reason": "the task asked for it", "request_key": "ma-standing",
		"tool": "fake", "variant": "test", "model": "model-b", "approved_by": id}
	text, failed := mcpToolCall(t, f, key, "spawn_agent", args)
	for _, want := range []string{"model_not_approved", "standing value differs from the message scope",
		"the message is not a standing approval, its author can use “Make standing approval” on it, or drop standing=true",
		"'approve-model tool=fake variant=test model=model-b standing=true'"} {
		if !failed || !strings.Contains(text, want) {
			t.Fatalf("refusal lacks %q: failed=%v %s", want, failed, text)
		}
	}
}

// An ask option holding the bare marker is what the person clicks: the reply
// is posted as "@agent" plus the option text. That answer must pass the spawn
// gate, the same as a message the person typed with the marker on its own line.
func TestAnswerFromBareMarkerOptionPassesTheSpawnGate(t *testing.T) {
	option := "approve-model tool=claude variant=docker model=claude-opus-5-5"
	request := agentSpawnRequest{Tool: "claude", Variant: "harness-docker", Model: "claude-opus-5-5"}
	if got := modelApprovalMarkerMismatch("@zeno "+option, request, []string{"Opus 5.5"}, false); got != "" {
		t.Fatalf("clicked marker option refused by the spawn gate: %s", got)
	}
}

// The route form of the same gate: a person's answer posted from a clicked
// bare-marker option arrives as "@agent" plus the marker, and an out-of-pool
// spawn citing it as approved_by through /api/agent/agents opens the gate the
// same way. The gate opens when the spawn is then refused by the adapter's own
// model list (adapter_unlisted), which is not this gate's answer.
func TestRouteSpawnOpensTheGateForAnAnswerPostedWithTheMentionPrefix(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	f.seed()
	lead, key := f.createToolAgent(t, "role_leader_default")
	seedFakePool(t, f, "worker")
	connectFakeSupervisor(t, f, map[string]string{lead.ID: key})
	id, _ := personMessage(t, f, f.room.ID, "@agent approve-model tool=fake variant=test model=model-b")
	resp := f.toolPost(t, "/api/agent/agents", key, "ma-route-mention", map[string]any{
		"room_id": f.room.ID, "role_key": "worker", "reason": "the task asked for it",
		"tool": "fake", "variant": "test", "model": "model-b", "approved_by": id,
	})
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(raw), "adapter_unlisted") || strings.Contains(string(raw), "model_not_approved") {
		t.Fatalf("route spawn with a mention-prefixed marker approval: %d %s", resp.StatusCode, raw)
	}
}
