package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/agentlog"
	"github.com/hrubymar10/aimebu/v2/internal/protocol"
)

func writeMachineKey(t *testing.T, root, relative string, mode os.FileMode, credential hostMachineCredential) string {
	t.Helper()
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(credential)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckMachineCredential(t *testing.T) {
	credential := hostMachineCredential{MachineID: "mch_1", Key: "key", ServerURL: "https://s.example"}
	t.Run("not paired warns", func(t *testing.T) {
		got, check := checkMachineCredential(t.TempDir())
		if got != nil || check.Status != statusWarn || check.Hint == "" {
			t.Fatalf("%v %+v", got, check)
		}
	})
	t.Run("paired", func(t *testing.T) {
		root := t.TempDir()
		writeMachineKey(t, root, "supervisor/machine.key", 0o600, credential)
		got, check := checkMachineCredential(root)
		if got == nil || got.MachineID != "mch_1" || check.Status != statusOK || strings.Contains(check.Description, "key\"") {
			t.Fatalf("%v %+v", got, check)
		}
	})
	t.Run("host key on the server's machine", func(t *testing.T) {
		root := t.TempDir()
		writeMachineKey(t, root, "server/host-machine.key", 0o600, hostMachineCredential{MachineID: "mch_host", Key: "k"})
		if got, check := checkMachineCredential(root); got == nil || check.Status != statusOK {
			t.Fatalf("%v %+v", got, check)
		}
	})
	t.Run("loose mode fails", func(t *testing.T) {
		root := t.TempDir()
		writeMachineKey(t, root, "supervisor/machine.key", 0o644, credential)
		got, check := checkMachineCredential(root)
		if got != nil || check.Status != statusFail || !strings.Contains(check.Hint, "chmod 600") {
			t.Fatalf("%v %+v", got, check)
		}
	})
	t.Run("garbage fails", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "supervisor", "machine.key")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{nope"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, check := checkMachineCredential(root); check.Status != statusFail {
			t.Fatalf("%+v", check)
		}
	})
}

func TestCheckSupervisorJournal(t *testing.T) {
	t.Run("none yet", func(t *testing.T) {
		if check := checkSupervisorJournal(filepath.Join(t.TempDir(), "journal.sqlite")); check.Status != statusOK {
			t.Fatalf("%+v", check)
		}
	})
	t.Run("healthy, in use by a running supervisor", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "journal.sqlite")
		createFixtureDatabase(t, path)
		lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(lock, 4242)
		check := checkSupervisorJournal(path)
		if check.Status != statusOK || !strings.Contains(check.Description, "in use by supervisor pid 4242") || !strings.Contains(check.Description, "quick_check ok") {
			t.Fatalf("%+v", check)
		}
	})
	t.Run("a free lock file is not in use", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.sqlite")
		createFixtureDatabase(t, path)
		if err := os.WriteFile(path+".lock", []byte("99\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if check := checkSupervisorJournal(path); strings.Contains(check.Description, "in use") {
			t.Fatalf("%+v", check)
		}
	})
	t.Run("corrupt fails", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "journal.sqlite")
		if err := os.WriteFile(path, []byte(strings.Repeat("junk", 500)), 0o600); err != nil {
			t.Fatal(err)
		}
		if check := checkSupervisorJournal(path); check.Status != statusFail || check.Hint == "" {
			t.Fatalf("%+v", check)
		}
	})
}

func TestCheckAgentToolsConfig(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent-tools")
	if check := checkAgentToolsConfig(dir); check.Status != statusOK {
		t.Fatalf("no folder: %+v", check)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if check := checkAgentToolsConfig(dir); check.Status != statusOK {
		t.Fatalf("empty folder: %+v", check)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if check := checkAgentToolsConfig(dir); check.Status != statusWarn || !strings.Contains(check.Description, "1 old agent config(s)") || check.Hint == "" {
		t.Fatalf("a left-over config holds a key: %+v", check)
	}
}

func TestCheckAgentLogs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "agent-logs")
	if check := checkAgentLogs(dir); check.Status != statusOK {
		t.Fatalf("none yet: %+v", check)
	}
	if err := os.MkdirAll(filepath.Join(dir, "agent-one"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "agent-one", agentlog.FileName), make([]byte, 2048), 0o600); err != nil {
		t.Fatal(err)
	}
	if check := checkAgentLogs(dir); check.Status != statusOK || !strings.Contains(check.Description, "2.0 KiB across 1 agent(s)") {
		t.Fatalf("small: %+v", check)
	}
}

