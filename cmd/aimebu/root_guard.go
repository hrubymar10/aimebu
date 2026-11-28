package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

var errV1RootWrite = errors.New("v1 data or an interrupted v1 move is present")
var errMixedV1RootWrite = errors.New("mixed v1/v2 database")

// refuseV1RootWrite protects a v1 installation until the server has moved its
// data into the cutover backup. CLI operations must not create v2 state in the
// live v1 tree, even when the caller bypasses an interactive confirmation.
func refuseV1RootWrite(root string) error { return refuseV1RootWriteWith(root, false) }

// refuseV1RootWriteHeld is refuseV1RootWrite for a caller that already holds server/.writer.lock (prune's recheck after it took the
// locks).
func refuseV1RootWriteHeld(root string) error { return refuseV1RootWriteWith(root, true) }

func refuseV1RootWriteWith(root string, lockHeld bool) error {
	pending, err := v1MovePendingWith(root, lockHeld)
	if err != nil {
		return err
	}
	if !pending {
		var mixed bool
		pending, mixed, err = classifyV1RootWith(root, lockHeld)
		if err != nil {
			return err
		}
		if mixed {
			if _, err := os.Lstat(filepath.Join(root, v1BackupName)); err == nil {
				return fmt.Errorf("refusing to write %s: %w; stop the v1 server, then restore the backup into a new folder (docs/migrating-from-v1.md, Roll back)", root, errMixedV1RootWrite)
			}
			return fmt.Errorf("refusing to write %s: %w; the database holds both v1 and v2 schemas and no %s backup exists to restore (docs/migrating-from-v1.md)", root, errMixedV1RootWrite, v1BackupName)
		}
	}
	if pending {
		return fmt.Errorf("refusing to write %s: %w; start the v2 server to finish cutover first", root, errV1RootWrite)
	}
	return nil
}

func reportSupervisorRootError(root string, err error) error {
	if errors.Is(err, errV1RootWrite) {
		return fmt.Errorf("this machine has aimebu v1 data in %s; set AIMEBU_CONFIG_DIR to a separate v2 root for the supervisor: %w", root, err)
	}
	return err
}

// oldDevelopmentRoot reports an earlier v2 install only while the caller uses
// the new default root. An empty legacy directory is not evidence of state.
func oldDevelopmentRoot() (string, bool) {
	if os.Getenv("AIMEBU_CONFIG_DIR") != "" {
		return "", false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	root := filepath.Join(home, ".aimebu2")
	for _, part := range []string{"server/aimebu.sqlite", "supervisor/machine.key", "supervisor/journal.sqlite", "switcher/state.json"} {
		if info, err := os.Stat(filepath.Join(root, part)); err == nil && !info.IsDir() {
			return root, true
		}
	}
	return "", false
}

func oldDevelopmentRootNotice() string {
	if root, ok := oldDevelopmentRoot(); ok {
		return fmt.Sprintf("v2 data found in %s; set AIMEBU_CONFIG_DIR=%s or move it", root, root)
	}
	return ""
}
