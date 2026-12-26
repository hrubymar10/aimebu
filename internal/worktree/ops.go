package worktree

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/processid"
)

const (
	operationMarkerDir    = ".ops"
	operationMarkerSuffix = ".json"
	operationTempPrefix   = ".tmp-"
)

const operationMarkerDirectoryRetryLimit = 128

var (
	afterDirectoryMkdir = func(string) {}
	// createOperationTemp, renameOperationTemp and readOperationDir are seams for tests to inject the macOS
	// directory-removal race (EINVAL from creating, renaming or reading in a directory another goroutine is removing),
	// which Linux cannot produce.
	createOperationTemp = os.CreateTemp
	renameOperationTemp = os.Rename
	readOperationDir    = os.ReadDir
	// processState is a seam for tests to inject an operation marker owner's state without depending on the host's ps or procfs.
	processState = processid.State
)

// operationMarker is one mutating worktree operation's ownership record under .aimebu/worktrees/.ops. The pid and its start
// string let another operation tell a live owner from a dead one and from a later process that reused the pid.
type operationMarker struct {
	Op           string `json:"op"`
	Target       string `json:"target"`
	PID          int    `json:"pid"`
	ProcessStart string `json:"process_start"`
	Nonce        string `json:"nonce"`
	path         string
	dirInfo      os.FileInfo
}

// beginOperation writes an atomic marker for a mutating operation before it changes anything, so a destructive operation can
// refuse while another operation on an overlapping target is live. The caller must remove the marker when the operation ends.
func beginOperation(root, op, target string) (*operationMarker, error) {
	nonce, err := newOperationNonce()
	if err != nil {
		return nil, err
	}
	pid := os.Getpid()
	marker := &operationMarker{
		Op:           op,
		Target:       filepath.Clean(target),
		PID:          pid,
		ProcessStart: processid.Start(pid),
		Nonce:        nonce,
	}
	data, err := json.Marshal(marker)
	if err != nil {
		return nil, err
	}
	for attempt := 0; ; attempt++ {
		retry := attempt < operationMarkerDirectoryRetryLimit
		opsRoot, err := ensureOperationDirectory(root)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && retry {
				if info, rootErr := os.Lstat(root); rootErr == nil && info.IsDir() {
					continue
				}
			}
			return nil, err
		}
		opsInfo, err := os.Lstat(opsRoot)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) && retry {
				if info, rootErr := os.Lstat(root); rootErr == nil && info.IsDir() {
					continue
				}
			}
			return nil, err
		}
		temp, err := createOperationTemp(opsRoot, operationTempPrefix+nonce+"-*")
		if err != nil {
			if retry && operationDirectoryRetryable(opsRoot, opsInfo, err) {
				continue
			}
			removeEmptyOperationDirectory(opsRoot, opsInfo)
			return nil, err
		}
		tempPath := temp.Name()
		if _, err := temp.Write(data); err != nil {
			_ = temp.Close()
			_ = os.Remove(tempPath)
			removeEmptyOperationDirectory(opsRoot, opsInfo)
			return nil, err
		}
		if err := temp.Sync(); err != nil {
			_ = temp.Close()
			_ = os.Remove(tempPath)
			removeEmptyOperationDirectory(opsRoot, opsInfo)
			return nil, err
		}
		if err := temp.Close(); err != nil {
			_ = os.Remove(tempPath)
			removeEmptyOperationDirectory(opsRoot, opsInfo)
			return nil, err
		}
		finalPath := filepath.Join(opsRoot, nonce+operationMarkerSuffix)
		if err := renameOperationTemp(tempPath, finalPath); err != nil {
			_ = os.Remove(tempPath)
			if retry && operationDirectoryRetryable(opsRoot, opsInfo, err) {
				continue
			}
			removeEmptyOperationDirectory(opsRoot, opsInfo)
			return nil, err
		}
		marker.path = finalPath
		marker.dirInfo = opsInfo
		return marker, nil
	}
}

