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
// A Docker turn is not read at all: the container ignores the person's config.toml (--ignore-user-config).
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

// autoCompactLimit is the limit of the config the warm session's process runs with: the person's own config.toml for a native
// session, nothing for a containerized one (the container ignores it; see compaction.go).
func (w *codexWarmSession) autoCompactLimit() *int64 {
	if w.containerized {
		return nil
	}
	return codexAutoCompactLimit(w.authPath)
}
