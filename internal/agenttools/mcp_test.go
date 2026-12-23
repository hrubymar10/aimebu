package agenttools

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/recoverychoice"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestWithdrawAskToolContract(t *testing.T) {
	for _, entry := range catalog {
		if entry.Name != "withdraw_ask" {
			continue
		}
		if !strings.Contains(entry.Description, "own open ask") || !strings.Contains(entry.Description, "reason") {
			t.Fatalf("description=%q", entry.Description)
		}
		data, _ := json.Marshal(entry.InputSchema)
		if !bytes.Contains(data, []byte(`"item_id"`)) || !bytes.Contains(data, []byte(`"reason"`)) {
			t.Fatalf("schema=%s", data)
		}
		return
	}
	t.Fatal("withdraw_ask is not in the tool catalog")
}

func TestWithdrawAskBridge(t *testing.T) {
	called := false
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodPost || r.URL.Path != "/api/agent/inbox/inb_test/withdraw" || r.Header.Get("Authorization") != "Bearer aak_test" || r.Header.Get("Idempotency-Key") != "withdraw_ask:inb_test" {
			t.Errorf("request=%s %s auth=%q key=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Idempotency-Key"))
		}
		var body struct {
			Reason string `json:"reason"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Reason != "answered by a peer" {
			t.Errorf("body=%+v err=%v", body, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer httpServer.Close()
	response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"withdraw_ask","arguments":{"item_id":"inb_test","reason":"answered by a peer"}}}`))
	if !called || bytes.Contains(response, []byte(`"isError":true`)) {
		t.Fatalf("called=%v response=%s", called, response)
	}
}

func TestWithdrawAskBridgeByNo(t *testing.T) {
	var wantReason string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/inbox/withdraw" || r.Header.Get("Idempotency-Key") != "withdraw_ask:no:71537" {
			t.Errorf("request=%s %s key=%q", r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"))
		}
		var body struct {
			Reason string `json:"reason"`
			No     int64  `json:"no"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Reason != wantReason || body.No != 71537 {
			t.Errorf("body=%+v want reason=%q err=%v", body, wantReason, err)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer httpServer.Close()
	process := func(args string) []byte {
		response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"withdraw_ask","arguments":`+args+`}}`))
		return response
	}
	wantReason = "moot"
	if bytes.Contains(process(`{"no":71537,"reason":"moot"}`), []byte(`"isError":true`)) {
		t.Fatal("numeric no rejected")
	}
	if !bytes.Contains(process(`{"reason":"no target"}`), []byte(`"isError":true`)) {
		t.Fatal("neither target accepted")
	}
	wantReason = "hash prefix"
	if bytes.Contains(process(`{"no":"#71537","reason":"hash prefix"}`), []byte(`"isError":true`)) {
		t.Fatal("hash-prefixed string no rejected")
	}
}

func TestAttachmentGetBoundsInlineContent(t *testing.T) {
	for _, tc := range []struct {
		name, contentType string
		data              []byte
		wantImage         bool
		wantText          string
	}{
		{"png", "image/png", []byte("png"), true, ""},
		{"bmp", "image/bmp", []byte("bmp"), false, "cannot be saved to your workspace here"},
		{"svg is read as source text", "image/svg+xml", []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`), false, "svg xmlns"},
		{"large svg", "image/svg+xml", bytes.Repeat([]byte("x"), 65<<10), false, "cannot be saved to your workspace here"},
		{"text", "text/plain", []byte("small note"), false, "small note"},
		{"large text", "text/plain", bytes.Repeat([]byte("x"), 65<<10), false, "cannot be saved to your workspace here"},
		{"binary", "application/octet-stream", bytes.Repeat([]byte{0xff}, 1<<20), false, "cannot be saved to your workspace here"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", tc.contentType)
				_, _ = w.Write(tc.data)
			}))
			defer httpServer.Close()
			response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"attachment_get","arguments":{"attachment_id":"att_test"}}}`))
			if got := bytes.Contains(response, []byte(`"type":"image"`)); got != tc.wantImage {
				t.Fatalf("image=%v response=%s", got, response)
			}
			if tc.wantText != "" && !bytes.Contains(response, []byte(tc.wantText)) {
				t.Fatalf("response=%s", response)
			}
			if len(response) > 2<<20 {
				t.Fatalf("unbounded response: %d bytes", len(response))
			}
		})
	}
}

