package supervisor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/adapter/opencode"
	"github.com/hrubymar10/aimebu/v2/internal/opencodeconfig"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestStripJSONC(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct{ in, want string }{
		"plain":                  {`{"a":1}`, `{"a":1}`},
		"line comment":           {"{\"a\":1, // note\n\"b\":2}", "{\"a\":1, \n\"b\":2}"},
		"block comment":          {`{"a":/* x */1}`, `{"a": 1}`},
		"comment markers in str": {`{"url":"https://x.example/a//b","c":"/* not */"}`, `{"url":"https://x.example/a//b","c":"/* not */"}`},
		"escaped quote":          {`{"a":"say \"//\" now"}`, `{"a":"say \"//\" now"}`},
		"trailing comma object":  {"{\"a\":1,\n}", "{\"a\":1\n}"},
		"trailing comma array":   {`[1,2,]`, `[1,2]`},
		"trailing comma comment": {"[1,2, // end\n]", "[1,2 \n]"},
		"inner commas stay":      {`{"a":[1,2],"b":3}`, `{"a":[1,2],"b":3}`},
	} {
		got := string(opencodeconfig.StripJSONC([]byte(c.in)))
		if got != c.want {
			t.Errorf("%s: got %q, want %q", name, got, c.want)
		}
		var any any
		if err := json.Unmarshal([]byte(got), &any); err != nil {
			t.Errorf("%s: the result is not JSON: %v (%q)", name, err, got)
		}
	}
}

const importFixture = `{
  // the person's own config
  "theme": "dark",
  "provider": {
    "corp-llm": {
      "npm": "@ai-sdk/openai-compatible",
      "name": "Corp LLM",
      "options": {"baseURL": "https://llm.example.com/v1", "apiKey": "{env:CORP_LLM_KEY}"},
      "models": {
        "fast": {"name": "Fast", "limit": {"context": 128000, "output": 8192}},
        "big": {"limit": {"context": 128000, "output": 8192}},
      },
    },
    "inline-llm": {
      "npm": "@ai-sdk/openai-compatible",
      "options": {"baseURL": "http://127.0.0.1:8080/v1", "apiKey": "sk-SECRETLITERAL-must-never-be-copied"},
      "models": {"x": {"limit": {"context": 1000, "output": 100}}, "y": {}}
    },
    "file-llm": {
      "npm": "@ai-sdk/openai-compatible",
      "options": {"baseURL": "https://f.example.com/v1", "apiKey": "{file:~/.secrets/key}"},
      "models": {"m": {}}
    },
    "other-sdk": {"npm": "@ai-sdk/anthropic", "options": {"baseURL": "https://a.example.com"}},
    "no-npm": {"options": {"baseURL": "https://b.example.com"}},
    "no-url": {"npm": "@ai-sdk/openai-compatible", "options": {}}
  }
}`

