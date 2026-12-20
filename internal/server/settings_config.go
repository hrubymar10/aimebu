package server

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/auth"
)

// The config file's settings API: GET shows every file-backed setting with
// its effective value and source (env > file > default), PUT saves the
// owner's changes to <config root>/config.toml. The owner's password gates
// the security-sensitive keys; the file is written atomically, mode 0600,
// and regenerated in aimebu's commented format.

type configSettingView struct {
	Key     string `json:"key"`
	Env     string `json:"env"`
	Kind    string `json:"kind"`
	Value   string `json:"value"`
	Source  string `json:"source"`
	Default string `json:"default,omitempty"`
	// FileValue is the file's own value when the environment overrides the
	// key and the file also sets it (the file value is ignored); masked
	// for a secret.
	FileValue *string `json:"file_value,omitempty"`
	Secret    bool    `json:"secret"`
	Sensitive bool    `json:"sensitive"`
	Restart   bool    `json:"restart"`
	Doc       string  `json:"doc"`
}

type configTableView struct {
	Table    string              `json:"table"`
	Settings []configSettingView `json:"settings"`
}

type configView struct {
	FilePath string `json:"file_path"`
	FileSet  bool   `json:"file_set"`
	// LoadError is set when the file does not parse: one sanitized line
	// naming the file, its line and column, the key and the parser's
	// reason, never quoting the file's contents. The rows then show the
	// last values the server could read from the file.
	LoadError string            `json:"load_error,omitempty"`
	Tables    []configTableView `json:"tables"`
}

// GET /api/settings/config: owner or admin. Secrets are masked wherever they
// show, including one that the environment set.
func (s *Server) settingsConfigGet(w http.ResponseWriter, r *http.Request) {
	if !s.adminMachine(w, r) {
		return
	}
	// Re-read the file so an answer reflects the current one, not a state an
	// earlier load cached (the server reads the file once at its start, and
	// the PUT refreshes; the doctor and `config init` run in other processes).
	// A file that does not parse still answers 200: the rows carry the last
	// values the server could read from it, and load_error says why the file
	// is out. The full error goes to the log; the web gets the sanitized
	// line only.
	path, err := appconfig.Path()
	if err != nil {
		fail(w, err)
		return
	}
	_, statErr := os.Stat(path)
	view := configView{FilePath: path, FileSet: statErr == nil, Tables: []configTableView{}}
	if err := appconfig.Load(); err != nil {
		log.Printf("config file does not parse: %v", err)
		view.LoadError = appconfig.LoadErrorText()
	}
	for _, table := range appconfig.Tables() {
		row := configTableView{Table: table, Settings: []configSettingView{}}
		for _, setting := range appconfig.Registry() {
			if setting.Table != table {
				continue
			}
			source := appconfig.SourceOf(setting.Env)
			value := appconfig.Lookup(setting.Env)
			if setting.Kind == appconfig.KindBool {
				// The checkbox shows the effective boolean, so the view spells
				// it canonically instead of the raw source spelling (an env
				// "0"/"2"/empty, a file "1"/"0").
				value = appconfig.CanonicalBool(setting.Env, value)
			}
			if setting.Secret {
				value = appconfig.MaskValue(value)
			}
			item := configSettingView{
				Key: setting.Table + "." + setting.Key, Env: setting.Env, Kind: setting.Kind.String(),
				Value: value, Source: source.String(), Default: setting.Default,
				Secret: setting.Secret, Sensitive: setting.Sensitive, Restart: setting.Restart, Doc: setting.Doc,
			}
			if source == appconfig.SourceEnv {
				if fileValue, set := appconfig.FileValue(setting.Env); set {
					if setting.Kind == appconfig.KindBool {
						// The file's own value, spelled from the file's TOML bool,
						// not by the environment's rule: with `usages = false` in the
						// file and AIMEBU_USAGES=false outside it the two disagree.
						fileValue = appconfig.CanonicalFileBool(setting.Env, fileValue)
					}
					if setting.Secret {
						fileValue = appconfig.MaskValue(fileValue)
					}
					item.FileValue = &fileValue
				}
			}
			row.Settings = append(row.Settings, item)
		}
		view.Tables = append(view.Tables, row)
	}
	writeJSON(w, 200, view)
}