func TestBridgeRetriesOnlyReplaySafeCalls(t *testing.T) {
	for _, tc := range []struct {
		label, name, arguments, retryAfter string
		status                             int
		wantCalls                          int
	}{
		{"deliberate unavailable read", "list_rooms", `{}`, "", http.StatusServiceUnavailable, 1},
		{"deliberate bad gateway write", "run_command", `{"cmd":"true","request_key":"stable"}`, "", http.StatusBadGateway, 1},
		{"maintenance read", "list_rooms", `{}`, "0", http.StatusServiceUnavailable, 2},
		{"maintenance keyed write", "run_command", `{"cmd":"true","request_key":"stable"}`, "0", http.StatusServiceUnavailable, 2},
		{"unkeyed write", "memory_add", `{"scope":"project","body":"note"}`, "0", http.StatusServiceUnavailable, 1},
		{"deliberate unavailable revisioned write", "handbook_update", `{"section":"current_state","content":"note","rev":1}`, "", http.StatusServiceUnavailable, 1},
		{"maintenance revisioned write", "handbook_update", `{"section":"current_state","content":"note","rev":1}`, "0", http.StatusServiceUnavailable, 2},
	} {
		t.Run(tc.label, func(t *testing.T) {
			calls := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if calls == 1 {
					if tc.retryAfter != "" {
						w.Header().Set("Retry-After", tc.retryAfter)
					}
					w.WriteHeader(tc.status)
					return
				}
				_, _ = w.Write([]byte(`{}`))
			}))
			defer server.Close()
			(Server{URL: server.URL, Key: "aak_test"}).call(t.Context(), tc.name, json.RawMessage(tc.arguments))
			if calls != tc.wantCalls {
				t.Fatalf("requests=%d want=%d", calls, tc.wantCalls)
			}
		})
	}
}

func TestBridgeReturnsMaintenanceResponseAfterRetryWindow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"maintenance"}`))
	}))
	defer server.Close()
	result := (Server{URL: server.URL, Key: "aak_test", retryWindow: 30 * time.Millisecond}).call(t.Context(), "list_rooms", nil).(map[string]any)
	content := result["content"].([]map[string]string)
	if result["isError"] != true || !strings.Contains(content[0]["text"], `HTTP 503: {"error":"maintenance"}`) {
		t.Fatalf("maintenance response lost: %v", result)
	}
}

func TestBridgeDoesNotLimitHealthyRequestToRetryWindow(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(40 * time.Millisecond)
		_, _ = w.Write([]byte(`{"rooms":[]}`))
	}))
	defer server.Close()
	result := (Server{URL: server.URL, Key: "aak_test", retryWindow: 10 * time.Millisecond}).call(t.Context(), "list_rooms", nil).(map[string]any)
	if result["isError"] != false {
		t.Fatalf("healthy request was cut short: %v", result)
	}
}

func TestBridgeRetriesSafeConnectionFailures(t *testing.T) {
	for _, firstError := range []error{syscall.ECONNREFUSED, io.EOF, io.ErrUnexpectedEOF} {
		t.Run(firstError.Error(), func(t *testing.T) {
			calls := 0
			client := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					return nil, firstError
				}
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})}
			result := (Server{URL: "http://127.0.0.1:1", Key: "aak_test", Client: client}).call(t.Context(), "list_rooms", nil).(map[string]any)
			if calls != 2 || result["isError"] != false {
				t.Fatalf("calls=%d result=%v", calls, result)
			}
		})
	}
}

func TestMCPRejectsOversizedToolResponse(t *testing.T) {
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte("x"), 1<<20+100))
	}))
	defer httpServer.Close()
	response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_rooms","arguments":{}}}`))
	if !bytes.Contains(response, []byte(`"isError":true`)) || !bytes.Contains(response, []byte("tool response exceeds 1 MB")) {
		t.Fatalf("oversized response was accepted: %s", response)
	}
}

