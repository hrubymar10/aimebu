package adapter

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// hangOnceLauncher writes a fake Docker launcher whose first feature probe hangs for hang and then answers, and
// whose later ones answer at once; it counts its runs in count.
func hangOnceLauncher(t *testing.T, dir, name, count string, hang time.Duration) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then` + "\n" +
		"  n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + count + "\n" +
		"  if [ \"$n\" = 1 ]; then sleep " + strconv.Itoa(int(hang/time.Second)) + "; fi\n" +
		"  echo forward_env; exit 0\n" +
		"fi\necho 1.0\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

// The turn-start probe waits out a launcher that is slow once — a heavy run on the host delays the launcher's own
// docker exec for seconds — and takes the answer that comes. The first hang is 12 s, past the 10 s one-attempt
// deadline of the parent tree's probe (internal/adapter/pi/pi.go asked DockerFeatures with a 10 s WithTimeout
// there), so on the parent the start fails where here the first attempt is retried after its back-off and the
// second answers; that is the red-on-parent proof for the retry behaviour, run on a parent archive with this test
// file plus a scratch-only shim of the parent's single bounded attempt behind the ProbedDockerFeatures name, and
// nothing else: the parent has no ProbedDockerFeatures, so the file alone does not compile there and the shim is
// not committed. The proof fails at the 10 s deadline on the parent shim (observed 11.0 s) and passes here, where
// the first attempt is retried after its back-off and the second answers (13.0 s).
func TestProbedDockerFeaturesSurvivesALauncherThatHangsOnce(t *testing.T) {
	root := t.TempDir()
	count := filepath.Join(root, "count")
	launcher := hangOnceLauncher(t, root, "hang-once", count, 12*time.Second)
	features, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err != nil || !features[FeatureForwardEnv] {
		t.Fatalf("a launcher that hangs once and then answers must be waited out: %v %v", features, err)
	}
}
