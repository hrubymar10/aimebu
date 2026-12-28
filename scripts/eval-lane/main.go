// The host side of make test-eval-task: build the eval-lane image once
// (scripts/eval-lane/Dockerfile, tagged by its content hash the way the
// e2e browser image is), then run internal/eval/task's tests inside it —
// no network, read-only source, a tmpfs for the build cache, the host's
// module cache mounted read-only, and the lane marker
// (AIMEBU_EVAL_TASK_LANE) set so the tests know they run where every
// fixture toolchain exists. Before the run the host fills the module
// cache the container reads (the container has no network), and the cache
// path comes from the go command itself.
//
// A handover from a toolchain-dependent test (internal/eval/task,
// lane_test.go) re-runs exactly one test: it passes -run with that test's
// name, and this program is otherwise the same run make test-eval-task
// makes.
//
// Docker is required, and there is no fallback: the same rule make
// test-web and make e2e keep. make test-eval-task checks docker and its
// daemon before calling this program; a handover from inside go test
// cannot, so the check happens here too.
package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// laneMarker is the environment variable the lane sets inside its
// container; internal/eval/task's tests read it (LaneEnv there) to tell
// "the image lost a toolchain" from "this host has none".
const laneMarker = "AIMEBU_EVAL_TASK_LANE"

// imageRepo is the local image name. The tag is the Dockerfile's content
// hash, so a Dockerfile change rebuilds and an unchanged one reuses.
const imageRepo = "aimebu-eval-task"

// lanePackage is what the lane runs, and testArgs the flags: the race
// flag and the timeout the host's test-race target uses, once through.
const (
	lanePackage = "./internal/eval/task/..."
	testFlags   = "-race -count=1 -timeout 45m"
)

// probeWait is how long docker info may take: an unreachable daemon must
// fail the run with a line, not hang it.
const probeWait = time.Minute

func main() {
	code, err := run(os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintln(os.Stderr, "make test-eval-task:", err)
	}
	if code != 0 {
		os.Exit(code)
	}
	if err != nil {
		os.Exit(1)
	}
}

// run does the whole job and reports the go test exit code the container
// ended with, so make and a handover see the tests' own verdict.
func run(stdout, stderr io.Writer) (int, error) {
	if runtime.GOOS == "windows" {
		return 0, fmt.Errorf("the eval lane runs on POSIX hosts only, and this is %s", runtime.GOOS)
	}
	root, err := repoRoot()
	if err != nil {
		return 0, err
	}
	if err := dockerReady(); err != nil {
		return 0, err
	}
	file := filepath.Join(root, "scripts", "eval-lane", "Dockerfile")
	contents, err := os.ReadFile(file)
	if err != nil {
		return 0, err
	}
	image := laneImage(contents)
	if err := ensureImage(image, file, filepath.Dir(file), stdout, stderr); err != nil {
		return 0, err
	}
	// The container runs with no network and a read-only module cache, so
	// the host fills the cache first: the same go, the same cache, and an
	// error here is the run's error, not a mystery inside the container.
	if out, err := goCommand(root, "mod", "download").CombinedOutput(); err != nil {
		return 0, fmt.Errorf("go mod download (the lane mounts the module cache read-only, so the host fills it): %v: %s", err, out)
	}
	out, err := goCommand(root, "env", "GOMODCACHE").Output()
	if err != nil {
		return 0, fmt.Errorf("reading the module cache path: %v: %s", err, out)
	}
	modcache := strings.TrimSpace(string(out))
	if modcache == "" {
		return 0, fmt.Errorf("go env GOMODCACHE answered nothing, and the lane mounts it read-only")
	}
	var runFilter string
	flag.StringVar(&runFilter, "run", "", "go test -run pattern inside the lane (a handover re-runs one test)")
	flag.Parse()
	args := containerArgs(image, root, modcache, runFilter)
	fmt.Fprintf(stderr, "eval-lane: running %s in %s (--network none, read-only source, module cache read-only)\n", strings.Join(goTestWords(runFilter), " "), image)
	container := exec.Command("docker", args...)
	container.Stdout, container.Stderr = stdout, stderr
	if err := container.Run(); err != nil {
		var failed *exec.ExitError
		if errors.As(err, &failed) {
			return failed.ExitCode(), fmt.Errorf("the lane's go test failed")
		}
		return 0, fmt.Errorf("running the lane container: %v", err)
	}
	return 0, nil
}