func TestMCPListsNarrowToolsAndSendsAgentKey(t *testing.T) {
	requests := 0
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/api/agent/rooms" || r.Header.Get("Authorization") != "Bearer aak_test" || r.Header.Get("Cookie") != "" {
			t.Errorf("unexpected request: %s %s %s", r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Cookie"))
		}
		_, _ = w.Write([]byte(`{"rooms":[]}`))
	}))
	defer httpServer.Close()
	input := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"list_rooms\",\"arguments\":{}}}\n")
	var output strings.Builder
	server := Server{URL: httpServer.URL, Key: "aak_test"}
	if err := server.Serve(context.Background(), input, &output); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 || requests != 1 {
		t.Fatalf("lines=%d requests=%d", len(lines), requests)
	}
	var listed struct {
		Result struct {
			Tools []tool `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Result.Tools) != 42 {
		t.Fatalf("tools=%+v", listed.Result.Tools)
	}
	for i, name := range []string{"list_recoveries", "resolve_recovery", "answer_ask", "list_rooms", "list_agents", "room_history", "list_macros", "list_schedules", "create_schedule", "delete_schedule", "usage_left", "run_command", "list_commands", "command_log", "cancel_command", "create_room", "dm_agent", "dm_human", "close_room", "add_agent_to_room", "reassign_room", "open_dispatcher_track", "close_dispatcher_track", "handbook_get", "handbook_update", "memory_add", "memory_list", "memory_update", "memory_remove", "memory_recall", "attachment_get", "attachment_put", "spawn_agent", "stop_agent", "compact_agent", "resume_agent", "agent_output", "set_role", "message_get", "withdraw_ask", "react", "reorientation"} {
		if listed.Result.Tools[i].Name != name {
			t.Fatalf("tool %d = %q", i, listed.Result.Tools[i].Name)
		}
	}
	spawn := listed.Result.Tools[32]
	if !strings.Contains(spawn.Description, "idle_agent_exists") || !strings.Contains(spawn.Description, "reason") {
		t.Fatalf("spawn description does not explain duplicate guard: %q", spawn.Description)
	}
	// usage_left's live_agents and live_slots_left count only the metered roles (store.meteredLiveAgents), so the description has to
	// say that instead of leaving the count looking like every live agent (a worker with a dispatcher live reads live_agents 1).
	if !strings.Contains(listed.Result.Tools[10].Description, "count only metered agents") {
		t.Fatalf("usage_left description does not say what live_agents counts: %q", listed.Result.Tools[10].Description)
	}
	reason := spawn.InputSchema["properties"].(map[string]any)["reason"].(map[string]any)["description"].(string)
	if !strings.Contains(reason, "second idle agent") {
		t.Fatalf("reason parameter does not explain deliberate duplicate: %q", reason)
	}
	var called struct {
		Result struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &called); err != nil {
		t.Fatal(err)
	}
	if called.Result.IsError || len(called.Result.Content) != 1 || called.Result.Content[0].Text != `{"rooms":[]}` {
		t.Fatalf("result=%+v", called)
	}
}

func TestCompactAgentBridge(t *testing.T) {
	called := false
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.Method != http.MethodPost || r.URL.Path != "/api/agent/agents/agt_target/compact" ||
			r.Header.Get("Authorization") != "Bearer aak_test" || r.Header.Get("Idempotency-Key") != "compact-request" {
			t.Errorf("request=%s %s key=%q", r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"))
		}
		var body struct {
			Rev int64 `json:"rev"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Rev != 7 {
			t.Errorf("body=%+v err=%v", body, err)
		}
		_, _ = w.Write([]byte(`{"id":"agt_target"}`))
	}))
	defer httpServer.Close()
	response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"compact_agent","arguments":{"agent_id":"agt_target","rev":7,"request_key":"compact-request"}}}`))
	if !called || bytes.Contains(response, []byte(`"isError":true`)) {
		t.Fatalf("called=%v response=%s", called, response)
	}
}

func TestReactToolRoutesAddAndRemove(t *testing.T) {
	var requests []string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer aak_test" {
			t.Errorf("agent key = %q", got)
		}
		requests = append(requests, r.Method+" "+r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer httpServer.Close()
	server := Server{URL: httpServer.URL, Key: "aak_test"}
	for _, args := range []string{
		`{"message_id":"msg_test","emoji":"👍"}`,
		`{"message_id":"msg_test","emoji":"👍","remove":true}`,
	} {
		result := server.call(t.Context(), "react", json.RawMessage(args)).(map[string]any)
		if result["isError"] != false {
			t.Fatalf("react result=%v", result)
		}
	}
	want := []string{"PUT /api/agent/messages/msg_test/reactions/👍", "DELETE /api/agent/messages/msg_test/reactions/👍"}
	if len(requests) != len(want) || requests[0] != want[0] || requests[1] != want[1] {
		t.Fatalf("requests=%v", requests)
	}
}

func TestSpawnAgentRequiresSingleChoice(t *testing.T) {
	type forwarded struct {
		path, key string
		body      map[string]any
	}
	var requests []forwarded
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		requests = append(requests, forwarded{r.URL.Path, r.Header.Get("Idempotency-Key"), body})
		if r.Header.Get("Authorization") != "Bearer aak_test" {
			t.Errorf("agent key missing")
		}
		_, _ = w.Write([]byte(`{"id":"agt_1"}`))
	}))
	defer httpServer.Close()
	input := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"spawn_agent\",\"arguments\":{\"room_id\":\"room_a\",\"team\":\"implement + review\",\"request_key\":\"team-key\"}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"spawn_agent\",\"arguments\":{\"room_id\":\"room_a\",\"role_key\":\"worker\",\"tool\":\"codex\",\"variant\":\"docker\",\"model\":\"gpt-6-sol\",\"worktree\":true,\"request_key\":\"single-key\"}}}\n")
	var output strings.Builder
	if err := (Server{URL: httpServer.URL, Key: "aak_test"}).Serve(context.Background(), input, &output); err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 || requests[0].path != "/api/agent/agents" || requests[0].key != "single-key" || requests[0].body["model"] != "gpt-6-sol" || requests[0].body["team"] != nil || requests[0].body["worktree"] != true {
		t.Fatalf("single request %+v", requests)
	}
	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"isError":true`) || !strings.Contains(lines[1], `\"id\":\"agt_1\"`) {
		t.Fatalf("responses %q", output.String())
	}
}

func TestAddAgentToRoomForwardsOnlyItsTwoIDs(t *testing.T) {
	requests := 0
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != "/api/agent/rooms/room_one/agents" || r.Header.Get("Authorization") != "Bearer aak_test" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body) != 1 || body["agent_id"] != "agt_existing" {
			t.Errorf("unexpected body: %+v", body)
		}
		_, _ = w.Write([]byte(`{"agent":{"id":"agt_existing"},"joined":true}`))
	}))
	defer httpServer.Close()
	result := (Server{URL: httpServer.URL, Key: "aak_test"}).call(t.Context(), "add_agent_to_room", json.RawMessage(`{"room_id":"room_one","agent_id":"agt_existing"}`)).(map[string]any)
	if result["isError"] != false || requests != 1 {
		t.Fatalf("result=%v requests=%d", result, requests)
	}
}

