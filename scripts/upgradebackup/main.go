// Command upgradebackup restores a backup into a disposable data root and compares safe snapshots.
//
// usage: go run ./scripts/upgradebackup BINARY ARCHIVE SCRATCH_DIR
//
// It reads the archive's manifest and database, restores the archive with BINARY into <scratch>/config, checks the restored rows and
// attachment files, starts the server on the restored data, runs `doctor`, takes a new backup of it and compares its rows again. The binary
// runs natively. The scratch directory's data root must not be the real one ($AIMEBU_REAL_DATA_ROOT, else ~/.aimebu).
package main

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"time"

	json "github.com/goccy/go-json"
	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) != 4 {
		fmt.Fprintln(os.Stderr, "FAIL backup upgrade: binary, archive and scratch directory required")
		os.Exit(1)
	}
	if err := run(os.Args[1], os.Args[2], os.Args[3]); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL backup upgrade: "+err.Error())
		os.Exit(1)
	}
}

type manifestFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type manifest struct {
	MissingAttachments []string       `json:"missing_attachments"`
	Files              []manifestFile `json:"files"`
}

// parseManifest reads the backup's manifest. It must list its files (a manifest without a files list would otherwise check no attachment
// at all and still print PASS), and it must not name missing attachments.
func parseManifest(raw []byte) (*manifest, error) {
	var m manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	if m.Files == nil {
		return nil, fmt.Errorf("backup manifest has no files list")
	}
	if len(m.MissingAttachments) > 0 {
		return nil, fmt.Errorf("backup has missing attachments")
	}
	return &m, nil
}

func (m *manifest) attachments() []manifestFile {
	var found []manifestFile
	for _, file := range m.Files {
		if strings.HasPrefix(file.Path, "server/attachments/") {
			found = append(found, file)
		}
	}
	return found
}

// the queries whose rows must survive the restore and the migration.
var queries = []struct{ name, query string }{
	{"projects", "SELECT id,name,folder FROM project ORDER BY id"},
	{"rooms", "SELECT id,project_id,kind,title FROM room ORDER BY id"},
	{"messages", "SELECT id,room_id,author_kind,body FROM message ORDER BY id"},
	{"agents", "SELECT id,slug,project_id,model FROM agent ORDER BY id"},
	{"attachments", "SELECT id,project_id,room_id,sha256,size FROM attachment ORDER BY id"},
}

func rows(file string) (map[string][][]any, error) {
	db, err := sql.Open("sqlite", "file:"+file+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	result := map[string][][]any{}
	for _, q := range queries {
		found, err := db.Query(q.query)
		if err != nil {
			return nil, fmt.Errorf("%s: %v", q.name, err)
		}
		columns, err := found.Columns()
		if err != nil {
			found.Close()
			return nil, err
		}
		list := [][]any{}
		for found.Next() {
			values := make([]any, len(columns))
			pointers := make([]any, len(columns))
			for i := range values {
				pointers[i] = &values[i]
			}
			if err := found.Scan(pointers...); err != nil {
				found.Close()
				return nil, err
			}
			for i, v := range values {
				if b, ok := v.([]byte); ok {
					values[i] = string(b)
				}
			}
			list = append(list, values)
		}
		found.Close()
		if err := found.Err(); err != nil {
			return nil, err
		}
		result[q.name] = list
	}
	return result, nil
}

// compare requires every query's rows to equal the baseline's, printing a PASS line for each.
func compare(actual, expected map[string][][]any, verb string) error {
	for _, q := range queries {
		if !reflect.DeepEqual(actual[q.name], expected[q.name]) {
			return fmt.Errorf("%s changed %s", q.name, verb)
		}
		fmt.Printf("PASS %s %s count and content\n", verb, q.name)
	}
	return nil
}

// extract writes one entry of a .tar.gz to target (the archive's own order is not assumed).
func extract(source, entry, target string) error {
	file, err := os.Open(source)
	if err != nil {
		return err
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		return err
	}
	reader := tar.NewReader(zr)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return fmt.Errorf("%s: %s not in the archive", source, entry)
		}
		if err != nil {
			return err
		}
		if header.Name != entry {
			continue
		}
		out, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, reader)
		if closeErr := out.Close(); err == nil {
			err = closeErr
		}
		return err
	}
}

