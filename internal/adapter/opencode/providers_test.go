package opencode

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

const providerSecret = "sk-corp-secret-value-123"

func TestTurnCompactionSettingReachesModelLimits(t *testing.T) {
	provider := adapter.CustomProvider{ID: "acme", Name: "Acme", NPM: adapter.CustomProviderNPM, BaseURL: "https://example.test", ContextTokens: 1000000,
		Models: []adapter.CustomProviderModel{{ID: "model-a", Name: "Model A"}}}
	setting := &adapter.CompactionSetting{Tokens: 220000, CapTokens: 730000, Source: "agent"}
	doc, _, err := providerDocumentForTurn([]adapter.CustomProvider{provider}, "acme/model-a", setting)
	if err != nil {
		t.Fatal(err)
	}
	limit := doc["acme"].(map[string]any)["models"].(map[string]any)["model-a"].(map[string]any)["limit"].(map[string]any)
	if limit["input"].(int64)-opencodeReservedTokens([]adapter.CustomProvider{provider}) != 220000 {
		t.Fatalf("limit=%v", limit)
	}
}

// providerRecorder writes a fake opencode (or opencode-docker, which answers the feature probe first) that records its arguments, the
// forward list, the inline config and what it finds in the provider's key variables, then replays a finished turn.
func providerRecorder(t *testing.T, root string, docker bool) (path, record string) {
	t.Helper()
	path, record = filepath.Join(root, "opencode"), filepath.Join(root, "record")
	source := "#!/bin/sh\n"
	if docker {
		path = filepath.Join(root, "opencode-docker")
		source += "if [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then echo forward_env; exit 0; fi\n"
	}
	source += "{ printf 'ARGS:'; for a in \"$@\"; do printf '[%s]' \"$a\"; done; printf '\\n';" +
		" for v in HARNESS_DOCKER_FORWARD_ENV CORP_LLM_KEY OTHER_KEY PATH_PROVIDER_KEY OPENCODE_CONFIG_CONTENT; do eval \"printf '%s=%s\\n' $v \\\"\\${$v-<unset>}\\\"\"; done; } > " + record + "\n" +
		"cat > /dev/null\ncat " + fixture(t, "ok.jsonl") + "\n"
	if err := testenv.WriteExecutable(path, []byte(source), 0700); err != nil {
		t.Fatal(err)
	}
	return path, record
}

func corpProvider() adapter.CustomProvider {
	return adapter.CustomProvider{ID: "corp-llm", Name: "Corp LLM", NPM: adapter.CustomProviderNPM, BaseURL: "https://llm.example.com/v1", KeyEnv: "CORP_LLM_KEY",
		ContextTokens: 128000, OutputTokens: 8192, Models: []adapter.CustomProviderModel{{ID: "fast", Name: "Fast"}, {ID: "big", Name: "Big"}}}
}

func runProviderTurn(t *testing.T, a *Adapter, s adapter.TurnSpec) (string, error) {
	t.Helper()
	turn, err := a.Start(context.Background(), s)
	if err != nil {
		return "", err
	}
	if _, exit, err := drain(t, turn); err != nil || !exit.TerminalEvent {
		t.Fatalf("exit=%+v err=%v", exit, err)
	}
	return "", nil
}

func recordedConfig(t *testing.T, record string) (config map[string]any, raw string) {
	t.Helper()
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	raw = string(data)
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "OPENCODE_CONFIG_CONTENT=") {
			if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "OPENCODE_CONFIG_CONTENT=")), &config); err != nil {
				t.Fatal(err)
			}
		}
	}
	if config == nil {
		t.Fatalf("no inline config recorded:\n%s", raw)
	}
	return config, raw
}

func providerEntry(t *testing.T, config map[string]any, id string) map[string]any {
	t.Helper()
	providers, _ := config["provider"].(map[string]any)
	entry, _ := providers[id].(map[string]any)
	if entry == nil {
		t.Fatalf("no provider %q in %+v", id, config)
	}
	return entry
}

