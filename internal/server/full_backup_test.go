package server

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/goccy/go-json"
)

type fullBackupBody struct {
	Running  bool   `json:"running"`
	Dir      string `json:"dir"`
	Archives []struct {
		Name    string `json:"name"`
		Path    string `json:"path"`
		Version string `json:"version"`
		Restore string `json:"restore_command"`
		Size    int64  `json:"size"`
	} `json:"archives"`
	Last *struct {
		OK       bool     `json:"ok"`
		Name     string   `json:"name"`
		Path     string   `json:"path"`
		Size     int64    `json:"size"`
		Warnings []string `json:"warnings"`
		Error    string   `json:"error"`
	} `json:"last"`
}

// fullBackupFixture is a fixture whose data root is a private temp directory.
func fullBackupFixture(t *testing.T) (*fixture, string) {
	t.Helper()
	f := newFixture(t)
	root := t.TempDir()
	f.srv.DataRoot = root
	f.srv.Version = "aimebu v2.9.9-test"
	// A backup in flight holds files under the temp root: end it before the directory goes.
	t.Cleanup(func() { fullBackupSettle(f) })
	return f, root
}

func fullBackupSettle(f *fixture) {
	for i := 0; i < 400; i++ {
		resp := f.request("GET", "/api/backups", nil, false)
		var body fullBackupBody
		err := json.NewDecoder(resp.Body).Decode(&body)
		resp.Body.Close()
		if resp.StatusCode != 200 || err != nil || !body.Running {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func fullBackupList(t *testing.T, f *fixture) fullBackupBody {
	t.Helper()
	resp := f.request("GET", "/api/backups", nil, false)
	if resp.StatusCode != 200 {
		resp.Body.Close()
		t.Fatalf("GET /api/backups = %d", resp.StatusCode)
	}
	var body fullBackupBody
	decodeBackupBody(t, resp, &body)
	return body
}

func fullBackupWaitDone(t *testing.T, f *fixture) fullBackupBody {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		body := fullBackupList(t, f)
		if !body.Running && body.Last != nil {
			return body
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatal("the backup did not finish")
	return fullBackupBody{}
}

func TestOwnerStartsAFullBackupAndTheArchiveAppears(t *testing.T) {
	f, root := fullBackupFixture(t)
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"k":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	resp := f.request("POST", "/api/backups", nil, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("POST /api/backups = %d", resp.StatusCode)
	}
	body := fullBackupWaitDone(t, f)
	if !body.Last.OK || body.Last.Error != "" {
		t.Fatalf("last = %+v", body.Last)
	}
	dir := filepath.Join(root, "backups")
	if body.Dir != dir || len(body.Archives) != 1 {
		t.Fatalf("dir %q archives %+v", body.Dir, body.Archives)
	}
	a := body.Archives[0]
	if a.Path != filepath.Join(dir, a.Name) || a.Path != body.Last.Path || a.Version != "v2.9.9-test" || a.Size <= 0 || a.Size != body.Last.Size {
		t.Fatalf("archive %+v last %+v", a, body.Last)
	}
	if a.Restore != "aimebu restore "+a.Path {
		t.Fatalf("restore command %q", a.Restore)
	}
	info, err := os.Stat(a.Path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("archive mode: %v %v", info, err)
	}
	names := tarNames(t, a.Path)
	for _, want := range []string{"manifest.json", "server/aimebu.sqlite", "config.json"} {
		if !names[want] {
			t.Fatalf("archive misses %s: %v", want, names)
		}
	}
	// The result is a system event the owner's feed shows.
	owner, err := f.db.UserByLogin(t.Context(), "owner")
	if err != nil {
		t.Fatal(err)
	}
	events, err := f.db.RecentSystemEvents(t.Context(), owner.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range events {
		if e.Kind == "full_backup" && strings.Contains(e.PayloadJSON, a.Name) {
			found = true
		}
	}
	if !found {
		t.Fatalf("no full_backup system event in %d events", len(events))
	}
}

func tarNames(t *testing.T, path string) map[string]bool {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	gz, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return names
		}
		if err != nil {
			t.Fatal(err)
		}
		names[h.Name] = true
	}
}

func TestOnlyTheOwnerMayListOrStartFullBackups(t *testing.T) {
	f, root := fullBackupFixture(t)
	adminCookie, adminCSRF := registerSecondUser(t, f, "deputy")
	deputy, err := f.db.UserByLogin(t.Context(), "deputy")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.exec(`UPDATE user SET admin=1 WHERE id=?`, deputy.ID); err != nil {
		t.Fatal(err)
	}
	f.seed()
	memberCookie, memberCSRF := f.member(t, "plain", "operator")
	for who, c := range map[string][2]any{"admin": {adminCookie, adminCSRF}, "member": {memberCookie, memberCSRF}} {
		cookie, csrf := c[0].(*http.Cookie), c[1].(string)
		for _, step := range [][2]string{{"POST", "/api/backups"}, {"GET", "/api/backups"}} {
			resp := f.requestAs(t, cookie, csrf, step[0], step[1], nil)
			resp.Body.Close()
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("%s %s %s = %d, want 403", who, step[0], step[1], resp.StatusCode)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(root, "backups")); !os.IsNotExist(err) {
		t.Fatalf("a refused request left a backups folder: %v", err)
	}
	// Refused before the body is read: a body the server would reject as too large is never looked at.
	resp := f.requestAs(t, adminCookie, adminCSRF, "POST", "/api/backups", strings.Repeat("x", 5<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("admin POST with a large body = %d, want 403", resp.StatusCode)
	}
}

func TestASecondFullBackupWhileOneRunsIs409(t *testing.T) {
	f, _ := fullBackupFixture(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.srv.backupSnapshot = func(ctx context.Context, dest string) error {
		once.Do(func() { close(entered); <-release })
		return f.db.Snapshot(ctx, dest)
	}
	resp := f.request("POST", "/api/backups", nil, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("first start = %d", resp.StatusCode)
	}
	<-entered
	if body := fullBackupList(t, f); !body.Running {
		t.Fatal("the list does not say a backup is running")
	}
	second := f.request("POST", "/api/backups", nil, true)
	second.Body.Close()
	if second.StatusCode != http.StatusConflict {
		close(release)
		t.Fatalf("second start = %d, want 409", second.StatusCode)
	}
	close(release)
	if body := fullBackupWaitDone(t, f); len(body.Archives) != 1 {
		t.Fatalf("archives = %d, want 1", len(body.Archives))
	}
	third := f.request("POST", "/api/backups", nil, true)
	third.Body.Close()
	if third.StatusCode != 200 {
		t.Fatalf("a start after the run ended = %d", third.StatusCode)
	}
}

func TestTheListNeverLeavesTheBackupsFolderAndKeepIsNotApplied(t *testing.T) {
	f, root := fullBackupFixture(t)
	dir := filepath.Join(root, "backups")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(root, "secret.tar.gz")
	for _, p := range []string{
		outside,
		filepath.Join(dir, "aimebu-v2.0.0-20250101T000000.000000000Z.tar.gz"),
		filepath.Join(dir, "aimebu-v2.0.1-20250102T000000.000000000Z.tar.gz"),
		filepath.Join(dir, "aimebu-v2.0.2-20250103T000000.000000000Z.tar.gz"),
		filepath.Join(dir, "notes.txt"),
	} {
		if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(outside, filepath.Join(dir, "aimebu-link.tar.gz")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "aimebu-dir.tar.gz"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tmp-backup-1"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	body := fullBackupList(t, f)
	if len(body.Archives) != 3 {
		t.Fatalf("archives = %+v", body.Archives)
	}
	for _, a := range body.Archives {
		if filepath.Dir(a.Path) != dir || strings.Contains(a.Name, "/") || !strings.HasPrefix(a.Name, "aimebu-") {
			t.Fatalf("archive outside the backups folder: %+v", a)
		}
	}
	if body.Archives[0].Name != "aimebu-v2.0.2-20250103T000000.000000000Z.tar.gz" || body.Archives[0].Version != "v2.0.2" {
		t.Fatalf("order or version: %+v", body.Archives[0])
	}
	// A client-supplied path is not read at all: the request carries one and the archive still lands in backups/.
	resp := f.request("POST", "/api/backups?out=/tmp/evil.tar.gz&path=/tmp/evil", map[string]string{"out": "/tmp/evil.tar.gz", "path": "/tmp/evil", "keep": "1"}, true)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("start = %d", resp.StatusCode)
	}
	done := fullBackupWaitDone(t, f)
	if !done.Last.OK || filepath.Dir(done.Last.Path) != dir {
		t.Fatalf("last = %+v", done.Last)
	}
	if len(done.Archives) != 4 {
		t.Fatalf("--keep was applied: %d archives, want 3 old + 1 new", len(done.Archives))
	}
	if _, err := os.Stat("/tmp/evil.tar.gz"); err == nil {
		t.Fatal("a client path was used")
	}
}

func TestAFailedFullBackupReportsTheErrorAndLeavesNoArchive(t *testing.T) {
	f, root := fullBackupFixture(t)
	f.srv.backupSnapshot = func(context.Context, string) error { return os.ErrPermission }
	resp := f.request("POST", "/api/backups", nil, true)
	resp.Body.Close()
	body := fullBackupWaitDone(t, f)
	if body.Last.OK || body.Last.Error == "" || len(body.Archives) != 0 {
		t.Fatalf("last = %+v archives = %d", body.Last, len(body.Archives))
	}
	entries, _ := os.ReadDir(filepath.Join(root, "backups"))
	if len(entries) != 0 {
		t.Fatalf("leftovers in backups/: %v", entries)
	}
}
