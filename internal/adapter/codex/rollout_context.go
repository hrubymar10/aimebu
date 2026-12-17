package codex

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/goccy/go-json"
)

const (
	codexRolloutTailBytes     = 4 << 20
	codexRolloutMaxEntries    = 20000
	codexRolloutMaxDirEntries = 4096
	codexRolloutMaxDepth      = 16
)

func codexRolloutContext(home, threadID string) (used, window *int64) {
	if home == "" || threadID == "" || strings.ContainsAny(threadID, "/\\\x00") {
		return nil, nil
	}
	path := findCodexRollout(filepath.Join(home, "sessions"), threadID)
	if path == "" {
		return nil, nil
	}
	return scanCodexRolloutContext(path)
}

func findCodexRollout(sessionsDir, threadID string) string {
	suffix := "-" + threadID + ".jsonl"
	budget := codexRolloutMaxEntries
	var found string
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if found != "" || budget <= 0 || depth > codexRolloutMaxDepth {
			return
		}
		entries := readRolloutDir(dir, min(budget, codexRolloutMaxDirEntries))
		if len(entries) == 0 {
			return
		}
		budget -= len(entries)
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() > entries[j].Name() })
		for _, entry := range entries {
			if found != "" {
				return
			}
			if entry.Type()&os.ModeSymlink != 0 {
				continue
			}
			if entry.IsDir() {
				walk(filepath.Join(dir, entry.Name()), depth+1)
				continue
			}
			if !entry.Type().IsRegular() {
				continue
			}
			if strings.HasSuffix(entry.Name(), suffix) {
				found = filepath.Join(dir, entry.Name())
				return
			}
		}
	}
	walk(sessionsDir, 0)
	return found
}

func readRolloutDir(dir string, limit int) []os.DirEntry {
	if limit <= 0 {
		return nil
	}
	file, err := os.Open(dir)
	if err != nil {
		return nil
	}
	defer file.Close()
	entries, err := file.ReadDir(limit)
	if len(entries) == 0 && err != nil {
		return nil
	}
	return entries
}

func scanCodexRolloutContext(path string) (used, window *int64) {
	file, err := os.Open(path)
	if err != nil {
		return nil, nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return nil, nil
	}
	start := int64(0)
	if info.Size() > codexRolloutTailBytes {
		start = info.Size() - codexRolloutTailBytes
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return nil, nil
	}
	data, err := io.ReadAll(io.LimitReader(file, codexRolloutTailBytes))
	if err != nil || len(data) == 0 {
		return nil, nil
	}
	if start > 0 {
		first := bytes.IndexByte(data, '\n')
		if first < 0 {
			return nil, nil
		}
		data = data[first+1:]
	}
	for end := len(data); end > 0; {
		index := bytes.LastIndexByte(data[:end], '\n')
		var line []byte
		if index >= 0 {
			line, end = data[index+1:end], index
		} else {
			line, end = data[:end], 0
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		var entry struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(line, &entry) != nil {
			return nil, nil
		}
		if entry.Type == "compacted" {
			return nil, nil
		}
		if entry.Type != "event_msg" || len(entry.Payload) == 0 {
			continue
		}
		var kind struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(entry.Payload, &kind) != nil {
			return nil, nil
		}
		if kind.Type == "context_compacted" {
			return nil, nil
		}
		if kind.Type != "token_count" {
			continue
		}
		var payload struct {
			Info *struct {
				Last struct {
					InputTokens *int64 `json:"input_tokens"`
				} `json:"last_token_usage"`
				ModelContextWindow json.RawMessage `json:"model_context_window"`
			} `json:"info"`
		}
		if json.Unmarshal(entry.Payload, &payload) != nil || payload.Info == nil ||
			payload.Info.Last.InputTokens == nil || *payload.Info.Last.InputTokens <= 0 {
			return nil, nil
		}
		value := *payload.Info.Last.InputTokens
		used = &value
		if n, ok := positiveJSONInt(payload.Info.ModelContextWindow); ok {
			value := n
			window = &value
		}
		return used, window
	}
	return nil, nil
}

func positiveJSONInt(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return 0, false
	}
	var value int64
	if json.Unmarshal(trimmed, &value) != nil || value <= 0 {
		return 0, false
	}
	return value, true
}
