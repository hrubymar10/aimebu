package main

import "testing"

// This same test fails on the parent commit, where an unconfigured server has
// no HTTPS certificate to listen with.
func TestUnconfiguredServerGetsHTTPSCertificate(t *testing.T) {
	t.Setenv("AIMEBU_CONFIG_DIR", t.TempDir())
	t.Setenv("AIMEBU_TLS_CERT", "")
	t.Setenv("AIMEBU_TLS_KEY", "")
	t.Setenv("AIMEBU_TLS_PORT", "")
	config, err := resolveServerTLSConfig(9897)
	if err != nil || config == nil {
		t.Fatalf("unconfigured HTTPS certificate = (%v, %v)", config, err)
	}
}
