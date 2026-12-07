package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/goccy/go-json"
)

// postProject POSTs the project creation body and decodes the JSON answer, whatever it carries.
func postProject(t *testing.T, f *fixture, body map[string]any) (int, map[string]any) {
	t.Helper()
	resp := f.request("POST", "/api/projects", body, true)
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	return resp.StatusCode, out
}

// A folder that is not there has its own refusal, the one the New project dialog offers Create folder on; a relative path keeps the old one.
func TestCreatingAProjectWithAMissingFolderAnswersFolderMissing(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	status, out := postProject(t, f, map[string]any{"name": "p", "folder": filepath.Join(t.TempDir(), "nope")})
	if status != 400 || out["error"] != "folder_missing" {
		t.Fatalf("missing folder: %d %+v", status, out)
	}
	if status, out := postProject(t, f, map[string]any{"name": "p", "folder": "work/repo", "create_folder": true}); status != 400 || out["error"] != "invalid_folder" {
		t.Fatalf("relative folder with the flag: %d %+v", status, out)
	}
}

// With create_folder the server makes the path (as deep as it needs) on its own machine and then creates the project as today.
func TestCreatingAProjectWithCreateFolderMakesTheMissingPath(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	missing := filepath.Join(t.TempDir(), "over", "deep", "repo")
	status, out := postProject(t, f, map[string]any{"name": "p", "folder": missing, "create_folder": true})
	if status != 201 || out["folder"] != missing {
		t.Fatalf("create the missing path: %d %+v", status, out)
	}
	if info, err := os.Stat(missing); err != nil || !info.IsDir() {
		t.Fatalf("the folder was not made: %v", err)
	}
}

// A component of the path that is already a file cannot be made into a folder: the refusal keeps invalid_folder and names the path and the OS reason.
func TestCreatingAProjectWithCreateFolderOverAFileNamesTheReason(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	under := filepath.Join(file, "under")
	status, out := postProject(t, f, map[string]any{"name": "p", "folder": under, "create_folder": true})
	if status != 400 || out["error"] != "invalid_folder" {
		t.Fatalf("a file in the path: %d %+v", status, out)
	}
	message, _ := out["message"].(string)
	if !strings.Contains(message, under) || !strings.Contains(message, "not a directory") {
		t.Fatalf("the refusal does not name the path and the OS reason: %q", message)
	}
}

// An existing folder with create_folder set is an ordinary creation, changed by nothing.
func TestCreatingAProjectWithCreateFolderOnAnExistingFolderIsANoOp(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	dir := t.TempDir()
	status, out := postProject(t, f, map[string]any{"name": "p", "folder": dir, "create_folder": true})
	if status != 201 || out["folder"] != dir {
		t.Fatalf("existing folder with the flag: %d %+v", status, out)
	}
}
