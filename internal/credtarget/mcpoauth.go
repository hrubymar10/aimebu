package credtarget

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/atomicfile"
)

// claudeMCPSection is the object of .credentials.json that holds the OAuth logins of
// the user's MCP servers, keyed by server. It is not part of the Claude account login
// and not owned by a profile: a login made to an MCP server must survive a profile
// switch, so the switcher carries it from the live file to the profile it activates.
const claudeMCPSection = "mcpOAuth"

// MCPMerge is the outcome of MergeClaudeMCPOAuth.
type MCPMerge struct {
	// Merged is the incoming document with the live MCP logins merged in; identical to
	// the incoming bytes when there was nothing to carry.
	Merged []byte
	// Conflicts are the server keys present on both sides with different content. The
	// live side won for each. Keys only, never values.
	Conflicts []string
	// Replaced reports that the incoming document's own mcpOAuth section was unusable
	// (not an object) and was replaced by the live one.
	Replaced bool
}

// LosesIncoming reports whether the merge overwrote content the incoming document had,
// which is when the caller must keep a copy of the incoming bytes first.
func (m MCPMerge) LosesIncoming() bool { return len(m.Conflicts) > 0 || m.Replaced }

// MergeClaudeMCPOAuth carries the MCP OAuth logins of live (the active, running
// credential file) into incoming (the full credential of the profile being activated):
// the union of both maps, and where the same server key holds different content the
// live entry wins (it is the session the user was just using; freshness is deliberately
// not inferred from expiry). Every other member of incoming, the account login above
// all, is kept byte for byte, so no refresh token of the live account reaches the
// incoming profile.
//
// A live document without a usable mcpOAuth section has nothing to carry: incoming is
// returned unchanged and no error is raised. An unreadable live mcpOAuth section is an
// error, which the caller reports and then switches without carrying anything.
func MergeClaudeMCPOAuth(incoming, live []byte) (MCPMerge, error) {
	liveEntries, err := claudeMCPEntries(live)
	if err != nil {
		return MCPMerge{}, fmt.Errorf("live credentials: %w", err)
	}
	if liveEntries == nil || len(liveEntries.members) == 0 {
		return MCPMerge{Merged: incoming}, nil
	}
	doc, err := parseObject(incoming)
	if err != nil {
		return MCPMerge{}, fmt.Errorf("incoming credentials: %w", err)
	}
	var result MCPMerge
	var section *object
	if raw, ok := doc.value(claudeMCPSection); ok && !isJSONNull(raw) {
		if section, err = parseObject(raw); err != nil {
			section = nil
			result.Replaced = true
		}
	}
	if section == nil {
		doc.set(claudeMCPSection, liveEntries.bytes())
		result.Merged = doc.bytes()
		return result, nil
	}
	for _, m := range liveEntries.members {
		have, ok := section.value(m.name)
		switch {
		case !ok:
			section.set(m.name, m.value)
		case !sameJSON(have, m.value):
			section.set(m.name, m.value)
			result.Conflicts = append(result.Conflicts, m.name)
		}
	}
	sort.Strings(result.Conflicts)
	doc.set(claudeMCPSection, section.bytes())
	result.Merged = doc.bytes()
	return result, nil
}

// ClaudeMCPOnly reduces a Claude credential document to its MCP OAuth logins: the
// account login and every other member are dropped. ok is false when the document has
// no usable mcpOAuth entries (absent, null, empty, unreadable), in which case there is
// nothing to keep and the caller removes the file as it always did.
//
// It is what a live file becomes when the active profile switches to an empty one: the
// outgoing account's tokens must go, the user's MCP logins must not.
func ClaudeMCPOnly(data []byte) (only []byte, ok bool) {
	entries, err := claudeMCPEntries(data)
	if err != nil || entries == nil || len(entries.members) == 0 {
		return nil, false
	}
	return []byte(`{"` + claudeMCPSection + `":` + string(entries.bytes()) + "}\n"), true
}

// claudeMCPEntries returns the parsed mcpOAuth object of a credential document, nil
// when the document has none (missing member, null or empty file). A document or
// section that is present but not an object is an error.
func claudeMCPEntries(data []byte) (*object, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	doc, err := parseObject(data)
	if err != nil {
		return nil, err
	}
	raw, ok := doc.value(claudeMCPSection)
	if !ok || isJSONNull(raw) {
		return nil, nil
	}
	entries, err := parseObject(raw)
	if err != nil {
		return nil, errors.New("mcpOAuth is not a JSON object")
	}
	return entries, nil
}

func isJSONNull(raw []byte) bool { return string(bytes.TrimSpace(raw)) == "null" }

// sameJSON reports whether two JSON values are the same apart from insignificant whitespace.
func sameJSON(a, b []byte) bool {
	var ca, cb bytes.Buffer
	if json.Compact(&ca, a) != nil || json.Compact(&cb, b) != nil {
		return bytes.Equal(a, b)
	}
	return bytes.Equal(ca.Bytes(), cb.Bytes())
}

// HeldLock is a Claude lock directory a caller holds across several steps
// (Writer.LockStorage, Writer.LockRefresh). Check reports ErrLockLost once the
// lock can no longer be considered exclusively ours — its heartbeat failed, or
// the lock directory on disk is gone or belongs to another holder — so the
// caller can refuse to read or write the credentials it no longer excludes
// others from. Release lets go of the lock and reports whether it was lost while
// held; a lost lock's directory is never removed, it belongs to whoever holds it
// now.
type HeldLock struct {
	lock *storageLock
}

