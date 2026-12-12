package store

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Store must depend on the wire protocol, not on the supervisor process.
func TestStoreDoesNotImportSupervisor(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "./internal/store")
	cmd.Dir = filepath.Join("..", "..")
	// The package test's TestMain isolates credentials and homes. Keep the
	// existing Go module cache, but do not fetch dependencies over the network.
	cmd.Env = append(os.Environ(), "GOPROXY=off")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps ./internal/store: %v\n%s", err, out)
	}
	for _, dependency := range strings.Split(string(out), "\n") {
		if dependency == "github.com/hrubymar10/aimebu/v2/internal/supervisor" {
			t.Fatal("internal/store imports internal/supervisor")
		}
	}
}
