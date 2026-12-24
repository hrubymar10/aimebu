//go:build !linux

package processid

// procStart has no procfs source outside Linux; Darwin and the other platforms use the ps query alone.
func procStart(int) (string, bool) { return "", false }