func TestCheckHarnessExecutables(t *testing.T) {
	if check := checkHarnessExecutables(nil); check.Status != statusWarn || check.Hint == "" {
		t.Fatalf("none: %+v", check)
	}
	// A Docker launcher alone is not a native harness.
	if check := checkHarnessExecutables([]protocol.HarnessCandidate{{Family: "claude", Command: "/bin/claude-docker", Containerized: true}}); check.Status != statusWarn {
		t.Fatalf("docker only: %+v", check)
	}
	check := checkHarnessExecutables([]protocol.HarnessCandidate{
		{Family: "codex", Command: "/bin/codex", Version: "codex 1.2"},
		{Family: "claude", Command: "/bin/claude"},
	})
	if check.Status != statusOK || check.Description != "claude /bin/claude; codex /bin/codex (codex 1.2)" {
		t.Fatalf("%+v", check)
	}
}

func TestCheckHarnessAnswerToolVersions(t *testing.T) {
	checks := checkHarnessAnswerTools([]protocol.HarnessCandidate{
		{Family: "pi", Version: "1.6.0", Command: "/bin/pi"},
		{Family: "opencode", Version: "1.19.5", Command: "/bin/opencode"},
		{Family: "pi", Version: "1.6.1", Command: "/bin/pi-new"},
		{Family: "opencode", Version: "1.19.6", Command: "/bin/opencode-new"},
	})
	if len(checks) != 2 || !strings.Contains(checks[0].Description, "update pi to 1.6.1") ||
		!strings.Contains(checks[1].Description, "update opencode to 1.19.6") {
		t.Fatalf("version checks=%+v", checks)
	}
}

func TestCheckDockerLauncherFeatures(t *testing.T) {
	original := doctorDockerFeatures
	t.Cleanup(func() { doctorDockerFeatures = original })
	candidates := []protocol.HarnessCandidate{
		{Family: "opencode", Command: "/bin/opencode-docker", Containerized: true},
		{Family: "vibe", Command: "/bin/vibe-docker", Containerized: true},
		{Family: "opencode", Command: "/bin/broken-opencode-docker", Containerized: true},
		{Family: "claude", Command: "/bin/claude-docker", Containerized: true}, // hands the agent key over by name: needs forward_env
		{Family: "pi", Command: "/bin/pi-docker", Containerized: true},         // needs forward_env since pi docker turns carry the toolbox
		{Family: "codex", Command: "/bin/codex"},                               // native: never run
	}
	var probed []string
	var dirs []string
	doctorDockerFeatures = func(_ context.Context, command string, _ []string, dir string, _ []string) (map[string]bool, error) {
		probed = append(probed, filepath.Base(command))
		dirs = append(dirs, dir)
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Errorf("the probe must start in an empty folder that exists: %v %v", entries, err)
		}
		switch filepath.Base(command) {
		case "opencode-docker", "pi-docker":
			return map[string]bool{adapter.FeatureForwardEnv: true}, nil
		case "vibe-docker":
			return map[string]bool{}, nil // a version string only: too old
		}
		return nil, fmt.Errorf("probe failed")
	}
	byName := map[string]doctorCheck{}
	for _, check := range checkDockerLauncherFeatures(context.Background(), candidates) {
		byName[check.Name] = check
	}
	if strings.Join(probed, ",") != "opencode-docker,vibe-docker,broken-opencode-docker,claude-docker,pi-docker" {
		t.Fatalf("probed %v: only Docker launchers of tools that need a feature may be run", probed)
	}
	if len(byName) != 5 {
		t.Fatalf("want five launcher checks, got %+v", byName)
	}
	if c := byName["launcher opencode-docker"]; c.Status != statusOK || c.Description != "forward_env" {
		t.Fatalf("opencode: %+v", c)
	}
	if c := byName["launcher vibe-docker"]; c.Status != statusWarn || !strings.Contains(c.Description, "too old") || !strings.Contains(c.Hint, "Update harness-docker") {
		t.Fatalf("vibe: %+v", c)
	}
	if c := byName["launcher broken-opencode-docker"]; c.Status != statusWarn || !strings.Contains(c.Description, "probe failed") {
		t.Fatalf("broken: %+v", c)
	}
	if c := byName["launcher pi-docker"]; c.Status != statusOK || c.Description != "forward_env" {
		t.Fatalf("pi: %+v", c)
	}
	if dirs[0] == "" || dirs[0] != dirs[1] {
		t.Fatalf("one empty folder serves the probes: %v", dirs)
	}
	if _, err := os.Stat(dirs[0]); !os.IsNotExist(err) {
		t.Fatalf("the probe folder was not removed: %v", err)
	}
}