func TestReassignRoomForwardsDispatcherAndRequestKey(t *testing.T) {
	requests := 0
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != "/api/agent/rooms/room_one/reassign" || r.Header.Get("Authorization") != "Bearer aak_test" || r.Header.Get("Idempotency-Key") != "reassign-key" {
			t.Errorf("unexpected request: %s %s key=%q", r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body) != 1 || body["dispatcher"] != "disp-b" {
			t.Errorf("unexpected body: %+v", body)
		}
		_, _ = w.Write([]byte(`{"room_id":"room_one","moved":2,"moved_room_ids":["room_one"],"moved_agent_ids":["agt_a","agt_b"],"moved_item_ids":["inb_a"]}`))
	}))
	defer httpServer.Close()
	result := (Server{URL: httpServer.URL, Key: "aak_test"}).call(t.Context(), "reassign_room", json.RawMessage(`{"room_id":"room_one","dispatcher":" disp-b ","request_key":"reassign-key"}`)).(map[string]any)
	if result["isError"] != false || requests != 1 {
		t.Fatalf("result=%v requests=%d", result, requests)
	}
	content, ok := result["content"].([]map[string]string)
	if !ok || len(content) != 1 || !strings.Contains(content[0]["text"], `"moved_agent_ids":["agt_a","agt_b"]`) || !strings.Contains(content[0]["text"], `"moved_item_ids":["inb_a"]`) || !strings.Contains(content[0]["text"], `"moved_room_ids":["room_one"]`) {
		t.Fatalf("result does not carry the moved ids: %#v", result)
	}
}

func TestReassignRoomDescriptionNamesMovedIDs(t *testing.T) {
	for _, entry := range catalog {
		if entry.Name != "reassign_room" {
			continue
		}
		for _, want := range []string{"room_id", "moved_room_ids", "moved_agent_ids", "moved_item_ids"} {
			if !strings.Contains(entry.Description, want) {
				t.Fatalf("reassign_room description lacks %q: %q", want, entry.Description)
			}
		}
		return
	}
	t.Fatal("reassign_room is not in the tool catalog")
}

func TestCloseDispatcherTrackToolForwardsBody(t *testing.T) {
	requests := 0
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method != http.MethodPost || r.URL.Path != "/api/agent/dispatcher-tracks/close" || r.Header.Get("Authorization") != "Bearer aak_test" || r.Header.Get("Idempotency-Key") != "close-key" {
			t.Errorf("unexpected request: %s %s key=%q", r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if len(body) != 3 || body["track"] != "routing-a" || body["target"] != "routing-b" || body["cancel_commands"] != true {
			t.Errorf("unexpected body: %+v", body)
		}
		_, _ = w.Write([]byte(`{"dispatcher_id":"agt_a","routing_room_id":"room_a"}`))
	}))
	defer httpServer.Close()
	result := (Server{URL: httpServer.URL, Key: "aak_test"}).call(t.Context(), "close_dispatcher_track", json.RawMessage(`{"track":" routing-a ","target":" routing-b ","cancel_commands":true,"request_key":"close-key"}`)).(map[string]any)
	if result["isError"] != false || requests != 1 {
		t.Fatalf("result=%v requests=%d", result, requests)
	}
}

func TestMemoryListSharedNotesDefaultsScopeKey(t *testing.T) {
	var paths []string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer httpServer.Close()
	s := Server{URL: httpServer.URL, Key: "aak_test"}
	// The list defaults an omitted shared-notes scope key to the global bucket, like the server's own list rule and the tool
	// description say; a write still names the key, because the update and remove routes keep the strict scope rule.
	response, _ := s.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"memory_list","arguments":{"scope":"agent_shared_notes"}}}`))
	if strings.Contains(string(response), `"isError":true`) {
		t.Fatalf("list refused an omitted shared-notes scope key: %s", response)
	}
	for name, args := range map[string]string{
		"memory_update": `{"scope":"agent_shared_notes","id":"knw_1","rev":1,"body":"next"}`,
		"memory_remove": `{"scope":"agent_shared_notes","id":"knw_1","rev":1}`,
	} {
		response, _ := s.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`))
		if !strings.Contains(string(response), `"isError":true`) {
			t.Fatalf("%s accepted an omitted shared-notes scope key: %s", name, response)
		}
	}
	if len(paths) != 1 || paths[0] != "GET /api/agent/memory?scope=agent_shared_notes&scope_key=global" {
		t.Fatalf("paths=%+v", paths)
	}
}