func TestImportReadsProvidersAndNeverCopiesAKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "opencode.jsonc")
	if err := os.WriteFile(path, []byte(importFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	answer, err := importOpencodeProviders([]string{filepath.Join(dir, "missing.json"), path})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Source != path {
		t.Fatalf("source %q", answer.Source)
	}
	byID := map[string]protocol.ProviderSuggestion{}
	for _, s := range answer.Suggestions {
		byID[s.Provider.ID] = s
	}
	if len(byID) != 3 {
		t.Fatalf("suggestions: %+v", answer.Suggestions)
	}
	corp := byID["corp-llm"]
	if corp.Provider.KeyEnv != "CORP_LLM_KEY" || corp.InlineKey || corp.Provider.Name != "Corp LLM" || corp.Provider.BaseURL != "https://llm.example.com/v1" ||
		len(corp.Provider.Models) != 2 ||
		corp.Provider.Models[0] != (adapter.CustomProviderModel{ID: "big", Name: "big", ContextTokens: 128000, OutputTokens: 8192}) ||
		corp.Provider.Models[1] != (adapter.CustomProviderModel{ID: "fast", Name: "Fast", ContextTokens: 128000, OutputTokens: 8192}) {
		t.Fatalf("corp-llm, each model with its own limits: %+v", corp)
	}
	inline := byID["inline-llm"]
	if inline.Provider.KeyEnv != "" || !inline.InlineKey || len(inline.Provider.Models) != 2 ||
		inline.Provider.Models[0] != (adapter.CustomProviderModel{ID: "x", Name: "x", ContextTokens: 1000, OutputTokens: 100}) ||
		inline.Provider.Models[1] != (adapter.CustomProviderModel{ID: "y", Name: "y"}) {
		t.Fatalf("a key written into the config is only flagged, and models that differ keep their own limits: %+v", inline)
	}
	if file := byID["file-llm"]; file.Provider.KeyEnv != "" || !file.InlineKey {
		t.Fatalf("a file reference is not a variable: %+v", file)
	}
	skipped := map[string]string{}
	for _, s := range answer.Skipped {
		skipped[s.ID] = s.Reason
	}
	if len(skipped) != 3 || !strings.Contains(skipped["other-sdk"], "@ai-sdk/anthropic") || skipped["no-npm"] == "" || skipped["no-url"] != "it has no base URL" {
		t.Fatalf("skipped: %+v", answer.Skipped)
	}
	// Nothing of any key's text is in the answer.
	raw, _ := json.Marshal(answer)
	for _, leaked := range []string{"SECRETLITERAL", ".secrets"} {
		if strings.Contains(string(raw), leaked) {
			t.Fatalf("the answer carries key text %q: %s", leaked, raw)
		}
	}
}

func TestImportWithoutAConfigOrWithABadOne(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	answer, err := importOpencodeProviders([]string{filepath.Join(dir, "none.json")})
	if err != nil || len(answer.Suggestions) != 0 || answer.Source != "" {
		t.Fatalf("no config: %+v %v", answer, err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{"provider": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := importOpencodeProviders([]string{bad}); err == nil || strings.Contains(err.Error(), dir+"x") {
		t.Fatalf("a broken config: %v", err)
	}
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, []byte(strings.Repeat(" ", providerConfigMax+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := importOpencodeProviders([]string{big}); err == nil {
		t.Fatal("an oversized config was read")
	}
	if err := os.WriteFile(filepath.Join(dir, "empty.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if answer, err := importOpencodeProviders([]string{filepath.Join(dir, "empty.json")}); err != nil || len(answer.Suggestions) != 0 || answer.Source == "" {
		t.Fatalf("a config without providers: %+v %v", answer, err)
	}
}

func TestProviderKeysAnswerSaysOnlyWhetherAndNeverForProtectedNames(t *testing.T) {
	t.Setenv("CORP_LLM_KEY", "sk-value-must-not-leave")
	t.Setenv("EMPTY_KEY", "")
	t.Setenv("REF_SOURCE", "referenced-value-must-not-leave")
	t.Setenv("OPENCODE_DB", "x")
	c := &Client{Launchers: []protocol.LauncherRow{{LauncherDefinition: protocol.LauncherDefinition{ID: "mln_a", EnvRefs: map[string]string{"VIA_REF_KEY": "REF_SOURCE"}}}}}
	frame := c.providerKeysAnswer(protocol.DetectRequest{Kind: "provider_keys", LauncherID: "mln_a",
		KeyNames: []string{"CORP_LLM_KEY", "EMPTY_KEY", "UNSET_KEY", "VIA_REF_KEY", "OPENCODE_DB", "PATH", "lower_case"}})
	if frame.Code != "" {
		t.Fatalf("answer: %+v", frame)
	}
	var answer protocol.ProviderKeysAnswer
	if err := json.Unmarshal(frame.Details, &answer); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"CORP_LLM_KEY": true, "EMPTY_KEY": false, "UNSET_KEY": false, "VIA_REF_KEY": true}
	if len(answer.Set) != len(want) {
		t.Fatalf("answered %+v", answer.Set)
	}
	for name, set := range want {
		if got, ok := answer.Set[name]; !ok || got != set {
			t.Errorf("%s = %v (asked: %v)", name, got, ok)
		}
	}
	if strings.Contains(string(frame.Details), "must-not-leave") {
		t.Fatalf("a value is in the answer: %s", frame.Details)
	}
	many := make([]string, providerKeyNamesMax+1)
	for i := range many {
		many[i] = "KEY_X"
	}
	if frame := c.providerKeysAnswer(protocol.DetectRequest{KeyNames: many}); frame.Code != "invalid_request" {
		t.Fatalf("too many names: %+v", frame)
	}
}

func TestEndpointModelsAskTheProvidersOwnEndpoint(t *testing.T) {
	t.Setenv("CORP_LLM_KEY", "sk-endpoint-key")
	var redirectedHits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirectedHits.Add(1)
		if r.Header.Get("Authorization") != "" {
			t.Errorf("the key followed a redirect to another host")
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"stolen"}]}`))
	}))
	defer other.Close()
	var seenAuth atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok/models":
			seenAuth.Store(r.Header.Get("Authorization"))
			_, _ = w.Write([]byte(`{"object":"list","data":[{"id":"fast"},{"id":"big:1"},{"id":"fast"},{"id":"bad id with spaces"},{"id":""}]}`))
		case "/denied/models":
			w.WriteHeader(401)
			_, _ = w.Write([]byte(`{"error":"bad key sk-endpoint-key"}`))
		case "/broken/models":
			_, _ = w.Write([]byte(`<html>nope</html>`))
		case "/redirect/models":
			http.Redirect(w, r, other.URL+"/models", http.StatusFound)
		case "/open/models":
			if r.Header.Get("Authorization") != "" {
				t.Errorf("a provider without a key was sent one")
			}
			_, _ = w.Write([]byte(`{"data":[{"id":"x"}]}`))
		default:
			w.WriteHeader(500)
		}
	}))
	defer server.Close()
	provider := func(id, path, key string) adapter.CustomProvider {
		return adapter.CustomProvider{ID: id, Name: id, NPM: adapter.CustomProviderNPM, BaseURL: server.URL + path, KeyEnv: key}
	}
	found, problems := providerEndpointModels(context.Background(), []adapter.CustomProvider{
		provider("okp", "/ok", "CORP_LLM_KEY"), provider("denied", "/denied", "CORP_LLM_KEY"), provider("broken", "/broken", ""), provider("redirects", "/redirect", "CORP_LLM_KEY"),
		provider("open", "/open", ""), provider("nokey", "/ok", "UNSET_PROVIDER_KEY"), {ID: "evil", NPM: "left-pad", BaseURL: server.URL + "/ok"},
		provider("protected", "/ok", "OPENCODE_DB"), provider("builtin", "/ok", "OPENAI_API_KEY")}, nil)
	if auth, _ := seenAuth.Load().(string); auth != "Bearer sk-endpoint-key" {
		t.Fatalf("the endpoint saw %q", auth)
	}
	var slugs []string
	for _, model := range found {
		slugs = append(slugs, model.Slug)
	}
	if strings.Join(slugs, ",") != "okp/fast,okp/big:1,open/x" {
		t.Fatalf("candidates: %v", slugs)
	}
	for id, want := range map[string]string{"denied": "refused the key (HTTP 401)", "broken": "did not answer with a model list", "redirects": "answered HTTP 302",
		"nokey": "UNSET_PROVIDER_KEY is not set", "evil": "not usable", "protected": "not usable", "builtin": "not usable"} {
		if !strings.Contains(problems[id], want) {
			t.Errorf("problem of %s = %q, want %q", id, problems[id], want)
		}
	}
	for id, problem := range problems {
		if strings.Contains(problem, "sk-endpoint-key") {
			t.Errorf("the problem of %s carries the key: %q", id, problem)
		}
	}
	if redirectedHits.Load() != 0 {
		t.Fatal("a redirect was followed")
	}
}

func TestOpencodeListingEnvIsThePrivateConfig(t *testing.T) {
	t.Parallel()
	provider := adapter.CustomProvider{ID: "corp-llm", Name: "Corp", NPM: adapter.CustomProviderNPM, BaseURL: "https://llm.example.com/v1", KeyEnv: "CORP_LLM_KEY",
		Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast"}}}
	dir := t.TempDir()
	env, cleanup, err := opencodeListingEnv(dir, false, []adapter.CustomProvider{provider})
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, item := range env {
		name, value, _ := strings.Cut(item, "=")
		values[name] = value
	}
	if values["OPENCODE_DISABLE_PROJECT_CONFIG"] != "1" || values["OPENCODE_DISABLE_CLAUDE_CODE"] != "1" || strings.HasPrefix(values["XDG_CONFIG_HOME"], dir) {
		t.Fatalf("env: %v (a native listing's private config home belongs under the temporary folder, not the folder the owner chose %s)", values, dir)
	}
	if info, err := os.Stat(values["XDG_CONFIG_HOME"]); err != nil || !info.IsDir() {
		t.Fatalf("the private config folder: %v", err)
	}
	var config struct {
		Provider map[string]struct {
			Options map[string]string `json:"options"`
		} `json:"provider"`
	}
	if err := json.Unmarshal([]byte(values["OPENCODE_CONFIG_CONTENT"]), &config); err != nil || config.Provider["corp-llm"].Options["apiKey"] != "{env:CORP_LLM_KEY}" {
		t.Fatalf("config %q: %v", values["OPENCODE_CONFIG_CONTENT"], err)
	}
	cleanup()
	if _, err := os.Stat(values["XDG_CONFIG_HOME"]); !os.IsNotExist(err) {
		t.Fatalf("cleanup left the private config folder: %v", err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("the folder the listing ran in was written to: %v", left)
	}
	// A container is handed the document and the config home through the launcher's forward list, as a turn is; its private home is below
	// the folder the launcher runs in (which the container mounts) and is removed again.
	env, cleanup, err = opencodeListingEnv(dir, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	var home string
	for _, item := range env {
		if value, ok := strings.CutPrefix(item, "XDG_CONFIG_HOME="); ok {
			home = value
		}
	}
	if !strings.Contains(joined, "HARNESS_DOCKER_FORWARD_ENV=OPENCODE_CONFIG_CONTENT,XDG_CONFIG_HOME,") || !strings.HasPrefix(home, dir+string(filepath.Separator)) {
		t.Fatalf("docker env: %v", env)
	}
	cleanup()
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Fatalf("a container listing left %v in the folder it ran in", left)
	}
	if _, cleanup, err := opencodeListingEnv(dir, false, []adapter.CustomProvider{{ID: "evil", NPM: "left-pad", BaseURL: "https://x.example.com"}}); err == nil || cleanup == nil {
		t.Fatal("a provider with another package was put into the config")
	}
}

// An OpenCode model listing runs in the private config an agent turn gets (the person's own config and the project's are off, the custom
// providers are defined), and adds what each custom provider's own endpoint serves; a listing that finds nothing itself still succeeds
// when an endpoint lists models.
func TestOpencodeListingUsesThePrivateConfigAndAsksEndpoints(t *testing.T) {
	// The stub lists a built-in provider's model, which the listing shows only when that provider has a login (model_visibility.go,
	// filterDetectedModels) or a key. Pin the person's home and the key so the result never depends on the machine's own OpenCode login.
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(fakeHome, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(fakeHome, "data"))
	t.Setenv("OLLAMA_API_KEY", "fixture-key")
	t.Setenv("CORP_LLM_KEY", "sk-listing-key")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models" && r.Header.Get("Authorization") == "Bearer sk-listing-key" {
			_, _ = w.Write([]byte(`{"data":[{"id":"fast"},{"id":"big"}]}`))
			return
		}
		w.WriteHeader(403)
	}))
	defer server.Close()
	root := t.TempDir()
	record := filepath.Join(root, "record")
	script := "#!/bin/sh\n{ printf 'ARGS:%s\\n' \"$*\"; for v in XDG_CONFIG_HOME OPENCODE_DISABLE_PROJECT_CONFIG OPENCODE_DISABLE_CLAUDE_CODE OPENCODE_CONFIG_CONTENT; do eval \"printf '%s=%s\\n' $v \\\"\\${$v-<unset>}\\\"\"; done; } > " + record + "\n" + "echo ollama-cloud/gemma4:31b\n"
	command := filepath.Join(root, "opencode")
	if err := testenv.WriteExecutable(command, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	provider := adapter.CustomProvider{ID: "corp-llm", Name: "Corp", NPM: adapter.CustomProviderNPM, BaseURL: server.URL + "/v1", KeyEnv: "CORP_LLM_KEY",
		Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast"}}}
	broken := adapter.CustomProvider{ID: "broken-llm", Name: "B", NPM: adapter.CustomProviderNPM, BaseURL: server.URL + "/nothing", KeyEnv: "CORP_LLM_KEY",
		Models: []adapter.CustomProviderModel{{ID: "fallback", Name: "Fallback"}}}
	extras := &detectExtras{providers: []adapter.CustomProvider{provider, broken}}
	dir := t.TempDir()
	models, err := detectModelsWith(t.Context(), "opencode", command, nil, dir, false, extras)
	if err != nil {
		t.Fatal(err)
	}
	var slugs []string
	for _, model := range models {
		slugs = append(slugs, model.Slug)
	}
	if strings.Join(slugs, ",") != "ollama-cloud/gemma4:31b,corp-llm/fast,broken-llm/fallback,corp-llm/big" {
		t.Fatalf("models: %v", slugs)
	}
	if !strings.Contains(extras.problems["broken-llm"], "HTTP 403") || len(extras.problems) != 1 {
		t.Fatalf("problems: %+v", extras.problems)
	}
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	got := string(data)
	for _, want := range []string{"ARGS:models", "OPENCODE_DISABLE_PROJECT_CONFIG=1", "OPENCODE_DISABLE_CLAUDE_CODE=1", `{env:CORP_LLM_KEY}`} {
		if !strings.Contains(got, want) {
			t.Errorf("the listing's environment lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "sk-listing-key\"") && strings.Contains(strings.SplitN(got, "OPENCODE_CONFIG_CONTENT=", 2)[1], "sk-listing-key") {
		t.Errorf("the key's value is in the config:\n%s", got)
	}
	// The folder the listing ran in (the owner may have chosen it) is left as it was found, and the private config home the listing used is gone.
	if left, err := os.ReadDir(dir); err != nil || len(left) != 0 {
		t.Fatalf("the listing wrote into %s: %v %v", dir, left, err)
	}
	var home string
	for _, line := range strings.Split(got, "\n") {
		if value, ok := strings.CutPrefix(line, "XDG_CONFIG_HOME="); ok {
			home = value
		}
	}
	if home == "" || strings.HasPrefix(home, dir) {
		t.Fatalf("the private config home %q is not a folder of its own under the temporary folder", home)
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatalf("the private config home was left behind: %v", err)
	}
	// A listing with nothing of its own is still a list when an endpoint serves models.
	empty := filepath.Join(root, "opencode-empty")
	if err := testenv.WriteExecutable(empty, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if models, err := detectModelsWith(t.Context(), "opencode", empty, nil, t.TempDir(), false, &detectExtras{providers: []adapter.CustomProvider{provider}}); err != nil || len(models) != 2 {
		t.Fatalf("endpoint models only: %v %v", models, err)
	}
	if _, err := detectModelsWith(t.Context(), "opencode", empty, nil, t.TempDir(), false, nil); err == nil {
		t.Fatal("a listing with nothing is an error without providers")
	}
}

// The endpoints of a listing are asked at once under one budget: sixteen that never answer cost the budget, not sixteen waits, the ones that do
// answer still come back, and a provider that ran out of time is named with that reason. The proof that all fifteen slow endpoints were
// asked is order-based, not clock-based: each slow handler waits for all fifteen to have arrived before it goes on, so a listing that asks
// them all opens the barrier and one that stops early never does.
func TestProviderEndpointsAreAskedInParallelUnderOneBudget(t *testing.T) {
	var mu sync.Mutex
	arrived := 0
	allArrived := make(chan struct{})
	var slowRequests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/quick/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"fast"}]}`))
			return
		}
		slowRequests.Add(1)
		mu.Lock()
		arrived++
		open := arrived == 15
		mu.Unlock()
		if open {
			close(allArrived)
		}
		select {
		case <-allArrived:
		case <-r.Context().Done():
			return
		}
		// The barrier is open; the endpoints still never answer, so the budget is what ends them.
		<-r.Context().Done()
	}))
	defer server.Close()
	previous := providerEndpointsBudget
	providerEndpointsBudget = 5 * time.Second
	t.Cleanup(func() { providerEndpointsBudget = previous })
	providers := []adapter.CustomProvider{{ID: "quick", Name: "quick", NPM: adapter.CustomProviderNPM, BaseURL: server.URL + "/quick"}}
	for i := 0; i < 15; i++ {
		providers = append(providers, adapter.CustomProvider{ID: fmt.Sprintf("slow%02d", i), Name: "slow", NPM: adapter.CustomProviderNPM, BaseURL: fmt.Sprintf("%s/slow%d", server.URL, i)})
	}
	found, problems := providerEndpointModels(context.Background(), providers, nil)
	if got := slowRequests.Load(); got != 15 {
		t.Fatalf("%d of 15 slow endpoints were asked before the shared budget ended", got)
	}
	if len(found) != 1 || found[0].Slug != "quick/fast" {
		t.Fatalf("the endpoint that answered is lost: %+v", found)
	}
	if len(problems) != 15 {
		t.Fatalf("problems: %v", problems)
	}
	for id, problem := range problems {
		if problem != "the endpoint was not asked in time" {
			t.Errorf("%s: %q", id, problem)
		}
	}
}

