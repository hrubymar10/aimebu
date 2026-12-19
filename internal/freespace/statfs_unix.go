//go:build darwin || linux

package freespace

import (
	"os"
	"syscall"
)

// volumeStat carries one statfs reading in bytes.
type volumeStat struct {
	free  int64
	total int64
	mount string
}

func statfs(path string) (volumeStat, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(path, &stat); err != nil {
		return volumeStat{}, err
	}
	return volumeStat{
		free:  int64(stat.Bavail) * int64(stat.Bsize),
		total: int64(stat.Blocks) * int64(stat.Bsize),
		mount: statfsMountName(&stat),
	}, nil
}

type fileDevice struct{ sys uint64 }

func (f fileDevice) device() uint64 { return f.sys }

func osStat(path string) (fileDevice, error) {
	info, err := os.Stat(path)
	if err != nil {
		return fileDevice{}, err
	}
	raw, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fileDevice{}, os.ErrInvalid
	}
	return fileDevice{sys: uint64(raw.Dev)}, nil
}