// A native turn on a custom provider gets the provider in its private config with the key as a reference, passes the key variable through
// by name, and never has the key's value in the config or the arguments.
func TestNativeTurnOnACustomProvider(t *testing.T) {
	root := t.TempDir()
	path, record := providerRecorder(t, root, false)
	t.Setenv("CORP_LLM_KEY", providerSecret)
	t.Setenv("OTHER_KEY", "other-key-must-not-reach-the-child")
	checkout := t.TempDir()
	s := spec(t, checkout)
	s.Agent.Model = "corp-llm/fast"
	s.Providers = []adapter.CustomProvider{corpProvider()}
	if _, err := runProviderTurn(t, &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	entry := providerEntry(t, config, "corp-llm")
	options := entry["options"].(map[string]any)
	if entry["npm"] != adapter.CustomProviderNPM || entry["name"] != "Corp LLM" || options["baseURL"] != "https://llm.example.com/v1" || options["apiKey"] != "{env:CORP_LLM_KEY}" {
		t.Fatalf("provider entry: %+v", entry)
	}
	models := entry["models"].(map[string]any)
	fast := models["fast"].(map[string]any)
	limit := fast["limit"].(map[string]any)
	if len(models) != 2 || fast["name"] != "Fast" || limit["context"] != float64(102400) || limit["output"] != float64(8192) {
		t.Fatalf("models: %+v", models)
	}
	// The request-size ceiling rides the declared limits: the harness compacts at `limit.input - compaction.reserved`, below the size the
	// provider is known to accept. Both context and input are 80% of the declared window; the shared buffer moves compaction earlier.
	if limit["input"] != float64(102400) || limit["input"].(float64)-float64(opencodeReservedTokens(s.Providers)) != 82400 {
		t.Fatalf("the declared limit lost its input ceiling: %+v", limit)
	}
	// Large declarations remain below the observed provider ceiling.
	if inputLimit(50000, 20000) != 40000 || inputLimit(2000000, 20000) != adapter.CompactionTriggerTokens {
		t.Fatalf("inputLimit: %d %d", inputLimit(50000, 20000), inputLimit(2000000, 20000))
	}
	if !strings.Contains(raw, "[-m][corp-llm/fast]") {
		t.Fatalf("the turn does not run the provider's model:\n%s", raw)
	}
	// The harness finds the key where it looks for it, and the value is nowhere else.
	if !strings.Contains(raw, "CORP_LLM_KEY="+providerSecret+"\n") {
		t.Fatalf("the key variable did not reach the child:\n%s", raw)
	}
	if strings.Count(raw, providerSecret) != 1 {
		t.Fatalf("the key's value appears outside its variable:\n%s", raw)
	}
	if strings.Contains(raw, "other-key-must-not-reach-the-child") {
		t.Fatalf("a variable nobody named reached the child:\n%s", raw)
	}
	// A turn with no providers is unchanged: no provider section.
	plain := spec(t, checkout)
	if _, err := runProviderTurn(t, &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}, plain); err != nil {
		t.Fatal(err)
	}
	if config, _ := recordedConfig(t, record); config["provider"] != nil {
		t.Fatalf("a turn without providers got a provider section: %+v", config["provider"])
	}
}

// The unchanged instance default keeps the harness's own threshold source; only a layered setting that moved the
// threshold names its layer.
func TestOpenCodeCompactionSourceForDefaultAndLayeredSetting(t *testing.T) {
	for name, c := range map[string]struct {
		setting   *adapter.CompactionSetting
		threshold int64
		source    string
		input     float64
	}{
		"default": {&adapter.CompactionSetting{Percent: 80, CapTokens: 730000, Source: "global"}, 82400, "", 102400},
		"layered": {&adapter.CompactionSetting{Percent: 60, CapTokens: 730000, Source: "agent"}, 76800, "setting_agent", 96800},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path, record := providerRecorder(t, root, false)
			t.Setenv("CORP_LLM_KEY", providerSecret)
			s := spec(t, t.TempDir())
			s.Agent.Model = "corp-llm/fast"
			s.Providers = []adapter.CustomProvider{corpProvider()}
			s.Compaction = c.setting
			a := &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}
			turn, err := a.Start(context.Background(), s)
			if err != nil {
				t.Fatal(err)
			}
			var usage *adapter.Usage
			for event := range turn.Events() {
				if event.Kind == adapter.EventUsage {
					usage = event.Usage
				}
			}
			if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
				t.Fatalf("exit=%+v err=%v", exit, err)
			}
			if usage == nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != c.threshold || usage.CompactionThresholdSource != c.source {
				t.Fatalf("usage=%+v, want threshold=%d source=%q", usage, c.threshold, c.source)
			}
			config, _ := recordedConfig(t, record)
			limit := providerEntry(t, config, "corp-llm")["models"].(map[string]any)["fast"].(map[string]any)["limit"].(map[string]any)
			if limit["input"] != c.input {
				t.Fatalf("limit=%+v, want input=%v", limit, c.input)
			}
		})
	}
}