func TestCheckDockerForLaunchers(t *testing.T) {
	original := dockerReachable
	t.Cleanup(func() { dockerReachable = original })
	launcher := []protocol.HarnessCandidate{{Family: "claude", Command: "/bin/claude-docker", Containerized: true}}
	dockerReachable = func() bool { return true }
	if got := checkDockerForLaunchers(nil); got[0].Status != statusOK {
		t.Fatalf("%+v", got)
	}
	dockerReachable = func() bool { return false }
	if got := checkDockerForLaunchers(nil); got[0].Status != statusOK {
		t.Fatalf("no launcher, no docker must be ok: %+v", got)
	}
	if got := checkDockerForLaunchers(launcher); got[0].Status != statusWarn || got[0].Hint == "" {
		t.Fatalf("launcher without docker: %+v", got)
	}
}

func TestCheckPairedServer(t *testing.T) {
	credential := hostMachineCredential{MachineID: "mch 1", Key: "secret-key"}
	serve := func(status int, body string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.EscapedPath() != "/api/machines/mch%201/pair-status" || r.Header.Get("Authorization") != "Bearer secret-key" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}))
	}
	for _, tt := range []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"approved", 200, `{"approved":true,"name":"x"}`, statusOK},
		{"awaiting approval", 200, `{"approved":false}`, statusWarn},
		{"rejected key", 401, `{}`, statusFail},
		{"unreadable answer", 200, `not json`, statusWarn},
		{"server error", 503, ``, statusWarn},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := serve(tt.status, tt.body)
			defer server.Close()
			check := checkPairedServer(context.Background(), server.URL, credential)
			if check.Status != tt.want {
				t.Fatalf("%+v", check)
			}
			if strings.Contains(check.Description, "secret-key") || strings.Contains(check.Hint, "secret-key") {
				t.Fatalf("the machine key leaked into the report: %+v", check)
			}
		})
	}
	t.Run("unreachable", func(t *testing.T) {
		server := serve(200, `{}`)
		url := server.URL
		server.Close()
		if check := checkPairedServer(context.Background(), url, credential); check.Status != statusFail || check.Hint == "" {
			t.Fatalf("%+v", check)
		}
	})
}

