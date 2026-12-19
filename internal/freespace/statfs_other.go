//go:build !darwin && !linux

package freespace

import "errors"

// volumeStat carries one statfs reading in bytes.
type volumeStat struct {
	free  int64
	total int64
	mount string
}

// statfs cannot read a volume on a platform the project does not build for;
// the caller treats the failure as an unreadable volume, never as a refusal.
func statfs(string) (volumeStat, error) {
	return volumeStat{}, errors.New("statfs is not implemented on this platform")
}

type fileDevice struct{}

func (fileDevice) device() uint64 { return 0 }

func osStat(string) (fileDevice, error) {
	return fileDevice{}, errors.New("device numbers are not available on this platform")
}