func digest(file string) (string, error) {
	raw, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// runBinary runs a binary with the given environment and timeout and returns its standard output.
func runBinary(binary string, args []string, env []string, timeout time.Duration) (stdout, stderr string, code int, err error) {
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err = cmd.Start(); err != nil {
		return "", "", -1, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		if exit, ok := waitErr.(*exec.ExitError); ok {
			return out.String(), errOut.String(), exit.ExitCode(), nil
		}
		return out.String(), errOut.String(), 0, waitErr
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return out.String(), errOut.String(), -1, fmt.Errorf("timed out after %s", timeout)
	}
}

// canonicalScratch resolves the scratch directory to its canonical absolute
// path (on macOS $TMPDIR is a symlink to /private/var/folders): the server's
// config root and every extracted file live under it, and the server refuses
// a launcher whose visible root is not canonical
// (internal/supervisor/launcher.go validateLauncher).
func canonicalScratch(scratch string) (string, error) {
	scratch, err := filepath.Abs(scratch)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(scratch)
}

func run(binary, archive, scratch string) error {
	scratch, err := canonicalScratch(scratch)
	if err != nil {
		return err
	}
	root := filepath.Join(scratch, "config")
	realRoot := os.Getenv("AIMEBU_REAL_DATA_ROOT")
	if realRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		realRoot = filepath.Join(home, ".aimebu")
	}
	realRoot, err = filepath.Abs(realRoot)
	if err != nil {
		return err
	}
	if root == realRoot {
		return fmt.Errorf("refusing real data root")
	}
	env := append(os.Environ(), "AIMEBU_CONFIG_DIR="+root, "AIMEBU_BIND=127.0.0.1", "AIMEBU_USAGES=0", "AIMEBU_WARM_IDLE=0", "AIMEBU_SENTRY_DSN=off")

	manifestFile := filepath.Join(scratch, "manifest.json")
	sourceDB := filepath.Join(scratch, "source.sqlite")
	if err := extract(archive, "manifest.json", manifestFile); err != nil {
		return err
	}
	rawManifest, err := os.ReadFile(manifestFile)
	if err != nil {
		return err
	}
	manifest, err := parseManifest(rawManifest)
	if err != nil {
		return err
	}
	if err := extract(archive, "server/aimebu.sqlite", sourceDB); err != nil {
		return err
	}
	baseline, err := rows(sourceDB)
	if err != nil {
		return err
	}
	attachments := manifest.attachments()
	fmt.Println("PASS backup manifest and attachment files")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	serverEnv := append(append([]string{}, env...), "AIMEBU_PORT="+strconv.Itoa(port))

	started := false
	var failure error
	func() {
		_, restoreErr, code, err := runBinary(binary, []string{"restore", archive, "--yes"}, serverEnv, 120*time.Second)
		if err != nil || code != 0 {
			failure = fmt.Errorf("restore failed (exit %d): %s %v", code, restoreErr, err)
			return
		}
		fmt.Println("PASS restore into isolated data root")
		restored, err := rows(filepath.Join(root, "server/aimebu.sqlite"))
		if err != nil {
			failure = err
			return
		}
		if failure = compare(restored, baseline, "restored"); failure != nil {
			return
		}
		for _, entry := range attachments {
			file, err := filepath.Abs(filepath.Join(root, entry.Path))
			if err != nil {
				failure = err
				return
			}
			if !strings.HasPrefix(file, root+string(filepath.Separator)) {
				failure = fmt.Errorf("attachment escapes temporary root")
				return
			}
			got, err := digest(file)
			if err != nil || got != entry.SHA256 {
				failure = fmt.Errorf("attachment %s changed", entry.Path)
				return
			}
		}
		fmt.Println("PASS restored attachment contents")
		_, startErr, code, err := runBinary(binary, []string{"server", "start"}, serverEnv, 120*time.Second)
		if err != nil || code != 0 {
			failure = fmt.Errorf("server start failed (exit %d): %s %v", code, startErr, err)
			return
		}
		started = true
		deadline := time.Now().Add(30 * time.Second)
		client := http.Client{Timeout: 2 * time.Second}
		for {
			response, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/api/session", port))
			if err == nil {
				response.Body.Close()
				if response.StatusCode == 200 {
					break
				}
			} else if time.Now().After(deadline) {
				failure = err
				return
			}
			if time.Now().After(deadline) {
				failure = fmt.Errorf("restored server did not answer")
				return
			}
			time.Sleep(200 * time.Millisecond)
		}
		fmt.Println("PASS restored server answers")
		doctorOut, doctorErr, code, err := runBinary(binary, []string{"doctor", "--json"}, serverEnv, 60*time.Second)
		if err != nil || code != 0 {
			failure = fmt.Errorf("doctor failed (exit %d): %s\n%s %v", code, doctorOut, doctorErr, err)
			return
		}
		fmt.Println("PASS live doctor")
		snapshot := filepath.Join(scratch, "restored-snapshot.tar.gz")
		if _, backupErr, code, err := runBinary(binary, []string{"backup", "--out", snapshot}, serverEnv, 120*time.Second); err != nil || code != 0 {
			failure = fmt.Errorf("backup failed (exit %d): %s %v", code, backupErr, err)
			return
		}
		afterDB := filepath.Join(scratch, "after.sqlite")
		if failure = extract(snapshot, "server/aimebu.sqlite", afterDB); failure != nil {
			return
		}
		after, err := rows(afterDB)
		if err != nil {
			failure = err
			return
		}
		failure = compare(after, baseline, "migrated")
	}()
	_, stopErr, code, stopRunErr := runBinary(binary, []string{"server", "stop", "--with-supervisor"}, serverEnv, 40*time.Second)
	if started && (code != 0 || stopRunErr != nil) && failure == nil {
		failure = fmt.Errorf("server cleanup failed: %s %v", stopErr, stopRunErr)
	}
	fmt.Println("PASS server cleanup")
	return failure
}
