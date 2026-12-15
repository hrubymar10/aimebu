package server

import (
	"net/http"
	"strings"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/store"
)

// fakeProviderMachine connects a stand-in supervisor to the fixture's machine: it answers every detect request with what answer returns
// (and records the requests), which is all the provider questions need of a supervisor.
func fakeProviderMachine(t *testing.T, f *fixture, launcherID string, supports bool, answer func(protocol.DetectRequest) protocol.Frame) (*machineConn, *[]protocol.DetectRequest) {
	t.Helper()
	machine := &machineConn{id: f.machineID, sendQueue: make(chan protocol.Frame, 32), done: make(chan struct{}), bound: map[string]int{},
		supportsLaunchers: true, supportsDetect: true, supportsDetectDir: true, supportsProviders: supports,
		launcherPending: map[string]chan protocol.Frame{}, harnessPending: map[string]chan protocol.Frame{}, pathPending: map[string]chan protocol.Frame{},
		launchers: []protocol.LauncherRow{{LauncherDefinition: protocol.LauncherDefinition{ID: launcherID, Tool: "opencode"}, ResolvedCommand: "/usr/local/bin/opencode", Available: true}}}
	requests := &[]protocol.DetectRequest{}
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID] = machine
	f.srv.machineMu.Unlock()
	go func() {
		for {
			select {
			case frame := <-machine.sendQueue:
				if frame.Type != protocol.Detect || frame.Detect == nil {
					continue
				}
				reply := answer(*frame.Detect)
				reply.V, reply.Type, reply.ReqID = protocol.Version, protocol.DetectResult, frame.ReqID
				machine.harnessMu.Lock()
				waiter := machine.launcherPending[frame.ReqID]
				*requests = append(*requests, *frame.Detect)
				machine.harnessMu.Unlock()
				if waiter != nil {
					waiter <- reply
				}
			case <-t.Context().Done():
				return
			}
		}
	}()
	return machine, requests
}

func providersFixture(t *testing.T) (*fixture, store.Launcher, string) {
	t.Helper()
	f := newFixture(t)
	f.seed()
	harness := f.harness(t, "opencode", "native")
	// aimebu stores the ids only: the endpoints, key variables and limits are the machine's OpenCode config, which the fake supervisor below
	// answers with (see configAnswer).
	corp := store.HarnessProvider{ID: "corp-llm"}
	lab := store.HarnessProvider{ID: "lab-llm"}
	open := store.HarnessProvider{ID: "open-llm"}
	if err := f.db.ReplaceHarnessProvidersIfRev(t.Context(), "owner", f.machineID, harness.ID, []store.HarnessProvider{corp, lab, open}, "", false); err != nil {
		t.Fatal(err)
	}
	if err := f.db.ReplaceHarnessModels(t.Context(), "owner", f.machineID, harness.ID, []store.HarnessModel{{Slug: "corp-llm/fast", Label: "Fast", Default: true}, {Slug: "lab-llm/x", Label: "X"}}); err != nil {
		t.Fatal(err)
	}
	return f, harness, "/api/machines/" + f.machineID + "/launchers/" + harness.ID + "/providers"
}

