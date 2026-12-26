package adapter

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

// probeRetryTiming shrinks the turn-start probe's budget for one test: the real numbers are minutes of waiting, the
// behaviour under test is the retry, the fallback and the failure shape.
func probeRetryTiming(t *testing.T, attempt, backoff, backoffMax, budget time.Duration, maxAttempts int) {
	t.Helper()
	oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts := LauncherProbeAttempt, LauncherProbeBackoff, LauncherProbeBackoffMax, LauncherProbeBudget, LauncherProbeMaxAttempts
	LauncherProbeAttempt, LauncherProbeBackoff, LauncherProbeBackoffMax, LauncherProbeBudget, LauncherProbeMaxAttempts = attempt, backoff, backoffMax, budget, maxAttempts
	t.Cleanup(func() {
		LauncherProbeAttempt, LauncherProbeBackoff, LauncherProbeBackoffMax, LauncherProbeBudget, LauncherProbeMaxAttempts = oldAttempt, oldBackoff, oldBackoffMax, oldBudget, oldMaxAttempts
	})
}

// probeLauncher writes a fake Docker launcher. Asked for features it takes 300 ms to reach its counter (longer
// than the old 100 ms attempt deadline, like a slow fork on a loaded host), counts its runs in count and, while
// flag exists, hangs instead of answering; otherwise it answers forward_env.
func probeLauncher(t *testing.T, dir, name, count, flag string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then` + "\n" +
		"  sleep 0.3\n" +
		"  n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + count + "\n" +
		"  if [ -e " + flag + " ]; then sleep 30; fi\n" +
		"  echo forward_env; exit 0\n" +
		"fi\necho 1.0\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

func probeCount(t *testing.T, count string) int {
	t.Helper()
	data, err := os.ReadFile(count)
	if err != nil {
		t.Fatalf("the probe never ran: %v", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("probe count %q: %v", data, err)
	}
	return n
}

// resetProbeState empties the feature cache and the last-known-good answers, so a test starts without what another
// test's launcher left behind (both are keyed by launcher path, and paths are unique per test, but a test that
// probes the same launcher twice needs the TTL cache out of the way).
func resetProbeState(t *testing.T) {
	t.Helper()
	dockerFeatureCache.Lock()
	dockerFeatureCache.entries = map[string]dockerFeatureEntry{}
	dockerFeatureCache.Unlock()
	launcherProbeLastGood.Lock()
	launcherProbeLastGood.entries = map[string]lastGoodFeatureEntry{}
	launcherProbeLastGood.Unlock()
}

// A launcher that does not answer its first probe within the attempt's deadline but answers the second one: the
// start waits for it instead of failing, and the turn would start.
func TestProbedDockerFeaturesRetriesAnUnansweredAttempt(t *testing.T) {
	root := t.TempDir()
	count := filepath.Join(root, "count")
	launcher := filepath.Join(root, "slow-then-answering")
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then` + "\n" +
		"  sleep 0.3\n" +
		"  n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + count + "\n" +
		"  if [ \"$n\" = 1 ]; then sleep 30; fi\n" +
		"  echo forward_env; exit 0\n" +
		"fi\necho 1.0\n"
	if err := testenv.WriteExecutable(launcher, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	resetProbeState(t)
	probeRetryTiming(t, 2*time.Second, 20*time.Millisecond, 40*time.Millisecond, time.Minute, 4)
	features, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err != nil || !features[FeatureForwardEnv] {
		t.Fatalf("features=%v err=%v", features, err)
	}
	if got := probeCount(t, count); got != 2 {
		t.Fatalf("the probe ran %d times, want 2", got)
	}
	// The answer is on the shared cached path: a second call within the TTL does not ask again.
	if _, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ()); err != nil {
		t.Fatal(err)
	}
	if got := probeCount(t, count); got != 2 {
		t.Fatalf("the cached answer was not used: the probe ran %d times, want 2", got)
	}
}

