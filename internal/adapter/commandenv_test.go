package adapter

import (
	"strings"
	"testing"
)

func TestNativeCommandEnvKeepsToolchainSettingsAndHonoursThePassList(t *testing.T) {
	got := strings.Join(NativeCommandEnv([]string{
		"PATH=/bin", "GOPATH=/g", "GOCACHE=/c", "GOMODCACHE=/m", "GOFLAGS=-x", "GOTOOLCHAIN=local", "GOPROXY=p", "http_proxy=h", "LC_TIME=C",
		"SSH_AUTH_SOCK=/s", "XDG_CACHE_HOME=/x", "COLORTERM=truecolor",
		"AIMEBU_OWNER_PASSWORD=pw", "OPENAI_API_KEY=sk", "GITHUB_TOKEN=gt", "NPM_CONFIG_REGISTRY=r", "MY_STRIPE_KEY=sk2", "AWS_SECRET=a",
		CommandEnvPassVar + "=NPM_CONFIG_REGISTRY, MY_STRIPE_KEY,AWS_SECRET,",
	}), "\n")
	for _, want := range []string{"PATH=", "GOPATH=", "GOCACHE=", "GOMODCACHE=", "GOFLAGS=", "GOTOOLCHAIN=", "GOPROXY=", "http_proxy=", "LC_TIME=", "SSH_AUTH_SOCK=",
		"XDG_CACHE_HOME=", "COLORTERM=", "NPM_CONFIG_REGISTRY="} {
		if !strings.Contains(got, want) {
			t.Errorf("%s was dropped", want)
		}
	}
	for _, leak := range []string{"AIMEBU_OWNER_PASSWORD", "OPENAI_API_KEY", "GITHUB_TOKEN", "MY_STRIPE_KEY", "AWS_SECRET", CommandEnvPassVar} {
		if strings.Contains(got, leak) {
			t.Errorf("%s was passed", leak)
		}
	}
}
