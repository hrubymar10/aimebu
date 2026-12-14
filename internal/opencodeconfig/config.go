// Package opencodeconfig reads the OpenCode config of the machine a turn runs on: the custom providers it declares and, per model, the token
// limits it gives them. The config is read live, every time a turn starts (and when the Providers page or `aimebu doctor` asks), and is never
// copied into aimebu's storage: the person's own opencode.json[c] stays the single source of truth, so an edit there reaches the next turn
// with no aimebu change.
package opencodeconfig

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/goccy/go-json"
)

// envReference is what an OpenCode config writes for a key it reads from the environment; any other text is the key itself.
var envReference = regexp.MustCompile(`^\{env:([A-Z][A-Z0-9_]{0,63})\}$`)

// MaxBytes is the largest config that is read. A bigger file is refused rather than parsed: the providers of a half-read config would be
// worse than a clear error.
const MaxBytes = 1 << 20

// Model is one model a provider declares. ContextTokens is the window the config gives it, and 0 when the config gives none: a turn on such a
// model fails to start (the supervisor refuses it, the doctor check and the Providers page flag it), never falling back to a larger point.
type Model struct {
	ID            string
	Name          string
	ContextTokens int
	OutputTokens  int
}

// MissingLimitKeys names the keys a model the config gives no context limit has to be given: limit.context, and limit.output too when the config
// declares no output limit either. The turn start (supervisor), the doctor check and the Providers page name the same keys.
func (m Model) MissingLimitKeys() string {
	if m.OutputTokens <= 0 {
		return "limit.context and limit.output"
	}
	return "limit.context"
}

// Provider is one custom provider the config declares.
type Provider struct {
	ID        string
	Name      string
	NPM       string
	BaseURL   string
	KeyEnv    string // the variable a "{env:NAME}" key refers to; empty when the config gives no such reference
	InlineKey bool   // the key is written into the config as text: it is reported, never copied
	Models    []Model
}

// Config is one read of the person's config.
type Config struct {
	Path        string // the file that was read; empty when none of the candidates exists
	ShortPath   string // the same path with the home folder shown as ~, for a message a person reads
	Providers   map[string]Provider
	ProviderIDs []string // the ids, sorted
}

// Files are the places OpenCode keeps the person's own config, in the order it prefers them: under XDG_CONFIG_HOME when it is an absolute
// path, then under ~/.config.
func Files() []string {
	var dirs []string
	if base := os.Getenv("XDG_CONFIG_HOME"); filepath.IsAbs(base) {
		dirs = append(dirs, filepath.Join(base, "opencode"))
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".config", "opencode"))
	}
	var files []string
	for _, dir := range dirs {
		files = append(files, filepath.Join(dir, "opencode.json"), filepath.Join(dir, "opencode.jsonc"))
	}
	return files
}

// Read reads the first candidate that exists. A machine with no OpenCode config answers an empty Config, not an error: the person may not
// have written one, and aimebu then has no custom provider to offer.
func Read(files []string) (Config, error) {
	for _, path := range files {
		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		config := Config{Path: path, ShortPath: ShortPath(path), Providers: map[string]Provider{}}
		if info.Size() > MaxBytes {
			return Config{}, fmt.Errorf("%s is larger than %d bytes", config.ShortPath, MaxBytes)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return Config{}, fmt.Errorf("%s could not be read", config.ShortPath)
		}
		if err := config.parse(data); err != nil {
			return Config{}, fmt.Errorf("%s is not a config OpenCode can read: %v", config.ShortPath, err)
		}
		return config, nil
	}
	return Config{Providers: map[string]Provider{}}, nil
}

func (c *Config) parse(data []byte) error {
	var parsed struct {
		Provider map[string]struct {
			NPM     string `json:"npm"`
			Name    string `json:"name"`
			Options struct {
				BaseURL string `json:"baseURL"`
				APIKey  any    `json:"apiKey"`
			} `json:"options"`
			Models map[string]struct {
				Name  string `json:"name"`
				Limit struct {
					Context int `json:"context"`
					Output  int `json:"output"`
				} `json:"limit"`
			} `json:"models"`
		} `json:"provider"`
	}
	if err := json.Unmarshal(StripJSONC(data), &parsed); err != nil {
		return err
	}
	for id, p := range parsed.Provider {
		provider := Provider{ID: id, Name: p.Name, NPM: p.NPM, BaseURL: p.Options.BaseURL, Models: []Model{}}
		switch key := p.Options.APIKey.(type) {
		case nil:
		case string:
			if match := envReference.FindStringSubmatch(key); match != nil {
				provider.KeyEnv = match[1]
			} else if key != "" {
				provider.InlineKey = true
			}
		default:
			provider.InlineKey = true
		}
		ids := make([]string, 0, len(p.Models))
		for model := range p.Models {
			ids = append(ids, model)
		}
		sort.Strings(ids)
		for _, model := range ids {
			m := p.Models[model]
			name := m.Name
			if name == "" {
				name = model
			}
			provider.Models = append(provider.Models, Model{ID: model, Name: name, ContextTokens: m.Limit.Context, OutputTokens: m.Limit.Output})
		}
		c.Providers[id] = provider
		c.ProviderIDs = append(c.ProviderIDs, id)
	}
	sort.Strings(c.ProviderIDs)
	return nil
}

// ShortPath shows a path under the home folder as ~/…, which is all a person needs to find the file.
func ShortPath(path string) string {
	if home, err := os.UserHomeDir(); err == nil && home != "" && strings.HasPrefix(path, home+string(filepath.Separator)) {
		return "~" + strings.TrimPrefix(path, home)
	}
	return path
}

// StripJSONC turns JSON with comments and trailing commas (what OpenCode's config allows) into plain JSON. Text inside strings is left alone.
func StripJSONC(in []byte) []byte {
	out := make([]byte, 0, len(in))
	for i := 0; i < len(in); i++ {
		c := in[i]
		switch {
		case c == '"':
			start := i
			for i++; i < len(in); i++ {
				if in[i] == '\\' {
					i++
				} else if in[i] == '"' {
					break
				}
			}
			end := i + 1
			if end > len(in) {
				end = len(in)
			}
			out = append(out, in[start:end]...)
		case c == '/' && i+1 < len(in) && in[i+1] == '/':
			for i < len(in) && in[i] != '\n' {
				i++
			}
			out = append(out, '\n')
		case c == '/' && i+1 < len(in) && in[i+1] == '*':
			i += 2
			for i+1 < len(in) && !(in[i] == '*' && in[i+1] == '/') {
				i++
			}
			i++
			out = append(out, ' ')
		case c == ',':
			// A comma followed only by whitespace or comments and then a closing bracket is a trailing one.
			j := i + 1
			for j < len(in) {
				switch {
				case in[j] == ' ' || in[j] == '\t' || in[j] == '\n' || in[j] == '\r':
					j++
				case in[j] == '/' && j+1 < len(in) && in[j+1] == '/':
					for j < len(in) && in[j] != '\n' {
						j++
					}
				case in[j] == '/' && j+1 < len(in) && in[j+1] == '*':
					j += 2
					for j+1 < len(in) && !(in[j] == '*' && in[j+1] == '/') {
						j++
					}
					j += 2
				default:
					goto decided
				}
			}
		decided:
			if j < len(in) && (in[j] == '}' || in[j] == ']') {
				continue
			}
			out = append(out, c)
		default:
			out = append(out, c)
		}
	}
	return out
}
