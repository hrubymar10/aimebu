package server

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
)

const testOwnerPassword = "correct horse battery staple"

// writeConfigFile puts a config.toml into the test's own config dir and
// points AIMEBU_CONFIG_DIR at it, so a test never touches a real one.
func writeConfigFile(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSettingsConfigGetShowsSourcesAndMasksSecrets(t *testing.T) {
	writeConfigFile(t, "[server]\nport = 9998\n[update]\nremote = \"origin\"\n")
	f := newFixture(t)
	resp := f.request(http.MethodGet, "/api/settings/config", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	var view struct {
		FilePath string `json:"file_path"`
		FileSet  bool   `json:"file_set"`
		Tables   []struct {
			Table    string `json:"table"`
			Settings []struct {
				Key    string `json:"key"`
				Value  string `json:"value"`
				Source string `json:"source"`
				Secret bool   `json:"secret"`
			} `json:"settings"`
		} `json:"tables"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	if !view.FileSet || !strings.HasSuffix(view.FilePath, "config.toml") {
		t.Fatalf("file_path %q file_set=%v", view.FilePath, view.FileSet)
	}
	type found struct {
		value  string
		source string
	}
	byKey := map[string]found{}
	for _, table := range view.Tables {
		for _, setting := range table.Settings {
			byKey[setting.Key] = found{setting.Value, setting.Source}
			if setting.Secret && strings.Contains(setting.Value, "example") {
				t.Fatalf("secret %s is not masked: %q", setting.Key, setting.Value)
			}
		}
	}
	if got := byKey["server.port"]; got.value != "9998" || got.source != "file" {
		t.Fatalf("server.port: %q from %s", got.value, got.source)
	}
	if got := byKey["update.remote"]; got.source != "file" {
		t.Fatalf("update.remote: %q from %s", got.value, got.source)
	}
	if got := byKey["server.bind"]; got.value != "" || got.source != "default" {
		t.Fatalf("server.bind: %q from %s", got.value, got.source)
	}
}

func TestSettingsConfigGetMasksAnEnvSecret(t *testing.T) {
	writeConfigFile(t, "")
	t.Setenv("AIMEBU_SENTRY_DSN", "https://secret@example.ingest.sentry.io/42")
	f := newFixture(t)
	resp := f.request(http.MethodGet, "/api/settings/config", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	var view struct {
		Tables []struct {
			Settings []struct {
				Key    string `json:"key"`
				Value  string `json:"value"`
				Source string `json:"source"`
			} `json:"settings"`
		} `json:"tables"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	for _, table := range view.Tables {
		for _, setting := range table.Settings {
			if setting.Key == "telemetry.sentry_dsn" {
				if setting.Source != "env" || strings.Contains(setting.Value, "secret") || !strings.Contains(setting.Value, "*") {
					t.Fatalf("sentry_dsn: source %s value %q", setting.Source, setting.Value)
				}
				return
			}
		}
	}
	t.Fatal("telemetry.sentry_dsn missing from the view")
}

func TestSettingsConfigPutValidatesBeforeSaving(t *testing.T) {
	dir := writeConfigFile(t, "[server]\nport = 9998\n")
	f := newFixture(t)
	before, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	// An unknown key.
	resp := f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"server.nope": "1"}}, true)
	if resp.StatusCode != 400 {
		t.Fatalf("unknown key: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// A bad value.
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"server.port": "notaport"}}, true)
	if resp.StatusCode != 400 {
		t.Fatalf("bad value: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// An environment-overridden key.
	t.Setenv("AIMEBU_BIND", "127.0.0.2")
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"server.bind": "127.0.0.3"}}, true)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 || !strings.Contains(string(body), "AIMEBU_BIND") {
		t.Fatalf("env-overridden key: %d: %s", resp.StatusCode, body)
	}
	after, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("a refused PUT changed the file")
	}
}

// A number spelling Go's parse accepts but the TOML file cannot hold (a
// non-finite float, a hexadecimal mantissa, a leading zero in an integer)
// is refused at the PUT boundary with 400 and changes nothing: writing it
// would leave a file the next start refuses.
func TestSettingsConfigPutRefusesNumbersTheFileCannotParse(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"telemetry.sentry_traces_sample_rate", "NaN"},
		{"telemetry.sentry_traces_sample_rate", "0x1p-2"},
		{"supervisor.warm_min_free_percent", "Infinity"},
		{"supervisor.stuck_minutes", "080"},
		{"server.port", "08080"},
	} {
		func() {
			dir := writeConfigFile(t, "[server]\nport = 9998\n")
			f := newFixture(t)
			before, err := os.ReadFile(filepath.Join(dir, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			resp := f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{tc.key: tc.value}}, true)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Fatalf("PUT %s = %q: %d: %s", tc.key, tc.value, resp.StatusCode, body)
			}
			after, err := os.ReadFile(filepath.Join(dir, "config.toml"))
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				t.Fatalf("PUT %s = %q changed the file", tc.key, tc.value)
			}
		}()
	}
}

