package gitenv_test

import (
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/gitenv"
	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestMain(m *testing.M) { testenv.Main(m) }

func TestRepositoryVarsAreLocalVarsWithoutConfigCarriers(t *testing.T) {
	got := append([]string(nil), gitenv.RepositoryVars...)
	want := append([]string(nil), gitenv.LocalVars...)
	for _, drop := range []string{"GIT_CONFIG_COUNT", "GIT_CONFIG_PARAMETERS"} {
		found := false
		for i, name := range want {
			if name == drop {
				want = append(want[:i], want[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("gitenv.LocalVars does not name %s", drop)
		}
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("gitenv.RepositoryVars = %v, want gitenv.LocalVars without GIT_CONFIG_COUNT and GIT_CONFIG_PARAMETERS = %v", got, want)
	}
}

func TestRepositoryVarListsInBuildAndScriptsMatch(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	want := append([]string(nil), gitenv.RepositoryVars...)
	sort.Strings(want)
	wantText := strings.Join(want, ",")
	re := regexp.MustCompile(`GIT_[A-Z0-9_]+`)

	checkFile := func(path string) int {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		checked := 0
		for _, line := range strings.Split(string(data), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "#") || !strings.Contains(line, "GIT_ALTERNATE_OBJECT_DIRECTORIES") {
				continue
			}
			names := re.FindAllString(line, -1)
			kept := names[:0]
			for _, name := range names {
				if name != "GIT_REPOSITORY_ENV_UNSET" {
					kept = append(kept, name)
				}
			}
			names = kept
			sort.Strings(names)
			if strings.Join(names, ",") != wantText {
				rel, _ := filepath.Rel(root, path)
				t.Fatalf("%s clears %v, want gitenv.RepositoryVars %v", rel, names, want)
			}
			checked++
		}
		return checked
	}

	if n := checkFile(filepath.Join(root, "Makefile")); n == 0 {
		t.Fatal("Makefile has no repository variable list line")
	}
	scripts, err := filepath.Glob(filepath.Join(root, "scripts", "*"))
	if err != nil {
		t.Fatal(err)
	}
	scriptChecks := 0
	for _, path := range scripts {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.IsDir() {
			continue
		}
		scriptChecks += checkFile(path)
	}
	if scriptChecks == 0 {
		t.Fatal("scripts have no repository variable list line")
	}
}