func TestMemoryToolsForwardScopeAndEncodedQuery(t *testing.T) {
	var paths []string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		if r.Header.Get("Authorization") != "Bearer aak_test" {
			t.Errorf("missing agent key")
		}
		if r.Method == "POST" {
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["scope"] != "task" || body["room_id"] != "room_1" || body["body"] != "remember this" || body["source_message_id"] != "" {
				t.Errorf("memory add body=%+v err=%v", body, err)
			}
		} else if r.Method == "PUT" {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["rev"] != float64(2) || body["body"] != "updated" {
				t.Errorf("memory update body=%+v err=%v", body, err)
			}
		}
		_, _ = w.Write([]byte(`{"results":[]}`))
	}))
	defer httpServer.Close()
	input := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/call\",\"params\":{\"name\":\"memory_add\",\"arguments\":{\"scope\":\"task\",\"room_id\":\"room_1\",\"body\":\"remember this\"}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"tools/call\",\"params\":{\"name\":\"memory_list\",\"arguments\":{\"scope\":\"task\",\"room_id\":\"room_1\"}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"tools/call\",\"params\":{\"name\":\"memory_update\",\"arguments\":{\"scope\":\"project\",\"id\":\"knw_1\",\"rev\":2,\"body\":\"updated\"}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":4,\"method\":\"tools/call\",\"params\":{\"name\":\"memory_remove\",\"arguments\":{\"scope\":\"project\",\"id\":\"knw_1\",\"rev\":3}}}\n" +
		"{\"jsonrpc\":\"2.0\",\"id\":5,\"method\":\"tools/call\",\"params\":{\"name\":\"memory_recall\",\"arguments\":{\"query\":\"two words\",\"limit\":3}}}\n")
	var output strings.Builder
	if err := (Server{URL: httpServer.URL, Key: "aak_test"}).Serve(context.Background(), input, &output); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 5 || paths[0] != "POST /api/agent/memory" || paths[1] != "GET /api/agent/memory?room_id=room_1&scope=task" || paths[2] != "PUT /api/agent/memory/knw_1?scope=project" || paths[3] != "DELETE /api/agent/memory/knw_1?scope=project&rev=3" || paths[4] != "GET /api/agent/recall?limit=3&query=two+words" {
		t.Fatalf("paths=%+v output=%s", paths, output.String())
	}
}

func TestRoomToolsForwardToNarrowRoutes(t *testing.T) {
	type call struct {
		Method, Path, Key string
		Body              map[string]any
	}
	var calls []call
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		if r.Method == http.MethodPost {
			_ = json.NewDecoder(r.Body).Decode(&body)
		}
		calls = append(calls, call{r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"), body})
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer httpServer.Close()
	s := Server{URL: httpServer.URL, Key: "aak_test"}
	for _, input := range []string{
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"create_room","arguments":{"title":"Task","parent_id":"room_parent","request_key":"create-key"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"close_room","arguments":{"room_id":"room_child","lifecycle_rev":2,"cascade":true,"request_key":"close-key"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"dm_agent","arguments":{"target_agent_id":"agt_other","body":"a question","request_key":"dm-key"}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"dm_human","arguments":{"target_user":" casey ","body":"a decision","request_key":"human-key"}}}`,
	} {
		response, _ := s.Process(context.Background(), []byte(input))
		if strings.Contains(string(response), `"isError":true`) {
			t.Fatalf("tool failed: %s", response)
		}
	}
	if len(calls) != 4 || calls[2].Method != "POST" || calls[2].Path != "/api/agent/dms" || calls[2].Key != "dm-key" || calls[2].Body["target_agent_id"] != "agt_other" || calls[2].Body["body"] != "a question" {
		t.Fatalf("dm_agent call=%+v", calls)
	}
	if _, sent := calls[2].Body["force"]; sent {
		t.Fatalf("dm_agent without force sent a force key: %+v", calls[2].Body)
	}
	forced, _ := s.Process(context.Background(), []byte(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"dm_agent","arguments":{"target_agent_id":"agt_other","body":"private","force":true,"request_key":"dm-force"}}}`))
	if strings.Contains(string(forced), `"isError":true`) || len(calls) != 5 || calls[4].Body["force"] != true {
		t.Fatalf("forced dm_agent: %s calls=%+v", forced, calls)
	}
	calls = calls[:4]
	if calls[3].Method != "POST" || calls[3].Path != "/api/agent/human-dms" || calls[3].Key != "human-key" || calls[3].Body["target_user"] != "casey" || calls[3].Body["body"] != "a decision" {
		t.Fatalf("dm_human call=%+v", calls)
	}
	if len(calls) != 4 ||
		calls[0].Method != "POST" || calls[0].Path != "/api/agent/rooms" || calls[0].Key != "create-key" || calls[0].Body["title"] != "Task" ||
		calls[1].Method != "POST" || calls[1].Path != "/api/agent/rooms/room_child/close" || calls[1].Key != "close-key" || calls[1].Body["lifecycle_rev"] != float64(2) || calls[1].Body["cascade"] != true {
		t.Fatalf("forwarded calls=%+v", calls)
	}
}

func TestCreateScheduleForwardsIdempotentLeadRequest(t *testing.T) {
	calls := 0
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != "POST" || r.URL.Path != "/api/agent/rooms/room_test/schedules" || r.Header.Get("Idempotency-Key") != "stable" {
			t.Errorf("request=%s %s key=%q", r.Method, r.URL.Path, r.Header.Get("Idempotency-Key"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["target_lead"] != true || body["interval_seconds"] != float64(300) || body["body"] != "check status" {
			t.Errorf("body=%v", body)
		}
		_, _ = w.Write([]byte(`{"id":"sch_test"}`))
	}))
	defer httpServer.Close()
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_schedule","arguments":{"room_id":"room_test","target_lead":true,"body":"check status","kind":"interval","timezone":"UTC","interval_seconds":300,"request_key":"stable"}}}`)
	result, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), raw)
	if calls != 1 || !bytes.Contains(result, []byte(`sch_test`)) {
		t.Fatalf("calls=%d result=%s", calls, result)
	}
}

