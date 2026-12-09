package adapter

import (
	"strings"
	"testing"
)

func TestQuietEnvNativeAndDocker(t *testing.T) {
	t.Setenv("AIMEBU_TEST_LOCK_QUIET", "22:00-09:00")
	t.Setenv("AIMEBU_TEST_LOCK_QUIET_TZ", "Europe/Prague")
	for _, docker := range []bool{false, true} {
		got := QuietEnv([]string{"PATH=/bin", "HARNESS_DOCKER_FORWARD_ENV=AIMEBU_AGENT_KEY"}, docker)
		joined := strings.Join(got, "\n")
		for _, want := range []string{"AIMEBU_TEST_LOCK_QUIET=22:00-09:00", "AIMEBU_TEST_LOCK_QUIET_TZ=Europe/Prague"} {
			if !strings.Contains(joined, want) {
				t.Fatalf("docker=%t: %s missing from %q", docker, want, joined)
			}
		}
		forwarded := strings.Join(got, "\n")
		if docker && !strings.Contains(forwarded, "HARNESS_DOCKER_FORWARD_ENV=AIMEBU_AGENT_KEY,AIMEBU_TEST_LOCK_QUIET,AIMEBU_TEST_LOCK_QUIET_TZ") {
			t.Fatalf("Docker forwarding: %q", got)
		}
	}
	filtered := NativeCommandEnv([]string{"PATH=/bin", "AIMEBU_TEST_LOCK_QUIET=22:00-09:00", "AIMEBU_TEST_LOCK_QUIET_TZ=Europe/Prague"}, nil)
	if len(filtered) != 3 {
		t.Fatalf("command allowlist: %q", filtered)
	}
}
