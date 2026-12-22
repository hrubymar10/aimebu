package runtimeignore

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnsureCreatesIgnoreAndPreservesExistingFile(t *testing.T) {
	root := t.TempDir()
	if err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".aimebu", ".gitignore")
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "*\n" {
		t.Fatalf("ignore = %q, %v", data, err)
	}
	if err := os.WriteFile(path, []byte("custom\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(root); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil || string(data) != "custom\n" {
		t.Fatalf("existing ignore = %q, %v", data, err)
	}
}

func TestRuntimeDirsListIsWellFormed(t *testing.T) {
	seen := make(map[string]bool, len(RuntimeDirs))
	for _, name := range RuntimeDirs {
		if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
			t.Fatalf("runtime dir %q is not a single path component", name)
		}
		if seen[name] {
			t.Fatalf("runtime dir %q is listed twice", name)
		}
		seen[name] = true
	}
	if len(RuntimeDirs) == 0 {
		t.Fatal("no runtime dirs listed")
	}
}

func TestRuntimeComponentsAndSubdirMatchTheProducersShapes(t *testing.T) {
	checkout := filepath.Join("some", "checkout")
	for _, name := range RuntimeDirs {
		components := RuntimeComponents(name)
		if len(components) != 2 || components[0] != ".aimebu" || components[1] != name {
			t.Fatalf("RuntimeComponents(%q) = %v, want [.aimebu %s]", name, components, name)
		}
		subdir := RuntimeSubdir(checkout, name)
		if want := filepath.Join(checkout, ".aimebu", name); subdir != want {
			t.Fatalf("RuntimeSubdir(%q, %q) = %q, want %q", checkout, name, subdir, want)
		}
	}
	if got := RuntimeSubdir("", "guard"); got != filepath.Join(".aimebu", "guard") {
		t.Fatalf("RuntimeSubdir(\"\", \"guard\") = %q, want the checkout-relative guard dir", got)
	}
}