// OpenCode's own list being empty ("no models") says nothing about a custom provider's endpoint: it is still asked, what it lists is offered,
// and when every endpoint fails as well the failure carries the endpoint problems instead of a bare error.
func TestOpencodeListingWithNoModelsStillAsksTheCustomEndpoints(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/good/models" {
			_, _ = w.Write([]byte(`{"data":[{"id":"fast"}]}`))
			return
		}
		w.WriteHeader(500)
	}))
	defer server.Close()
	root := t.TempDir()
	command := filepath.Join(root, "opencode")
	if err := testenv.WriteExecutable(command, []byte("#!/bin/sh\necho 'error: no models available' >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	custom := func(id, path string) adapter.CustomProvider {
		return adapter.CustomProvider{ID: id, Name: id, NPM: adapter.CustomProviderNPM, BaseURL: server.URL + path}
	}
	// One endpoint lists models: they are the answer.
	extras := &detectExtras{providers: []adapter.CustomProvider{custom("good", "/good"), custom("bad", "/bad")}}
	models, err := detectModelsWith(t.Context(), "opencode", command, nil, t.TempDir(), false, extras)
	if err != nil || len(models) != 1 || models[0].Slug != "good/fast" || !strings.Contains(extras.problems["bad"], "HTTP 500") {
		t.Fatalf("models=%+v err=%v problems=%v", models, err, extras.problems)
	}
	// None does: the harness's own "no models" stays the error, and the problems are kept for the answer.
	extras = &detectExtras{providers: []adapter.CustomProvider{custom("bad", "/bad"), custom("worse", "/worse")}}
	if _, err := detectModelsWith(t.Context(), "opencode", command, nil, t.TempDir(), false, extras); err == nil || !strings.Contains(err.Error(), "no models") {
		t.Fatalf("err=%v", err)
	}
	if len(extras.problems) != 2 {
		t.Fatalf("problems: %v", extras.problems)
	}
	// The answer frame carries them with the failure. A detect frame sends provider ids only, so the endpoint and the key are the machine's
	// own config: it has to declare the provider, or the listing fails before any endpoint is asked.
	liveConfigFixture(t, fmt.Sprintf(`{"provider":{"bad":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":%q},"models":{"fast":{}}}}}`, server.URL+"/bad"))
	client := &Client{ConfigDir: t.TempDir()}
	result := client.detectResult(t.Context(), protocol.Frame{ReqID: "r", Detect: &protocol.DetectRequest{Kind: "models", Family: "opencode", Command: command, LauncherID: "none",
		Providers: []adapter.CustomProvider{custom("bad", "/bad")}}})
	var asked protocol.ProviderModelsAnswer
	if result.Code != "detect_failed" || json.Unmarshal(result.Details, &asked) != nil || !strings.Contains(asked.EndpointProblems["bad"], "HTTP 500") {
		t.Fatalf("the failure frame: %+v", result)
	}
}