func (m *operationMarker) remove() {
	if m != nil && m.path != "" {
		_ = os.Remove(m.path)
		removeEmptyOperationDirectory(filepath.Dir(m.path), m.dirInfo)
	}
}

// removeEmptyOperationDirectory tries to remove opsRoot when the path still names the directory the marker was written
// into, so cleanup after a failed write or remove does not normally delete a fresh .ops another operation recreated at
// the same path. It compares os.SameFile alone, so a reused inode can defeat that check, but os.Remove only removes an
// empty directory.
func removeEmptyOperationDirectory(opsRoot string, expected os.FileInfo) {
	if expected == nil {
		return
	}
	current, err := os.Lstat(opsRoot)
	if err != nil || !os.SameFile(expected, current) {
		return
	}
	_ = os.Remove(opsRoot)
}

// operationDirectoryGoneOrReplaced decides the retry after a failed CreateTemp, rename or directory read by rechecking
// the directory: on macOS (APFS) creating, renaming or reading an entry in a directory another goroutine is removing at
// that moment can fail with EINVAL, where Linux returns ENOENT.
func operationDirectoryGoneOrReplaced(opsRoot string, expected os.FileInfo) bool {
	current, err := os.Lstat(opsRoot)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	return expected == nil || !os.SameFile(expected, current)
}

// operationDirectoryRetryable reports whether a failed .ops directory operation is the removal race that a bounded
// retry heals. It does not rely on os.SameFile alone: a removed and recreated directory may be assigned the freed inode
// number, making the identity check see one directory, and an EINVAL or ENOENT from the race still needs a retry.
func operationDirectoryRetryable(opsRoot string, expected os.FileInfo, err error) bool {
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, os.ErrNotExist) {
		return true
	}
	return operationDirectoryGoneOrReplaced(opsRoot, expected)
}

// ensureOperationDirectory creates .aimebu/worktrees/.ops without following a symlinked .aimebu or worktrees parent.
func ensureOperationDirectory(root string) (string, error) {
	for _, path := range []string{filepath.Join(root, ".aimebu"), filepath.Join(root, ".aimebu", "worktrees")} {
		if err := ensureRealDirectory(path); err != nil {
			return "", err
		}
	}
	opsRoot := filepath.Join(root, ".aimebu", "worktrees", operationMarkerDir)
	if err := ensureRealDirectory(opsRoot); err != nil {
		return "", err
	}
	return opsRoot, nil
}

func ensureRealDirectory(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if err := os.Mkdir(path, 0700); err != nil {
			if !errors.Is(err, os.ErrExist) {
				return err
			}
		} else {
			afterDirectoryMkdir(path)
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return problem("unsafe_path", ".aimebu worktree parent must be a real directory")
	}
	return nil
}

func newOperationNonce() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(raw[:]), nil
}

// checkActiveOperations refuses with worktree_operation_active when a marker for an overlapping target belongs to a live
// process with the recorded start, or when the process state cannot be determined. Markers whose owner is gone or whose pid
// was reused by a process with a different start are stale and are cleaned. The operation's own marker is excluded.
func checkActiveOperations(opsRoot string, own *operationMarker) error {
	for attempt := 0; ; attempt++ {
		retry := attempt < operationMarkerDirectoryRetryLimit
		opsInfo, err := os.Lstat(opsRoot)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		entries, err := readOperationDir(opsRoot)
		if err != nil {
			// The same directory-removal race beginOperation handles: a concurrent operation can remove or replace .ops
			// between the marker write and this read, and on macOS read then fails with EINVAL rather than ENOENT. Recheck
			// the directory identity and the transient errno before deciding; a replaced .ops is read again so its new
			// markers are seen.
			if retry && operationDirectoryRetryable(opsRoot, opsInfo, err) {
				continue
			}
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			name := entry.Name()
			if strings.HasPrefix(name, operationTempPrefix) || !strings.HasSuffix(name, operationMarkerSuffix) {
				continue
			}
			path := filepath.Join(opsRoot, name)
			data, err := os.ReadFile(path)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return problem("worktree_operation_active", "cannot read a worktree operation marker that may belong to an active operation: "+name)
			}
			var marker operationMarker
			if err := json.Unmarshal(data, &marker); err != nil {
				return problem("worktree_operation_active", "an unreadable worktree operation marker may belong to an active operation: "+name)
			}
			if own != nil && marker.Nonce == own.Nonce {
				continue
			}
			if marker.Nonce == "" || marker.PID <= 0 || marker.Target == "" {
				return problem("worktree_operation_active", "a worktree operation marker is incomplete and may belong to an active operation: "+name)
			}
			if own != nil && !operationTargetsOverlap(own.Target, marker.Target) {
				continue
			}
			state, start := processState(marker.PID)
			switch state {
			case processid.StartKnown:
				if marker.ProcessStart == "" || start == marker.ProcessStart {
					return operationActiveError(marker)
				}
				_ = os.Remove(path)
			case processid.StartGone:
				_ = os.Remove(path)
			default:
				return problem("worktree_operation_active", fmt.Sprintf("cannot tell whether another worktree operation (%s on %s, pid %d) is still running", marker.Op, marker.Target, marker.PID))
			}
		}
		return nil
	}
}

