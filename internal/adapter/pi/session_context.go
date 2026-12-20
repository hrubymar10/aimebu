package pi

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/goccy/go-json"

	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// storedSessionTokens reports the size in tokens of the stored native session a turn would resume: the prompt of the
// newest measured model request in the session's file. Each assistant message the session records carries the usage of
// the request that produced it, so the last usage entry is the session's current size, and the prompt is the uncached
// input plus the cache reads and writes it names. ok is false when the session has no file, no measured usage, or one
// whose counts are all zero: the pre-turn oversized-session check then cannot run, and the named silent-exit evidence
// is the backstop.
func storedSessionTokens(sessionDir, sessionID string) (int64, bool) {
	if sessionID == "" || strings.ContainsAny(sessionID, `*?[\`) {
		return 0, false // a handle with a glob metacharacter must not widen the search
	}
	matches, err := filepath.Glob(filepath.Join(sessionDir, "*_"+sessionID+".jsonl"))
	if err != nil || len(matches) == 0 {
		return 0, false
	}
	sort.Slice(matches, func(i, j int) bool { // a resumed session may have several files: the newest holds its state
		return statTime(matches[i]).After(statTime(matches[j]))
	})
	return sessionFileTokens(matches[0])
}

// statTime is a file's modification time, zero when it cannot be read.
func statTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

// sessionFileTokens reads one session file and reports its newest measured prompt size.
func sessionFileTokens(path string) (int64, bool) {
	file, err := os.Open(path)
	if err != nil {
		return 0, false
	}
	defer file.Close()
	var last int64
	decoder := json.NewDecoder(file)
	for {
		var entry struct {
			Message *struct {
				Usage *struct {
					Input      *int64 `json:"input"`
					CacheRead  *int64 `json:"cacheRead"`
					CacheWrite *int64 `json:"cacheWrite"`
				} `json:"usage"`
			} `json:"message"`
		}
		if err := decoder.Decode(&entry); err != nil {
			break // the end of the stream, or a malformed entry: what was measured before it stands
		}
		if entry.Message == nil || entry.Message.Usage == nil {
			continue
		}
		size := int64(0)
		for _, count := range []*int64{entry.Message.Usage.Input, entry.Message.Usage.CacheRead, entry.Message.Usage.CacheWrite} {
			if count != nil && *count > 0 {
				size += *count
			}
		}
		if size > 0 {
			last = size
		}
	}
	if last <= 0 {
		return 0, false
	}
	return last, true
}

// oversizeSessionError is the error a failed pre-turn compaction returns. It names the stored session's size and the
// model's declared window, and it is phrased so adapter.ContextOverflow classifies it: a session that cannot fit cannot
// be resumed or retried, so the store continues the agent on a fresh native session with the overflow handoff, the way
// it continues an overflow the harness itself reported.
func oversizeSessionError(used, window int64, cause error) error {
	return adapter.ClassifyError(fmt.Errorf("the stored native session (%d tokens) exceeds the model's context window (%d tokens) and compaction failed: %w",
		used, window, cause), adapter.ErrContextOverflowCompactionFailed)
}