// liveConfigFixture writes a person's OpenCode config under a temporary XDG_CONFIG_HOME and returns nothing: liveProviders reads the same lookup
// a turn uses, so a test needs no home folder and the real ~/.config/opencode is never read.
func liveConfigFixture(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	folder := filepath.Join(dir, "opencode")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "opencode.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// liveConfigBody is one custom provider whose fast model declares a small window and whose big model declares none.
func liveConfigBody(contextTokens int) string {
	return fmt.Sprintf(`{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","name":"Corp LLM",
		"options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:CORP_KEY}"},
		"models":{"fast":{"name":"Fast","limit":{"context":%d,"output":2000}},"big":{"limit":{}}}}}}`, contextTokens)
}

// The turn's provider document is built from the config as it is at that start: an edit between two starts changes the generated limits with no
// aimebu change, and a model the config gives no window keeps today's fallback (adapter.CompactionTriggerTokens).
func TestLaunchProvidersAreReadLiveFromTheConfig(t *testing.T) {
	liveConfigFixture(t, liveConfigBody(32000))
	config, err := liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	if config.Path == "" || !strings.HasSuffix(config.Path, filepath.Join("opencode", "opencode.json")) {
		t.Fatalf("the live config's path: %q", config.Path)
	}
	resolved, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast")
	if err != nil {
		t.Fatal(err)
	}
	if len(resolved) != 1 || resolved[0].BaseURL != "https://llm.example.com/v1" || resolved[0].KeyEnv != "CORP_KEY" || resolved[0].Name != "Corp LLM" {
		t.Fatalf("the provider's live endpoint: %+v", resolved)
	}
	if len(resolved[0].Models) != 2 || resolved[0].Models[0] != (adapter.CustomProviderModel{ID: "big", Name: "big"}) ||
		resolved[0].Models[1] != (adapter.CustomProviderModel{ID: "fast", Name: "Fast", ContextTokens: 32000, OutputTokens: 2000}) {
		t.Fatalf("the models' live limits: %+v", resolved[0].Models)
	}
	limits := func(providers []adapter.CustomProvider) map[string]map[string]any {
		t.Helper()
		document, _, err := opencode.ProviderDocument(providers)
		if err != nil {
			t.Fatal(err)
		}
		models := document["corp"].(map[string]any)["models"].(map[string]any)
		out := map[string]map[string]any{}
		for id, entry := range models {
			out[id] = entry.(map[string]any)["limit"].(map[string]any)
		}
		return out
	}
	first := limits(resolved)
	if first["fast"]["context"] != int64(25600) || first["fast"]["output"] != int64(2000) {
		t.Fatalf("fast at its own 32k window: %+v", first["fast"])
	}
	// The big model declares no window: today's fallback plus the turn's shared buffer for the small model.
	if first["big"]["context"] != int64(adapter.CompactionTriggerTokens+6400) {
		t.Fatalf("big on the fallback: %+v", first["big"])
	}
	// The person edits the config; the next start builds from the new text.
	liveConfigFixture(t, liveConfigBody(128000))
	again, err := liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err = provisionedProviders(again, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast")
	if err != nil {
		t.Fatal(err)
	}
	if second := limits(resolved); second["fast"]["context"] != int64(102400) {
		t.Fatalf("after the config edit the limit is still the old one: %+v", second["fast"])
	}
}

// A provider or model the config no longer declares fails the start with the file named; a key written into the config as text does too. There is
// no silent fallback to a stale endpoint or to a model the config does not declare.
func TestLaunchProvidersRefuseWhatTheConfigNoLongerDeclares(t *testing.T) {
	liveConfigFixture(t, liveConfigBody(32000))
	config, err := liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "gone"}}, "gone/x"); err == nil ||
		!strings.Contains(err.Error(), "gone") || !strings.Contains(err.Error(), config.ShortPath) {
		t.Fatalf("a provider the config lost: %v", err)
	}
	if _, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/nope"); err == nil ||
		!strings.Contains(err.Error(), "nope") || !strings.Contains(err.Error(), "big, fast") {
		t.Fatalf("a model the config lost: %v", err)
	}
	liveConfigFixture(t, `{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://llm.example.com/v1","apiKey":"sk-literal"},"models":{"fast":{}}}}}`)
	config, err = liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast"); err == nil || !strings.Contains(err.Error(), "writes its key into the config as text") {
		t.Fatalf("a key in the config text: %v", err)
	}
	// A machine with no config at all: the provider cannot be resolved, and the error says where a config belongs.
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	config, err = liveProviders()
	if err != nil || config.Path != "" {
		t.Fatalf("no config: %+v %v", config, err)
	}
	if _, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast"); err == nil || !strings.Contains(err.Error(), "opencode.json") {
		t.Fatalf("no config file: %v", err)
	}
}

