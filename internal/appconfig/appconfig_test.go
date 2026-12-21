package appconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
)

func writeFile(t *testing.T, body string, mode os.FileMode) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

func TestPrecedenceEnvOverFileOverDefault(t *testing.T) {
	writeFile(t, "[server]\nport = 9998\n", 0o600)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := Lookup("AIMEBU_PORT"); got != "9998" {
		t.Fatalf("file value: got %q", got)
	}
	if got := SourceOf("AIMEBU_PORT"); got != SourceFile {
		t.Fatalf("file source: got %v", got)
	}
	t.Setenv("AIMEBU_PORT", "1234")
	if got := Lookup("AIMEBU_PORT"); got != "1234" {
		t.Fatalf("env wins: got %q", got)
	}
	if got := SourceOf("AIMEBU_PORT"); got != SourceEnv {
		t.Fatalf("env source: got %v", got)
	}
	if _, set := LookupSet("AIMEBU_UPDATE_REMOTE"); set {
		t.Fatal("unset setting reports set")
	}
	if got := SourceOf("AIMEBU_UPDATE_REMOTE"); got != SourceDefault {
		t.Fatalf("unset source: got %v", got)
	}
}

func TestEnvPresentButEmptyWins(t *testing.T) {
	writeFile(t, "[update]\nremote = \"upstream\"\n", 0o600)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMEBU_UPDATE_REMOTE", "")
	value, set := LookupSet("AIMEBU_UPDATE_REMOTE")
	if !set || value != "" {
		t.Fatalf("present-but-empty env must win with an empty value, got %q set=%v", value, set)
	}
}

func TestMissingFileIsFine(t *testing.T) {
	t.Setenv("AIMEBU_CONFIG_DIR", t.TempDir())
	if err := Load(); err != nil {
		t.Fatalf("missing file: %v", err)
	}
	if got := Lookup("AIMEBU_PORT"); got != "" {
		t.Fatalf("no file, no env: got %q", got)
	}
}

func TestUnknownKeyNamesFileLineAndKey(t *testing.T) {
	writeFile(t, "[server]\nprotocal = \"x\"\n", 0o600)
	err := Load()
	if err == nil {
		t.Fatal("unknown key must fail")
	}
	for _, want := range []string{"config.toml", "protocal"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q misses %q", err, want)
		}
	}
}

func TestWrongTypeNamesFileAndKey(t *testing.T) {
	writeFile(t, "[server]\nport = \"abc\"\n", 0o600)
	err := Load()
	if err == nil {
		t.Fatal("wrong type must fail")
	}
	for _, want := range []string{"config.toml", "port"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error %q misses %q", err, want)
		}
	}
}

func TestSecretNeedsMode0600(t *testing.T) {
	writeFile(t, "[telemetry]\nsentry_dsn = \"https://example@example.ingest.sentry.io/1\"\n", 0o644)
	err := Load()
	if err == nil || !strings.Contains(err.Error(), "0600") {
		t.Fatalf("secret in a 0644 file must be refused, got %v", err)
	}
	writeFile(t, "[telemetry]\nsentry_dsn = \"https://example@example.ingest.sentry.io/1\"\n", 0o600)
	if err := Load(); err != nil {
		t.Fatalf("secret in a 0600 file is fine: %v", err)
	}
}

func TestBoolRules(t *testing.T) {
	writeFile(t, "[server]\nusages = false\ndebug_pprof = true\n[debug]\nlog_lookups = true\n", 0o600)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if Bool("AIMEBU_USAGES") {
		t.Fatal("file false must win over the true default")
	}
	if !Bool("AIMEBU_DEBUG_PPROF") {
		t.Fatal("file true must enable")
	}
	if !Bool("AIMEBU_DEBUG") {
		t.Fatal("file true must enable a present-rule bool")
	}
	t.Setenv("AIMEBU_DEBUG_PPROF", "0")
	if Bool("AIMEBU_DEBUG_PPROF") {
		t.Fatal("env 0 must disable an eq1 bool")
	}
	t.Setenv("AIMEBU_DEBUG", "yes")
	if !Bool("AIMEBU_DEBUG") {
		t.Fatal("any non-empty env value enables a present-rule bool")
	}
	t.Setenv("AIMEBU_EMBEDDED_SUPERVISOR", "")
	if !Bool("AIMEBU_EMBEDDED_SUPERVISOR") {
		t.Fatal("a present-but-empty env value counts as set and enables a ne0 bool")
	}
}

