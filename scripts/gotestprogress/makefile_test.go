package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// The Makefile is read by every make call, on machines that have no node (the web tests run in Docker, so `make test-full` needs Docker, Go and make,
// and nothing else). A $(shell ...) in it runs when make reads the file, before any target, so one that calls node breaks every target there. These
// tests keep node out of the parts of the Makefile that are read, and check the CPU-count defaults against a getconf that says what the test wants.

// makeTool finds make, or skips: a test machine without it has nothing to check.
func makeTool(t *testing.T) string {
	t.Helper()
	path, err := exec.LookPath("make")
	if err != nil {
		t.Skip("make is not installed")
	}
	return path
}

// runMake runs make in the repository root with PATH made of one directory that holds make and the given extra tools, so anything else (node, go,
// docker) is not found. It returns what make wrote to stdout and stderr.
func runMake(t *testing.T, extra map[string]string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	bin := t.TempDir()
	if err := os.Symlink(makeTool(t), filepath.Join(bin, "make")); err != nil {
		t.Fatal(err)
	}
	for name, script := range extra {
		if err := testenv.WriteExecutable(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("make", append([]string{"--no-print-directory"}, args...)...)
	cmd.Dir = filepath.Join("..", "..")
	cmd.Env = append(os.Environ(), "PATH="+bin)
	// A value the person's shell set would win over the Makefile's default: take the ones under test out. So are the variables a parent make leaves
	// in the environment of what it runs (the gate runs `make -C <dir> test-full`, and this test is in that run): with MAKELEVEL and MAKEFLAGS set,
	// make prints "Entering directory" lines around its output and looks for the parent's job server, and the test would be about the parent.
	cmd.Env = withoutEnv(cmd.Env, "NCPU", "GO_TEST_SHARDS", "UI_JOBS", "MAKELEVEL", "MAKEFLAGS", "MFLAGS", "MAKEOVERRIDES", "GNUMAKEFLAGS")
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func withoutEnv(env []string, names ...string) []string {
	var kept []string
next:
	for _, entry := range env {
		for _, name := range names {
			if strings.HasPrefix(entry, name+"=") {
				continue next
			}
		}
		kept = append(kept, entry)
	}
	return kept
}

func TestMakeTestFullReadsTheMakefileWithoutNode(t *testing.T) {
	// getconf is the one tool the Makefile asks for to count CPUs; with only it and make on PATH, a node call or any other missing tool is an error.
	stdout, stderr, err := runMake(t, map[string]string{"getconf": "echo 16"}, "-n", "test-full")
	if err != nil || stderr != "" {
		t.Fatalf("make -n test-full with no node on PATH: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "test-full-locked") {
		t.Fatalf("make -n test-full printed no locked suite:\n%s", stdout)
	}
	locked, stderr, err := runMake(t, map[string]string{"getconf": "echo 16"}, "-n", "test-full-locked")
	if err != nil || stderr != "" || !strings.Contains(locked, "go vet") {
		t.Fatalf("make -n test-full-locked missed Go checks: %v\nstderr: %s\nstdout: %s", err, stderr, locked)
	}
	// A dry run prints recipes and does not start them, and make builds the environment of a recipe only when it starts one, which is when an
	// exported variable (GO_TEST_SHARDS) is expanded and a $(shell) in it runs. So start one: a recipe that does nothing.
	noop := filepath.Join(t.TempDir(), "noop.mk")
	if err := os.WriteFile(noop, []byte("noop: ; @echo \"ok\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, stderr, err := runMake(t, map[string]string{"getconf": "echo 16"}, "-f", "Makefile", "-f", noop, "noop"); err != nil || stderr != "" || strings.TrimSpace(out) != "ok" {
		t.Fatalf("starting a recipe with no node on PATH: %v\nstdout: %s\nstderr: %s", err, out, stderr)
	}
	// The recipes of the Go checks are Go only. (test-web's recipe names node in its local branch, which is text until WEB_TEST_RUNNER=local picks it.)
	goOnly, stderr, err := runMake(t, map[string]string{"getconf": "echo 16"}, "-n", "fmt-check", "vet", "test-race")
	if err != nil || stderr != "" {
		t.Fatalf("make -n fmt-check vet test-race: %v\nstderr: %s", err, stderr)
	}
	if regexp.MustCompile(`(^|[\s;&|(])node(\s|$)`).MatchString(goOnly) {
		t.Fatalf("a Go check calls node:\n%s", goOnly)
	}
}

func TestNoShellCallInTheMakefileUsesNode(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
	if err != nil {
		t.Fatal(err)
	}
	// A $(shell ...) runs whenever the variable it is in is expanded: for an exported or := variable, every make call.
	for number, line := range strings.Split(string(data), "\n") {
		if strings.Contains(line, "$(shell") && regexp.MustCompile(`\bnode\b`).MatchString(line) {
			t.Errorf("Makefile line %d runs node when make reads the file: %s", number+1, line)
		}
	}
}

func TestMakefileDefaultsFollowTheCPUCount(t *testing.T) {
	printer := filepath.Join(t.TempDir(), "print.mk")
	if err := os.WriteFile(printer, []byte("print-%: ; @echo \"$($*)\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// What getconf says, and what the Makefile then makes of it: the shards only from 8 CPUs, UI jobs a quarter of them within 1 to 4, and anything
	// that is not a whole number as 1 CPU.
	shards := "internal/server=4,internal/store=3,cmd/aimebu=2"
	for _, tc := range []struct{ getconf, ncpu, shards, jobs string }{
		{"echo 18", "18", shards, "4"},
		{"echo 8", "8", shards, "2"},
		{"echo 7", "7", "", "1"},
		{"echo 2", "2", "", "1"},
		{"echo undefined", "1", "", "1"},
		{"exit 1", "1", "", "1"}, // no getconf answer and no sysctl: one CPU
	} {
		got := map[string]string{}
		for _, name := range []string{"NCPU", "GO_TEST_SHARDS", "UI_JOBS"} {
			stdout, stderr, err := runMake(t, map[string]string{"getconf": tc.getconf}, "-s", "-f", filepath.Join("Makefile"), "-f", printer, "print-"+name)
			if err != nil || stderr != "" {
				t.Fatalf("getconf %q, %s: %v\nstderr: %s", tc.getconf, name, err, stderr)
			}
			got[name] = strings.TrimSpace(stdout)
		}
		if got["NCPU"] != tc.ncpu || got["GO_TEST_SHARDS"] != tc.shards || got["UI_JOBS"] != tc.jobs {
			t.Errorf("getconf %q: NCPU %q, GO_TEST_SHARDS %q, UI_JOBS %q; want %q, %q, %q", tc.getconf, got["NCPU"], got["GO_TEST_SHARDS"], got["UI_JOBS"], tc.ncpu, tc.shards, tc.jobs)
		}
	}
}

// The checks above run inside `make test-full`, which is a make: its environment carries MAKELEVEL, MAKEFLAGS (with -w, which makes a sub-make print
// "Entering directory") and a job server it hands to children. A child make must not take those for its own, or its output is the parent's business.
func TestTheChecksDoNotDependOnAParentMake(t *testing.T) {
	t.Setenv("MAKELEVEL", "1")
	t.Setenv("MAKEFLAGS", "w -j4 --jobserver-auth=3,4")
	t.Setenv("MFLAGS", "-w -j4")
	t.Setenv("GNUMAKEFLAGS", "-w")
	noop := filepath.Join(t.TempDir(), "noop.mk")
	if err := os.WriteFile(noop, []byte("noop: ; @echo \"ok\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := runMake(t, map[string]string{"getconf": "echo 16"}, "-f", "Makefile", "-f", noop, "noop")
	if err != nil || strings.TrimSpace(out) != "ok" || stderr != "" {
		t.Fatalf("with a parent make's variables in the environment: %v\nstdout: %q\nstderr: %q", err, out, stderr)
	}
}

// The helper is built into tmp/<gohostos>-<gohostarch>/, keyed by the platform the `go` on PATH reports for the machine it runs on. The old shared
// tmp/gotestprogress made a Linux gate exec a macOS Mach-O an earlier Mac build had left there (the Makefile rule saw it as up to date). These
// checks run make in a scratch copy of the tree, with a fake foreign helper with the exec bit planted at the old path that writes a marker next
// to itself if anything execs it.

// goHostWords reports what the real go answers to the Makefile's parse-time `go env GOHOSTOS GOHOSTARCH`.
func goHostWords(t *testing.T) (string, string) {
	t.Helper()
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go is not installed")
	}
	out, err := exec.Command(goTool, "env", "GOHOSTOS", "GOHOSTARCH").Output()
	if err != nil {
		t.Fatalf("go env GOHOSTOS GOHOSTARCH: %v", err)
	}
	words := strings.Fields(string(out))
	if len(words) != 2 {
		t.Fatalf("go env GOHOSTOS GOHOSTARCH printed %d words, want 2: %q", len(words), strings.TrimSpace(string(out)))
	}
	return words[0], words[1]
}

// scratchTree copies the files a build of the helper needs into a scratch directory, and plants the fake at the old shared path.
func scratchTree(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	for _, name := range []string{"Makefile", "go.mod", "go.sum"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(scratch, "scripts", "gotestprogress"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(scratch, "tmp"), 0o755); err != nil {
		t.Fatal(err)
	}
	sources, err := filepath.Glob(filepath.Join(root, "scripts", "gotestprogress", "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, source := range sources {
		data, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(scratch, "scripts", "gotestprogress", filepath.Base(source)), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// A fake a Mac could have left at the old shared path: an executable that marks itself when anything execs it.
	if err := testenv.WriteExecutable(filepath.Join(scratch, "tmp", "gotestprogress"), []byte("#!/bin/sh\n: > \"$0.was-execed\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return scratch
}

// scratchBin builds the tool directory of a scratch make run: symlinks to the named real tools, plus the given scripts (a go stub answers what
// the Makefile's parse-time call and its recipe ask). The rest of the machine, node included, stays off PATH.
func scratchBin(t *testing.T, real []string, scripts map[string]string) string {
	t.Helper()
	bin := t.TempDir()
	for _, name := range real {
		path, err := exec.LookPath(name)
		if err != nil {
			t.Skipf("%s is not installed", name)
		}
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range scripts {
		if err := testenv.WriteExecutable(filepath.Join(bin, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return bin
}

// runMakeIn runs make in a scratch tree with PATH holding only the scratch tool directory (see scratchBin), plus the given extra environment.
// It returns what make wrote to stdout and stderr.
func runMakeIn(t *testing.T, dir, bin string, extraEnv []string, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command("make", append([]string{"--no-print-directory"}, args...)...)
	cmd.Dir = dir
	env := append(os.Environ(), "PATH="+bin, "GOTOOLCHAIN=local", "GOPROXY=off")
	env = append(env, extraEnv...)
	env = withoutEnv(env, "NCPU", "GO_TEST_SHARDS", "UI_JOBS", "MAKELEVEL", "MAKEFLAGS", "MFLAGS", "MAKEOVERRIDES", "GNUMAKEFLAGS")
	cmd.Env = env
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func TestTheHelperBuildsIntoAPerPlatformDirectory(t *testing.T) {
	hostos, hostarch := goHostWords(t)
	scratch := scratchTree(t)
	bin := scratchBin(t, []string{"make", "go", "getconf", "mkdir", "sh", "uname"}, nil)
	if _, stderr, err := runMakeIn(t, scratch, bin, nil, "-s", "tmp/"+hostos+"-"+hostarch+"/gotestprogress"); err != nil || stderr != "" {
		t.Fatalf("make on the per-platform helper target: %v\nstderr: %s", err, stderr)
	}
	if _, err := os.Stat(filepath.Join(scratch, "tmp", hostos+"-"+hostarch, "gotestprogress")); err != nil {
		t.Fatalf("the helper was not built at the per-platform path: %v", err)
	}
	if _, err := os.Stat(filepath.Join(scratch, "tmp", "gotestprogress.was-execed")); err == nil {
		t.Fatal("the fake at the old shared path was exec'd")
	}
	fake, err := os.ReadFile(filepath.Join(scratch, "tmp", "gotestprogress"))
	if err != nil || !strings.Contains(string(fake), "was-execed") {
		t.Fatalf("the fake at the old shared path changed: %v", err)
	}
	// A dry run of the tests names the helper only at its per-platform path.
	plan, _, err := runMakeIn(t, scratch, bin, nil, "-n", "test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "tmp/"+hostos+"-"+hostarch+"/gotestprogress") {
		t.Fatalf("make -n test does not name the per-platform helper:\n%s", plan)
	}
	if strings.Contains(plan, "tmp/gotestprogress") {
		t.Fatalf("make -n test still names the shared old path:\n%s", plan)
	}
}

func TestTheHelperPathIgnoresACrossCompileGOOS(t *testing.T) {
	hostos, hostarch := goHostWords(t)
	// A cross-compile setting must differ from the host's own values, or on a Mac the correct host path is already tmp/darwin-<arch>/ and the
	// absence check below would fail although the Makefile behaved right.
	foreignos, foreignarch := "darwin", "arm64"
	if hostos == "darwin" {
		foreignos, foreignarch = "linux", hostarch
		if hostarch == "arm64" {
			foreignarch = "amd64"
		}
	}
	scratch := scratchTree(t)
	bin := scratchBin(t, []string{"make", "go", "getconf", "mkdir", "sh", "uname"}, nil)
	// The helper runs on the machine that built it, so a cross-compile GOOS in the environment must not move its path, and the recipe must pin
	// the host values for the build, or an exported GOOS would rebuild the bug.
	plan, _, err := runMakeIn(t, scratch, bin, []string{"GOOS=" + foreignos, "GOARCH=" + foreignarch}, "-n", "test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "tmp/"+hostos+"-"+hostarch+"/gotestprogress") {
		t.Fatalf("a cross-compile GOOS moved the helper path:\n%s", plan)
	}
	if strings.Contains(plan, "tmp/"+foreignos+"-") {
		t.Fatalf("a cross-compile GOOS named a %s path:\n%s", foreignos, plan)
	}
	if !strings.Contains(plan, "GOOS="+hostos+" GOARCH="+hostarch+" go build") {
		t.Fatalf("the recipe does not pin the host platform for the build:\n%s", plan)
	}
}

func TestTheHelperPathFollowsTheHostTheGoToolReports(t *testing.T) {
	hostos, hostarch := goHostWords(t)
	// The stub must report a host different from the real one, or on a Mac reporting darwin is the real host and the absence check below (and
	// the build-path distinction) would say nothing about following the reported host.
	stubos, stubarch := "darwin", "arm64"
	if hostos == "darwin" {
		stubos, stubarch = "linux", hostarch
		if hostarch == "arm64" {
			stubarch = "amd64"
		}
	}
	scratch := scratchTree(t)
	// A go that answers the parse-time call for the stubbed host and builds by writing the -o file: the helper's path must follow what go
	// reports for its host, not what the machine running make is.
	bin := scratchBin(t, []string{"make", "getconf", "mkdir", "sh"}, map[string]string{"go": `if [ "$1" = env ]; then
	printf '` + stubos + `\n` + stubarch + `\n'
	exit 0
fi
while [ "$#" -gt 0 ]; do
	if [ "$1" = -o ]; then
		printf '#!/bin/sh\necho stub\n' > "$2"
		exit 0
	fi
	shift
done
exit 2`})
	plan, _, err := runMakeIn(t, scratch, bin, nil, "-n", "test")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(plan, "tmp/"+stubos+"-"+stubarch+"/gotestprogress") {
		t.Fatalf("a go that reports a %s host did not put the helper at tmp/%s-%s/gotestprogress:\n%s", stubos, stubos, stubarch, plan)
	}
	if strings.Contains(plan, "tmp/"+hostos+"-") {
		t.Fatalf("the helper path names the machine's platform beside a go that reports another:\n%s", plan)
	}
	if _, stderr, err := runMakeIn(t, scratch, bin, nil, "-s", "tmp/"+stubos+"-"+stubarch+"/gotestprogress"); err != nil || stderr != "" {
		t.Fatalf("make on the stubbed %s host: %v\nstderr: %s", stubos, err, stderr)
	}
	if _, err := os.Stat(filepath.Join(scratch, "tmp", stubos+"-"+stubarch, "gotestprogress")); err != nil {
		t.Fatalf("the helper was not built at the stubbed %s path: %v", stubos, err)
	}
}

func TestTheHelperPathFallsBackWhenGoIsMissing(t *testing.T) {
	// make reads the Makefile before any target, also on a machine without go (the Makefile checks above run make without it): the parse-time
	// `go env` must stay silent and the path must fall back, never to tmp//gotestprogress.
	stdout, stderr, err := runMake(t, map[string]string{"getconf": "echo 16"}, "-n", "test")
	if err != nil || stderr != "" {
		t.Fatalf("make -n test with no go on PATH: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "tmp/unknown/gotestprogress") {
		t.Fatalf("make -n test without go named no fallback path:\n%s", stdout)
	}
	if strings.Contains(stdout, "tmp//gotestprogress") {
		t.Fatalf("make -n test without go left an empty platform in the path:\n%s", stdout)
	}
	// A go that answers only one word (an odd build of the tool, or a stub half answering) must fall back too, or the path becomes
	// tmp/<os>-/gotestprogress: the fallback needs both words. The run needs the scratch tree (go.mod and the source) plus make, getconf and
	// the stub go, and nothing else on PATH, so the one-word answer cannot hide behind a real go.
	scratch := scratchTree(t)
	bin := scratchBin(t, []string{"make", "getconf"}, map[string]string{"go": "printf 'linux\\n'"})
	stdout, stderr, err = runMakeIn(t, scratch, bin, nil, "-n", "test")
	if err != nil || stderr != "" {
		t.Fatalf("make -n test with a one-word go: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "tmp/unknown/gotestprogress") {
		t.Fatalf("a one-word go env answer did not fall back:\n%s", stdout)
	}
	if strings.Contains(stdout, "tmp/linux-") {
		t.Fatalf("a one-word go env answer left a half platform in the path:\n%s", stdout)
	}
}