// A launcher that never answers: the budget runs out, the failure names the slow host and the elapsed time through
// the sentinel, and nothing is retried past the budget.
func TestProbedDockerFeaturesFailsWithTheSentinelWhenTheLauncherNeverAnswers(t *testing.T) {
	root := t.TempDir()
	count, flag := filepath.Join(root, "count"), filepath.Join(root, "flag")
	if err := os.WriteFile(flag, []byte("hang"), 0600); err != nil {
		t.Fatal(err)
	}
	launcher := probeLauncher(t, root, "always-hanging", count, flag)
	resetProbeState(t)
	probeRetryTiming(t, 2*time.Second, 10*time.Millisecond, 20*time.Millisecond, time.Minute, 2)
	start := time.Now()
	_, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err == nil || !errors.Is(err, ErrLauncherProbeTimeout) {
		t.Fatalf("err=%v", err)
	}
	if !strings.Contains(err.Error(), "too slow") || !strings.Contains(err.Error(), "Docker launcher feature probe: context deadline exceeded") {
		t.Fatalf("the failure does not say why: %v", err)
	}
	if got := probeCount(t, count); got != 2 {
		t.Fatalf("the probe ran %d times, want 2", got)
	}
	// Two attempts of 2 s each plus the 10 ms pause between them and the 1 s grace a killed fake launcher's
	// sleeper child can hold the output pipe for: 2*(2+1)+0.01 = 6.01 s. Twenty seconds leaves slow-host slack
	// and still proves the one-minute budget was not waited out.
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("the budget was not honoured: %s", elapsed)
	}
}