// A model the config declares without a context limit does not start at the fallback compaction point: the turn is refused, naming the file, the
// provider and the model and the keys to set (limit.context, and limit.output too when the config declares none either). A model the config
// gives a context limit but no output limit still starts, with OpenCode's own default output limit, and a model listing (no turn) is not refused.
func TestLaunchProvidersRefuseAModelWithoutAContextLimit(t *testing.T) {
	liveConfigFixture(t, `{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","name":"Corp LLM",
		"options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:CORP_KEY}"},
		"models":{"fast":{"name":"Fast","limit":{}}}}}}`)
	config, err := liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast"); err == nil ||
		!strings.Contains(err.Error(), config.ShortPath) || !strings.Contains(err.Error(), `"fast"`) || !strings.Contains(err.Error(), `"corp"`) ||
		!strings.Contains(err.Error(), "limit.context and limit.output") || !strings.Contains(err.Error(), "fails to start") {
		t.Fatalf("a model with no limit at all: %v", err)
	}
	// An output limit alone is not a context limit, and the message then asks only for limit.context.
	liveConfigFixture(t, `{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","name":"Corp LLM",
		"options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:CORP_KEY}"},
		"models":{"fast":{"name":"Fast","limit":{"output":2000}}}}}}`)
	config, err = liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast"); err == nil ||
		!strings.Contains(err.Error(), "limit.context") || strings.Contains(err.Error(), "limit.output") {
		t.Fatalf("a model with an output limit only: %v", err)
	}
	// The model listing (no turn) keeps the models as they are and fills in whatever limits the config has.
	listed, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp", Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast"}}}}, "")
	if err != nil || len(listed) != 1 || len(listed[0].Models) != 1 || listed[0].Models[0].ContextTokens != 0 || listed[0].Models[0].OutputTokens != 2000 {
		t.Fatalf("a model listing: %+v %v", listed, err)
	}
	// A context limit is what a start needs; with it the turn goes through even when the config declares no output limit.
	liveConfigFixture(t, `{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","name":"Corp LLM",
		"options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:CORP_KEY}"},
		"models":{"fast":{"name":"Fast","limit":{"context":320000}}}}}}`)
	config, err = liveProviders()
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, "corp/fast")
	if err != nil || len(resolved) != 1 || len(resolved[0].Models) != 1 || resolved[0].Models[0].ContextTokens != 320000 || resolved[0].Models[0].OutputTokens != 0 {
		t.Fatalf("a model with a context limit alone: %+v %v", resolved, err)
	}
	document, _, err := opencode.ProviderDocument(resolved)
	if err != nil {
		t.Fatal(err)
	}
	limit := document["corp"].(map[string]any)["models"].(map[string]any)["fast"].(map[string]any)["limit"].(map[string]any)
	if limit["context"] != int64(256000) || limit["output"] != int64(32000) {
		t.Fatalf("the generated limit of a context-only model: %+v", limit)
	}
}