// PUT /api/settings/config: owner only. {values: {"server.port": "9998"},
// password}. Every key must be known, validate, and not be overridden by the
// environment; a security-sensitive key needs the owner's password
// re-entered. The file is regenerated in full (comments are not preserved)
// and written atomically; the answer names the settings whose change needs a
// server restart, and warns about losing access when bind, allow or a port
// changes.
func (s *Server) settingsConfigPut(w http.ResponseWriter, r *http.Request) {
	if !s.ownerMachine(w, r) {
		return
	}
	var req struct {
		Values   map[string]string `json:"values"`
		Password string            `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.Values) == 0 {
		apiError(w, 400, "invalid_request", "values is empty")
		return
	}
	// A file that does not parse is refused at the entry: the save builds on
	// the file's own values, and a save built on nothing would write a file
	// holding only the PUT's rows — every other value lost. Nothing is
	// touched until the file reads back.
	if err := appconfig.Load(); err != nil {
		log.Printf("config save refused, the file does not parse: %v", err)
		apiError(w, 400, "invalid_request", "the config file does not parse; fix it before saving ("+appconfig.LoadErrorText()+")")
		return
	}

	// Validate everything before touching the file; one bad key saves nothing.
	keys := make([]string, 0, len(req.Values))
	for key := range req.Values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	settings := make([]appconfig.Setting, 0, len(keys))
	for _, key := range keys {
		setting, ok := appconfig.ByTable(key)
		if !ok {
			apiError(w, 400, "invalid_request", "unknown setting "+key)
			return
		}
		if err := appconfig.ValidateValue(key, req.Values[key]); err != nil {
			apiError(w, 400, "invalid_request", err.Error())
			return
		}
		if appconfig.SourceOf(setting.Env) == appconfig.SourceEnv {
			apiError(w, 400, "invalid_request",
				fmt.Sprintf("%s is overridden by the environment %s; a change here has no effect until the variable is gone", key, setting.Env))
			return
		}
		settings = append(settings, setting)
	}

	// The security-sensitive keys need the owner's password again.
	needsPassword := false
	for _, setting := range settings {
		if setting.Sensitive {
			needsPassword = true
			break
		}
	}
	if needsPassword {
		if err := s.Auth.CheckCurrentPassword(r.Context(), userID(r), req.Password, s.clientIP(r)); err != nil {
			switch {
			case errors.Is(err, auth.ErrRateLimited):
				user, _ := s.Store.UserByID(r.Context(), userID(r))
				seconds := int((s.Auth.LoginRetryAfter(user.Login, s.clientIP(r)) + time.Second - 1) / time.Second)
				if seconds < 1 {
					seconds = 1
				}
				w.Header().Set("Retry-After", fmt.Sprint(seconds))
				apiError(w, 429, "rate_limited", "rate limited")
			case errors.Is(err, auth.ErrInvalidCredentials):
				apiError(w, 403, "invalid_credentials", "the password is wrong")
			default:
				fail(w, err)
			}
			return
		}
	}

	// The new file keeps every value the file already holds and applies the
	// PUT's changes on top; the registry renders it with fresh comments.
	values := appconfig.FileValues()
	changed := map[string]bool{}
	for _, setting := range settings {
		key := setting.Table + "." + setting.Key
		before, had := values[key]
		after := req.Values[key]
		if !had || before != after {
			changed[key] = true
		}
		values[key] = after
	}
	if err := appconfig.WriteFile(appconfig.RenderFile(values)); err != nil {
		fail(w, err)
		return
	}
	if err := appconfig.Load(); err != nil {
		fail(w, err)
		return
	}
	restart := []string{}
	accessRisk := false
	for _, key := range keys {
		if !changed[key] {
			continue
		}
		setting, _ := appconfig.ByTable(key)
		if setting.Restart {
			restart = append(restart, key)
		}
		if setting.Table == "server" && (setting.Key == "bind" || setting.Key == "allow" || setting.Key == "port") ||
			setting.Table == "tls" && setting.Key == "port" {
			accessRisk = true
		}
	}
	answer := map[string]any{"saved": keys, "restart": restart, "file_path": mustConfigPath()}
	if accessRisk {
		answer["access_warning"] = "you may lose access from this device after restart"
	}
	writeJSON(w, 200, answer)
}

func mustConfigPath() string {
	path, err := appconfig.Path()
	if err != nil {
		return ""
	}
	return path
}