// create_schedule forwards a cron schedule's expression untouched, and its schema and text tell the lead about the kind.
func TestCreateScheduleForwardsCron(t *testing.T) {
	var body map[string]any
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"id":"sch_cron"}`))
	}))
	defer httpServer.Close()
	raw := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"create_schedule","arguments":{"room_id":"room_test","target_lead":true,"body":"standup","kind":"cron","cron":"0 8,12,16,20 * * *","timezone":"Europe/Prague","request_key":"k"}}}`)
	result, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), raw)
	if body["kind"] != "cron" || body["cron"] != "0 8,12,16,20 * * *" || body["timezone"] != "Europe/Prague" || !bytes.Contains(result, []byte(`sch_cron`)) {
		t.Fatalf("body=%v result=%s", body, result)
	}
	for _, entry := range catalog {
		if entry.Name != "create_schedule" {
			continue
		}
		properties := entry.InputSchema["properties"].(map[string]any)
		if _, ok := properties["cron"]; !ok || !strings.Contains(entry.Description, "cron") || !strings.Contains(entry.Description, "0 8,12,16,20 * * *") {
			t.Fatalf("create_schedule does not describe cron: %v / %s", properties, entry.Description)
		}
	}
}

// A lead may pick restart (the fresh session of a broken-session recovery) through resolve_recovery.
func TestMCPResolveRecoveryAcceptsRestart(t *testing.T) {
	var gotPath, gotBody string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		gotPath, gotBody = r.URL.Path, string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer httpServer.Close()
	server := Server{URL: httpServer.URL, Key: "aak_test"}
	response, _ := server.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"resolve_recovery","arguments":{"item_id":"inb_x","choice":"restart"}}}`))
	if gotPath != "/api/agent/recoveries/inb_x/decision" || !strings.Contains(gotBody, `"restart"`) || bytes.Contains(response, []byte(`"isError":true`)) {
		t.Fatalf("path=%q body=%q response=%s", gotPath, gotBody, response)
	}
	if !bytes.Contains(listTools(t, server), []byte(`"restart"`)) {
		t.Fatal("restart is not in the resolve_recovery enum")
	}
}

// A lead may pick abandon_stop (Abandon plus stopping the agent) through resolve_recovery; the tool lists it and its description says what it does.
func TestMCPResolveRecoveryAcceptsAbandonStop(t *testing.T) {
	var gotPath, gotBody, gotKey string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		gotPath, gotBody, gotKey = r.URL.Path, string(data), r.Header.Get("Idempotency-Key")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer httpServer.Close()
	server := Server{URL: httpServer.URL, Key: "aak_test"}
	response, _ := server.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"resolve_recovery","arguments":{"item_id":"inb_x","choice":"abandon_stop"}}}`))
	if gotPath != "/api/agent/recoveries/inb_x/decision" || !strings.Contains(gotBody, `"abandon_stop"`) || !strings.Contains(gotKey, "abandon_stop") || bytes.Contains(response, []byte(`"isError":true`)) {
		t.Fatalf("path=%q body=%q key=%q response=%s", gotPath, gotBody, gotKey, response)
	}
	tools := listTools(t, server)
	if !bytes.Contains(tools, []byte(`"abandon_stop"`)) || !bytes.Contains(tools, []byte("stop_agent needs")) {
		t.Fatal("abandon_stop is not in the resolve_recovery enum or its description")
	}
}

func listTools(t *testing.T, server Server) []byte {
	t.Helper()
	response, _ := server.Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
	return response
}

// The recovery tools are open to an active lead and to an active role that can spawn (a flow's dispatcher), as the server and the store
// allow them (internal/server/agent_recovery.go, internal/store/recovery_decision.go): the description must not say "lead only".
func TestRecoveryToolDescriptionsNameEveryoneWhoMayDecide(t *testing.T) {
	seen := 0
	for _, entry := range catalog {
		if entry.Name != "list_recoveries" && entry.Name != "resolve_recovery" {
			continue
		}
		seen++
		if strings.Contains(entry.Description, "lead only") || !strings.Contains(entry.Description, "can spawn agents") {
			t.Fatalf("%s: %q", entry.Name, entry.Description)
		}
	}
	if seen != 2 {
		t.Fatalf("recovery tools in the catalog: %d", seen)
	}
}

