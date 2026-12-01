package supervisor

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/telemetry"
)

var dockerUsage = regexp.MustCompile(`^\s*([\d.]+)\s*([KMGT]?i?B)\b`)

// dockerMemory is what the machine Docker runs on has and the containers use, in bytes: the total memory of the Docker host (the VM, on a
// Mac) from `docker info`, and the sum of what every running container uses from `docker stats`. A warm Docker process's memory is the
// container's, so the supervisor's own figures (the host's) do not show it.
func dockerMemory() (used, total int64, err error) {
	out, err := dockerOutput("info", "--format", "{{.MemTotal}}")
	if err != nil {
		return 0, 0, err
	}
	total, err = strconv.ParseInt(strings.TrimSpace(out), 10, 64)
	if err != nil || total <= 0 {
		return 0, 0, errors.New("docker did not report its memory")
	}
	stats, err := dockerOutput("stats", "--no-stream", "--format", "{{.MemUsage}}")
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(stats, "\n") {
		if bytes, ok := parseDockerSize(strings.SplitN(line, "/", 2)[0]); ok {
			used += bytes
		}
	}
	return used, total, nil
}

func dockerOutput(args ...string) (string, error) {
	return dockerOutputWithin(15*time.Second, args...)
}

func dockerOutputWithin(limit time.Duration, args ...string) (string, error) {
	// The context bounds the call itself: the exec package starts its kill watcher inside Start, after the process
	// exists, so the timeout cannot race the process's creation (a Kill from a timer branch read cmd.Process while
	// Start could still be setting it, a race the start-failure daemon probe's tests exposed).
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	done := make(chan struct{})
	var out []byte
	var err error
	// A docker call that never answers is ended by the context above; a panic in it would end the supervisor,
	// so it is reported (when telemetry is on) and raised again as always (telemetry.Go).
	telemetry.Go(context.Background(), func() { out, err = cmd.Output(); close(done) })
	<-done
	if err != nil && ctx.Err() != nil {
		return "", errors.New("docker did not answer in time")
	}
	return string(out), err
}

// parseDockerSize reads a size as `docker stats` prints it ("123.4MiB", "1.2GiB", "980kB").
func parseDockerSize(text string) (int64, bool) {
	m := dockerUsage.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return 0, false
	}
	value, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	unit := map[string]float64{"B": 1, "KB": 1e3, "KIB": 1 << 10, "MB": 1e6, "MIB": 1 << 20, "GB": 1e9, "GIB": 1 << 30, "TB": 1e12, "TIB": 1 << 40}[strings.ToUpper(m[2])]
	if unit == 0 {
		return 0, false
	}
	return int64(value * unit), true
}
