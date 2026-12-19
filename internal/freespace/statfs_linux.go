//go:build linux

package freespace

import "syscall"

func statfsMountName(*syscall.Statfs_t) string {
	return ""
}