// A config.toml that does not parse must not take the page down or invite a
// wiping save: the GET still answers 200 with the last values the server
// could read and a sanitized load_error, and the PUT is refused at the
// entry — a save built on the file's own values, of which a broken file
// yields none, would write a file holding only the PUT's rows.
func TestSettingsConfigGetAndPutSurviveAFileThatDoesNotParse(t *testing.T) {
	dir := writeConfigFile(t, "[server]\nport = 9998\n")
	f := newFixture(t)
	resp := f.request(http.MethodGet, "/api/settings/config", nil, true)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("the first GET: %d", resp.StatusCode)
	}
	// Break the file with contents a sanitized error must not quote back.
	broken := []byte("[server]\nport = 9998\nhunter2-secret-marker = [[[\n")
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), broken, 0o600); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodGet, "/api/settings/config", nil, true)
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("a broken file is still a 200: %d", resp.StatusCode)
	}
	var view struct {
		LoadError string `json:"load_error"`
		Tables    []struct {
			Settings []struct {
				Key    string `json:"key"`
				Value  string `json:"value"`
				Source string `json:"source"`
			} `json:"settings"`
		} `json:"tables"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		t.Fatal(err)
	}
	if view.LoadError == "" {
		t.Fatal("the GET does not carry load_error for a broken file")
	}
	if strings.Contains(view.LoadError, "hunter2-secret-marker") {
		t.Fatalf("load_error quotes the file's contents: %s", view.LoadError)
	}
	var port *struct {
		Value  string `json:"value"`
		Source string `json:"source"`
	}
	for _, table := range view.Tables {
		for _, setting := range table.Settings {
			if setting.Key == "server.port" {
				s := struct {
					Value  string `json:"value"`
					Source string `json:"source"`
				}{setting.Value, setting.Source}
				port = &s
			}
		}
	}
	if port == nil || port.Value != "9998" || port.Source != "file" {
		t.Fatalf("the last good rows are gone: %+v", port)
	}
	// The PUT is refused at the entry and changes nothing.
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"supervisor.stuck_minutes": "45"}}, true)
	putBody, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("a PUT while the file does not parse: %d: %s", resp.StatusCode, putBody)
	}
	after, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(broken) {
		t.Fatalf("the refused PUT changed the broken file: %q", after)
	}
	// Fixing the file unblocks the save.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[server]\nport = 9998\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"supervisor.stuck_minutes": "45"}}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("a PUT after the file is fixed: %d", resp.StatusCode)
	}
}

// A bool row shows the effective boolean spelled true/false, whatever the
// raw source holds: an environment spelling the rule accepts (ne0's
// "false"/"2"/empty enable, eq1's "1" enables) and the file's "1"/"0" are
// canonicalized in value and file_value, so the checkbox shows the truth.
func TestSettingsConfigGetCanonicalizesBoolValues(t *testing.T) {
	t.Cleanup(func() { _ = appconfig.Load() })
	// The file sets two bools the environment then overrides with spellings
	// the rules read the other way: the view must show the file's own TOML
	// bool in `file_value` and the environment's effective bool in `value`.
	writeConfigFile(t, "[server]\nport = 9998\nusages = false\ndebug_pprof = true\n")
	// ne0 with the raw env spelling "false": the setting is ENABLED, and the
	// view must say so with "true", not echo "false".
	t.Setenv("AIMEBU_USAGES", "false")
	f := newFixture(t)
	resp := f.request(http.MethodGet, "/api/settings/config", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	var view struct {
		Tables []struct {
			Settings []struct {
				Key       string  `json:"key"`
				Kind      string  `json:"kind"`
				Value     string  `json:"value"`
				Source    string  `json:"source"`
				FileValue *string `json:"file_value"`
			} `json:"settings"`
		} `json:"tables"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	row := map[string]*struct {
		Key       string  `json:"key"`
		Kind      string  `json:"kind"`
		Value     string  `json:"value"`
		Source    string  `json:"source"`
		FileValue *string `json:"file_value"`
	}{}
	for _, table := range view.Tables {
		for i, setting := range table.Settings {
			s := &table.Settings[i]
			row[setting.Key] = s
		}
	}
	if got := row["server.usages"]; got == nil || got.Value != "true" || got.Source != "env" {
		t.Fatalf("ne0 with env false: %+v, want value true from env", got)
	}
	if fv := row["server.usages"].FileValue; fv == nil {
		t.Fatalf("ne0 with env false: file_value missing, want the file's own false")
	} else if *fv != "false" {
		t.Fatalf("ne0 with env false: file_value %q, want the file's own false", *fv)
	}
	if got := row["server.port"]; got == nil || got.Value != "9998" {
		t.Fatalf("server.port untouched: %+v", got)
	}
	// eq1 with the raw env spelling "0": the setting is DISABLED, while the
	// file's own true stays visible in file_value.
	t.Setenv("AIMEBU_DEBUG_PPROF", "0")
	resp = f.request(http.MethodGet, "/api/settings/config", nil, false)
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("second GET: %d", resp.StatusCode)
	}
	view = struct {
		Tables []struct {
			Settings []struct {
				Key       string  `json:"key"`
				Kind      string  `json:"kind"`
				Value     string  `json:"value"`
				Source    string  `json:"source"`
				FileValue *string `json:"file_value"`
			} `json:"settings"`
		} `json:"tables"`
	}{}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	row = map[string]*struct {
		Key       string  `json:"key"`
		Kind      string  `json:"kind"`
		Value     string  `json:"value"`
		Source    string  `json:"source"`
		FileValue *string `json:"file_value"`
	}{}
	for _, table := range view.Tables {
		for i, setting := range table.Settings {
			s := &table.Settings[i]
			row[setting.Key] = s
		}
	}
	if got := row["server.debug_pprof"]; got == nil || got.Value != "false" || got.Source != "env" {
		t.Fatalf("eq1 with env 0: %+v, want value false from env", got)
	}
	if fv := row["server.debug_pprof"].FileValue; fv == nil {
		t.Fatalf("eq1 with env 0: file_value missing, want the file's own true")
	} else if *fv != "true" {
		t.Fatalf("eq1 with env 0: file_value %q, want the file's own true", *fv)
	}
	if got := row["server.embedded_supervisor"]; got == nil || got.Value != "true" {
		t.Fatalf("the default-on bool: %+v, want true", got)
	}
}

