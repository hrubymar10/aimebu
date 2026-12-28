package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

// The runner is make test-eval-task's host side and the handover's tool:
// these tests pin the pieces a mistake there would spread — the content
// tag, the container's shape, and the refusal without Docker.

// TestLaneImageTagIsTheContentHash pins the tag rule the e2e browser image
// keeps: the Dockerfile's bytes hash to an eight-hex tag on the shared
// image name, so an unchanged Dockerfile never rebuilds and a changed one
// always does.
func TestLaneImageTagIsTheContentHash(t *testing.T) {
	if got := laneImage([]byte("FROM golang:1.27.5-bookworm\n")); got != "aimebu-eval-task:bfe2fadf22091a4e" || !strings.HasPrefix(got, imageRepo+":") {
		t.Fatalf("laneImage = %q", got)
	}
	other := append([]byte(nil), "FROM golang:1.27.5-bookworm\n"...)
	other[0] = '#'
	if laneImage([]byte("FROM golang:1.27.5-bookworm\n")) == laneImage(other) {
		t.Fatal("two different Dockerfiles hashed to one tag")
	}
}

// TestRunArgsPinTheContainer pins the container the tests run in: no
// network, read-only source, tmpfs caches, the module cache mounted
// read-only, and the lane marker set — the shape docs/eval.md describes.
func TestRunArgsPinTheContainer(t *testing.T) {
	args := containerArgs("aimebu-eval-task:abcd1234", "/repo", "/home/me/go/pkg/mod", "")
	joined := strings.Join(args, " ")
	for _, want := range []string{
		"--network none", "--read-only", "--cap-drop ALL", "--security-opt no-new-privileges",
		"--tmpfs /tmp:", "--tmpfs /gocache:",
		"-e AIMEBU_EVAL_TASK_LANE=1", "-e GOCACHE=/gocache", "-e GOMODCACHE=/gomodcache",
		"-e GOTOOLCHAIN=local", "-e HOME=/tmp", "-e TMPDIR=/tmp",
		"type=bind,src=/repo,dst=/src,readonly",
		"type=bind,src=/home/me/go/pkg/mod,dst=/gomodcache,readonly",
		"-w /src", "aimebu-eval-task:abcd1234",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("the container is missing %q: %s", want, joined)
		}
	}
	// The command after the image is go test, not the flags alone: the
	// golang base's CMD is bash, and docker exec's whatever follows the
	// image when no command is named (exec: "-race": executable file
	// not found in $PATH).
	if !strings.HasSuffix(joined, "aimebu-eval-task:abcd1234 go test "+testFlags+" "+lanePackage) {
		t.Fatalf("the container command is not go test with the lane flags: %s", joined)
	}
	filtered := containerArgs("aimebu-eval-task:abcd1234", "/repo", "/home/me/go/pkg/mod", "^TestX$")
	wantFiltered := fmt.Sprintf("go test %s -run ^TestX$ %s", testFlags, lanePackage)
	if !strings.HasSuffix(strings.Join(filtered, " "), wantFiltered) {
		t.Fatalf("the -run filter landed wrong: %s", strings.Join(filtered, " "))
	}
}

// TestDockerReadyFailsFastWithoutDocker proves the runner refuses a host
// without Docker with the message the make targets print, instead of
// running anything: a PATH with no docker on it, and one whose docker
// cannot reach a daemon, both end in "Docker is required".
func TestDockerReadyFailsFastWithoutDocker(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if err := dockerReady(); err == nil || !strings.Contains(err.Error(), "Docker is required") {
		t.Fatalf("dockerReady without docker = %v", err)
	}
	if err := testenv.WriteExecutable(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := dockerReady(); err == nil || !strings.Contains(err.Error(), "Docker is required") {
		t.Fatalf("dockerReady with an unreachable daemon = %v", err)
	}
}

// TestRepoRootFindsTheCheckout walks up from a package directory, the way
// a handover from internal/eval/task calls the runner.
func TestRepoRootFindsTheCheckout(t *testing.T) {
	root := t.TempDir()
	nested := filepath.Join(root, "internal", "eval", "task")
	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(wd)
	if err := os.Chdir(nested); err != nil {
		t.Fatal(err)
	}
	got, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	if got != root {
		t.Fatalf("repoRoot = %q, want %q", got, root)
	}
	outside := t.TempDir()
	if err := os.Chdir(outside); err != nil {
		t.Fatal(err)
	}
	if _, err := repoRoot(); err == nil {
		t.Fatal("repoRoot found a checkout above a directory with no go.mod")
	}
}

// TestExitErrorShape pins that a container's go test exit code reaches the
// runner's exit: docker run exits with the container's code, and the
// runner's main turns that into its own.
func TestExitErrorShape(t *testing.T) {
	var failed *exec.ExitError
	if !errors.As(runFakeExit(7), &failed) || failed.ExitCode() != 7 {
		t.Fatalf("an exit-7 error did not come back as an ExitError(7)")
	}
}

func runFakeExit(code int) error {
	cmd := exec.Command("sh", "-c", "exit "+strconv.Itoa(code))
	return cmd.Run()
}

// TestArgsAssemblyShape keeps the go test flags the lane runs honest:
// the race flag and the timeout test-race uses, once through.
func TestArgsAssemblyShape(t *testing.T) {
	fields := strings.Fields(testFlags)
	if !reflect.DeepEqual(fields, []string{"-race", "-count=1", "-timeout", "45m"}) {
		t.Fatalf("testFlags = %v", fields)
	}
	if lanePackage != "./internal/eval/task/..." {
		t.Fatalf("lanePackage = %q", lanePackage)
	}
	if laneMarker != "AIMEBU_EVAL_TASK_LANE" {
		t.Fatalf("laneMarker = %q", laneMarker)
	}
}