// A saved compaction setting that would place OpenCode's ceiling at or close to the model's declared window is
// capped below the window and leaves room for the model's output; the threshold reported in usage is the one
// OpenCode really uses. A model with an unknown window keeps the resolved setting as before.
func TestOpenCodeLayeredCompactionLimitStaysBelowTheWindow(t *testing.T) {
	const (
		window        = 128000
		output        = 8192
		reserved      = int64(20000)
		fitsBelow     = int64(window - output) // 119808: the ceiling leaves the declared output inside the window
		clampedLimit  = float64(fitsBelow)
		clampedThresh = fitsBelow - reserved // 99808
	)
	unknown := corpProvider()
	unknown.ContextTokens = 0
	for name, c := range map[string]struct {
		provider      adapter.CustomProvider
		tokens        int64
		wantLimit     float64
		wantThreshold int64
	}{
		"above the window": {corpProvider(), 200000, clampedLimit, clampedThresh},
		"equal to window":  {corpProvider(), window, clampedLimit, clampedThresh},
		"below the window": {corpProvider(), 60000, float64(60000 + reserved), 60000},
		"unknown window":   {unknown, 200000, float64(200000 + reserved), 200000},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path, record := providerRecorder(t, root, false)
			t.Setenv("CORP_LLM_KEY", providerSecret)
			s := spec(t, t.TempDir())
			s.Agent.Model = "corp-llm/fast"
			s.Providers = []adapter.CustomProvider{c.provider}
			s.Compaction = &adapter.CompactionSetting{Tokens: c.tokens, CapTokens: 730000, Source: "agent"}
			turn, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), s)
			if err != nil {
				t.Fatal(err)
			}
			var usage *adapter.Usage
			for event := range turn.Events() {
				if event.Kind == adapter.EventUsage {
					usage = event.Usage
				}
			}
			if exit, err := turn.Wait(); err != nil || !exit.TerminalEvent {
				t.Fatalf("exit=%+v err=%v", exit, err)
			}
			if usage == nil || usage.CompactionThreshold == nil || *usage.CompactionThreshold != c.wantThreshold || usage.CompactionThresholdSource != "setting_agent" {
				t.Fatalf("usage=%+v, want threshold=%d source=setting_agent", usage, c.wantThreshold)
			}
			config, _ := recordedConfig(t, record)
			limit := providerEntry(t, config, "corp-llm")["models"].(map[string]any)["fast"].(map[string]any)["limit"].(map[string]any)
			if limit["context"] != c.wantLimit || limit["input"] != c.wantLimit || limit["output"] != float64(output) {
				t.Fatalf("limit=%+v, want context/input %v and output %d", limit, c.wantLimit, output)
			}
			if c.provider.ContextTokens > 0 && limit["input"].(float64)+limit["output"].(float64) > window {
				t.Fatalf("limit=%+v leaves no room for the window %d", limit, window)
			}
		})
	}
}

