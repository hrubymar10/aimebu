package server

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// switchPreviewFixture seeds a fixture whose machine lists the fake and the
// Claude harnesses and holds one active worker agent, the setup the switch
// preview tests share.
func switchPreviewFixture(t *testing.T) (*fixture, store.AgentCard) {
	t.Helper()
	t.Setenv("AIMEBU_ALLOW_NATIVE", "1")
	f := newFixture(t)
	f.seed()
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{}, supportsModelResume: true,
		capabilities: []protocol.CapabilityReport{{Tool: "fake", Environment: adapter.Environment{Variant: "test"}}, {Tool: "claude", Environment: adapter.Environment{Variant: "native"}}}}
	f.srv.machineMu.Unlock()
	status, card, raw := f.spawnRequest(t, "switch-preview-spawn", "worker")
	if status != 201 || card.ID == "" {
		f.t.Fatalf("spawn %d %+v", status, raw)
	}
	return f, card
}

// previewPOST posts a switch preview body and answers with status and the
// decoded response object.
func previewPOST(t *testing.T, f *fixture, agentID string, body map[string]any) (int, map[string]any) {
	t.Helper()
	resp := f.request(http.MethodPost, "/api/agents/"+agentID+"/switch/preview", body, true)
	defer resp.Body.Close()
	var raw map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, raw
}

// The web's switch dialog sends effort with every preview (web/js/pages/agents/
// switch-store.js params(), the body agent-source.js posts verbatim plus rev),
// so the preview must accept the field exactly as the switch route does and
// answer 200 instead of 400 invalid_request "invalid JSON".
func TestAgentSwitchPreviewAcceptsTheWebBody(t *testing.T) {
	f, card := switchPreviewFixture(t)
	body := map[string]any{"room_id": f.room.ID, "tool": "fake", "variant": "test", "launcher_id": "", "model": "test", "effort": "", "machine_id": f.machineID, "rev": card.DesiredRev}
	code, raw := previewPOST(t, f, card.ID, body)
	if code != 200 || raw["handoff_status"] != "available" {
		t.Fatalf("preview with the web's body: %d %+v", code, raw)
	}
	if target, _ := raw["target"].(map[string]any); target == nil || target["effort"] != "" {
		t.Fatalf("the preview must echo the effort it was sent: %+v", raw["target"])
	}
}

// The preview's effort follows the switch route's rule (agents.go, the
// refuseInvalidEffort check both share): an omitted field and the empty clear
// pass, a level is echoed in the target, and a level outside the vocabulary or
// beyond the target harness's list is 400 invalid_effort.
func TestAgentSwitchPreviewEffortEchoAndValidation(t *testing.T) {
	f, card := switchPreviewFixture(t)
	base := func(tool, variant, model string) map[string]any {
		return map[string]any{"room_id": f.room.ID, "tool": tool, "variant": variant, "model": model, "machine_id": f.machineID, "rev": card.DesiredRev}
	}
	code, raw := previewPOST(t, f, card.ID, base("fake", "test", "test"))
	if code != 200 {
		t.Fatalf("effort absent: %d %+v", code, raw)
	}
	target, _ := raw["target"].(map[string]any)
	if _, echoed := target["effort"]; echoed {
		t.Fatalf("an absent effort must be echoed as absent: %+v", target)
	}
	body := base("fake", "test", "test")
	body["effort"] = "high"
	code, raw = previewPOST(t, f, card.ID, body)
	if code != 200 {
		t.Fatalf("valid effort on fake: %d %+v", code, raw)
	}
	if target, _ := raw["target"].(map[string]any); target["effort"] != "high" {
		t.Fatalf("valid effort not echoed: %+v", target)
	}
	body["effort"] = ""
	code, raw = previewPOST(t, f, card.ID, body)
	if code != 200 {
		t.Fatalf("the clear: %d %+v", code, raw)
	}
	body["effort"] = "HIGH"
	if code, raw := previewPOST(t, f, card.ID, body); code != 400 || raw["error"] != "invalid_effort" {
		t.Fatalf("level outside the vocabulary: %d %+v", code, raw)
	}
	claude := base("claude", "native", "haiku")
	claude["effort"] = "max"
	if code, raw := previewPOST(t, f, card.ID, claude); code != 400 || raw["error"] != "invalid_effort" {
		t.Fatalf("level the target harness cannot pass: %d %+v", code, raw)
	}
}

// With the effort switch off (the v2.0 default) the preview still accepts the
// field and still checks a level, behaving as the switch route does while the
// switch is off.
func TestAgentSwitchPreviewWithEffortOff(t *testing.T) {
	t.Setenv("AIMEBU_EFFORT", "0")
	f, card := switchPreviewFixture(t)
	body := func(effort string) map[string]any {
		return map[string]any{"room_id": f.room.ID, "tool": "fake", "variant": "test", "model": "test", "effort": effort, "machine_id": f.machineID, "rev": card.DesiredRev}
	}
	if code, raw := previewPOST(t, f, card.ID, body("")); code != 200 {
		t.Fatalf("the clear while the switch is off: %d %+v", code, raw)
	}
	code, raw := previewPOST(t, f, card.ID, body("high"))
	if code != 200 {
		t.Fatalf("a level while the switch is off: %d %+v", code, raw)
	}
	if target, _ := raw["target"].(map[string]any); target["effort"] != "high" {
		t.Fatalf("a level while the switch is off not echoed: %+v", target)
	}
	if code, raw := previewPOST(t, f, card.ID, body("HIGH")); code != 400 || raw["error"] != "invalid_effort" {
		t.Fatalf("an invalid level while the switch is off: %d %+v", code, raw)
	}
}