func TestUnregisteredVariableStaysEnvironmentOnly(t *testing.T) {
	t.Setenv("AIMEBU_AGENT_KEY", "k")
	if got := Lookup("AIMEBU_AGENT_KEY"); got != "k" {
		t.Fatalf("unregistered variable: got %q", got)
	}
}

func TestRegistryMatchesFileShape(t *testing.T) {
	// Every registry key must exist in the typed shape, and the shape must
	// have no key the registry does not know.
	var body strings.Builder
	for _, table := range tableOrder {
		body.WriteString("[" + table + "]\n")
		for _, s := range registry {
			if s.Table != table {
				continue
			}
			switch s.Kind {
			case KindBool:
				body.WriteString(s.Key + " = false\n")
			case KindInt:
				body.WriteString(s.Key + " = 1\n")
			case KindFloat:
				body.WriteString(s.Key + " = 0.5\n")
			default:
				body.WriteString(s.Key + " = \"x\"\n")
			}
		}
	}
	var shape fileConfig
	if err := decodeStrict(body.String(), &shape); err != nil {
		t.Fatalf("registry keys do not match the file shape: %v", err)
	}
	var raw map[string]map[string]any
	if err := decodeLoose(body.String(), &raw); err != nil {
		t.Fatal(err)
	}
	for table, keys := range raw {
		for key := range keys {
			if _, ok := byTable[table+"."+key]; !ok {
				t.Fatalf("file key %s.%s is decoded but not registered", table, key)
			}
		}
	}
	fields := 0
	shapes := reflect.ValueOf(fileConfig{})
	for i := 0; i < shapes.NumField(); i++ {
		fields += shapes.Field(i).Type().NumField()
	}
	if fields != len(registry) {
		t.Fatalf("the file shape has %d keys, the registry %d", fields, len(registry))
	}
}

func decodeStrict(body string, into any) error {
	return toml.NewDecoder(bytes.NewReader([]byte(body))).DisallowUnknownFields().Decode(into)
}

func decodeLoose(body string, into any) error {
	return toml.NewDecoder(bytes.NewReader([]byte(body))).Decode(into)
}

// The generated file says what the resolver would answer: a bool whose
// environment value the setting's rule accepts renders as true, not as
// false, so `config init` and the Settings save do not write a file that
// reads differently from the running server.
func TestRenderFileReadsBoolsLikeTheResolver(t *testing.T) {
	t.Setenv("AIMEBU_EMBEDDED_SUPERVISOR", "yes")
	values, _ := InitValues()
	if got := tomlValue(byEnv["AIMEBU_EMBEDDED_SUPERVISOR"], values["server.embedded_supervisor"]); got != "true" {
		t.Fatalf("AIMEBU_EMBEDDED_SUPERVISOR=yes renders %q, want true", got)
	}
	t.Setenv("AIMEBU_EMBEDDED_SUPERVISOR", "0")
	values, _ = InitValues()
	if got := tomlValue(byEnv["AIMEBU_EMBEDDED_SUPERVISOR"], values["server.embedded_supervisor"]); got != "false" {
		t.Fatalf("AIMEBU_EMBEDDED_SUPERVISOR=0 renders %q, want false", got)
	}
	t.Setenv("AIMEBU_DEBUG_PPROF", "yes")
	values, _ = InitValues()
	if got := tomlValue(byEnv["AIMEBU_DEBUG_PPROF"], values["server.debug_pprof"]); got != "false" {
		t.Fatalf("AIMEBU_DEBUG_PPROF=yes renders %q, want false (eq1)", got)
	}
}

