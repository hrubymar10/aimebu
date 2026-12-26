package appconfig

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// fileConfig is the typed shape of config.toml. It exists so a wrong type or
// an unknown key fails the decode with the file position; the values
// themselves are read from the raw map, rendered per kind. Keep its keys in
// sync with the registry: TestRegistryMatchesFileShape proves they agree.
type fileConfig struct {
	Server struct {
		Bind                      *string `toml:"bind"`
		Port                      *int    `toml:"port"`
		Allow                     *string `toml:"allow"`
		TrustedProxies            *string `toml:"trusted_proxies"`
		AllowedHosts              *string `toml:"allowed_hosts"`
		PublicURL                 *string `toml:"public_url"`
		OwnerLogin                *string `toml:"owner_login"`
		EmbeddedSupervisor        *bool   `toml:"embedded_supervisor"`
		ForceEnableRemoteMachines *bool   `toml:"force_enable_remote_machines"`
		AllowNative               *bool   `toml:"allow_native"`
		Usages                    *bool   `toml:"usages"`
		EffortEnabled             *bool   `toml:"effort_enabled"`
		DebugPprof                *bool   `toml:"debug_pprof"`
		DBCheckInterval           *string `toml:"db_check_interval"`
		CompactionLoopLimit       *int    `toml:"compaction_loop_limit"`
		CompactionLoopWindowMin   *int    `toml:"compaction_loop_window_minutes"`
	} `toml:"server"`
	TLS struct {
		Cert *string `toml:"cert"`
		Key  *string `toml:"key"`
		Port *int    `toml:"port"`
	} `toml:"tls"`
	Telemetry struct {
		SentryDSN        *string  `toml:"sentry_dsn"`
		SentryEnv        *string  `toml:"sentry_env"`
		SentryTracesRate *float64 `toml:"sentry_traces_sample_rate"`
	} `toml:"telemetry"`
	Update struct {
		Channel *string `toml:"channel"`
		Check   *string `toml:"check"`
		Remote  *string `toml:"remote"`
	} `toml:"update"`
	Supervisor struct {
		StuckMinutes       *int     `toml:"stuck_minutes"`
		TurnIdle           *string  `toml:"turn_idle"`
		TurnMax            *string  `toml:"turn_max"`
		TurnAck            *string  `toml:"turn_ack"`
		TurnFirstEvent     *string  `toml:"turn_first_event"`
		WarmIdle           *string  `toml:"warm_idle"`
		WarmMaxLifetime    *string  `toml:"warm_max_lifetime"`
		WarmMinFreeMB      *int     `toml:"warm_min_free_mb"`
		WarmMinFreePercent *float64 `toml:"warm_min_free_percent"`
		QuietHoursSchedule *string  `toml:"quiet_hours_schedule"`
		QuietHoursTZ       *string  `toml:"quiet_hours_tz"`
		CommandEnvPass     *string  `toml:"command_env_pass"`
	} `toml:"supervisor"`
	Debug struct {
		BaseDriftMin *int  `toml:"base_drift_min"`
		LogLookups   *bool `toml:"log_lookups"`
	} `toml:"debug"`
	Tokens struct {
		TokenLeadClaude *string `toml:"token_lead_claude"`
		TokenLeadCodex  *string `toml:"token_lead_codex"`
	} `toml:"tokens"`
	Client struct {
		URL *string `toml:"url"`
	} `toml:"client"`
}

// loadFailure is a read failure that carries two forms: the full error for
// the server's log, and a sanitized one-line text for the web — the file,
// its line and column, the key, and the parser's own reason, never the
// multi-line snippet that quotes the file's contents.
type loadFailure struct {
	err       error
	sanitized string
}

func (e *loadFailure) Error() string { return e.err.Error() }
func (e *loadFailure) Unwrap() error { return e.err }

// read loads and validates the config file, with every failure wrapped so
// both forms travel together. A missing file passes through unwrapped: Load
// answers it with os.IsNotExist and treats it as "no file source" (os
// IsNotExist does not see through wrappers). Every other failure becomes a
// loadFailure — a decode error carries its sanitized line; a stat or read
// error's own text is already safe for the web.
func read() (*state, error) {
	st, err := readFile()
	if err == nil {
		return st, nil
	}
	if os.IsNotExist(err) {
		return nil, err
	}
	var failure *loadFailure
	if errors.As(err, &failure) {
		return nil, failure
	}
	return nil, &loadFailure{err: err, sanitized: err.Error()}
}