// A delivery with a context but no output limit still uses its declared window
// and OpenCode's default output assumption.
func TestCustomProviderWithoutOutputLimitUsesDeclaredContext(t *testing.T) {
	root := t.TempDir()
	path, record := providerRecorder(t, root, false)
	s := spec(t, t.TempDir())
	s.Agent.Model = "local-llm/x"
	local := adapter.CustomProvider{ID: "local-llm", Name: "", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1", ContextTokens: 1000,
		Models: []adapter.CustomProviderModel{{ID: "x", Name: "X"}}}
	s.Providers = []adapter.CustomProvider{local}
	if _, err := runProviderTurn(t, &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}, s); err != nil {
		t.Fatal(err)
	}
	config, _ := recordedConfig(t, record)
	entry := providerEntry(t, config, "local-llm")
	options := entry["options"].(map[string]any)
	if _, ok := options["apiKey"]; ok || options["baseURL"] != "http://127.0.0.1:8080/v1" || entry["name"] != "local-llm" {
		t.Fatalf("a provider without a key: %+v", entry)
	}
	limit, ok := entry["models"].(map[string]any)["x"].(map[string]any)["limit"].(map[string]any)
	if !ok {
		t.Fatalf("the request-size ceiling was not written: %+v", entry["models"])
	}
	if limit["context"] != float64(800) || limit["input"] != float64(800) ||
		limit["output"] != float64(800) {
		t.Fatalf("limit: %+v", limit)
	}
	compaction, _ := config["compaction"].(map[string]any)
	if compaction["auto"] != true || compaction["reserved"] != float64(opencodeReservedTokens(s.Providers)) {
		t.Fatalf("compaction config: %+v", config["compaction"])
	}
	// A turn with no providers is unchanged: no compaction config, no provider section.
	plain := spec(t, t.TempDir())
	if _, err := runProviderTurn(t, &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}, plain); err != nil {
		t.Fatal(err)
	}
	if config, _ := recordedConfig(t, record); config["compaction"] != nil || config["provider"] != nil {
		t.Fatalf("a turn without providers got a provider or compaction section: %+v", config)
	}
}

func TestProviderDocumentUsesEachDeclaredWindow(t *testing.T) {
	providers := []adapter.CustomProvider{
		{ID: "small", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1", ContextTokens: 1000, OutputTokens: 100,
			Models: []adapter.CustomProviderModel{{ID: "x", Name: "X"}}},
		{ID: "large", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1", ContextTokens: 1048576, OutputTokens: 8192,
			Models: []adapter.CustomProviderModel{{ID: "x", Name: "X"}}},
		{ID: "unknown", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1",
			Models: []adapter.CustomProviderModel{{ID: "x", Name: "X"}}},
	}
	doc, _, err := ProviderDocument(providers)
	if err != nil {
		t.Fatal(err)
	}
	if got := opencodeReservedTokens(providers); got != 200 {
		t.Fatalf("shared reserved buffer = %d, want 200", got)
	}
	for _, tc := range []struct {
		id   string
		want int64
	}{{"small", 800}, {"large", 730000}, {"unknown", 730200}} {
		entry := doc[tc.id].(map[string]any)
		model := entry["models"].(map[string]any)["x"].(map[string]any)
		limit := model["limit"].(map[string]any)
		if limit["context"] != tc.want || limit["input"] != tc.want {
			t.Errorf("%s limit = %+v, want context and input %d", tc.id, limit, tc.want)
		}
	}
}

