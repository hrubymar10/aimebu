package processid

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// lstartLayout is the local-time shape ps prints for lstart, so an identity read through procfs compares with one written by
// the ps path.
const lstartLayout = "Mon Jan _2 15:04:05 2006"

// userHz is Linux procfs USER_HZ, the tick rate of /proc/<pid>/stat starttime. Every architecture Go supports uses 100.
const userHz = 100

// procStart reads pid's start from Linux /proc/<pid>/stat and renders it in the lstart shape. A missing, unreadable, short or
// malformed entry reports false rather than gone, so the caller falls through to its liveness check.
func procStart(pid int) (string, bool) {
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return "", false
	}
	ticks, ok := procStartTicks(string(data))
	if !ok {
		return "", false
	}
	btime, ok := procBootTime()
	if !ok {
		return "", false
	}
	seconds := btime + int64(ticks/userHz)
	return time.Unix(seconds, 0).In(time.Local).Format(lstartLayout), true
}

// procStartTicks reads field 22 (starttime, in USER_HZ ticks since boot) from /proc/<pid>/stat. The comm field can contain
// spaces and parentheses, so fields are counted after the last ')'.
func procStartTicks(stat string) (uint64, bool) {
	end := strings.LastIndexByte(stat, ')')
	if end < 0 || end+1 >= len(stat) {
		return 0, false
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) <= 19 {
		return 0, false
	}
	ticks, err := strconv.ParseUint(fields[19], 10, 64)
	if err != nil {
		return 0, false
	}
	return ticks, true
}

func procBootTime() (int64, bool) {
	data, err := os.ReadFile(filepath.Join(procRoot, "stat"))
	if err != nil {
		return 0, false
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "btime ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return 0, false
		}
		btime, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil || btime <= 0 {
			return 0, false
		}
		return btime, true
	}
	return 0, false
}
