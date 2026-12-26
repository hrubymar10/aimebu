package codex

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	toml "github.com/pelletier/go-toml/v2"
)

// compactionConfigPath names the config whose declared model window a percentage setting resolves against: the
// launcher-reported Codex home for Docker turns (same source as otelForTurn and WarmAuthPath), and the host config
// next to authPath for native turns.
func compactionConfigPath(variant string, spec adapter.TurnSpec, authPath string) string {
	if variant == "docker" {
		if spec.LauncherCodexHome == "" || !filepath.IsAbs(spec.LauncherCodexHome) {
			return ""
		}
		return filepath.Join(spec.LauncherCodexHome, "config.toml")
	}
	if authPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(authPath), "config.toml")
}

// compactionLimitForTurn resolves the layered setting for a turn: an explicit token count needs no window, while a
// percentage needs a window declared in configPath. The unchanged instance default leaves a harness's native
// compaction behavior alone and returns zero.
func compactionLimitForTurn(spec adapter.TurnSpec, configPath string) int64 {
	if spec.Compaction == nil || adapter.IsDefaultCompactionSetting(spec.Compaction) {
		return 0
	}
	if spec.Compaction.Tokens > 0 {
		return adapter.ResolveCompactionSetting(spec.Compaction, 0)
	}
	if configPath == "" {
		return 0
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		return 0
	}
	var doc struct {
		ModelContextWindow int64 `toml:"model_context_window"`
	}
	if toml.Unmarshal(data, &doc) != nil {
		return 0
	}
	return adapter.ResolveCompactionSetting(spec.Compaction, doc.ModelContextWindow)
}

func compactionArgs(limit int64) []string {
	if limit <= 0 {
		return nil
	}
	return []string{"-c", "model_auto_compact_token_limit=" + fmt.Sprint(limit)}
}

// codexAutoCompactLimit is the context size Codex auto-compacts at, from the person's own config.toml `model_auto_compact_token_limit`
// (read read-only; the config next to their auth file, as readUserMCP reads it). Codex compacts well below a long-context model's
// window, so the window alone would place the memory bar far from the next compaction. A config that is missing, unreadable, or not
// valid TOML names no limit, and so does an absent value or one that is not a positive integer: the card falls back rather than guess.
// Only a process that actually loads that config.toml may report it: a Docker warm session's app-server reads the person's mounted
// config.toml (warm_docker.go), so its turns count the limit; a native turn runs with a private CODEX_HOME whose generated
// config.toml never carries it (the person's model, profile and approval settings never apply to a native turn, see user_mcp.go),
// and a cold Docker turn runs --ignore-user-config — neither may name a threshold the process never applies.
func codexAutoCompactLimit(authPath string) *int64 {
	if authPath == "" {
		return nil
	}
	data, err := os.ReadFile(filepath.Join(filepath.Dir(authPath), "config.toml"))
	if err != nil {
		return nil
	}
	var doc struct {
		ModelAutoCompactTokenLimit *int64 `toml:"model_auto_compact_token_limit"`
	}
	if toml.Unmarshal(data, &doc) != nil {
		return nil
	}
	if doc.ModelAutoCompactTokenLimit == nil || *doc.ModelAutoCompactTokenLimit <= 0 {
		return nil
	}
	return doc.ModelAutoCompactTokenLimit
}

// autoCompactLimit is the limit of the config the warm session's process runs with: the person's own config.toml for a containerized
// session, whose app-server reads it from the mounted home (warm_docker.go), and nothing for a native session, whose private
// CODEX_HOME holds a generated config.toml that never carries the person's model_auto_compact_token_limit (compaction.go).
func (w *codexWarmSession) autoCompactLimit() *int64 {
	if !w.containerized {
		return nil
	}
	return codexAutoCompactLimit(w.authPath)
}