// A provider whose base URL is plain http to a host that is neither this machine nor a private network address would send the key
// over the network in the clear, so the provider is refused, naming the file, the provider and the host — a turn and a model listing
// alike. Plain http to this machine or a private address, and https anywhere, still start.
func TestLaunchProvidersRefusePlainHTTPToAPublicHost(t *testing.T) {
	body := func(baseURL string) string {
		return fmt.Sprintf(`{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","name":"Corp LLM",
			"options":{"baseURL":%q,"apiKey":"{env:CORP_KEY}"},
			"models":{"fast":{"name":"Fast","limit":{"context":32000,"output":2000}}}}}}`, baseURL)
	}
	resolve := func(baseURL, model string) error {
		t.Helper()
		liveConfigFixture(t, body(baseURL))
		config, err := liveProviders()
		if err != nil {
			t.Fatal(err)
		}
		_, err = provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, model)
		return err
	}
	if err := resolve("http://api.example.com/v1", "corp/fast"); err == nil ||
		!strings.Contains(err.Error(), "plain http") || !strings.Contains(err.Error(), "opencode.json") ||
		!strings.Contains(err.Error(), `"corp"`) || !strings.Contains(err.Error(), "api.example.com") {
		t.Fatalf("plain http to a public host on a turn: %v", err)
	}
	if err := resolve("http://api.example.com/v1", ""); err == nil || !strings.Contains(err.Error(), "plain http") {
		t.Fatalf("plain http to a public host on a model listing: %v", err)
	}
	for _, allowed := range []string{
		"http://127.0.0.1:8080/v1",
		"http://[::1]:8080/v1",
		"http://localhost:3000/v1",
		"http://my.localhost:3000/v1",
		"http://host.docker.internal:3000/v1",
		"http://10.1.2.3:9000/v1",
		"http://192.168.7.7:9000/v1",
		"https://api.example.com/v1",
	} {
		if err := resolve(allowed, "corp/fast"); err != nil {
			t.Fatalf("%s must start: %v", allowed, err)
		}
	}
}