func TestHandbookGetForwardsReadFilters(t *testing.T) {
	var query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/agent/handbook" {
			t.Errorf("path %s", r.URL.Path)
		}
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(`{"total_lines":0,"has_more":false,"next_offset":null}`))
	}))
	defer server.Close()
	(Server{URL: server.URL, Key: "aak_test"}).call(t.Context(), "handbook_get", json.RawMessage(`{"section":"open_backlog","offset":4,"limit":2,"grep":"Done"}`))
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{"section": "open_backlog", "offset": "4", "limit": "2", "grep": "Done"} {
		if values.Get(key) != want {
			t.Fatalf("%s=%q want %q", key, values.Get(key), want)
		}
	}
}

// The resolve_recovery description lists the choices each kind of recovery takes, from the table the store enforces (recoverychoice), and the tool's
// enum is that table's enum. A kind that gains a choice there, or a description edited by hand, fails here until both say the same.
func TestMCPResolveRecoveryDescriptionListsTheChoicesOfEachKind(t *testing.T) {
	server := Server{URL: "http://127.0.0.1:1", Key: "aak_test"}
	var listed struct {
		Result struct {
			Tools []struct {
				Name        string `json:"name"`
				Description string `json:"description"`
				InputSchema struct {
					Properties struct {
						Choice struct {
							Enum []string `json:"enum"`
						} `json:"choice"`
					} `json:"properties"`
				} `json:"inputSchema"`
			} `json:"tools"`
		} `json:"result"`
	}
	if err := json.Unmarshal(listTools(t, server), &listed); err != nil {
		t.Fatal(err)
	}
	for _, tool := range listed.Result.Tools {
		if tool.Name != "resolve_recovery" {
			continue
		}
		if strings.Join(tool.InputSchema.Properties.Choice.Enum, ",") != strings.Join(recoverychoice.ToolChoices, ",") {
			t.Fatalf("enum %v differs from the table's %v", tool.InputSchema.Properties.Choice.Enum, recoverychoice.ToolChoices)
		}
		// What a person reading the description may rely on, written out by hand: a change to the table must change this too.
		for _, want := range []string{
			"a broken session takes restart, abandon, abandon_stop",
			"a held answer takes retry, abandon, abandon_stop",
			"left a warm process unconfirmed ended takes resume, retry, abandon, abandon_stop",
			"a loop-budget pause takes continue, abandon, abandon_stop",
			"a wait for an old process to end takes override, abandon, abandon_stop",
			"a compaction loop pause takes continue, abandon, abandon_stop",
		} {
			if !strings.Contains(tool.Description, want) {
				t.Fatalf("the description lacks %q: %s", want, tool.Description)
			}
		}
		if !strings.Contains(tool.Description, recoverychoice.Describe()) {
			t.Fatalf("the description is not the table's: %s", tool.Description)
		}
		return
	}
	t.Fatal("resolve_recovery is not listed")
}

func TestHandbookUpdateForwardsPatchPosition(t *testing.T) {
	var body []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/agent/handbook" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"rev":1,"line_count":{},"over_budget":false}`))
	}))
	defer server.Close()
	(Server{URL: server.URL, Key: "aak_test"}).call(t.Context(), "handbook_update", json.RawMessage(`{"section":"timeline","patch":"entry","position":"top","rev":0}`))
	var sent struct {
		Section  string  `json:"section"`
		Patch    string  `json:"patch"`
		Position *string `json:"position"`
		Rev      int64   `json:"rev"`
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Section != "timeline" || sent.Patch != "entry" || sent.Position == nil || *sent.Position != "top" || sent.Rev != 0 {
		t.Fatalf("forwarded %+v", sent)
	}
	(Server{URL: server.URL, Key: "aak_test"}).call(t.Context(), "handbook_update", json.RawMessage(`{"section":"timeline","patch":"entry","rev":0}`))
	var omitted struct {
		Position *string `json:"position"`
	}
	if err := json.Unmarshal(body, &omitted); err != nil {
		t.Fatal(err)
	}
	if omitted.Position != nil {
		t.Fatalf("omitted position forwarded %q", *omitted.Position)
	}
	bad := (Server{URL: "http://127.0.0.1:1", Key: "aak_test"}).call(t.Context(), "handbook_update", json.RawMessage(`{"section":"timeline","patch":"entry","position":"middle","rev":0}`))
	encoded, err := json.Marshal(bad)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(encoded, []byte(`"isError":true`)) || !bytes.Contains(encoded, []byte("position must be end or top")) {
		t.Fatalf("bad position: %s", encoded)
	}
}

// The catalogue revision is a function of what tools/list serves: it is stable, differs with the submit_answer offer, and changes when a tool's
// schema does (a parameter added to a tool such as handbook_update), which is what tells a running harness that its tool list is stale.
func TestCatalogRevisionTracksTheServedCatalogue(t *testing.T) {
	first := CatalogRevision(true, false)
	if len(first) != 16 || first != CatalogRevision(true, false) {
		t.Fatalf("revision %q is not a stable 16-digit value", first)
	}
	if first == CatalogRevision(false, false) {
		t.Fatal("the revision ignores whether submit_answer is offered")
	}
	original := catalog
	t.Cleanup(func() { catalog = original })
	changed := append([]tool(nil), original...)
	for i, def := range changed {
		if def.Name == "handbook_update" {
			schema := map[string]any{"type": "object", "properties": map[string]any{}}
			changed[i].InputSchema = schema
		}
	}
	catalog = changed
	if CatalogRevision(true, false) == first {
		t.Fatal("a changed tool schema left the revision as it was")
	}
}