func TestSettingsConfigPutNeedsTheOwnerPasswordForSensitiveKeys(t *testing.T) {
	dir := writeConfigFile(t, "")
	f := newFixture(t)
	// The docs list the [tls] keys as security-sensitive: a save to each is refused without the password, like server.debug_pprof.
	for _, key := range []string{"tls.cert", "tls.key", "tls.port"} {
		resp := f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{key: "1"}}, true)
		if resp.StatusCode != 403 {
			t.Fatalf("%s without password: %d (%s)", key, resp.StatusCode, readAll(t, resp))
		}
		resp.Body.Close()
	}
	// Without a password.
	resp := f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"server.debug_pprof": "true"}}, true)
	if resp.StatusCode != 403 {
		t.Fatalf("sensitive key without password: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// With a wrong password.
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"server.debug_pprof": "true"}, "password": "wrong"}, true)
	if resp.StatusCode != 403 {
		t.Fatalf("sensitive key with a wrong password: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// A non-sensitive key needs no password.
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"update.remote": "upstream"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("non-sensitive key: %d: %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	// With the right password, and the answer marks the restart and the access risk.
	resp = f.request(http.MethodPut, "/api/settings/config", map[string]any{
		"values":   map[string]string{"server.debug_pprof": "true", "server.port": "9998"},
		"password": testOwnerPassword,
	}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("sensitive key with the password: %d: %s", resp.StatusCode, readAll(t, resp))
	}
	var answer struct {
		Saved         []string `json:"saved"`
		Restart       []string `json:"restart"`
		AccessWarning string   `json:"access_warning"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if len(answer.Restart) != 2 || answer.AccessWarning == "" {
		t.Fatalf("restart %v access_warning %q", answer.Restart, answer.AccessWarning)
	}
	info, err := os.Stat(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode %o, want 0600", info.Mode().Perm())
	}
	body, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[server]", "debug_pprof = true", "port = 9998", "hand-written comments are lost"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("file misses %q:\n%s", want, body)
		}
	}
	// The resolver answers the new values at once.
	if got := appconfig.Lookup("AIMEBU_PORT"); got != "9998" {
		t.Fatalf("after PUT the resolver answers %q", got)
	}
	if !appconfig.Bool("AIMEBU_DEBUG_PPROF") {
		t.Fatal("after PUT debug_pprof is still off")
	}
}

// Saving one setting must not rewrite a bool the file already holds through
// the environment's spelling: the file's own value survives the save, and the
// resolved effective value keeps coming from the environment.
func TestSettingsConfigPutKeepsFileBoolsUnderAnEnvOverride(t *testing.T) {
	dir := writeConfigFile(t, "[server]\nusages = false\n[debug]\nbase_drift_min = 7\n")
	t.Setenv("AIMEBU_USAGES", "false")
	t.Cleanup(func() { _ = appconfig.Load() })
	if err := appconfig.Load(); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	resp := f.request(http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"update.remote": "upstream"}}, true)
	if resp.StatusCode != 200 {
		t.Fatalf("PUT: %d: %s", resp.StatusCode, readAll(t, resp))
	}
	resp.Body.Close()
	body, err := os.ReadFile(filepath.Join(dir, "config.toml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"usages = false", "base_drift_min = 7", "remote = \"upstream\""} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("the saved file misses %q:\n%s", want, body)
		}
	}
	if !appconfig.Bool("AIMEBU_USAGES") {
		t.Fatal("the env override still decides usages at runtime")
	}
}

func TestSettingsConfigPutIsOwnerOnly(t *testing.T) {
	writeConfigFile(t, "")
	f := newFixture(t)
	cookie, csrf := registerSecondUser(t, f, "cfgoperator")
	// Find the second user's id to appoint them an admin.
	resp := f.request(http.MethodGet, "/api/users", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("list users: %d", resp.StatusCode)
	}
	var users struct {
		Users []struct {
			ID    string `json:"id"`
			Login string `json:"login"`
		} `json:"users"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&users); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	id := ""
	for _, user := range users.Users {
		if user.Login == "cfgoperator" {
			id = user.ID
		}
	}
	if id == "" {
		t.Fatal("the second user is missing from the list")
	}
	resp = f.request(http.MethodPut, "/api/users/"+id+"/admin", map[string]bool{"admin": true}, true)
	if resp.StatusCode != 204 {
		t.Fatalf("appoint the admin: %d", resp.StatusCode)
	}
	resp.Body.Close()
	// An admin reads it.
	req := f.requestAs(t, cookie, csrf, http.MethodGet, "/api/settings/config", nil)
	if req.StatusCode != 200 {
		t.Fatalf("admin GET: %d", req.StatusCode)
	}
	req.Body.Close()
	// An admin cannot save.
	req = f.requestAs(t, cookie, csrf, http.MethodPut, "/api/settings/config", map[string]any{"values": map[string]string{"update.remote": "upstream"}})
	if req.StatusCode != 403 {
		t.Fatalf("admin PUT: %d", req.StatusCode)
	}
	req.Body.Close()
}

// TestSettingsConfigRefusesAnAgentKey proves an agent token reaches neither
// route: the routes take a person's session, and no cookie means 401 before
// anything else runs.
func TestSettingsConfigRefusesAnAgentKey(t *testing.T) {
	writeConfigFile(t, "")
	f := newFixture(t)
	f.seed()
	_, agentKey := f.createToolAgentNamed(t, "role_worker_default", "cfgagent")
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		req, err := http.NewRequest(method, f.http.URL+"/api/settings/config", strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+agentKey)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s with an agent token answered %d, want 401", method, resp.StatusCode)
		}
	}
}

