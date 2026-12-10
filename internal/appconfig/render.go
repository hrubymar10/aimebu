package appconfig

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// FileHeader is the comment block every generated file starts with. It says
// what saving does to hand-written comments, so nobody is surprised twice.
const FileHeader = `# aimebu configuration file (see docs/reference.md, "Configuration file").
# Settings the environment sets win over this file; anything unset here
# falls back to the documented default (env > file > default).
# Saving from the web's Settings regenerates this file in this format:
# hand-written comments are lost.
`

// RenderFile writes the commented config file for the given file values.
// The keys are "table.key" strings; a missing key is simply absent from the
// file. This is the one generator both `aimebu config init` and the
// Settings page save go through, so the two agree on the format.
func RenderFile(values map[string]string) string {
	var out strings.Builder
	out.WriteString(FileHeader)
	for _, table := range tableOrder {
		var lines []string
		for _, s := range registry {
			if s.Table != table {
				continue
			}
			value, ok := values[s.Table+"."+s.Key]
			if !ok {
				continue
			}
			lines = append(lines, renderSetting(s, value)...)
		}
		if len(lines) == 0 {
			continue
		}
		out.WriteString("\n[" + table + "]\n")
		for _, line := range lines {
			out.WriteString(line)
			out.WriteString("\n")
		}
	}
	return out.String()
}

func renderSetting(s Setting, value string) []string {
	var lines []string
	for _, part := range strings.Split(s.Doc, "\n") {
		lines = append(lines, "# "+part)
	}
	flags := flagNotes(s)
	if len(flags) > 0 {
		lines = append(lines, "# "+strings.Join(flags, "; "))
	}
	lines = append(lines, s.Key+" = "+tomlValue(s, value))
	return lines
}

func flagNotes(s Setting) []string {
	var notes []string
	if s.Secret {
		notes = append(notes, "secret: keep this file mode 0600")
	}
	if s.Sensitive {
		notes = append(notes, "saving it on the Settings page needs the owner's password re-entered")
	}
	if s.Restart {
		notes = append(notes, "a change needs a server restart")
	}
	return notes
}

func tomlValue(s Setting, value string) string {
	switch s.Kind {
	case KindBool:
		// The same reading the resolver uses (Bool): a value the
		// environment would accept enables the setting, so the generated
		// file says true for it. tomlValue sees file values, defaults and
		// the environment's effective value; an env value parses by the
		// setting's own rule, a file value is the TOML bool "1"/"0".
		if value, set := os.LookupEnv(s.Env); set {
			switch s.boolRule {
			case "eq1":
				return boolText(value == "1")
			case "present":
				return boolText(value != "")
			default: // "ne0"
				return boolText(value != "0")
			}
		}
		return boolText(value == "1" || value == "true")
	case KindInt:
		return value
	case KindFloat:
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return "0"
		}
		return value
	case KindString, KindDuration:
		if value == "" {
			return `""`
		}
		return strconv.Quote(value)
	}
	return strconv.Quote(value)
}

func boolText(enabled bool) string {
	if enabled {
		return "true"
	}
	return "false"
}

// InitValues builds the file values `aimebu config init` writes: the current
// effective value of every setting, except a secret, which is left out (the
// environment's secret never lands on disk by accident). An environment-
// overridden setting keeps its effective value, and the caller can say so in
// the surrounding text; overrides[name] marks those names.
func InitValues() (values map[string]string, overrides map[string]bool) {
	values = map[string]string{}
	overrides = map[string]bool{}
	for _, s := range Registry() {
		if s.Secret {
			continue
		}
		source := SourceOf(s.Env)
		value := Lookup(s.Env)
		switch {
		case source == SourceEnv:
			overrides[s.Env] = true
			if value != "" {
				values[s.Table+"."+s.Key] = value
			} else if s.Default != "" {
				values[s.Table+"."+s.Key] = s.Default
			}
		case source == SourceFile:
			values[s.Table+"."+s.Key] = value
		case s.Default != "":
			values[s.Table+"."+s.Key] = s.Default
		}
	}
	return values, overrides
}

