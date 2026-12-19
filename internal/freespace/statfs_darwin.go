//go:build darwin

package freespace

import "syscall"

func statfsMountName(stat *syscall.Statfs_t) string {
	raw := stat.Mntonname[:]
	n := 0
	for n < len(raw) && raw[n] != 0 {
		n++
	}
	buf := make([]byte, n)
	for i := 0; i < n; i++ {
		buf[i] = byte(raw[i])
	}
	return string(buf)
}
