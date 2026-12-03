package claude

import (
	"os"
	"path/filepath"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/usages"
)

// The compaction threshold a Claude Code process compacts at is not its context window: Claude Code compacts as the context
// approaches an auto-compact window of its own, which is far below the window of a long-context model (a 1M-token model is
// compacted at 400k). The window comes from the agent's own configuration, read read-only, in this order (the first that
// names the agent's model wins):
//
//  1. settings.json's modelSettings.<model>.autoCompactWindow — the per-model /autocompact window configured in Claude Code;
//  2. settings.json's top-level autoCompactWindow — the same setting, not scoped to a model;
//  3. .claude.json's autoCompactWindowsCache (or auto_compact_windows) — the per-model auto-compact window Claude Code itself
//     was served, the one it compacts at when the person configured none.
//
// A value that is not a positive integer (absent, "auto", a fraction) names nothing. Model keys are matched exactly; an alias
// Claude Code would normalize is not found here, and the fallbacks apply. Nothing is ever written.
const claudeConfigMax = 1 << 20

// compactionSources is what one turn read from the agent's config dir, resolved per model at the result.
type compactionSources struct {
	configured map[string]*int64 // settings.json: model key -> autoCompactWindow
	topLevel   *int64            // settings.json: autoCompactWindow
	served     map[string]*int64 // .claude.json: model or "default" key -> served auto-compact window
}

// readCompactionSources reads the two configuration files of the launch's Claude state: settings.json in configDir, and the
// account-state .claude.json at accountFile. A config dir that cannot be named (a Docker turn's container config dir has no
// host path map), a missing file, an unparsable one, or one over claudeConfigMax contributes nothing: the turn reports no
// threshold rather than a guess, and the card falls back.
func readCompactionSources(configDir, accountFile string) *compactionSources {
	if configDir == "" {
		return nil
	}
	sources := &compactionSources{}
	if settings := readJSONFile(filepath.Join(configDir, "settings.json")); settings != nil {
		var parsed struct {
			AutoCompactWindow *int64 `json:"autoCompactWindow"`
			ModelSettings     map[string]struct {
				AutoCompactWindow *int64 `json:"autoCompactWindow"`
			} `json:"modelSettings"`
		}
		if json.Unmarshal(settings, &parsed) == nil {
			sources.topLevel = positive(parsed.AutoCompactWindow)
			sources.configured = map[string]*int64{}
			for model, settings := range parsed.ModelSettings {
				if window := positive(settings.AutoCompactWindow); window != nil {
					sources.configured[model] = window
				}
			}
			if len(sources.configured) == 0 {
				sources.configured = nil
			}
		}
	}
	var global []byte
	if accountFile != "" {
		global = readJSONFile(accountFile)
	}
	if global != nil {
		var parsed struct {
			AutoCompactWindowsCache map[string]json.RawMessage `json:"autoCompactWindowsCache"`
			AutoCompactWindows      map[string]json.RawMessage `json:"auto_compact_windows"`
		}
		if json.Unmarshal(global, &parsed) == nil {
			windows := parsed.AutoCompactWindowsCache
			if windows == nil {
				windows = parsed.AutoCompactWindows
			}
			if len(windows) > 0 {
				sources.served = map[string]*int64{}
				for key, raw := range windows {
					var value json.Number
					if json.Unmarshal(raw, &value) == nil {
						if window := positiveNumber(value); window != nil {
							sources.served[key] = window
						}
					}
				}
				if len(sources.served) == 0 {
					sources.served = nil
				}
			}
		}
	}
	if sources.configured == nil && sources.topLevel == nil && sources.served == nil {
		return nil
	}
	return sources
}

// accountFile is the host path of the .claude.json account-state file the launch's Claude state keeps, or "" when the
// launch's config dir cannot be named on the host. Claude Code keeps the file inside $CLAUDE_CONFIG_DIR when the launch
// sets that variable, and beside the home directory itself when it does not; usages.ClaudeAccountFile is the one definition
// of that rule (the usage email label reads the same file). A launcher that remaps CLAUDE_CONFIG_DIR into its container
// names the host spelling of the dir through configDir (hostConfigDir mapped it), so the override is taken from there when
// the two differ.
func accountFile(spec adapter.TurnSpec, configDir string, env []string) string {
	if configDir == "" {
		return ""
	}
	override := envValue(env, "CLAUDE_CONFIG_DIR")
	if spec.LauncherContainerized && override != "" && override != configDir {
		override = configDir
	}
	return usages.ClaudeAccountFile(override, envValue(env, "HOME"))
}

// thresholdFor is the auto-compact window the source named for model, in the read order above.
func (s *compactionSources) thresholdFor(model string) *int64 {
	if s == nil {
		return nil
	}
	if model != "" {
		if window, ok := s.configured[model]; ok {
			return window
		}
	}
	if s.topLevel != nil {
		return s.topLevel
	}
	if model != "" {
		if window, ok := s.served[model]; ok {
			return window
		}
	}
	if window, ok := s.served["default"]; ok {
		return window
	}
	return nil
}

func positive(window *int64) *int64 {
	if window == nil || *window <= 0 {
		return nil
	}
	return window
}

func positiveNumber(value json.Number) *int64 {
	number, err := value.Int64()
	if err != nil || number <= 0 {
		return nil
	}
	return &number
}

func readJSONFile(path string) []byte {
	data, err := os.ReadFile(path)
	if err != nil || len(data) > claudeConfigMax {
		return nil
	}
	if json.Valid(data) {
		return data
	}
	return nil
}