// A base URL that carries credentials, a query or a fragment would put the credential into the launch config and the logs, so it is
// refused, naming only the config file and the provider — never the URL itself or any part that could carry the secret.
func TestLaunchProvidersRefuseAURLWithSecretPartsAndNeverPrintIt(t *testing.T) {
	body := func(baseURL string) string {
		return fmt.Sprintf(`{"provider":{"corp":{"npm":"@ai-sdk/openai-compatible","name":"Corp LLM",
			"options":{"baseURL":%q,"apiKey":"{env:CORP_KEY}"},
			"models":{"fast":{"name":"Fast","limit":{"context":32000,"output":2000}}}}}}`, baseURL)
	}
	resolve := func(baseURL, model string) error {
		t.Helper()
		liveConfigFixture(t, body(baseURL))
		config, err := liveProviders()
		if err != nil {
			t.Fatal(err)
		}
		_, err = provisionedProviders(config, []adapter.CustomProvider{{ID: "corp"}}, model)
		return err
	}
	for _, bad := range map[string]string{
		"userinfo":    "https://user:secret@api.example.com/v1",
		"query":       "https://api.example.com/v1?key=secret",
		"fragment":    "https://api.example.com/v1#secret",
		"bad scheme":  "ftp://user:secret@api.example.com/v1",
		"unparseable": "://not a url",
	} {
		err := resolve(bad, "corp/fast")
		if err == nil || !strings.Contains(err.Error(), `"corp"`) || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s must be refused and the URL never printed: %v", bad, err)
		}
		if err := resolve(bad, ""); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%s must be refused on a listing and the URL never printed: %v", bad, err)
		}
	}
}