// What a turn on a custom provider refuses before anything starts: a key variable that is not set (naming it), one the harness uses itself,
// another npm package, an unusable id or URL.
func TestCustomProviderRefusals(t *testing.T) {
	root := t.TempDir()
	path, record := providerRecorder(t, root, false)
	for name, c := range map[string]struct {
		edit func(*adapter.CustomProvider)
		want string
	}{
		"key variable not set":  {func(p *adapter.CustomProvider) { p.KeyEnv = "UNSET_CORP_KEY" }, "UNSET_CORP_KEY is not set on this machine"},
		"protected variable":    {func(p *adapter.CustomProvider) { p.KeyEnv = "OPENCODE_CONFIG_CONTENT" }, "cannot hold a key"},
		"path variable":         {func(p *adapter.CustomProvider) { p.KeyEnv = "PATH" }, "cannot hold a key"},
		"built-in provider key": {func(p *adapter.CustomProvider) { p.KeyEnv = "OPENAI_API_KEY" }, "cannot hold a key"},
		"other npm package":     {func(p *adapter.CustomProvider) { p.NPM = "left-pad" }, "only @ai-sdk/openai-compatible is allowed"},
		"id with a slash":       {func(p *adapter.CustomProvider) { p.ID = "corp/llm" }, "is not usable"},
		"no id":                 {func(p *adapter.CustomProvider) { p.ID = "" }, "is not usable"},
		"file url":              {func(p *adapter.CustomProvider) { p.BaseURL = "file:///etc/passwd" }, "no usable base URL"},
	} {
		t.Setenv("CORP_LLM_KEY", providerSecret)
		_ = os.Remove(record)
		s := spec(t, t.TempDir())
		s.Agent.Model = "corp-llm/fast"
		p := corpProvider()
		c.edit(&p)
		s.Providers = []adapter.CustomProvider{p}
		_, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), s)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err=%v, want %q", name, err, c.want)
		}
		if strings.Contains(errString(err), providerSecret) {
			t.Errorf("%s: the error carries a key: %v", name, err)
		}
		if _, statErr := os.Stat(record); statErr == nil {
			t.Errorf("%s: the harness was started", name)
		}
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// A launcher that references another variable for the key supplies it from there; the key variable itself need not be set.
func TestCustomProviderKeyFromALauncherReference(t *testing.T) {
	root := t.TempDir()
	path, record := providerRecorder(t, root, false)
	t.Setenv("HOST_HELD_KEY", providerSecret)
	s := spec(t, t.TempDir())
	s.Agent.Model = "corp-llm/fast"
	s.Providers = []adapter.CustomProvider{corpProvider()}
	s.LauncherEnvRefs = map[string]string{"CORP_LLM_KEY": "HOST_HELD_KEY"}
	if _, err := runProviderTurn(t, &Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}, s); err != nil {
		t.Fatal(err)
	}
	config, raw := recordedConfig(t, record)
	if providerEntry(t, config, "corp-llm")["options"].(map[string]any)["apiKey"] != "{env:CORP_LLM_KEY}" || !strings.Contains(raw, "CORP_LLM_KEY="+providerSecret+"\n") {
		t.Fatalf("the referenced key did not arrive under the provider's variable:\n%s", raw)
	}
	// With neither set the turn is refused, naming the variable.
	t.Setenv("HOST_HELD_KEY", "")
	if _, err := (&Adapter{Command: path, RuntimeRoot: filepath.Join(root, "runtime")}).Start(context.Background(), s); err == nil || !strings.Contains(err.Error(), "CORP_LLM_KEY is not set") {
		t.Fatalf("a reference to an unset variable: %v", err)
	}
}

// A Docker turn forwards the key by name, in the launcher's forward list, and the value is only in the launcher's environment. Where the
// owner's launcher references another variable for the key, that variable's value is the key, forwarded under the provider's name.
func TestDockerTurnOnACustomProviderForwardsTheKeyByName(t *testing.T) {
	for name, c := range map[string]struct {
		setup func(t *testing.T, s *adapter.TurnSpec)
	}{
		"from the key variable": {func(t *testing.T, s *adapter.TurnSpec) { t.Setenv("CORP_LLM_KEY", providerSecret) }},
		"from a launcher reference": {func(t *testing.T, s *adapter.TurnSpec) {
			t.Setenv("CORP_LLM_KEY", "")
			t.Setenv("HOST_HELD_KEY", providerSecret)
			s.LauncherEnvRefs = map[string]string{"CORP_LLM_KEY": "HOST_HELD_KEY"}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			path, record := providerRecorder(t, root, true)
			s := dockerSpec(t, t.TempDir())
			s.Agent.Model = "corp-llm/fast"
			s.Providers = []adapter.CustomProvider{corpProvider()}
			c.setup(t, &s)
			if _, err := runProviderTurn(t, &Adapter{Command: path, Variant: "docker"}, s); err != nil {
				t.Fatal(err)
			}
			config, raw := recordedConfig(t, record)
			if providerEntry(t, config, "corp-llm")["options"].(map[string]any)["apiKey"] != "{env:CORP_LLM_KEY}" {
				t.Fatalf("provider entry: %+v", config["provider"])
			}
			var forward string
			for _, line := range strings.Split(raw, "\n") {
				if strings.HasPrefix(line, "HARNESS_DOCKER_FORWARD_ENV=") {
					forward = strings.TrimPrefix(line, "HARNESS_DOCKER_FORWARD_ENV=")
				}
			}
			found := 0
			for _, item := range strings.Split(forward, ",") {
				if item == "CORP_LLM_KEY" {
					found++
				}
			}
			if found != 1 {
				t.Fatalf("the key variable is forwarded %d times: %q", found, forward)
			}
			if !strings.Contains(raw, "CORP_LLM_KEY="+providerSecret+"\n") {
				t.Fatalf("the launcher does not carry the key under its name:\n%s", raw)
			}
			configAt := strings.Index(raw, "OPENCODE_CONFIG_CONTENT=")
			if strings.Contains(strings.SplitN(raw, "\n", 2)[0], providerSecret) || strings.Contains(raw[configAt:], providerSecret) {
				t.Fatalf("the key's value is in the arguments or the config:\n%s", raw)
			}
		})
	}
	// Not set anywhere: refused before the container starts.
	t.Setenv("CORP_LLM_KEY", "")
	root := t.TempDir()
	path, record := providerRecorder(t, root, true)
	s := dockerSpec(t, t.TempDir())
	s.Agent.Model = "corp-llm/fast"
	s.Providers = []adapter.CustomProvider{corpProvider()}
	if _, err := (&Adapter{Command: path, Variant: "docker"}).Start(context.Background(), s); err == nil || !strings.Contains(err.Error(), "CORP_LLM_KEY is not set") {
		t.Fatalf("an unset key in Docker: %v", err)
	}
	if _, err := os.Stat(record); err == nil {
		t.Fatal("the launcher was started for a turn that was refused")
	}
}