func TestDoctorMachineMode(t *testing.T) {
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"approved":true}`)
	}))
	defer server.Close()
	writeMachineKey(t, root, "supervisor/machine.key", 0o600, hostMachineCredential{MachineID: "mch_1", Key: "k", ServerURL: server.URL})
	t.Setenv("AIMEBU_CONFIG_DIR", root)
	t.Setenv("AIMEBU_PORT", strconv.Itoa(testServerPort(t, server.URL)))
	t.Setenv("AIMEBU_URL", "")
	originalDetect, originalDocker := doctorDetectHarnesses, dockerReachable
	t.Cleanup(func() { doctorDetectHarnesses, dockerReachable = originalDetect, originalDocker })
	doctorDetectHarnesses = func(context.Context) []protocol.HarnessCandidate {
		return []protocol.HarnessCandidate{{Family: "claude", Command: "/bin/claude", Version: "1.0"}}
	}
	dockerReachable = func() bool { return false }
	before := treeDigest(t, root)
	var stdout, stderr bytes.Buffer
	code := doctorCommand(context.Background(), []string{"--machine", "--json"}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	var decoded doctorResult
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, check := range decoded.Checks {
		names[check.Name] = true
		if check.Scope != scopeMachine {
			t.Errorf("%s scope %q, want machine", check.Name, check.Scope)
		}
	}
	for _, want := range []string{"config dir", "machine credential", "supervisor journal", "agent tools config", "agent logs", "harnesses", "docker", "paired server"} {
		if !names[want] {
			t.Errorf("machine mode is missing %q: %v", want, names)
		}
	}
	for _, server := range []string{"sqlite database", "server", "tls", "disk space", "machines"} {
		if names[server] {
			t.Errorf("machine mode ran the server check %q", server)
		}
	}
	if after := treeDigest(t, root); after != before {
		t.Fatalf("machine mode changed the config root\nbefore:\n%s\nafter:\n%s", before, after)
	}
}

// A custom provider's key variable is read from this machine's own OpenCode config, never from aimebu's storage: doctor is run where the turns
// run, so the file beside it is the truth. The paired server supplies the enabled OpenCode launchers' environment references, which are applied
// as a turn does. Only whether the variable is set is reported, never a value.
func TestCheckProviderKeys(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	folder := filepath.Join(dir, "opencode")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	config := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(folder, "opencode.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	config(`{"provider":{
		"corp-llm":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:DOCTOR_CORP_KEY}"}},
		"lab-llm":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"http://192.168.1.4:8080/v1","apiKey":"{env:DOCTOR_LAB_KEY}"}},
		"inline-llm":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://x.example.com/v1","apiKey":"sk-value-must-not-be-printed"}}}}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pair-status") || r.Header.Get("Authorization") != "Bearer secret-key" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, `{"approved":true,"launchers":[{"id":"mln_1","label":"OpenCode","env_refs":{}}]}`)
	}))
	defer server.Close()
	credential := hostMachineCredential{MachineID: "mch1", Key: "secret-key"}
	check := func() []doctorCheck { return checkProviderKeys(context.Background(), server.URL, credential) }
	t.Setenv("DOCTOR_CORP_KEY", "sk-value-must-not-be-printed")
	t.Setenv("DOCTOR_LAB_KEY", "")
	checks := check()
	if len(checks) != 1 || checks[0].Status != statusWarn || !strings.Contains(checks[0].Description, "DOCTOR_LAB_KEY (provider lab-llm)") ||
		strings.Contains(checks[0].Description, "DOCTOR_CORP_KEY") || checks[0].Hint == "" {
		t.Fatalf("a missing key: %+v", checks)
	}
	t.Setenv("DOCTOR_LAB_KEY", "value")
	checks = check()
	if len(checks) != 1 || checks[0].Status != statusOK || !strings.Contains(checks[0].Description, "2 key variable") {
		t.Fatalf("all set: %+v", checks)
	}
	for _, check := range checks {
		if strings.Contains(check.Description+check.Hint, "must-not-be-printed") {
			t.Fatalf("a value leaked into the report: %+v", check)
		}
	}
	// A protected name is never judged by the environment: it is reported as unusable, and only names are ever printed.
	config(`{"provider":{"open-llm":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"http://127.0.0.1:8080/v1","apiKey":"{env:PATH}"}}}}`)
	if checks := check(); len(checks) != 1 || checks[0].Status != statusWarn || !strings.Contains(checks[0].Description, "open-llm") {
		t.Fatalf("a protected name: %+v", checks)
	}
	// Nothing to say: a config without custom providers, and a machine with no config at all.
	config(`{"provider":{"openai":{"models":{}}}}`)
	if checks := check(); len(checks) != 0 {
		t.Fatalf("no custom provider: %+v", checks)
	}
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if checks := check(); len(checks) != 0 {
		t.Fatalf("no config: %+v", checks)
	}
}