// A launcher that answers with an error (a real launcher failure, with stderr) fails at once: no retry can fix it.
func TestProbedDockerFeaturesFailsAtOnceForALauncherThatAnswersAnError(t *testing.T) {
	root := t.TempDir()
	launcher := filepath.Join(root, "failing")
	if err := testenv.WriteExecutable(launcher, []byte("#!/bin/sh\nif [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then echo 'Docker is not running.' >&2; exit 1; fi\necho 1.0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	resetProbeState(t)
	probeRetryTiming(t, 10*time.Second, time.Second, 2*time.Second, time.Minute, 4)
	start := time.Now()
	_, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err == nil || errors.Is(err, ErrLauncherProbeTimeout) || !strings.Contains(err.Error(), "Docker is not running") {
		t.Fatalf("err=%v", err)
	}
	// One answered error, not a hung attempt's 10 s deadline, with room for a slow process start.
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("a launcher error must fail at once, took %s", elapsed)
	}
}

// A launcher that answered an earlier probe may stop answering (a host busy with a heavy run): the turn starts on
// the last-known-good answer. A launcher file that was replaced does not: its identity differs.
func TestProbedDockerFeaturesFallsBackToTheLastKnownGoodOfTheSameBinaryOnly(t *testing.T) {
	root := t.TempDir()
	count, flag := filepath.Join(root, "count"), filepath.Join(root, "flag")
	launcher := probeLauncher(t, root, "flaky", count, flag)
	resetProbeState(t)
	probeRetryTiming(t, 2*time.Second, 10*time.Millisecond, 20*time.Millisecond, time.Minute, 2)

	features, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err != nil || !features[FeatureForwardEnv] {
		t.Fatalf("the first probe failed: %v %v", features, err)
	}
	// The same launcher file stops answering: the last-known-good answer of the same binary is used. The TTL cache
	// is out of the way, so the probe is really asked and falls back.
	dockerFeatureCache.Lock()
	dockerFeatureCache.entries = map[string]dockerFeatureEntry{}
	dockerFeatureCache.Unlock()
	if err := os.WriteFile(flag, []byte("hang"), 0600); err != nil {
		t.Fatal(err)
	}
	features, err = ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err != nil || !features[FeatureForwardEnv] {
		t.Fatalf("the same binary must fall back to its last-known-good answer: %v %v", features, err)
	}
	if got := probeCount(t, count); got != 3 { // the first probe, and two attempts of the second
		t.Fatalf("the probe ran %d times, want 3", got)
	}

	// A replaced launcher is a different binary: its identity differs, so the old answer is not used.
	probeRetryTiming(t, 2*time.Second, 10*time.Millisecond, 20*time.Millisecond, time.Minute, 1)
	if err := testenv.WriteExecutable(launcher, []byte("#!/bin/sh\nif [ \"$HARNESS_DOCKER_PRINT_FEATURES\" = 1 ]; then sleep 30; fi\necho 1.0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	_, err = ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err == nil || !errors.Is(err, ErrLauncherProbeTimeout) {
		t.Fatalf("a changed binary must not use the old answer: %v", err)
	}
}

// The launcher row's answer, seeded as the probe's last-known-good, covers a launcher that has never answered a
// probe of ours: the first turn after a restart starts on it instead of failing, and never touches the TTL cache.
// A seeded answer for another binary (a different path) is not used.
func TestSeedLauncherProbeLastGoodCoversAProbeThatNeverAnswers(t *testing.T) {
	root := t.TempDir()
	count, flag := filepath.Join(root, "count"), filepath.Join(root, "flag")
	if err := os.WriteFile(flag, []byte("hang"), 0600); err != nil {
		t.Fatal(err)
	}
	launcher := probeLauncher(t, root, "seeded", count, flag)
	other := probeLauncher(t, root, "other", filepath.Join(root, "other-count"), flag)
	resetProbeState(t)
	probeRetryTiming(t, 2*time.Second, 10*time.Millisecond, 20*time.Millisecond, time.Minute, 1)

	SeedLauncherProbeLastGood(launcher, nil, map[string]bool{FeatureForwardEnv: true, "something_else": true})
	features, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
	if err != nil || !features[FeatureForwardEnv] || !features["something_else"] {
		t.Fatalf("the seeded answer must cover the first turn: %v %v", features, err)
	}
	// The seed is the fallback after the budget, not a cache hit: the probe is asked once within the budget, hangs,
	// and the turn still starts on the seeded answer.
	if got := probeCount(t, count); got != 1 {
		t.Fatalf("the probe ran %d times, want 1", got)
	}
	// The seeded answer is the fallback only: the TTL cache stays empty, so a later probe is really asked.
	dockerFeatureCache.Lock()
	length := len(dockerFeatureCache.entries)
	dockerFeatureCache.Unlock()
	if length != 0 {
		t.Fatalf("seeding must not fill the TTL cache, holds %d entries", length)
	}
	// A launcher whose row never answered (nothing seeded for it) still fails with the sentinel.
	if _, err := ProbedDockerFeatures(t.Context(), other, nil, root, os.Environ()); !errors.Is(err, ErrLauncherProbeTimeout) {
		t.Fatalf("a launcher with no answer of its own must not use another's: %v", err)
	}
}

// alwaysHangLauncher writes a launcher whose feature probe hangs forever: it replaces itself with a sleeper, so a
// killed attempt ends at its own deadline with none of the leftover-child grace, and the timing of a test that
// races a parent deadline against the attempts stays exact.
func alwaysHangLauncher(t *testing.T, dir, name, count string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	script := "#!/bin/sh\n" +
		`if [ "$HARNESS_DOCKER_PRINT_FEATURES" = 1 ]; then` + "\n" +
		"  n=$(cat " + count + " 2>/dev/null || echo 0); n=$((n+1)); echo $n > " + count + "\n" +
		"  exec sleep 30\n" +
		"fi\necho 1.0\n"
	if err := testenv.WriteExecutable(path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return path
}

// A caller context that ends during the attempt that also ends the budget (the last one, here) ends the probe wait
// with that error: never with a probe timeout of ours — the supervisor's start-retry window must not spend a
// recovery on a turn whose context is already over — and never with a last-known-good answer, which would answer
// an expired turn context as success. The first attempt ends near its 2 s deadline, the second spans the 3.5 s
// deadline of the parent context, so the budget runs out with the parent already over.
func TestExpiredCallerContextEndsWithThatErrorNotTheSentinelOrTheSeed(t *testing.T) {
	for _, seeded := range []struct {
		name string
		seed bool
	}{{"no last-known-good", false}, {"last-known-good seeded", true}} {
		t.Run(seeded.name, func(t *testing.T) {
			root := t.TempDir()
			count := filepath.Join(root, "count")
			launcher := alwaysHangLauncher(t, root, "over", count)
			resetProbeState(t)
			probeRetryTiming(t, 2*time.Second, 20*time.Millisecond, 40*time.Millisecond, time.Minute, 2)
			if seeded.seed {
				SeedLauncherProbeLastGood(launcher, nil, map[string]bool{FeatureForwardEnv: true})
			}
			ctx, cancel := context.WithTimeout(t.Context(), 3500*time.Millisecond)
			defer cancel()
			_, err := ProbedDockerFeatures(ctx, launcher, nil, root, os.Environ())
			if err == nil {
				t.Fatal("an expired caller context must not be answered, from the probe or from the last-known-good")
			}
			if errors.Is(err, ErrLauncherProbeTimeout) {
				t.Fatalf("the expired context became a probe timeout: %v", err)
			}
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the error is not the context's: %v", err)
			}
		})
	}
}

// A successful probe, cached or fresh, refreshes the last-known-good: the fallback must carry the launcher's
// latest answer, not one an earlier probe left behind. Each subtest corrupts the last-known-good directly, lets
// the successful answer under test refresh it, then asks a launcher that never answers and checks what the
// fallback returns.
func TestASuccessfulProbeCachedOrFreshRefreshesTheLastKnownGood(t *testing.T) {
	cases := []struct {
		name string
		// fresh runs one successful probe that fills the cache; corrupt runs before it where the fresh answer
		// itself is the refresh under test, after it where a cache hit is.
		corruptBeforeFresh bool
		hit                func(launcher, dir string) // nil when the fresh answer is the refresh under test
	}{
		{"a fresh answer of CachedDockerFeatures", true, nil},
		{"a cache hit of ProbedDockerFeatures", false, func(launcher, dir string) {
			_, err := ProbedDockerFeatures(t.Context(), launcher, nil, dir, os.Environ()) // a cache hit
			if err != nil {
				t.Fatal(err)
			}
		}},
		{"a cache hit of CachedDockerFeatures", false, func(launcher, dir string) {
			_, err := CachedDockerFeatures(t.Context(), launcher, nil, dir, os.Environ()) // a cache hit
			if err != nil {
				t.Fatal(err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			count, flag := filepath.Join(root, "count"), filepath.Join(root, "flag")
			launcher := probeLauncher(t, root, "refresh", count, flag) // no flag yet: the launcher answers
			resetProbeState(t)
			corrupt := func() {
				_, identity, key := launcherProbeKey(launcher, nil)
				launcherProbeLastGood.Lock()
				launcherProbeLastGood.entries[key] = lastGoodFeatureEntry{identity: identity, features: map[string]bool{"stale_feature": true}}
				launcherProbeLastGood.Unlock()
			}
			if tc.corruptBeforeFresh {
				corrupt()
			}
			if features, err := CachedDockerFeatures(t.Context(), launcher, nil, root, os.Environ()); err != nil || !features[FeatureForwardEnv] {
				t.Fatalf("the fresh probe: %v %v", features, err)
			}
			if tc.hit != nil {
				corrupt()
				tc.hit(launcher, root)
			}
			_, _, key := launcherProbeKey(launcher, nil)
			dockerFeatureCache.Lock()
			delete(dockerFeatureCache.entries, key)
			dockerFeatureCache.Unlock()
			if err := os.WriteFile(flag, []byte("hang"), 0600); err != nil {
				t.Fatal(err)
			}
			probeRetryTiming(t, 2*time.Second, 10*time.Millisecond, 20*time.Millisecond, time.Minute, 1)
			features, err := ProbedDockerFeatures(t.Context(), launcher, nil, root, os.Environ())
			if err != nil || !features[FeatureForwardEnv] || features["stale_feature"] {
				t.Fatalf("the fallback must carry the launcher's latest answer, not the stale one: %v %v", features, err)
			}
		})
	}
}
