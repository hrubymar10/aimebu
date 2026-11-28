package secretpattern

import (
	"regexp"
	"strings"
	"testing"
)

func TestAlternationMatchesEveryFamilyAndOnlyLongRuns(t *testing.T) {
	re := regexp.MustCompile(`^(?:` + Alternation(0) + `)$`)
	for _, token := range []string{"aak_0123456789", "amk_0123456789", "as_0123456789abcdef", "amp_0123456789abcdef", "aui_0123456789abcdef",
		"setup_0123456789abcdef", "csrf_0123456789abcdef", "sk-ant-0123456789abc", "ghp_0123456789abcdefghij", "ghs_0123456789abcdefghij",
		"github_pat_0123456789abcdefghij", "xoxb-0123456789", "AKIAABCDEFGHIJKLMNOP"} {
		if !re.MatchString(token) {
			t.Errorf("%q is not matched", token)
		}
	}
	for _, other := range []string{"setup_done", "csrf_check", "amplifier", "as_ok", "AKIASHORT", "aak_short"} {
		if re.MatchString(other) {
			t.Errorf("%q is matched", other)
		}
	}
	short := regexp.MustCompile(`^(?:` + Alternation(8) + `)$`)
	if !short.MatchString("as_01234567") || short.MatchString("as_0123") {
		t.Error("the override does not shorten the minimum to 8")
	}
}

func TestSecretName(t *testing.T) {
	for _, name := range []string{"STRIPE_KEY", "AWS_SECRET_ACCESS_KEY", "GH_TOKEN", "DB_PASSWORD", "client_secret", "SERVICE_CREDENTIALS", "KEY_FILE"} {
		if !SecretName(name) {
			t.Errorf("%q is not a secret name", name)
		}
	}
	for _, name := range []string{"GOPATH", "SSH_AUTH_SOCK", "KEYBOARD", "MONKEY", "LC_ALL"} {
		if SecretName(name) {
			t.Errorf("%q is a secret name", name)
		}
	}
}

func TestPrefixesListEveryFamilyPrefix(t *testing.T) {
	got := map[string]bool{}
	for _, p := range Prefixes() {
		got[p] = true
	}
	for _, want := range []string{"aak_", "amp_", "aui_", "setup_", "csrf_", "sk-", "ghp_", "ghs_", "github_pat_", "xoxb-", "akia"} {
		if !got[want] {
			t.Errorf("Prefixes() lacks %q", want)
		}
	}
}

func TestSecretNamePatternsNameEveryRuleSecretNameApplies(t *testing.T) {
	if len(SecretNamePatterns()) != len(nameRules) {
		t.Fatalf("patterns %v do not match the rules", SecretNamePatterns())
	}
	help := strings.Join(SecretNamePatterns(), " ")
	for _, want := range []string{"KEY_", "PASSWD", "CREDENTIAL", "KEY", "_KEY", "SECRET", "TOKEN", "PASSWORD"} {
		if !strings.Contains(help, want) {
			t.Errorf("help patterns %q lack %s", help, want)
		}
	}
}