// Check reports whether the lock is still exclusively ours (see HeldLock).
func (h *HeldLock) Check() error { return h.lock.check() }

// Release lets go of the lock and reports whether it was lost while held, and
// any error of the removal itself other than the directory already being gone
// (the removal is made safe against a successor's takeover, see storageLock).
func (h *HeldLock) Release() (lost bool, err error) { return h.lock.release() }

// LockStorage takes Claude's `<dir>/.storage-write.lock` for a caller that has to hold it
// across several steps (the switcher reading and replacing the live file). dir must exist.
// Call Check before every step that reads the credentials to decide on and every step
// that writes them, and refuse the step on ErrLockLost: the lock may have been taken over
// while the caller stalled. Release lets go of the lock and reports whether it was lost
// while held, in which case the exclusion was not guaranteed for the whole time.
func (w *Writer) LockStorage(dir string) (*HeldLock, error) {
	lock, err := w.lockStorage(dir)
	if err != nil {
		return nil, err
	}
	return &HeldLock{lock: lock}, nil
}

// LockRefresh takes Claude's `<dir>/.oauth_refresh.lock`, the lock a Claude process holds while it refreshes its OAuth token, the same way LockStorage
// takes the storage-write lock. The switcher holds it across the file swap so a refresh in flight finishes before the swap and a new one starts after
// it: Claude re-reads the file before every refresh, so it then refreshes the incoming account's token, never the outgoing one's. When both are
// taken, this one comes first (Claude's own order). dir must exist.
func (w *Writer) LockRefresh(dir string) (*HeldLock, error) {
	lock, err := w.lockDir(dir, OAuthRefreshLockPath)
	if err != nil {
		return nil, err
	}
	return &HeldLock{lock: lock}, nil
}

// ClearTarget removes the account login from t. A Claude target keeps its MCP OAuth
// logins (ClaudeMCPOnly) and is removed outright only when it has none; every other
// target is removed. A target that is already gone is cleared. It never destroys an
// unimported login: a refresh token on disk returns ErrRefreshTokenPresent and changes
// nothing. The Claude check and rewrite run under the storage-write lock, so an MCP
// login the CLI writes meanwhile is not lost; a lock that is no longer ours aborts the
// clear with ErrLockLost before the file is touched.
//
// The clear is conditional: the file that was read is snapshotted (existence
// and the SHA-256 of its contents) and the removal or the MCP-only rewrite is
// abandoned with ErrTargetChanged when the file changed in between — a clear
// never deletes or rewrites a file it did not inspect. A clear does not retry:
// the caller decides whether the file's new state still warrants clearing.
// The window between the check and the removal is not closed; a change landing
// inside it can still be removed. A live credential symlink is followed, never
// replaced: the rewrite or the removal lands on the file the link resolves to
// (an already-missing dangling target is a no-op) and the link stays.
func (w *Writer) ClearTarget(t Target) (err error) {
	if t.Tool != ToolClaude && t.Tool != ToolCodex {
		return fmt.Errorf("credtarget: unknown tool %q", t.Tool)
	}
	var lock *storageLock
	if t.Tool == ToolClaude {
		dir := filepath.Dir(t.Path)
		if _, statErr := os.Stat(dir); statErr == nil {
			held, lockErr := w.lockStorage(dir)
			if lockErr != nil {
				return lockErr
			}
			lock = held
			defer func() {
				lost, relErr := lock.release()
				if err == nil {
					if relErr != nil {
						err = relErr
					} else if lost {
						err = ErrLockLost
					}
				}
			}()
		}
	}
	if w.afterLock != nil {
		w.afterLock()
	}
	// The lock we hold may no longer be ours (a stalled hold lets a contender take
	// the stale directory over): refuse to work from a lock we do not own, before
	// anything is read or removed.
	if lock != nil {
		if checkErr := lock.check(); checkErr != nil {
			return checkErr
		}
	}
	existing, readErr := os.ReadFile(t.Path)
	switch {
	case errors.Is(readErr, fs.ErrNotExist):
		return nil
	case readErr != nil:
		return fmt.Errorf("%s: cannot check for an unimported login: %w", t.ID, readErr)
	case refreshTokenOnDisk(t.Tool, existing):
		return fmt.Errorf("%w: %s", ErrRefreshTokenPresent, t.Path)
	}
	snap := atomicfile.SnapshotOf(existing)
	// The mutation to perform: a Claude target that holds MCP OAuth logins keeps
	// them and is rewritten to its reduced form; one already in that form is
	// left alone; every other target is removed.
	var only []byte
	rewrite := false
	if t.Tool == ToolClaude {
		if reduced, ok := ClaudeMCPOnly(existing); ok {
			if bytes.Equal(reduced, existing) {
				return nil
			}
			only, rewrite = reduced, true
		}
	}
	// Last look before the mutating action: the lock must still be ours, or the
	// clear is aborted leaving the target as it was. The beforeWrite hook runs
	// after it, so the invariant of Writer.beforeWrite — right before the file
	// is published or removed, after the last guard checks — holds here too.
	if lock != nil {
		if checkErr := lock.check(); checkErr != nil {
			return checkErr
		}
	}
	if w.beforeWrite != nil {
		w.beforeWrite()
	}
	if rewrite {
		return mapChanged(atomicfile.Publish(t.Path, snap, only, atomicfile.Options{Mode: 0o600, FollowSymlinks: true}), t.Path)
	}
	if rmErr := atomicfile.Remove(t.Path, snap, atomicfile.RemoveOptions{FollowSymlinks: true}); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
		return mapChanged(rmErr, t.Path)
	}
	return nil
}