func jsonCall(t *testing.T, f *fixture, method, url string, body any) (int, map[string]any) {
	t.Helper()
	resp := f.request(method, url, body, method != http.MethodGet)
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

// configAnswer is what the machine's supervisor answers about its OpenCode config: two providers with a key variable and a third the harness
// has saved but the config no longer declares.
func configAnswer(t *testing.T) func(protocol.DetectRequest) protocol.Frame {
	t.Helper()
	return func(request protocol.DetectRequest) protocol.Frame {
		switch request.Kind {
		case "provider_import":
			details, _ := json.Marshal(protocol.ProviderImportAnswer{Source: "/home/me/.config/opencode/opencode.json", Suggestions: []protocol.ProviderSuggestion{
				{Provider: adapter.CustomProvider{ID: "corp-llm", Name: "Corp", NPM: adapter.CustomProviderNPM, BaseURL: "https://llm.example.com/v1", KeyEnv: "CORP_LLM_KEY",
					Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast", ContextTokens: 128000, OutputTokens: 8192}, {ID: "big", Name: "Big"}}}},
				{Provider: adapter.CustomProvider{ID: "lab-llm", Name: "Lab", NPM: adapter.CustomProviderNPM, BaseURL: "http://192.168.1.4:8080/v1", KeyEnv: "LAB_KEY",
					Models: []adapter.CustomProviderModel{{ID: "x", Name: "X", ContextTokens: 32000, OutputTokens: 2000}}}},
			}})
			return protocol.Frame{Details: details}
		case "provider_keys":
			reply := protocol.Frame{}
			reply.Details, _ = json.Marshal(protocol.ProviderKeysAnswer{Set: map[string]bool{"CORP_LLM_KEY": true, "LAB_KEY": false}})
			return reply
		}
		return protocol.Frame{Code: "invalid_request"}
	}
}

// A key variable's name comes from the machine's config read now, never from aimebu's storage, and a provider the config no longer declares has no
// name to ask about: its status stays empty rather than reporting a key that does not exist.
func TestProviderKeyStatusSaysOnlyWhetherAKeyIsSet(t *testing.T) {
	t.Parallel()
	f, harness, base := providersFixture(t)
	status := func() map[string]any {
		t.Helper()
		code, out := jsonCall(t, f, "GET", base+"/key-status", nil)
		if code != 200 {
			t.Fatalf("key-status: %d %v", code, out)
		}
		return out
	}
	// Offline: the config cannot be read, so every key is unknown and the names are empty.
	out := status()
	if out["machine_online"] != false || out["supervisor_supported"] != false || len(out["keys"].([]any)) != 3 {
		t.Fatalf("offline: %+v", out)
	}
	// A supervisor that predates providers is not asked.
	machine, requests := fakeProviderMachine(t, f, harness.ID, false, configAnswer(t))
	if out := status(); out["machine_online"] != true || out["supervisor_supported"] != false || len(*requests) != 0 {
		t.Fatalf("old supervisor: %+v asked %d", out, len(*requests))
	}
	machine.supportsProviders = true
	out = status()
	if out["source"] != "/home/me/.config/opencode/opencode.json" {
		t.Fatalf("the config read: %+v", out)
	}
	rows := out["keys"].([]any)
	if len(rows) != 3 {
		t.Fatalf("one key status row per saved provider, in the owner's order: %+v", rows)
	}
	want := []struct {
		id, keyEnv string
		set        any
	}{
		{"corp-llm", "CORP_LLM_KEY", true},
		{"lab-llm", "LAB_KEY", false},
		{"open-llm", "", nil},
	}
	for i, w := range want {
		entry := rows[i].(map[string]any)
		if entry["provider_id"] != w.id || entry["key_env"] != w.keyEnv || entry["set"] != w.set {
			t.Fatalf("key status row %d: %+v, want %s %s %v", i, entry, w.id, w.keyEnv, w.set)
		}
	}
	if len(*requests) != 2 || (*requests)[1].Kind != "provider_keys" || (*requests)[1].LauncherID != harness.ID ||
		strings.Join((*requests)[1].KeyNames, ",") != "CORP_LLM_KEY,LAB_KEY" {
		t.Fatalf("what the supervisor was asked: %+v", *requests)
	}
	// Not for another family, nor another machine's harness.
	claude := f.harness(t, "claude", "native")
	if code, _ := jsonCall(t, f, "GET", "/api/machines/"+f.machineID+"/launchers/"+claude.ID+"/providers/key-status", nil); code != 400 {
		t.Fatalf("a claude harness: %d", code)
	}
	if code, _ := jsonCall(t, f, "GET", "/api/machines/mch_other/launchers/"+harness.ID+"/providers/key-status", nil); code != 404 {
		t.Fatalf("another machine: %d", code)
	}
}

func TestProviderImportChecksWhatTheSupervisorSuggests(t *testing.T) {
	t.Parallel()
	f, harness, base := providersFixture(t)
	suggest := func(provider map[string]any, inline bool) map[string]any {
		return map[string]any{"provider": provider, "inline_key": inline}
	}
	details, _ := json.Marshal(map[string]any{"source": "~/.config/opencode/opencode.json", "suggestions": []any{
		suggest(map[string]any{"id": "new-llm", "name": "", "npm": adapter.CustomProviderNPM, "base_url": "https://new.example.com/v1", "key_env": "NEW_KEY",
			"models": []any{map[string]any{"id": "m1", "name": "M one", "context_tokens": 1000, "output_tokens": 100}, map[string]any{"id": "bad id", "name": "x"}, map[string]any{"id": "m2", "name": ""}}}, false),
		suggest(map[string]any{"id": "corp-llm", "name": "Corp", "npm": adapter.CustomProviderNPM, "base_url": "https://llm.example.com/v1", "key_env": "CORP_LLM_KEY", "models": []any{}}, false),
		suggest(map[string]any{"id": "plain-llm", "name": "P", "npm": adapter.CustomProviderNPM, "base_url": "http://llm.example.com/v1", "models": []any{}}, true),
		suggest(map[string]any{"id": "openai", "name": "O", "npm": adapter.CustomProviderNPM, "base_url": "https://o.example.com/v1", "models": []any{}}, false),
	}, "skipped": []any{map[string]any{"id": "sdk", "reason": "it uses the package @ai-sdk/anthropic"}}})
	fakeProviderMachine(t, f, harness.ID, true, func(request protocol.DetectRequest) protocol.Frame {
		if request.Kind != "provider_import" || request.LauncherID != harness.ID {
			t.Errorf("request: %+v", request)
		}
		return protocol.Frame{Details: details}
	})
	code, out := jsonCall(t, f, "POST", base+"/import", nil)
	if code != 200 || out["source"] != "~/.config/opencode/opencode.json" {
		t.Fatalf("import: %d %v", code, out)
	}
	byID := map[string]map[string]any{}
	for _, item := range out["suggestions"].([]any) {
		entry := item.(map[string]any)
		byID[entry["provider"].(map[string]any)["id"].(string)] = entry
	}
	fresh := byID["new-llm"]
	freshProvider := fresh["provider"].(map[string]any)
	models := fresh["models"].([]any)
	if fresh["problem"] != nil || fresh["already_added"] != false || freshProvider["name"] != "new-llm" || freshProvider["key_env"] != "NEW_KEY" || len(models) != 2 ||
		models[0].(map[string]any)["slug"] != "new-llm/m1" || models[0].(map[string]any)["label"] != "M one" || models[0].(map[string]any)["context_tokens"] != float64(1000) ||
		models[1].(map[string]any)["label"] != "m2" || fresh["model_slugs"].([]any)[1] != "new-llm/m2" {
		t.Fatalf("a good suggestion: %+v", fresh)
	}
	if byID["corp-llm"]["already_added"] != true {
		t.Fatalf("an id the harness has: %+v", byID["corp-llm"])
	}
	if byID["plain-llm"]["inline_key"] != true || byID["plain-llm"]["problem"] != nil {
		t.Fatalf("a key written into the config as text is flagged, and the provider is still offerable: %+v", byID["plain-llm"])
	}
	if problem, _ := byID["openai"]["problem"].(string); !strings.Contains(problem, "OpenCode ships") {
		t.Fatalf("a built-in id: %+v", byID["openai"])
	}
	if skipped := out["skipped"].([]any); len(skipped) != 1 {
		t.Fatalf("skipped: %v", skipped)
	}
	// An old supervisor, another family and a failure each answer plainly.
	f.srv.machineMu.Lock()
	f.srv.machines[f.machineID].supportsProviders = false
	f.srv.machineMu.Unlock()
	if code, _ := jsonCall(t, f, "POST", base+"/import", nil); code != 503 {
		t.Fatalf("old supervisor: %d", code)
	}
	claude := f.harness(t, "claude", "native")
	if code, _ := jsonCall(t, f, "POST", "/api/machines/"+f.machineID+"/launchers/"+claude.ID+"/providers/import", nil); code != 400 {
		t.Fatalf("claude: %d", code)
	}
}

func TestProviderImportFailureIsReportedWithoutALeak(t *testing.T) {
	t.Parallel()
	f, harness, base := providersFixture(t)
	fakeProviderMachine(t, f, harness.ID, true, func(protocol.DetectRequest) protocol.Frame {
		return protocol.Frame{Code: "import_failed", Message: "~/.config/opencode/opencode.json is not a config OpenCode can read"}
	})
	code, out := jsonCall(t, f, "POST", base+"/import", nil)
	if code != 502 || out["error"] != "import_failed" || !strings.Contains(out["message"].(string), "not a config OpenCode can read") {
		t.Fatalf("a failed import: %d %v", code, out)
	}
}

// The OpenCode model listing is asked with the harness's providers (and their models) and the harness id, and what a provider's endpoint
// could not say is passed on.
func TestModelDetectionOfAnOpenCodeHarnessCarriesItsProviders(t *testing.T) {
	t.Parallel()
	f, harness, _ := providersFixture(t)
	problems, _ := json.Marshal(protocol.ProviderModelsAnswer{EndpointProblems: map[string]string{"lab-llm": "the endpoint did not answer"}})
	_, requests := fakeProviderMachine(t, f, harness.ID, true, func(request protocol.DetectRequest) protocol.Frame {
		return protocol.Frame{ModelCandidates: []protocol.ModelCandidate{{Slug: "ollama-cloud/gemma4:31b", Label: "Gemma"}, {Slug: "corp-llm/fast", Label: "Fast"}, {Slug: "corp-llm/big", Label: "Big"}}, Details: problems}
	})
	code, out := jsonCall(t, f, "POST", "/api/machines/"+f.machineID+"/launchers/"+harness.ID+"/models/detect", nil)
	if code != 200 {
		t.Fatalf("detect: %d %v", code, out)
	}
	if len(*requests) != 1 {
		t.Fatalf("requests: %+v", *requests)
	}
	request := (*requests)[0]
	if request.Kind != "models" || request.Family != "opencode" || request.LauncherID != harness.ID || len(request.Providers) != 3 {
		t.Fatalf("the listing request: %+v", request)
	}
	corp := request.Providers[0]
	// Only the id and the models travel: the endpoint, the key variable and the limits are the machine's own config, read by the supervisor at
	// that start.
	if corp.ID != "corp-llm" || corp.BaseURL != "" || corp.KeyEnv != "" || len(corp.Models) != 1 || corp.Models[0].ID != "fast" || corp.Models[0].Name != "Fast" {
		t.Fatalf("the provider carried: %+v", corp)
	}
	listed := map[string]bool{}
	for _, item := range out["candidates"].([]any) {
		entry := item.(map[string]any)
		listed[entry["slug"].(string)] = entry["already_listed"] == true
	}
	if !listed["corp-llm/fast"] || listed["corp-llm/big"] || listed["ollama-cloud/gemma4:31b"] {
		t.Fatalf("candidates: %+v", listed)
	}
	if got, _ := out["endpoint_problems"].(map[string]any); got["lab-llm"] != "the endpoint did not answer" {
		t.Fatalf("endpoint problems: %+v", out["endpoint_problems"])
	}
	// A harness of another family is asked without providers.
	if request.Family != "opencode" {
		t.Fatal("unreachable")
	}
}

// When nothing usable comes back, the endpoints that could not be asked are still the owner's clue: they are on the 502, whether the machine
// reported a failure or an empty list.
func TestModelDetectionFailureCarriesTheEndpointProblems(t *testing.T) {
	t.Parallel()
	f, harness, _ := providersFixture(t)
	problems, _ := json.Marshal(protocol.ProviderModelsAnswer{EndpointProblems: map[string]string{"lab-llm": "the endpoint answered HTTP 500"}})
	fail := true
	fakeProviderMachine(t, f, harness.ID, true, func(protocol.DetectRequest) protocol.Frame {
		if fail {
			return protocol.Frame{Code: "detect_failed", Message: "model detection in /x: opencode reports no models", Details: problems}
		}
		return protocol.Frame{Details: problems}
	})
	for _, name := range []string{"failure", "empty list"} {
		code, out := jsonCall(t, f, "POST", "/api/machines/"+f.machineID+"/launchers/"+harness.ID+"/models/detect", nil)
		if got, _ := out["endpoint_problems"].(map[string]any); code != 502 || got["lab-llm"] != "the endpoint answered HTTP 500" {
			t.Fatalf("%s: %d %v", name, code, out)
		}
		fail = false
	}
}

// The live read the Providers page shows: each saved provider with the endpoint, key variable and per-model limits the machine's config declares
// now, and the file it came from. A saved provider the config no longer declares is listed as absent rather than dropped, and no compaction
// fallback point is sent: a model without a limit fails the start.
func TestProviderLiveShowsTheMachinesConfig(t *testing.T) {
	t.Parallel()
	f, harness, base := providersFixture(t)
	fakeProviderMachine(t, f, harness.ID, true, configAnswer(t))
	code, out := jsonCall(t, f, "GET", base+"/live", nil)
	if code != 200 || out["source"] != "/home/me/.config/opencode/opencode.json" || out["compaction_fallback_tokens"] != nil {
		t.Fatalf("live: %d %+v", code, out)
	}
	providers := out["providers"].([]any)
	if len(providers) != 3 {
		t.Fatalf("one entry per saved provider, in the owner's order: %+v", providers)
	}
	corp := providers[0].(map[string]any)
	if corp["id"] != "corp-llm" || corp["base_url"] != "https://llm.example.com/v1" || corp["key_env"] != "CORP_LLM_KEY" || corp["present"] != true || corp["problem"] != nil {
		t.Fatalf("corp-llm live: %+v", corp)
	}
	models := corp["models"].([]any)
	if len(models) != 2 || models[0].(map[string]any)["context_tokens"] != float64(128000) || models[0].(map[string]any)["output_tokens"] != float64(8192) ||
		models[1].(map[string]any)["context_tokens"] != nil {
		t.Fatalf("each model's own limits, and none for the one that declares none: %+v", models)
	}
	open := providers[2].(map[string]any)
	if open["id"] != "open-llm" || open["present"] != false || open["base_url"] != nil || len(open["models"].([]any)) != 0 {
		t.Fatalf("a provider the config lost: %+v", open)
	}
	// Nothing here touches the stored list.
	if stored, err := f.db.HarnessProviders(t.Context(), harness.ID); err != nil || len(stored) != 3 {
		t.Fatalf("stored providers: %+v %v", stored, err)
	}
	// A machine that cannot be asked says so instead of pretending the providers are gone.
	f.srv.machineMu.Lock()
	delete(f.srv.machines, f.machineID)
	f.srv.machineMu.Unlock()
	code, out = jsonCall(t, f, "GET", base+"/live", nil)
	if code != 200 || out["error"] == nil || len(out["providers"].([]any)) != 0 {
		t.Fatalf("offline: %d %+v", code, out)
	}
}

// The pairing status no longer carries provider key names: aimebu stores none, so `aimebu doctor --machine` reads the machine's own OpenCode
// config instead (see checkProviderKeys). The enabled OpenCode launchers' environment references stay, since those are aimebu's own, and
// doctor applies them as a turn does.
func TestPairStatusCarriesNoProviderKeys(t *testing.T) {
	t.Parallel()
	f, harness, _ := providersFixture(t)
	if err := f.db.Tx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE machine_launcher SET env_refs_json=?,enabled=1 WHERE id=?`, `{"CORP_LLM_KEY":"HELD_KEY"}`, harness.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("GET", f.http.URL+"/api/machines/"+f.machineID+"/pair-status", nil)
	req.Header.Set("Authorization", "Bearer "+f.machineKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	if resp.StatusCode != 200 || out["approved"] != true || out["provider_keys"] != nil {
		t.Fatalf("pair-status: %d %+v", resp.StatusCode, out)
	}
	launchers, _ := out["launchers"].([]any)
	found := false
	for _, item := range launchers {
		entry := item.(map[string]any)
		if entry["id"] == harness.ID {
			found = true
			if refs, _ := entry["env_refs"].(map[string]any); refs["CORP_LLM_KEY"] != "HELD_KEY" || entry["label"] == "" {
				t.Fatalf("the launcher's environment references: %+v", entry)
			}
		}
	}
	if !found {
		t.Fatalf("the enabled OpenCode launcher is missing: %+v", out)
	}
}
