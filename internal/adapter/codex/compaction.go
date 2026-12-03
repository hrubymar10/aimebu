package codex

import (
	"os"
	"path/filepath"

	toml "github.com/pelletier/go-toml/v2"
)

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