// The run_command timeout covers the wait, not only the run: a job that queues
// through a quiet window needs the wait allowed for inside the maximum.
func TestRunCommandTimeoutDescriptionCountsTheWait(t *testing.T) {
	for _, entry := range catalog {
		if entry.Name != "run_command" {
			continue
		}
		properties, ok := entry.InputSchema["properties"].(map[string]any)
		if !ok {
			t.Fatalf("schema=%v", entry.InputSchema)
		}
		timeout, ok := properties["timeout_seconds"].(map[string]string)
		if !ok {
			t.Fatalf("timeout_seconds property=%v", properties["timeout_seconds"])
		}
		description := timeout["description"]
		for _, want := range []string{"Hard timeout in seconds", "waiting for a queue or lock", "quiet window", "allow for the wait plus the run within the maximum"} {
			if !strings.Contains(description, want) {
				t.Fatalf("timeout_seconds description lost %q: %s", want, description)
			}
		}
		return
	}
	t.Fatal("run_command is not in the tool catalog")
}

func TestCompactAgentBridgeOmittedAgentIDTargetsSelf(t *testing.T) {
	called := false
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		if r.URL.Path != "/api/agent/agents/self/compact" {
			t.Errorf("path=%q", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"id":"agt_caller"}`))
	}))
	defer httpServer.Close()
	response, _ := (Server{URL: httpServer.URL, Key: "aak_test"}).Process(t.Context(), []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"compact_agent","arguments":{"rev":3,"request_key":"self-compact"}}}`))
	if !called || bytes.Contains(response, []byte(`"isError":true`)) {
		t.Fatalf("called=%v response=%s", called, response)
	}
}

func TestCompactAgentToolDescriptionAndSchema(t *testing.T) {
	var entry *tool
	for _, candidate := range Definitions(false, false) {
		if candidate.Name == "compact_agent" {
			entry = &candidate
			break
		}
	}
	if entry == nil {
		t.Fatal("compact_agent is not in the catalog")
	}
	const wantDescription = "Compact your own session, or (leader/dispatcher) one you manage. It runs after the current turn ends and before the next one; it never interrupts a turn. Only a harness that supports explicit compaction can do this: pi, claude, codex (native or Docker), and opencode (native or Docker); check list_agents can_compact, and an unsupported harness answers compaction_unsupported."
	if entry.Description != wantDescription {
		t.Fatalf("description=%q", entry.Description)
	}
	required, ok := entry.InputSchema["required"].([]string)
	if !ok || len(required) != 2 {
		t.Fatalf("required=%v", entry.InputSchema["required"])
	}
	properties := entry.InputSchema["properties"].(map[string]any)
	agentID, ok := properties["agent_id"].(map[string]string)
	if !ok {
		t.Fatalf("agent_id property=%v", properties["agent_id"])
	}
	for _, want := range []string{"omit", "self", "own"} {
		if !strings.Contains(agentID["description"], want) {
			t.Fatalf("agent_id description lost %q: %s", want, agentID["description"])
		}
	}
}

// list_agents hands its paging arguments on as query parameters and nothing else: a bare call asks for the default page, and a limit
// outside the range the server accepts is refused before any request leaves the harness.
func TestListAgentsForwardsItsPagingArguments(t *testing.T) {
	var requests []string
	httpServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer aak_test" {
			t.Errorf("agent key = %q", got)
		}
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		_, _ = w.Write([]byte(`{"agents":[],"has_more":false}`))
	}))
	defer httpServer.Close()
	server := Server{URL: httpServer.URL, Key: "aak_test"}
	for _, args := range []string{
		`{}`,
		`{"include_stopped":true,"limit":200,"cursor":"Y3Vyc29y"}`,
		`{"include_stopped":false}`,
	} {
		result := server.call(t.Context(), "list_agents", json.RawMessage(args)).(map[string]any)
		if result["isError"] != false {
			t.Fatalf("list_agents %s result=%v", args, result)
		}
	}
	want := []string{
		"GET /api/agent/agents",
		"GET /api/agent/agents?cursor=Y3Vyc29y&include_stopped=true&limit=200",
		"GET /api/agent/agents",
	}
	if !slices.Equal(requests, want) {
		t.Fatalf("requests=%v want=%v", requests, want)
	}
	// The server's own bounds are checked here too, so a page the server would refuse is refused without a request.
	for _, args := range []string{`{"limit":0}`, `{"limit":201}`, `{"cursor":"` + strings.Repeat("a", 201) + `"}`} {
		result := server.call(t.Context(), "list_agents", json.RawMessage(args)).(map[string]any)
		if result["isError"] != true {
			t.Fatalf("list_agents %s answered %v", args, result)
		}
	}
	if len(requests) != len(want) {
		t.Fatalf("a refused call still reached the server: %v", requests)
	}
}
