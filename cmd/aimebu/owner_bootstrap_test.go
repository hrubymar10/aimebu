package main

import (
	"strings"
	"testing"
)

func TestWithoutOwnerBootstrapDropsBothVariables(t *testing.T) {
	env := []string{"PATH=/bin", "AIMEBU_OWNER_PASSWORD=x", "AIMEBU_OWNER_LOGIN=y", "AIMEBU_URL=http://h", "HOME=/h"}
	got := strings.Join(withoutOwnerBootstrap(env), " ")
	if strings.Contains(got, "AIMEBU_OWNER") || !strings.Contains(got, "PATH=/bin") || !strings.Contains(got, "AIMEBU_URL=") || !strings.Contains(got, "HOME=/h") {
		t.Fatalf("got %q", got)
	}
}