func readFile() (*state, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var shape fileConfig
	if err := toml.NewDecoder(bytes.NewReader(data)).DisallowUnknownFields().Decode(&shape); err != nil {
		return nil, decodeError(path, err, data)
	}
	var raw map[string]map[string]any
	if err := toml.NewDecoder(bytes.NewReader(data)).Decode(&raw); err != nil {
		return nil, decodeError(path, err, data)
	}
	if raw == nil {
		raw = map[string]map[string]any{}
	}

	// A secret in the file is only acceptable when the file is private.
	for _, s := range registry {
		if !s.Secret {
			continue
		}
		if _, set := raw[s.Table][s.Key]; !set {
			continue
		}
		if perm := info.Mode().Perm(); perm != 0o600 {
			return nil, fmt.Errorf("%s: %s.%s is a secret and needs the file mode 0600 (it is %s): chmod 600 %s",
				path, s.Table, s.Key, perm, path)
		}
	}

	st := &state{path: path, present: map[string]map[string]bool{}, values: map[string]string{}}
	for table, keys := range raw {
		if st.present[table] == nil {
			st.present[table] = map[string]bool{}
		}
		for key, value := range keys {
			st.present[table][key] = true
			s, ok := byTable[table+"."+key]
			if !ok {
				continue // rejected by the typed decode already
			}
			rendered, rerr := renderValue(s, value)
			if rerr != nil {
				return nil, fmt.Errorf("%s: %s.%s: %v", path, table, key, rerr)
			}
			st.values[table+"."+key] = rendered
		}
	}
	return st, nil
}

func decodeError(path string, err error, data []byte) error {
	var de *toml.DecodeError
	if errors.As(err, &de) {
		message := de.String()
		// Name the key the offending line sets: the human string shows the
		// line, and the key in front of its "=" is what a person fixes.
		if row, _ := de.Position(); row >= 1 {
			lines := strings.Split(string(data), "\n")
			if row <= len(lines) {
				if key, _, ok := strings.Cut(strings.TrimSpace(lines[row-1]), "="); ok {
					key = strings.TrimSpace(key)
					key = strings.Trim(key, "[]\"")
					if key != "" {
						message = fmt.Sprintf("%s (key %s)", message, key)
					}
				}
			}
		}
		full := fmt.Errorf("%s: %s", path, message)
		return &loadFailure{err: full, sanitized: sanitizeDecodeError(path, err)}
	}
	err = fmt.Errorf("%s: %v", path, err)
	return &loadFailure{err: err, sanitized: err.Error()}
}

// sanitizeDecodeError reduces a decode error to one line that names the
// file, its line and column, the key, and the parser's reason — everything
// the web needs to point at the broken line, without the snippet that
// quotes the file's contents.
func sanitizeDecodeError(path string, err error) string {
	var de *toml.DecodeError
	if !errors.As(err, &de) {
		return fmt.Sprintf("%s: %v", path, err)
	}
	row, column := de.Position()
	text := fmt.Sprintf("%s: line %d, column %d", path, row, column)
	if key := de.Key(); len(key) > 0 {
		text += ", key " + strings.Join(key, ".")
	}
	return text + ": " + de.Error()
}

// renderValue turns a decoded TOML value into the env-comparable string the
// accessors answer: a bool renders as "1"/"0" so the environment-style
// comparisons keep working, an integer and a float render canonically, a
// string (and a duration, which is a string in the file) passes through.
func renderValue(s Setting, value any) (string, error) {
	switch s.Kind {
	case KindBool:
		b, ok := value.(bool)
		if !ok {
			return "", fmt.Errorf("want a boolean, got %T", value)
		}
		if b {
			return "1", nil
		}
		return "0", nil
	case KindInt:
		n, ok := value.(int64)
		if !ok {
			return "", fmt.Errorf("want an integer, got %T", value)
		}
		return fmt.Sprintf("%d", n), nil
	case KindFloat:
		switch n := value.(type) {
		case float64:
			return strconv.FormatFloat(n, 'g', -1, 64), nil
		case int64:
			return fmt.Sprintf("%d", n), nil
		default:
			return "", fmt.Errorf("want a number, got %T", value)
		}
	case KindString, KindDuration:
		str, ok := value.(string)
		if !ok {
			return "", fmt.Errorf("want a %s, got %T", s.Kind, value)
		}
		return str, nil
	}
	return "", fmt.Errorf("unknown kind")
}
