package adapter

import (
	"strings"
	"testing"
)

// The Go toolchain names left the code's default list (migration 179 moved them into every existing project's setting): a native command gets
// them only when the project setting or AIMEBU_COMMAND_ENV_PASS names them, and nothing the supervisor's environment holds beyond the basic
// allowlist otherwise. Provider keys, the owner's bootstrap variables and any other secret stay out of a command the agent writes.
func TestNativeCommandEnvKeepsToolchainSettingsAndHonoursTheLists(t *testing.T) {
	environ := []string{
		"PATH=/bin", "GOPATH=/g", "GOCACHE=/c", "GOMODCACHE=/m", "GOFLAGS=-x", "GOTOOLCHAIN=local", "GOPROXY=p", "http_proxy=h", "LC_TIME=C",
		"SSH_AUTH_SOCK=/s", "XDG_CACHE_HOME=/x", "COLORTERM=truecolor", "MY_TOOLCHAIN_ROOT=/t",
		"AIMEBU_OWNER_PASSWORD=pw", "OPENAI_API_KEY=sk", "GITHUB_TOKEN=gt", "NPM_CONFIG_REGISTRY=r", "MY_STRIPE_KEY=sk2", "AWS_SECRET=a",
		CommandEnvPassVar + "=NPM_CONFIG_REGISTRY, MY_STRIPE_KEY,AWS_SECRET,MY_PASSWORD",
	}
	got := strings.Join(NativeCommandEnv(environ, []string{"GOPATH", "GOCACHE", "GOTOOLCHAIN", "MY_TOOLCHAIN_ROOT", "GITHUB_TOKEN"}), "\n")
	for _, want := range []string{"PATH=", "GOPATH=", "GOCACHE=", "GOTOOLCHAIN=", "MY_TOOLCHAIN_ROOT=", "http_proxy=", "LC_TIME=", "SSH_AUTH_SOCK=",
		"XDG_CACHE_HOME=", "COLORTERM=", "NPM_CONFIG_REGISTRY="} {
		if !strings.Contains(got, want) {
			t.Errorf("%s was dropped", want)
		}
	}
	for _, leak := range []string{"AIMEBU_OWNER_PASSWORD", "OPENAI_API_KEY", "GITHUB_TOKEN", "MY_STRIPE_KEY", "AWS_SECRET", "MY_PASSWORD=", CommandEnvPassVar, "GOMODCACHE=", "GOFLAGS=", "GOPROXY="} {
		if strings.Contains(got, leak) {
			t.Errorf("%s was passed", leak)
		}
	}
	// Without the project setting's names (an older supervisor got no frame field, a project that emptied the list sends none) only the basic
	// allowlist and the pass variable decide.
	without := strings.Join(NativeCommandEnv(environ, nil), "\n")
	for _, dropped := range []string{"GOPATH=", "GOCACHE=", "MY_TOOLCHAIN_ROOT="} {
		if strings.Contains(without, dropped) {
			t.Errorf("%s was passed with no project list", dropped)
		}
	}
	if !strings.Contains(without, "NPM_CONFIG_REGISTRY=") {
		t.Errorf("the pass variable stopped working: %q", without)
	}
}
