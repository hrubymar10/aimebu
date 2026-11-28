package adapter

import (
	"strings"
	"testing"
)

// The prefixes aimebu and its neighbours issue, and the names that say a value is a key or a secret, are redacted; nearby identifiers stay.
func TestRedactSecretsCoversEveryIssuedPrefixAndKeyNames(t *testing.T) {
	secrets := []string{"amp_0123456789abcdefABCD", "aui_0123456789abcdefABCD", "setup_0123456789abcdefABCD", "csrf_0123456789abcdefABCD",
		"ghs_0123456789abcdefghijABCDEF", "AKIAABCDEFGHIJKLMNOP", "stripe-live-value-1", "aws-secret-value-2", "client-secret-value-3"}
	text := "tokens amp_0123456789abcdefABCD and aui_0123456789abcdefABCD, setup_0123456789abcdefABCD csrf_0123456789abcdefABCD\n" +
		"ghs_0123456789abcdefghijABCDEF AKIAABCDEFGHIJKLMNOP\n" +
		"STRIPE_KEY=stripe-live-value-1\nAWS_SECRET_ACCESS_KEY=aws-secret-value-2\nCLIENT_SECRET_VALUE=client-secret-value-3\n" +
		"keyboard monkey=1 amplifier camp_site setup_done csrf_check"
	got := RedactSecrets(text)
	for _, secret := range secrets {
		if strings.Contains(got, secret) {
			t.Errorf("%q survived in %q", secret, got)
		}
	}
	for _, kept := range []string{"keyboard monkey=1 amplifier camp_site setup_done csrf_check", "STRIPE_KEY=[redacted]", "AWS_SECRET_ACCESS_KEY=[redacted]"} {
		if !strings.Contains(got, kept) {
			t.Errorf("%q was not kept in %q", kept, got)
		}
	}
}