// laneImage is the image tag the Dockerfile's bytes hash to: the e2e
// browser image's rule, so an unchanged Dockerfile never rebuilds and a
// changed one always does.
func laneImage(contents []byte) string {
	digest := sha256.Sum256(contents)
	return fmt.Sprintf("%s:%x", imageRepo, digest[:8])
}

// dockerReady refuses to run without Docker, with the message the make
// targets print: an unavailable daemon fails the run, it never falls back.
func dockerReady() error {
	ctx, cancel := context.WithTimeout(context.Background(), probeWait)
	defer cancel()
	probe := exec.CommandContext(ctx, "docker", "info")
	probe.Stdout, probe.Stderr = nil, nil
	if err := probe.Run(); err != nil {
		return fmt.Errorf("Docker is required: install Docker and start its daemon (docker info failed: %v)", err)
	}
	return nil
}

// ensureImage builds the lane image unless its content tag is already
// local, streaming the build's output: the first run pulls the pinned
// bases and installs TypeScript, later runs reuse the image.
func ensureImage(image, file, dir string, stdout, stderr io.Writer) error {
	check := exec.Command("docker", "images", "-q", image)
	output, err := check.CombinedOutput()
	if err != nil {
		return fmt.Errorf("inspecting the lane image: %v: %s", err, output)
	}
	if strings.TrimSpace(string(output)) != "" {
		fmt.Fprintln(stdout, "eval-lane: cached image", image)
		return nil
	}
	fmt.Fprintln(stdout, "eval-lane: building image", image)
	build := exec.Command("docker", "build", "-f", file, "-t", image, dir)
	build.Stdout, build.Stderr = stdout, stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("building the lane image: %v", err)
	}
	return nil
}

// runArgs is the container the tests run in: the source read-only, the
// build cache and the temporary directory on tmpfs, the host's module
// cache mounted read-only, no network, no added privileges, and the lane
// marker set. Nothing is installed on the host or into the checkout.
func runArgs(image, root, modcache string) []string {
	return []string{
		"run", "--rm",
		"--network", "none",
		"--read-only",
		"--cap-drop", "ALL",
		"--security-opt", "no-new-privileges",
		// exec on the tmpfs mounts: docker's --tmpfs defaults to noexec,
		// and go test must execute the test binary it compiles into the
		// cache (fork/exec .../task.test: permission denied). The size is
		// above the server's 3 GiB disk refusal level: a case's scratch
		// server runs inside /tmp (TMPDIR), and a spawn on a volume with
		// less free space than the refusal level is refused with disk_full
		// (409) — a 2 GiB tmpfs could never admit a case worker.
		"--tmpfs", "/tmp:rw,size=12g,mode=1777,exec",
		"--tmpfs", "/gocache:rw,size=8g,mode=1777,exec",
		"-u", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"-e", "HOME=/tmp",
		"-e", "TMPDIR=/tmp",
		"-e", "GOCACHE=/gocache",
		"-e", "GOMODCACHE=/gomodcache",
		// The image's go serves the go directive go.mod names; a toolchain
		// download would need the network the lane does not have.
		"-e", "GOTOOLCHAIN=local",
		"-e", laneMarker + "=1",
		"--mount", "type=bind,src=" + root + ",dst=/src,readonly",
		"--mount", "type=bind,src=" + modcache + ",dst=/gomodcache,readonly",
		"-w", "/src",
		image,
	}
}

// containerArgs is the full docker argv: the container shape from
// runArgs, then the command — go test is named after the image because
// the golang base's CMD is bash, and docker exec's whatever follows the
// image when no command is named —, the flags, an optional -run filter
// and the package.
func containerArgs(image, root, modcache, runFilter string) []string {
	return append(runArgs(image, root, modcache), goTestWords(runFilter)...)
}

// goTestWords is the command the container runs: go test is named after
// the image (see containerArgs), the flags, an optional -run filter and
// the package. The progress line prints these words, so what it shows is
// what runs.
func goTestWords(runFilter string) []string {
	words := append([]string{"go", "test"}, strings.Fields(testFlags)...)
	if runFilter != "" {
		words = append(words, "-run", runFilter)
	}
	return append(words, lanePackage)
}

// goCommand runs the host's go tool in the checkout.
func goCommand(root string, args ...string) *exec.Cmd {
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	return cmd
}

// repoRoot is the checkout the runner belongs to, found from the working
// directory: a make call runs at the root, a handover from the package.
func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod above %s: run the lane from the checkout", dir)
		}
		dir = parent
	}
}
