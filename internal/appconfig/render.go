package appconfig

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
	"github.com/pelletier/go-toml/v2"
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
		// The value the map carries decides: a file value is the TOML bool
		// as the reader stored it ("1"/"0"), and `config init` snapshots
		// an environment-sourced bool as the resolver's canonical
		// "true"/"false" (InitValues). The environment is never consulted
		// here at render time, so saving one setting cannot bake an env
		// override into the file — the file keeps its own value while the
		// variable is set.
		return boolText(value == "1" || value == "true")
	case KindInt:
		// Canonical decimal spelling: a value the map carries in a form the
		// file parse would refuse (a leading zero, a sign-prefixed zero) is
		// re-emitted as the plain integer it names.
		if n, err := strconv.Atoi(value); err == nil {
			return strconv.Itoa(n)
		}
		return value
	case KindFloat:
		f, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return "0"
		}
		switch {
		case math.IsNaN(f):
			return "nan"
		case math.IsInf(f, 1):
			return "inf"
		case math.IsInf(f, -1):
			return "-inf"
		}
		// A float must be a TOML float token: a bare "1" is an integer and
		// would not decode into the file's float fields, so a value with no
		// fractional or exponent part gets ".0".
		text := strconv.FormatFloat(f, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text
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

// validTOMLFloat says whether value is a float spelling the rendered TOML
// file can hold: an optional sign, an integer part with no leading zero
// ("0" alone or a nonzero first digit), and an optional fractional and
// exponent part, each a run of digits with single underscores between them
// as TOML spells them. A bare integer counts too: tomlValue re-emits it with
// a ".0", so the file still holds a float. A spelling Go's ParseFloat
// accepts but TOML refuses — a hexadecimal mantissa, a leading zero, a
// missing integer or digit — is refused here so the written file never
// refuses the next start.
func validTOMLFloat(value string) bool {
	body := value
	if len(body) > 0 && (body[0] == '+' || body[0] == '-') {
		body = body[1:]
	}
	integer := tomlDigitRun(body)
	if integer == 0 || (body[0] == '0' && integer > 1) {
		return false
	}
	rest := body[integer:]
	if len(rest) > 0 && rest[0] == '.' {
		digits := tomlDigitRun(rest[1:])
		if digits == 0 {
			return false
		}
		rest = rest[1+digits:]
	}
	if len(rest) > 0 && (rest[0] == 'e' || rest[0] == 'E') {
		rest = rest[1:]
		if len(rest) > 0 && (rest[0] == '+' || rest[0] == '-') {
			rest = rest[1:]
		}
		digits := tomlDigitRun(rest)
		if digits == 0 {
			return false
		}
		rest = rest[digits:]
	}
	return rest == ""
}

// tomlDigitRun returns the length of the leading TOML decimal-digit run of
// body: digits with single underscores between two digits.
func tomlDigitRun(body string) int {
	i, digits := 0, 0
	for i < len(body) {
		switch {
		case body[i] >= '0' && body[i] <= '9':
			digits++
			i++
		case body[i] == '_' && digits > 0 && i+1 < len(body) && body[i+1] >= '0' && body[i+1] <= '9':
			i++
		default:
			return i
		}
	}
	return i
}

// InitValues builds the file values `aimebu config init` writes: the current
// effective value of every setting, except a secret, which is left out (the
// environment's secret never lands on disk by accident). An environment-
// overridden setting keeps its effective value, and the caller can say so in
// the surrounding text; overrides[name] marks those names. An environment-
// sourced bool is normalized through the resolver (Bool) to the canonical
// "true"/"false" — a set-but-empty value resolves by the setting's own rule,
// which can differ from the default, so it is recorded too.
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
			if s.Kind == KindBool {
				values[s.Table+"."+s.Key] = boolText(Bool(s.Env))
			} else if value != "" {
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
// would: the kind must fit, the value must satisfy the setting's own rule,
// and a number must be a spelling the rendered file can hold — an integer
// in canonical decimal form (no leading zero, no sign on zero), a float
// finite and spelled the way the file's TOML parse accepts (no NaN, no
// infinity, no hexadecimal mantissa, no leading zero). A float spelling
// that names the number differently from the file's shortest form, such as
// 1.0 or 0.50, is accepted and re-emitted canonically by tomlValue. Used by
// the Settings page's PUT so the web and the file agree.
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
		if strconv.Itoa(n) != value {
			return fmt.Errorf("%s.%s: want a plain integer (no leading zero, no sign on zero), got %q", s.Table, s.Key, value)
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
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("%s.%s: want a finite number, got %q", s.Table, s.Key, value)
		}
		if !validTOMLFloat(value) {
			return fmt.Errorf("%s.%s: want a number the file can hold (for example 0.5), got %q", s.Table, s.Key, value)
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

// WriteFile writes body to the config file atomically: a synced temp file in
// the same directory, mode 0600, then a rename over the target, followed by a
// sync of the directory, so a reader never sees a half-written file, a failure
// never destroys the old one and a crash loses neither the contents nor the
// rename. A config.toml that is itself a symlink keeps pointing at the file
// behind it, which is the one replaced.
func WriteFile(body string) error {
	path, err := Path()
	if err != nil {
		return err
	}
	// The last gate before disk: whatever reaches this file must decode into
	// the file's own shape, or the next start refuses it and every value the
	// file held is lost. A body that does not parse is refused here, with the
	// old file left in place.
	var shape fileConfig
	if err := toml.NewDecoder(strings.NewReader(body)).DisallowUnknownFields().Decode(&shape); err != nil {
		return fmt.Errorf("the new config file does not parse, nothing was written: %v", err)
	}
	return atomicfile.Write(path, []byte(body), atomicfile.Options{Mode: 0o600, FollowSymlinks: true})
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