// MaskValue hides a secret's value: a masked form that shows enough to
// recognize it without giving it away.
func MaskValue(value string) string {
	switch {
	case value == "":
		return ""
	case len(value) <= 8:
		return strings.Repeat("*", len(value))
	default:
		return value[:3] + strings.Repeat("*", 8) + value[len(value)-3:]
	}
}

// ValidateValue checks one "table.key" = value pair the way the file parse
// would: the kind must fit, and the value must satisfy the setting's own
// rule. Used by the Settings page's PUT so the web and the file agree.
func ValidateValue(key, value string) error {
	s, ok := byTable[key]
	if !ok {
		return fmt.Errorf("unknown setting %q", key)
	}
	// The value must survive the round trip through the file: go-toml rejects
	// an escape sequence it cannot read on the re-load, and a value the
	// generated file cannot represent would leave the written file refusing
	// the next start (control characters other than tab).
	if s.Kind == KindString || s.Kind == KindDuration {
		if err := validTOMLString(value); err != nil {
			return fmt.Errorf("%s: %v", key, err)
		}
	}
	switch s.Kind {
	case KindBool:
		if value != "true" && value != "false" && value != "1" && value != "0" {
			return fmt.Errorf("%s.%s: want true or false, got %q", s.Table, s.Key, value)
		}
	case KindInt:
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("%s.%s: want an integer, got %q", s.Table, s.Key, value)
		}
		if s.Table == "server" && s.Key == "port" || s.Table == "tls" && s.Key == "port" {
			if n < 1 || n > 65535 {
				return fmt.Errorf("%s.%s: must be a TCP port", s.Table, s.Key)
			}
		}
		if s.Table == "supervisor" && s.Key == "stuck_minutes" && (n < 1 || n > 1440) {
			return fmt.Errorf("%s.%s: want 1 to 1440", s.Table, s.Key)
		}
	case KindFloat:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return fmt.Errorf("%s.%s: want a number, got %q", s.Table, s.Key, value)
		}
		if s.Table == "telemetry" && s.Key == "sentry_traces_sample_rate" && (f < 0 || f > 1) {
			return fmt.Errorf("%s.%s: want a number from 0 to 1", s.Table, s.Key)
		}
	case KindDuration:
		if !validDuration(value) {
			return fmt.Errorf("%s.%s: want a Go duration (for example 30m), got %q", s.Table, s.Key, value)
		}
	case KindString:
		if s.Table == "server" && s.Key == "public_url" && value != "" {
			if !validPublicURL(value) {
				return fmt.Errorf("%s.%s: must be an HTTP or HTTPS origin without a path, credentials, query, or fragment", s.Table, s.Key)
			}
		}
	}
	return nil
}

// WriteFile writes body to the config file atomically: a temp file in the
// same directory, mode 0600, then a rename over the target, so a reader
// never sees a half-written file and a failure never destroys the old one.
func WriteFile(body string) error {
	path, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	temp, err := os.CreateTemp(dir, ".config-*.toml")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	defer os.Remove(tempName)
	if _, err := temp.WriteString(body); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	return os.Rename(tempName, path)
}

// SortedKeys returns the value map's keys in table-then-key order, for
// stable output.
func SortedKeys(values map[string]string) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// validDuration mirrors the Go duration the environment values accept.
func validDuration(value string) bool {
	_, err := time.ParseDuration(value)
	return err == nil
}

// validPublicURL mirrors resolvePublicURL's rules in cmd/aimebu: a bare
// HTTP(S) origin, no path (but "/"), no credentials, query or fragment.
func validPublicURL(value string) bool {
	parsed, err := url.Parse(value)
	if err != nil || parsed.Hostname() == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || (parsed.Path != "" && parsed.Path != "/") {
		return false
	}
	return true
}

// validTOMLString says whether a string value round-trips through the
// generated file: strconv.Quote escapes a control character as \xNN (or a
// raw byte for some), which go-toml refuses to read back ("invalid escape"),
// so a file holding one makes every later start fail. Tab is the one control
// character TOML strings carry literally.
func validTOMLString(value string) error {
	for _, r := range value {
		if r < 0x20 && r != '\t' {
			return fmt.Errorf("control character %#x: a value with one cannot be written to the file and read back", r)
		}
		if r == 0x7f {
			return fmt.Errorf("control character 0x7f: a value with one cannot be written to the file and read back")
		}
	}
	return nil
}