// liveOperationTargets returns the targets named by live operation markers under opsRoot, for the leftover-trash sweep: a trash
// directory that overlaps one of them is left alone. An unreadable, incomplete or unknown-owner marker keeps the caller from
// sweeping anything (the error is returned; when unsure, keep). A gone .ops is no markers, and a read race is retried with the
// same errno-and-directory-identity retry as checkActiveOperations.
func liveOperationTargets(opsRoot string) ([]string, error) {
	for attempt := 0; ; attempt++ {
		retry := attempt < operationMarkerDirectoryRetryLimit
		opsInfo, err := os.Lstat(opsRoot)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		entries, err := readOperationDir(opsRoot)
		if err != nil {
			if retry && operationDirectoryRetryable(opsRoot, opsInfo, err) {
				continue
			}
			if errors.Is(err, os.ErrNotExist) {
				return nil, nil
			}
			return nil, err
		}
		var targets []string
		for _, entry := range entries {
			name := entry.Name()
			if entry.IsDir() || strings.HasPrefix(name, operationTempPrefix) || !strings.HasSuffix(name, operationMarkerSuffix) {
				continue
			}
			data, err := os.ReadFile(filepath.Join(opsRoot, name))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			var marker operationMarker
			if err := json.Unmarshal(data, &marker); err != nil {
				return nil, err
			}
			if marker.Nonce == "" || marker.PID <= 0 || marker.Target == "" {
				return nil, errors.New("incomplete worktree operation marker")
			}
			state, start := processState(marker.PID)
			switch state {
			case processid.StartKnown:
				if marker.ProcessStart == "" || start == marker.ProcessStart {
					targets = append(targets, marker.Target)
				}
			case processid.StartGone:
			default:
				return nil, errors.New("cannot tell whether a worktree operation marker owner is still running")
			}
		}
		return targets, nil
	}
}

func operationActiveError(marker operationMarker) error {
	return problem("worktree_operation_active", fmt.Sprintf("another worktree operation (%s on %s, pid %d) is active", marker.Op, marker.Target, marker.PID))
}

func operationTargetsOverlap(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	return underFolder(a, b) || underFolder(b, a)
}

// projectWorktreeRoot names the main worktree root whose .aimebu/worktrees folder holds the operation markers, even when
// path is a linked worktree (as for a reclaim whose path is the worktree being cleaned).
func projectWorktreeRoot(ctx context.Context, path string) (string, error) {
	output, err := git(ctx, path, "worktree", "list", "--porcelain")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(output, "\n") {
		if !strings.HasPrefix(line, "worktree ") {
			continue
		}
		root := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		if resolved, err := filepath.EvalSymlinks(root); err == nil {
			root = resolved
		}
		return filepath.Clean(root), nil
	}
	return "", errors.New("git worktree list did not name a worktree")
}