// A model with limits of its own uses them, while the provider-wide pair stays the default for the models without one: one endpoint can hold a
// large and a small model, and each has to compact below its own window. A model with neither keeps the fallback compaction point.
func TestProviderDocumentUsesEachModelsOwnLimits(t *testing.T) {
	providers := []adapter.CustomProvider{{ID: "mix", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1", ContextTokens: 200000, OutputTokens: 16000,
		Models: []adapter.CustomProviderModel{
			{ID: "small", Name: "Small", ContextTokens: 32000, OutputTokens: 2000},
			{ID: "plain", Name: "Plain"},
			{ID: "unknown", Name: "Unknown", ContextTokens: 0},
		}}}
	// A model that shares the provider-wide pair says so by carrying no own pair; the provider-wide 200k applies to "plain".
	providers[0].Models[2] = adapter.CustomProviderModel{ID: "big", Name: "Big", ContextTokens: 1000000, OutputTokens: 64000}
	doc, _, err := ProviderDocument(providers)
	if err != nil {
		t.Fatal(err)
	}
	// The shared buffer follows the smallest declared window: the small model's 32k means a 6,400 buffer.
	if got := opencodeReservedTokens(providers); got != 6400 {
		t.Fatalf("shared reserved buffer = %d, want 6400", got)
	}
	models := doc["mix"].(map[string]any)["models"].(map[string]any)
	for _, tc := range []struct {
		id          string
		window, out int64
	}{{"small", 25600, 2000}, {"plain", 160000, 16000}, {"big", 730000, 64000}} {
		limit := models[tc.id].(map[string]any)["limit"].(map[string]any)
		if limit["context"] != tc.window || limit["input"] != tc.window || limit["output"] != tc.out {
			t.Errorf("%s limit = %+v, want context and input %d and output %d", tc.id, limit, tc.window, tc.out)
		}
	}
}

// A model the config declares no window for keeps today's fallback: the compaction point plus the turn's shared buffer, never a smaller invented
// one. This is the case the Providers page and `aimebu doctor` warn about.
func TestProviderDocumentFallsBackForAModelWithoutAWindow(t *testing.T) {
	providers := []adapter.CustomProvider{{ID: "plain", NPM: adapter.CustomProviderNPM, BaseURL: "http://127.0.0.1:8080/v1",
		Models: []adapter.CustomProviderModel{{ID: "x", Name: "X"}}}}
	doc, _, err := ProviderDocument(providers)
	if err != nil {
		t.Fatal(err)
	}
	limit := doc["plain"].(map[string]any)["models"].(map[string]any)["x"].(map[string]any)["limit"].(map[string]any)
	if got, want := limit["context"], adapter.OpencodeCompactionInputLimit(); got != want {
		t.Fatalf("fallback context = %v, want %v", got, want)
	}
	if got := limit["output"]; got != int64(opencodeDefaultOutputTokens) {
		t.Fatalf("fallback output = %v", got)
	}
}