// webSwitchBodyKeys parses the keys of the web switch dialog's params()
// (web/js/pages/agents/switch-store.js): the body the dialog sends with every
// preview and every switch (agent-source.js posts it verbatim, plus rev). A key
// the web adds that a handler does not decode fails that call with 400
// invalid_request "invalid JSON", so this guard feeds the exact key set to both
// handlers and fails when either refuses it.
func webSwitchBodyKeys(t *testing.T) []string {
	t.Helper()
	source, err := os.ReadFile(filepath.Join("..", "..", "web", "js", "pages", "agents", "switch-store.js"))
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`params\(\) \{[\s\S]*?return \{([^}]*)\};`).FindSubmatch(source)
	if match == nil {
		t.Fatal("params() not found in web/js/pages/agents/switch-store.js")
	}
	var keys []string
	for _, pair := range regexp.MustCompile(`([a-z_]+):`).FindAllSubmatch(match[1], -1) {
		keys = append(keys, string(pair[1]))
	}
	if len(keys) == 0 || !strings.Contains(strings.Join(keys, ","), "effort") {
		t.Fatalf("params() keys parsed wrong: %v", keys)
	}
	return keys
}

func TestAgentSwitchHandlersAcceptTheWebSwitchBodyKeys(t *testing.T) {
	f, card := switchPreviewFixture(t)
	keys := webSwitchBodyKeys(t)
	// The switch target differs from the agent's current fake harness (the store refuses a no-change switch, internal/store/agent_switch.go),
	// while the key set stays exactly the web's params() plus the rev agent-source.js adds.
	values := map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "launcher_id": "", "model": "haiku", "effort": "", "machine_id": f.machineID}
	body := map[string]any{"rev": card.DesiredRev}
	for _, key := range keys {
		if value, ok := values[key]; ok {
			body[key] = value
		} else {
			body[key] = ""
		}
	}
	if code, raw := previewPOST(t, f, card.ID, body); code != 200 {
		t.Fatalf("the preview refuses a key of the web's params(): %d %+v (keys %v)", code, raw, keys)
	}
	code, _, raw := effortSwitchPOST(t, f, card.ID, "web-body-keys-switch", body)
	if code != 202 {
		t.Fatalf("the switch refuses a key of the web's params(): %d %+v (keys %v)", code, raw, keys)
	}
}

// The preview answers the keep picture independently of the requested plan: keep_possible and keep_blocked_reason describe
// the target, session_plan follows the request (an absent one keeps where possible), so the dialog's "Start as a new
// session" checkbox can never trap a user who unchecked it.
func TestAgentSwitchPreviewReportsKeepPossibility(t *testing.T) {
	f, card := switchPreviewFixture(t)
	body := func(plan string) map[string]any {
		b := map[string]any{"room_id": f.room.ID, "tool": "fake", "variant": "test", "launcher_id": "", "model": "test", "effort": "", "machine_id": f.machineID, "rev": card.DesiredRev}
		if plan != "" {
			b["session_plan"] = plan
		}
		return b
	}
	// A fake-tool agent cannot keep its session under another model: the reason names the harness.
	code, raw := previewPOST(t, f, card.ID, body(""))
	if code != 200 {
		t.Fatalf("preview %d %+v", code, raw)
	}
	if raw["session_plan"] != "fresh" || raw["keep_possible"] != false {
		t.Fatalf("keep picture %+v", raw)
	}
	if reason, _ := raw["keep_blocked_reason"].(string); !strings.Contains(reason, "harness") {
		t.Fatalf("keep_blocked_reason %q", reason)
	}
	if reason, _ := raw["session_plan_reason"].(string); reason == "" {
		t.Fatalf("a fallback plan must say why: %+v", raw)
	}
	// A fresh request is answered fresh without a fallback reason.
	code, raw = previewPOST(t, f, card.ID, body("fresh"))
	if code != 200 || raw["session_plan"] != "fresh" {
		t.Fatalf("fresh preview %d %+v", code, raw)
	}
	if _, ok := raw["session_plan_reason"]; ok {
		t.Fatalf("a requested fresh plan needs no reason: %+v", raw)
	}
	if raw["keep_possible"] != false {
		t.Fatalf("keep_possible must not follow the requested plan: %+v", raw)
	}
}

// An old supervisor without the model-resume capability cannot keep a session at all: the preview says the machine is the
// blocker, and the switch route starts a fresh session with a handoff summary the way an old server ran switches.
func TestAgentSwitchPreviewNamesAMachineThatCannotKeep(t *testing.T) {
	f, card := switchPreviewFixture(t)
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID].supportsModelResume = false
	f.srv.machineMu.Unlock()
	body := map[string]any{"room_id": f.room.ID, "tool": "claude", "variant": "native", "launcher_id": "", "model": "haiku", "effort": "", "machine_id": f.machineID, "rev": card.DesiredRev}
	code, raw := previewPOST(t, f, card.ID, body)
	if code != 200 {
		t.Fatalf("preview %d %+v", code, raw)
	}
	if raw["keep_possible"] != false || raw["session_plan"] != "fresh" {
		t.Fatalf("keep picture %+v", raw)
	}
	if reason, _ := raw["keep_blocked_reason"].(string); !strings.Contains(reason, "supervisor") {
		t.Fatalf("keep_blocked_reason %q", reason)
	}
	if reason, _ := raw["session_plan_reason"].(string); !strings.Contains(reason, "supervisor") {
		t.Fatalf("session_plan_reason %q", reason)
	}
}
