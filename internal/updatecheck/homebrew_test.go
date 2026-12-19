package updatecheck

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/testenv"
)

func TestHomebrewExecutableResolvesSymlinks(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "Cellar", "aimebu", "2.1.0", "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	executable := filepath.Join(bin, "aimebu")
	if err := testenv.WriteExecutable(executable, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "aimebu")
	if err := os.Symlink(executable, link); err != nil {
		t.Fatal(err)
	}
	if !HomebrewExecutable(link) {
		t.Fatal("linked Cellar binary was not recognised")
	}
	if HomebrewExecutable(filepath.Join(root, "missing")) {
		t.Fatal("missing executable was recognised")
	}
	plain := filepath.Join(root, "aimebu-other")
	if err := testenv.WriteExecutable(plain, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if HomebrewExecutable(plain) {
		t.Fatal("plain binary was recognised")
	}
}

func TestCheckHomebrewStableChannelSkipsPrereleasesAndDrafts(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"tag_name":"v2.2.0-rc.1"},{"tag_name":"v3.0.0"},{"tag_name":"v2.1.0","draft":true},{"tag_name":"v2.0.1"}]`))
	}))
	defer fixture.Close()
	status, err := CheckHomebrew(context.Background(), fixture.Client(), fixture.URL, "aimebu v2.0.0")
	if err != nil || status.State != "available" || status.Version != "v2.0.1" || status.Channel != Stable {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	status, err = CheckHomebrew(context.Background(), fixture.Client(), fixture.URL, "aimebu v2.0.1")
	if err != nil || status.State != "" {
		t.Fatalf("current status=%+v err=%v", status, err)
	}
}

func TestCheckHomebrewConfiguredPrereleaseChannel(t *testing.T) {
	t.Setenv("AIMEBU_UPDATE_CHANNEL", Prerelease)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"tag_name":"v2.1.0-beta.2"},{"tag_name":"v2.1.0-beta.3","draft":true},{"tag_name":"v2.0.1"}]`))
	}))
	defer fixture.Close()
	status, err := CheckHomebrew(context.Background(), fixture.Client(), fixture.URL, "aimebu v2.0.0")
	if err != nil || status.State != "available" || status.Version != "v2.1.0-beta.2" || status.Channel != Prerelease {
		t.Fatalf("configured status=%+v err=%v", status, err)
	}
}

// CheckHomebrew reads the channel file from the configured config root, not from
// the default ~/.aimebu, so a non-default AIMEBU_CONFIG_DIR install is honoured.
func TestCheckHomebrewReadsChannelFromConfigRoot(t *testing.T) {
	tempRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(tempRoot, "update-channel"), []byte(Prerelease+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	decoyHome := t.TempDir()
	if err := os.MkdirAll(filepath.Join(decoyHome, ".aimebu"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(decoyHome, ".aimebu", "update-channel"), []byte(Stable+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIMEBU_CONFIG_DIR", tempRoot)
	t.Setenv("HOME", decoyHome)
	t.Setenv("AIMEBU_UPDATE_CHANNEL", "")
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"tag_name":"v2.1.0-beta.1"},{"tag_name":"v2.0.1"}]`))
	}))
	defer fixture.Close()
	status, err := CheckHomebrew(context.Background(), fixture.Client(), fixture.URL, "aimebu v2.0.0")
	if err != nil || status.State != "available" || status.Version != "v2.1.0-beta.1" || status.Channel != Prerelease {
		t.Fatalf("config-root status=%+v err=%v", status, err)
	}
}

func TestCheckHomebrewOffersNewerBetaWhenNoStableReleaseExists(t *testing.T) {
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`[{"tag_name":"v2.0.0-beta.3","draft":true},{"tag_name":"v2.0.0-beta.2"},{"tag_name":"v2.0.0-beta.1"}]`))
	}))
	defer fixture.Close()
	status, err := CheckHomebrew(context.Background(), fixture.Client(), fixture.URL, "aimebu v2.0.0-beta.1")
	if err != nil || status.State != "available" || status.Version != "v2.0.0-beta.2" || status.Channel != Prerelease {
		t.Fatalf("beta status=%+v err=%v", status, err)
	}
}
