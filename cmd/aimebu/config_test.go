package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hrubymar10/aimebu/v2/internal/appconfig"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
	"github.com/hrubymar10/aimebu/v2/internal/supervisor"
)

func TestConfigInitWritesCommentedFileAndRefusesOverwrite(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	var stdout, stderr bytes.Buffer
	if code := configCommand([]string{"init"}, &stdout, &stderr); code != 0 {
		t.Fatalf("config init: %d: %s", code, stderr.String())
	}
	path := filepath.Join(dir, "config.toml")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode %o, want 0600", info.Mode().Perm())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# aimebu configuration file", "[server]", "port = 9997", "hand-written comments are lost"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("the written file misses %q:\n%s", want, body)
		}
	}
	// A setting with no default and nothing set takes no line: [client] url is
	// written only when the URL is known.
	if strings.Contains(string(body), "[client]") {
		t.Fatalf("an unset no-default setting must take no line:\n%s", body)
	}
	t.Setenv("AIMEBU_URL", "http://127.0.0.1:9997")
	if code := configCommand([]string{"init", "--force"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init with a URL: %d: %s", code, stderr.String())
	}
	body, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[client]", `url = "http://127.0.0.1:9997"`} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("the file with a URL set misses %q:\n%s", want, body)
		}
	}
	t.Setenv("AIMEBU_URL", "")
	// A second run refuses; --force overwrites.
	stdout.Reset()
	if code := configCommand([]string{"init"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "--force") {
		t.Fatalf("second init: %d: %s", code, stderr.String())
	}
	if code := configCommand([]string{"init", "--force"}, &stdout, &stderr); code != 0 {
		t.Fatalf("init --force: %d: %s", code, stderr.String())
	}
	// The written file round-trips: the resolver reads it without error and
	// the sources say file.
	if err := appconfig.Load(); err != nil {
		t.Fatalf("the generated file does not parse: %v", err)
	}
	if got := appconfig.SourceOf("AIMEBU_PORT"); got != appconfig.SourceFile {
		t.Fatalf("after init the port comes from %v", got)
	}
	if got := appconfig.Lookup("AIMEBU_PORT"); got != "9997" {
		t.Fatalf("after init the port is %q", got)
	}
}

func TestSupervisorPicksUpTheConfigFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[supervisor]\nwarm_idle = \"7m\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.Load(); err != nil {
		t.Fatal(err)
	}
	journal, err := supervisor.OpenJournal(context.Background(), filepath.Join(t.TempDir(), "journal.sqlite"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { journal.Close() })
	client := supervisor.NewClient("mch_test", "key", "http://127.0.0.1:9897", journal, adapter.NewFake())
	if got := client.Warm.Idle; got.String() != "7m0s" {
		t.Fatalf("the supervisor's warm idle is %s, want 7m from the config file", got)
	}
}

func TestDoctorReportsTheConfigFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AIMEBU_CONFIG_DIR", dir)
	// No file: fine, and it says so.
	check := checkConfigFile()
	if check.Status != statusOK || !strings.Contains(check.Description, "no config file") {
		t.Fatalf("without a file: %+v", check)
	}
	// A good file: the check names the keys the file decides.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[server]\nport = 9998\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check = checkConfigFile()
	if check.Status != statusOK || !strings.Contains(check.Description, "[server] port") {
		t.Fatalf("with a file: %+v", check)
	}
	// A broken file fails the check with the parse error.
	if err := os.WriteFile(filepath.Join(dir, "config.toml"), []byte("[server]\nprotocal = \"x\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	check = checkConfigFile()
	if check.Status != statusFail || !strings.Contains(check.Description, "protocal") {
		t.Fatalf("with a broken file: %+v", check)
	}
}