// A string value with a control character cannot round-trip through the
// file: strconv.Quote escapes it as \xNN and go-toml refuses that escape on
// the re-load. The PUT refuses such a value with 400 before anything is
// written (ValidateValue), and a file that already holds one makes startup
// fail naming the key and the line (read's renderValue error).
func TestControlCharacterRefusedAtPutAndNamedAtLoad(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	// The PUT-side refusal.
	if err := ValidateValue("update.remote", "ori\x01gin"); err == nil || !strings.Contains(err.Error(), "control character") {
		t.Fatalf("ValidateValue on a control character: %v", err)
	}
	if err := ValidateValue("update.remote", "ori\tgin"); err != nil {
		t.Fatalf("tab is carried literally: %v", err)
	}
	if err := ValidateValue("update.remote", "origin"); err != nil {
		t.Fatalf("an ordinary value passes: %v", err)
	}
	// The startup-side error names the key and the line.
	body := "[update]\nremote = \"ori\x01gin\"\n"
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Load()
	if err == nil {
		t.Fatal("a file with a control character loaded")
	}
	if !strings.Contains(err.Error(), "(key remote)") {
		t.Fatalf("the load error does not name the key: %v", err)
	}
}

// A file that stops parsing must not take the last good state down with it:
// Load keeps the values it last read while the file is broken, so the server
// keeps answering from the file as it last was, and the failure the web
// shows is the sanitized line — file, line and column, key, parser's
// reason — never the snippet that quotes the file's contents. Fixing the
// file clears the failure and swaps the state in.
func TestLoadKeepsTheLastGoodFileWhenANewOneDoesNotParse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nport = 9998\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := FileValues()["server.port"]; got != "9998" {
		t.Fatalf("the file's value: got %q", got)
	}
	// A malformed file the reader stored a secret-looking line into: the
	// sanitized error must not quote it back to the web.
	broken := "[server]\nport = 9998\nhunter2-secret-marker = [[[\n"
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err == nil {
		t.Fatal("the broken file loaded")
	}
	if got := FileValues()["server.port"]; got != "9998" {
		t.Fatalf("the last good values are gone after a failed load: got %q", got)
	}
	text := LoadErrorText()
	if text == "" {
		t.Fatal("LoadErrorText is empty after a failed load")
	}
	for _, want := range []string{"config.toml", "line"} {
		if !strings.Contains(text, want) {
			t.Fatalf("the sanitized load error misses %q: %s", want, text)
		}
	}
	if strings.Contains(text, "hunter2-secret-marker") {
		t.Fatalf("the sanitized load error quotes the file's contents: %s", text)
	}
	if len(strings.Split(text, "\n")) != 1 {
		t.Fatalf("the sanitized load error is not one line: %q", text)
	}
	// A wrong-typed value names its key and its line.
	if err := os.WriteFile(path, []byte("[server]\nport = \"text\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err == nil {
		t.Fatal("the wrong-typed file loaded")
	}
	text = LoadErrorText()
	if !strings.Contains(text, "key server.port") || !strings.Contains(text, "line 2") {
		t.Fatalf("the sanitized load error does not name the key and the line: %s", text)
	}
	// Fixing the file clears the failure and swaps the state in.
	if err := os.WriteFile(path, []byte("[server]\nport = 9997\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatalf("the fixed file: %v", err)
	}
	if LoadErrorText() != "" {
		t.Fatalf("the failure survived a good load: %q", LoadErrorText())
	}
	if got := FileValues()["server.port"]; got != "9997" {
		t.Fatalf("the fixed file's value: got %q", got)
	}
}

// The last good state of one config root must not answer for another: a
// load failure in a different config root drops the kept state, so a
// renderer built on FileValues never writes one root's values into
// another's file.
func TestLoadDoesNotKeepAnotherRootsLastGoodFile(t *testing.T) {
	good := t.TempDir()
	broken := t.TempDir()
	path := filepath.Join(good, "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nport = 9998\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMEBU_CONFIG_DIR", good)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := FileValues()["server.port"]; got != "9998" {
		t.Fatalf("the good root's value: got %q", got)
	}
	if err := os.WriteFile(filepath.Join(broken, "config.toml"), []byte("[server]\nport = \"not a number\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMEBU_CONFIG_DIR", broken)
	if err := Load(); err == nil {
		t.Fatal("the broken root loaded")
	}
	if got := FileValues()["server.port"]; got != "" {
		t.Fatalf("the other root's last good value leaked: got %q", got)
	}
}

// CanonicalBool spells a bool setting's effective value true/false whatever
// the raw source holds: every environment spelling each rule accepts (eq1:
// "1" enables, "" and "true" and "2" do not; ne0: "false", "2" and the empty
// string enable, "0" does not; present: anything non-empty enables), a file
// bool, and the documented default when nothing is set.
func TestCanonicalBoolSpellsEveryRule(t *testing.T) {
	// eq1: only "1" enables.
	t.Setenv("AIMEBU_DEBUG_PPROF", "1")
	if got := CanonicalBool("AIMEBU_DEBUG_PPROF", Lookup("AIMEBU_DEBUG_PPROF")); got != "true" {
		t.Fatalf("eq1 with 1: %q", got)
	}
	t.Setenv("AIMEBU_DEBUG_PPROF", "true")
	if got := CanonicalBool("AIMEBU_DEBUG_PPROF", Lookup("AIMEBU_DEBUG_PPROF")); got != "false" {
		t.Fatalf("eq1 with true: %q", got)
	}
	t.Setenv("AIMEBU_DEBUG_PPROF", "")
	if got := CanonicalBool("AIMEBU_DEBUG_PPROF", Lookup("AIMEBU_DEBUG_PPROF")); got != "false" {
		t.Fatalf("eq1 with empty: %q", got)
	}
	os.Unsetenv("AIMEBU_DEBUG_PPROF")
	// ne0: only "0" disables.
	t.Setenv("AIMEBU_USAGES", "0")
	if got := CanonicalBool("AIMEBU_USAGES", Lookup("AIMEBU_USAGES")); got != "false" {
		t.Fatalf("ne0 with 0: %q", got)
	}
	t.Setenv("AIMEBU_USAGES", "false")
	if got := CanonicalBool("AIMEBU_USAGES", Lookup("AIMEBU_USAGES")); got != "true" {
		t.Fatalf("ne0 with false: %q", got)
	}
	t.Setenv("AIMEBU_USAGES", "2")
	if got := CanonicalBool("AIMEBU_USAGES", Lookup("AIMEBU_USAGES")); got != "true" {
		t.Fatalf("ne0 with 2: %q", got)
	}
	t.Setenv("AIMEBU_USAGES", "")
	if got := CanonicalBool("AIMEBU_USAGES", Lookup("AIMEBU_USAGES")); got != "true" {
		t.Fatalf("ne0 with empty: %q", got)
	}
	os.Unsetenv("AIMEBU_USAGES")
	// present: any non-empty enables.
	t.Setenv("AIMEBU_DEBUG", "1")
	if got := CanonicalBool("AIMEBU_DEBUG", Lookup("AIMEBU_DEBUG")); got != "true" {
		t.Fatalf("present with 1: %q", got)
	}
	t.Setenv("AIMEBU_DEBUG", "0")
	if got := CanonicalBool("AIMEBU_DEBUG", Lookup("AIMEBU_DEBUG")); got != "true" {
		t.Fatalf("present with 0: %q", got)
	}
	t.Setenv("AIMEBU_DEBUG", "")
	if got := CanonicalBool("AIMEBU_DEBUG", Lookup("AIMEBU_DEBUG")); got != "false" {
		t.Fatalf("present with empty: %q", got)
	}
	os.Unsetenv("AIMEBU_DEBUG")
	// Defaults when nothing is set.
	if got := CanonicalBool("AIMEBU_USAGES", ""); got != "true" {
		t.Fatalf("usages default: %q", got)
	}
	if got := CanonicalBool("AIMEBU_EFFORT", ""); got != "false" {
		t.Fatalf("effort default: %q", got)
	}
	// A file bool canonicalizes too (a file holds "1"/"0" in the raw map, rendered through renderValue).
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[server]\nport = 9998\n[debug]\nlog_lookups = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := CanonicalBool("AIMEBU_DEBUG", Lookup("AIMEBU_DEBUG")); got != "true" {
		t.Fatalf("file bool true: %q", got)
	}
	// A non-bool value comes back unchanged.
	if got := CanonicalBool("AIMEBU_PORT", "9998"); got != "9998" {
		t.Fatalf("non-bool passthrough: %q", got)
	}
}

// CanonicalFileBool spells the file's own TOML bool, never the environment's
// rule: with `usages = false` in the file and AIMEBU_USAGES=false outside it
// the ne0 rule reads the env as enabled while the file stays false, and with
// `debug_pprof = true` and AIMEBU_DEBUG_PPROF=0 the eq1 rule reads the env as
// disabled while the file stays true.
func TestCanonicalFileBoolSpellsTheFileValue(t *testing.T) {
	t.Setenv("AIMEBU_USAGES", "false")
	if got := CanonicalFileBool("AIMEBU_USAGES", "0"); got != "false" {
		t.Fatalf("ne0 env false, file 0: %q, want false", got)
	}
	if got := CanonicalFileBool("AIMEBU_USAGES", "1"); got != "true" {
		t.Fatalf("ne0 env false, file 1: %q, want true", got)
	}
	t.Setenv("AIMEBU_DEBUG_PPROF", "0")
	if got := CanonicalFileBool("AIMEBU_DEBUG_PPROF", "1"); got != "true" {
		t.Fatalf("eq1 env 0, file 1: %q, want true", got)
	}
	if got := CanonicalFileBool("AIMEBU_DEBUG_PPROF", "0"); got != "false" {
		t.Fatalf("eq1 env 0, file 0: %q, want false", got)
	}
	// A non-bool value comes back unchanged.
	if got := CanonicalFileBool("AIMEBU_PORT", "9998"); got != "9998" {
		t.Fatalf("non-bool passthrough: %q", got)
	}
}

// A number the web PUTs must survive the round trip through the file: a
// spelling Go's ParseFloat or Atoi accepts but TOML does not (a non-finite
// float, a hexadecimal mantissa, a leading zero in an integer) would leave
// the written file refusing the next start, so ValidateValue refuses it at
// the boundary, and tomlValue emits only canonical tokens whatever the map
// carries.
func TestValidateValueRejectsNumbersTheFileCannotParse(t *testing.T) {
	bad := []struct{ key, value string }{
		{"telemetry.sentry_traces_sample_rate", "NaN"},
		{"telemetry.sentry_traces_sample_rate", "nan"},
		{"telemetry.sentry_traces_sample_rate", "Inf"},
		{"telemetry.sentry_traces_sample_rate", "+Inf"},
		{"telemetry.sentry_traces_sample_rate", "-Inf"},
		{"telemetry.sentry_traces_sample_rate", "Infinity"},
		{"telemetry.sentry_traces_sample_rate", "0x1p-2"},
		{"supervisor.warm_min_free_percent", "NaN"},
		{"supervisor.warm_min_free_percent", "-Infinity"},
		{"supervisor.stuck_minutes", "080"},
		{"supervisor.stuck_minutes", "0100"},
		{"supervisor.stuck_minutes", "+08080"},
		{"server.port", "08080"},
	}
	for _, tc := range bad {
		if err := ValidateValue(tc.key, tc.value); err == nil {
			t.Fatalf("ValidateValue(%q, %q) accepted a number the rendered file cannot hold", tc.key, tc.value)
		}
	}
	good := []struct{ key, value string }{
		{"telemetry.sentry_traces_sample_rate", "0.5"},
		{"telemetry.sentry_traces_sample_rate", "1"},
		{"telemetry.sentry_traces_sample_rate", "0"},
		{"supervisor.warm_min_free_percent", "2.5"},
		{"supervisor.stuck_minutes", "30"},
		{"server.port", "8080"},
	}
	for _, tc := range good {
		if err := ValidateValue(tc.key, tc.value); err != nil {
			t.Fatalf("ValidateValue(%q, %q): %v", tc.key, tc.value, err)
		}
	}
}

// A float the web PUTs may carry a trailing zero or an exponent the file's
// shortest form does not: 1.0 and 0.50 name the same numbers as 1 and 0.5,
// TOML accepts the spellings, and tomlValue re-emits them canonically, so
// ValidateValue takes them. A spelling the file parse refuses — a bare
// fraction, a trailing decimal point, a leading zero, a hexadecimal
// mantissa — stays refused.
func TestValidateValueAcceptsFloatSpellingsTheFileCanHold(t *testing.T) {
	good := []string{"1.0", "0.50", "0.500", "+1.0", "-0.0", "1e5", "1.5E-2", "1_000.5", "1", "0"}
	for _, value := range good {
		if err := ValidateValue("supervisor.warm_min_free_percent", value); err != nil {
			t.Fatalf("ValidateValue(percent, %q): %v", value, err)
		}
	}
	bad := []string{".5", "1.", "0100.5", "0_1", "1_", "1..5", "0x1p-2", "1.0e", "+.5"}
	for _, value := range bad {
		if err := ValidateValue("supervisor.warm_min_free_percent", value); err == nil {
			t.Fatalf("ValidateValue(percent, %q) accepted a spelling the file cannot hold", value)
		}
	}
}

// Whatever the values map carries, RenderFile writes only tokens the file
// parse accepts: an integer is emitted in its canonical decimal spelling,
// a float always carries a fractional or exponent part (a bare "1" is a
// TOML integer, and the file shape reads the rate into a float), and a
// non-finite value the file itself held is re-emitted in the lowercase
// spelling TOML spells nan and inf with.
func TestRenderFileEmitsCanonicalNumbers(t *testing.T) {
	body := RenderFile(map[string]string{
		"supervisor.stuck_minutes":            "080",
		"supervisor.warm_min_free_percent":    "2",
		"telemetry.sentry_traces_sample_rate": "0.5",
	})
	for _, want := range []string{
		"stuck_minutes = 80",
		"warm_min_free_percent = 2.0",
		"sentry_traces_sample_rate = 0.5",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("the rendered file misses %q:\n%s", want, body)
		}
	}
	// A file value the reader stored in its own spelling re-emits canonically
	// too: TOML spells nan and inf in lowercase, and "NaN" on the wire would
	// leave the saved file refusing the next start.
	nonFinite := RenderFile(map[string]string{
		"telemetry.sentry_traces_sample_rate": "NaN",
		"supervisor.warm_min_free_percent":    "Inf",
	})
	if !strings.Contains(nonFinite, "sentry_traces_sample_rate = nan") ||
		!strings.Contains(nonFinite, "warm_min_free_percent = inf") {
		t.Fatalf("a non-finite file value is not re-emitted in the TOML spelling:\n%s", nonFinite)
	}
	// Whatever the map carries, the file must parse back.
	var shape fileConfig
	if err := toml.NewDecoder(strings.NewReader(body)).DisallowUnknownFields().Decode(&shape); err != nil {
		t.Fatalf("the rendered file does not parse: %v", err)
	}
}

// A body that does not decode into the file's shape must never reach disk:
// WriteFile is the last gate both the Settings page's save and `config init`
// go through, and a body it wrote that the next start cannot read back is
// exactly the loss this guards against. The file behind a refused write is
// left as it was.
func TestWriteFileRefusesABodyThatDoesNotParse(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte("[server]\nport = 9998\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteFile("[server]\nport = 08080\n"); err == nil {
		t.Fatal("WriteFile wrote a body the file parse refuses")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("a refused write changed the file")
	}
	if err := WriteFile(FileHeader + "[server]\nport = 9998\n"); err != nil {
		t.Fatalf("a body the file parse accepts: %v", err)
	}
}

// Saving must never bake an environment bool override into the file: while
// the variable is set the file keeps its own value, and `config init` — which
// does snapshot the effective values — writes the resolver's answer in the
// canonical true/false spelling, a set-but-empty value included, because the
// rule may read an empty value differently from the default.
func TestEnvBoolOverrideNeverLandsInTheFile(t *testing.T) {
	t.Setenv("AIMEBU_USAGES", "false")
	values, overrides := InitValues()
	if !overrides["AIMEBU_USAGES"] {
		t.Fatal("AIMEBU_USAGES is an override")
	}
	if got := values["server.usages"]; got != "true" {
		t.Fatalf("AIMEBU_USAGES=false snapshots %q, want the canonical true (anything but 0 enables)", got)
	}
	if got := tomlValue(byEnv["AIMEBU_USAGES"], values["server.usages"]); got != "true" {
		t.Fatalf("AIMEBU_USAGES=false renders %q, want true", got)
	}
	t.Setenv("AIMEBU_USAGES", "2")
	values, _ = InitValues()
	if got := values["server.usages"]; got != "true" {
		t.Fatalf("AIMEBU_USAGES=2 snapshots %q, want the canonical true (anything but 0 enables)", got)
	}
	t.Setenv("AIMEBU_USAGES", "")
	values, _ = InitValues()
	if got := values["server.usages"]; got != "true" {
		t.Fatalf("a set-but-empty AIMEBU_USAGES snapshots %q, want the canonical true (anything but 0 enables)", got)
	}
	t.Setenv("AIMEBU_EFFORT", "")
	values, _ = InitValues()
	if got := values["server.effort_enabled"]; got != "false" {
		t.Fatalf("a set-but-empty AIMEBU_EFFORT snapshots %q, want the canonical false (only 1 enables)", got)
	}
}

// The rendered file keeps the file's own bool under an environment override:
// the map value is what lands in the file, never a fresh read of the
// environment at render time.
func TestRenderFileKeepsTheFileBoolUnderAnEnvOverride(t *testing.T) {
	t.Setenv("AIMEBU_USAGES", "1")
	if got := tomlValue(byEnv["AIMEBU_USAGES"], "0"); got != "false" {
		t.Fatalf("the file's own 0 renders %q under an env override, want false", got)
	}
	if got := tomlValue(byEnv["AIMEBU_USAGES"], "1"); got != "true" {
		t.Fatalf("the file's own 1 renders %q under an env override, want true", got)
	}
}

func TestEffortSwitchIsRegisteredAndDefaultsOff(t *testing.T) {
	setting, ok := ByEnv("AIMEBU_EFFORT")
	if !ok || setting.Table != "server" || setting.Key != "effort_enabled" || setting.Kind != KindBool || setting.Default != "false" {
		t.Fatalf("AIMEBU_EFFORT registry entry = %+v ok=%t", setting, ok)
	}
	writeFile(t, "", 0o600)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	os.Unsetenv("AIMEBU_EFFORT")
	if Bool("AIMEBU_EFFORT") {
		t.Fatal("the switch must default to off")
	}
	t.Setenv("AIMEBU_EFFORT", "1")
	if !Bool("AIMEBU_EFFORT") {
		t.Fatal("AIMEBU_EFFORT=1 must enable the switch")
	}
	writeFile(t, "[server]\neffort_enabled = true\n", 0o600)
	os.Unsetenv("AIMEBU_EFFORT")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if !Bool("AIMEBU_EFFORT") {
		t.Fatal("the file's effort_enabled must enable the switch")
	}
}

func TestCompactionLoopSettingsRegisteredAndDocumented(t *testing.T) {
	for _, want := range []struct{ env, key, def string }{
		{"AIMEBU_COMPACTION_LOOP_LIMIT", "compaction_loop_limit", "3"},
		{"AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES", "compaction_loop_window_minutes", "10"},
	} {
		setting, ok := byEnv[want.env]
		if !ok || setting.Table != "server" || setting.Key != want.key || setting.Kind != KindInt || setting.Default != want.def || setting.Doc == "" {
			t.Fatalf("%s setting=%+v ok=%v", want.env, setting, ok)
		}
	}
	writeFile(t, "[server]\ncompaction_loop_limit = 5\ncompaction_loop_window_minutes = 7\n", 0o600)
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if got := Lookup("AIMEBU_COMPACTION_LOOP_LIMIT"); got != "5" {
		t.Fatalf("file limit=%q", got)
	}
	if got := Lookup("AIMEBU_COMPACTION_LOOP_WINDOW_MINUTES"); got != "7" {
		t.Fatalf("file window=%q", got)
	}
	t.Setenv("AIMEBU_COMPACTION_LOOP_LIMIT", "9")
	if got := Lookup("AIMEBU_COMPACTION_LOOP_LIMIT"); got != "9" {
		t.Fatalf("env limit=%q", got)
	}
}