func readAll(t *testing.T, resp *http.Response) string {
	t.Helper()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestSettingsConfigGetShowsAnIgnoredFileValue(t *testing.T) {
	// The GET reloads the process-wide config state from this test's file; reload it from the restored config dir once the test is over, so a later
	// test does not read this file's DSN (registered first, it runs after the environment is restored).
	t.Cleanup(func() { _ = appconfig.Load() })
	writeConfigFile(t, "[server]\nbind = \"0.0.0.0\"\nport = 9998\n[telemetry]\nsentry_dsn = \"https://filesecret@example.ingest.sentry.io/1\"\n")
	t.Setenv("AIMEBU_BIND", "127.0.0.1")
	t.Setenv("AIMEBU_SENTRY_DSN", "https://envsecret@example.ingest.sentry.io/2")
	f := newFixture(t)
	resp := f.request(http.MethodGet, "/api/settings/config", nil, false)
	if resp.StatusCode != 200 {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
	defer resp.Body.Close()
	var view struct {
		Tables []struct {
			Settings []struct {
				Key       string  `json:"key"`
				Source    string  `json:"source"`
				FileValue *string `json:"file_value"`
			} `json:"settings"`
		} `json:"tables"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&view); err != nil {
		t.Fatal(err)
	}
	got := map[string]*string{}
	for _, table := range view.Tables {
		for _, setting := range table.Settings {
			got[setting.Key] = setting.FileValue
			if setting.FileValue != nil && strings.Contains(*setting.FileValue, "filesecret") {
				t.Fatalf("%s: the file secret is not masked: %q", setting.Key, *setting.FileValue)
			}
		}
	}
	if got["server.bind"] == nil || *got["server.bind"] != "0.0.0.0" {
		t.Fatalf("server.bind (env over file) file_value: %v", got["server.bind"])
	}
	if got["telemetry.sentry_dsn"] == nil {
		t.Fatal("telemetry.sentry_dsn: the ignored file value is missing")
	}
	if got["server.port"] != nil {
		t.Fatalf("server.port is from the file, not overridden: file_value %q", *got["server.port"])
	}
}