// runMachineProviderKeyCheck runs `aimebu doctor --machine --json` against a temporary config root and fake paired server, and returns the
// custom provider keys check.
func runMachineProviderKeyCheck(t *testing.T, configJSON string, env map[string]string, pairStatus string) doctorCheck {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	folder := filepath.Join(dir, "opencode")
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "opencode.json"), []byte(configJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, value := range env {
		t.Setenv(name, value)
	}
	root := t.TempDir()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/pair-status") || r.Header.Get("Authorization") != "Bearer key" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		fmt.Fprint(w, pairStatus)
	}))
	defer server.Close()
	writeMachineKey(t, root, "supervisor/machine.key", 0o600, hostMachineCredential{MachineID: "mch_1", Key: "key", ServerURL: server.URL})
	t.Setenv("AIMEBU_CONFIG_DIR", root)
	t.Setenv("AIMEBU_PORT", strconv.Itoa(testServerPort(t, server.URL)))
	t.Setenv("AIMEBU_URL", "")
	originalDetect, originalDocker := doctorDetectHarnesses, dockerReachable
	t.Cleanup(func() { doctorDetectHarnesses, dockerReachable = originalDetect, originalDocker })
	doctorDetectHarnesses = func(context.Context) []protocol.HarnessCandidate { return nil }
	dockerReachable = func() bool { return false }
	var stdout, stderr bytes.Buffer
	doctorCommand(context.Background(), []string{"--machine", "--json"}, &stdout, &stderr)
	var decoded doctorResult
	if err := json.Unmarshal(stdout.Bytes(), &decoded); err != nil {
		t.Fatalf("doctor output: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	for _, check := range decoded.Checks {
		if check.Name == "custom provider keys" {
			return check
		}
	}
	t.Fatalf("custom provider keys check missing:\n%s%s", stdout.String(), stderr.String())
	return doctorCheck{}
}

// A key set only through the launcher's mapped variable is set, because a turn resolves it through the launcher's environment references.
func TestCheckProviderKeysMappedVariableOnly(t *testing.T) {
	check := runMachineProviderKeyCheck(t,
		`{"provider":{"mapped-llm":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:DOCTOR_MAPPED_KEY}"}}}}`,
		map[string]string{"DOCTOR_MAPPED_KEY": "", "DOCTOR_MAPPED_SOURCE": "value"},
		`{"approved":true,"launchers":[{"id":"mln_1","label":"OpenCode","env_refs":{"DOCTOR_MAPPED_KEY":"DOCTOR_MAPPED_SOURCE"}}]}`)
	if check.Status != statusOK || !strings.Contains(check.Description, "1 key variable") {
		t.Fatalf("a key set through the launcher's reference: %+v", check)
	}
}

// A key set only under its direct name is not set when the launcher maps that name to another variable that is empty: the reference wins, as
// it does when a turn starts.
func TestCheckProviderKeysDirectVariableOnlyWhenLauncherMapsIt(t *testing.T) {
	check := runMachineProviderKeyCheck(t,
		`{"provider":{"mapped-llm":{"npm":"@ai-sdk/openai-compatible","options":{"baseURL":"https://llm.example.com/v1","apiKey":"{env:DOCTOR_MAPPED_KEY}"}}}}`,
		map[string]string{"DOCTOR_MAPPED_KEY": "value", "DOCTOR_MAPPED_SOURCE": ""},
		`{"approved":true,"launchers":[{"id":"mln_1","label":"OpenCode","env_refs":{"DOCTOR_MAPPED_KEY":"DOCTOR_MAPPED_SOURCE"}}]}`)
	if check.Status != statusWarn || !strings.Contains(check.Description, "DOCTOR_MAPPED_KEY (provider mapped-llm)") || strings.Contains(check.Description, "value") {
		t.Fatalf("a direct key overridden by the launcher's reference: %+v", check)
	}
}
