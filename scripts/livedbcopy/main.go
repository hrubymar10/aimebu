// Command livedbcopy exercises scripts/live-db-copy.sh against a fixture root only: it never touches the machine's real ~/.aimebu* and
// never opens any live database. It builds a WAL-mode database in a temporary root, keeps two writers of its own attached (the fixture's
// own connection, and a second process with a committed row that exists only in the -wal sidecar), runs the copy script while they hold
// the WAL, and asserts the copy passes PRAGMA integrity_check with the WAL's data, that the original files are untouched (their mtimes,
// the -shm one included, do not change and -shm is never copied), and that a PATH without sqlite3 still yields the copy with a
// skipped-check warning. The script's own integrity check needs a sqlite3 binary; where the machine has none the test does the check
// itself through the same SQLite library the server uses, so a green run proves the copy either way.
//
// usage: go run ./scripts/livedbcopy [path-to-live-db-copy.sh]   (default scripts/live-db-copy.sh)
//
// It fails (exit 1, a FAIL line on standard error) on a tree that predates the script, which is the expected red on the parent.
package main

import (
	"bufio"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	if len(os.Args) == 3 && os.Args[1] == "writer" {
		os.Exit(writerMain(os.Args[2]))
	}
	if len(os.Args) > 2 {
		fmt.Fprintln(os.Stderr, "FAIL livedbcopy: usage: go run ./scripts/livedbcopy [path-to-live-db-copy.sh]")
		os.Exit(1)
	}
	script := "scripts/live-db-copy.sh"
	if len(os.Args) == 2 {
		script = os.Args[1]
	}
	if err := run(script); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL livedbcopy: "+err.Error())
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "PASS livedbcopy")
}

func bail(format string, args ...any) error {
	return fmt.Errorf(format, args...)
}

func run(script string) error {
	if _, err := os.Stat(script); err != nil {
		return bail("scripts/live-db-copy.sh not found: %v (this is the expected red on a parent that predates the script)", err)
	}
	explicit := fixtureRoot("fixture")
	if err := runCase("explicit root", script, explicit, nil, []string{explicit}); err != nil {
		return err
	}
	home := tempDir("home")
	if err := os.MkdirAll(filepath.Join(home, ".aimebu", "server"), 0o700); err != nil {
		return err
	}
	if err := runCase("default root", script, filepath.Join(home, ".aimebu"), []string{"HOME=" + home}, nil); err != nil {
		return err
	}
	return runMissingSQLiteCase(script)
}

func fixtureRoot(name string) string {
	root := filepath.Join(tempDir(name), name)
	if err := os.MkdirAll(filepath.Join(root, "server"), 0o700); err != nil {
		panic(err)
	}
	return root
}

func tempDir(name string) string {
	dir, err := os.MkdirTemp("", "livedbcopy-"+name+"-")
	if err != nil {
		panic(err)
	}
	return dir
}

// openFixture creates a WAL-mode database with one committed row and leaves the connection open: it is the "server" of the fixture, the
// process that holds the database open while the copy is made.
func openFixture(path string) (*sql.DB, error) {
	server, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	if _, err := server.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		server.Close()
		return nil, err
	}
	if _, err := server.Exec(`CREATE TABLE t (x INTEGER)`); err != nil {
		server.Close()
		return nil, err
	}
	if _, err := server.Exec(`INSERT INTO t VALUES (42)`); err != nil {
		server.Close()
		return nil, err
	}
	return server, nil
}

// runCase starts the second-process writer, runs the script (env sets the case's environment; a nil args list means the script's default
// root), and asserts the copy, the untouched original and the WAL's data.
func runCase(label, script, root string, env, args []string) error {
	db := filepath.Join(root, "server", "aimebu.sqlite")
	server, err := openFixture(db)
	if err != nil {
		return err
	}
	defer server.Close()

	writer, err := startWriter(db)
	if err != nil {
		return err
	}
	defer writer.stop()
	if err := writer.ready(30 * time.Second); err != nil {
		return bail("%s: %v", label, err)
	}
	wal := db + "-wal"
	if info, err := os.Stat(wal); err != nil || info.Size() == 0 {
		return bail("%s: the fixture has no -wal data (%v)", label, err)
	}
	if _, err := os.Stat(db + "-shm"); err != nil {
		return bail("%s: the fixture has no -shm file: %v", label, err)
	}
	var before []mtime
	for _, name := range []string{db, wal, db + "-shm"} {
		stamped, err := os.Stat(name)
		if err != nil {
			return bail("%s: stat %s: %v", label, name, err)
		}
		before = append(before, mtime{name: name, mod: stamped.ModTime()})
	}

	argv := []string{script}
	argv = append(argv, args...)
	cmd := exec.Command("sh", argv...)
	cmd.Env = childEnv(env)
	out, errText, err := runCapture(cmd)
	writer.stop()
	if err != nil {
		return bail("%s: the script failed (%v): %s", label, err, strings.TrimSpace(errText))
	}
	copyPath := ""
	for _, line := range strings.Split(out, "\n") {
		if path, ok := strings.CutPrefix(line, "copy: "); ok {
			copyPath = strings.TrimSpace(path)
			break
		}
	}
	if copyPath == "" {
		return bail("%s: no copy: line in the output: %q", label, out)
	}
	if info, err := os.Stat(copyPath); err != nil || info.Size() == 0 {
		return bail("%s: the copy %s is missing or empty (%v)", label, copyPath, err)
	}
	for _, stamped := range before {
		after, err := os.Stat(stamped.name)
		if err != nil {
			return bail("%s: stat %s after the run: %v", label, stamped.name, err)
		}
		if !after.ModTime().Equal(stamped.mod) {
			return bail("%s: the original %s was touched by the script", label, stamped.name)
		}
	}
	if !hasSQLite3() {
		// Without a sqlite3 binary the script cannot have opened the copy either, so the copy directory must hold exactly the database
		// and its copied -wal: no -shm, no journal, nothing else.
		if err := assertCleanCopyDir(label, copyPath); err != nil {
			return err
		}
		if !strings.Contains(errText, "integrity_check was skipped") {
			return bail("%s: a missing sqlite3 is not reported as a skipped check: %q", label, strings.TrimSpace(errText))
		}
	}
	if err := checkCopy(copyPath); err != nil {
		return bail("%s: %v", label, err)
	}
	fmt.Fprintf(os.Stderr, "ok livedbcopy: %s (%s)\n", label, copyPath)
	return nil
}

type mtime struct {
	name string
	mod  time.Time
}

type writerProc struct {
	cmd     *exec.Cmd
	lines   *bufio.Scanner
	stopped bool
}

// startWriter runs this program again as a separate process that commits one row into the fixture's WAL and holds the database open
// without checkpointing: the row exists only in the -wal sidecar while the copy is made, and the process is killed afterwards, so the
// clean close that would checkpoint the WAL away never happens.
func startWriter(db string) (*writerProc, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(self, "writer", db)
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &writerProc{cmd: cmd, lines: bufio.NewScanner(pipe)}, nil
}

func (w *writerProc) ready(limit time.Duration) error {
	w.lines.Scan() // blocks until the writer's "ready" line or its death
	if w.lines.Text() != "ready" || w.lines.Err() != nil {
		return errors.New("the writer did not report ready")
	}
	return nil
}

func (w *writerProc) stop() {
	if w.stopped {
		return
	}
	w.stopped = true
	if w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
	}
	_ = w.cmd.Wait()
}

// writerMain is the writer mode: commit one row, report ready, then hold the connection open until the parent kills the process.
func writerMain(db string) int {
	server, err := sql.Open("sqlite", db)
	if err != nil {
		return 1
	}
	defer server.Close()
	if _, err := server.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		return 1
	}
	if _, err := server.Exec(`INSERT INTO t VALUES (7)`); err != nil {
		return 1
	}
	fmt.Println("ready")
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
	}
	return 0
}

// checkCopy opens the copy with the SQLite library the server itself uses and runs the checks the acceptance names: integrity_check says
// ok, and the WAL's committed rows are all there.
func checkCopy(copyPath string) error {
	db, err := sql.Open("sqlite", copyPath)
	if err != nil {
		return bail("open the copy: %v", err)
	}
	defer db.Close()
	var verdict string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&verdict); err != nil {
		return bail("integrity_check on the copy: %v", err)
	}
	if verdict != "ok" {
		return bail("integrity_check on the copy: %s", verdict)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM t`).Scan(&rows); err != nil {
		return bail("read the copy: %v", err)
	}
	if rows != 2 {
		return bail("the copy holds %d rows, want the base row and the WAL's committed one", rows)
	}
	return nil
}

// assertCleanCopyDir fails when the copy directory holds anything but the database and its copied -wal: a -shm or a journal there would
// mean the script created or copied one.
func assertCleanCopyDir(label, copyPath string) error {
	entries, err := os.ReadDir(filepath.Dir(copyPath))
	if err != nil {
		return bail("%s: read the copy directory: %v", label, err)
	}
	want := map[string]bool{filepath.Base(copyPath): true}
	if _, err := os.Stat(copyPath + "-wal"); err == nil {
		want[filepath.Base(copyPath)+"-wal"] = true
	}
	for _, entry := range entries {
		if !want[entry.Name()] {
			return bail("%s: the copy directory holds %s, which the script must not create or copy", label, entry.Name())
		}
	}
	return nil
}

// runMissingSQLiteCase checks the PATH-without-sqlite3 branch of the script where the machine does have sqlite3; on a machine without the
// binary the two cases above already ran that branch and asserted the warning. Like runCase it keeps a second-process writer attached so
// the fixture holds two rows at copy time: without it the copy replays only the fixture connection's own row and checkCopy's two-row
// expectation fails on every machine that has a sqlite3 binary, which the sqlite3-less gate never noticed because the case skips itself
// there (macOS ships /usr/bin/sqlite3, so it was the first place the case really ran).
func runMissingSQLiteCase(script string) error {
	if !hasSQLite3() {
		return nil
	}
	minbin := tempDir("minbin")
	defer os.RemoveAll(minbin)
	for _, tool := range []string{"sh", "cp", "mktemp", "chmod", "rm", "sleep"} {
		found, err := exec.LookPath(tool)
		if err != nil {
			return bail("linking %s into the minimal PATH: %v", tool, err)
		}
		if err := os.Symlink(found, filepath.Join(minbin, tool)); err != nil {
			return err
		}
	}
	root := fixtureRoot("nosqlite")
	db := filepath.Join(root, "server", "aimebu.sqlite")
	server, err := openFixture(db)
	if err != nil {
		return err
	}
	defer server.Close()
	writer, err := startWriter(db)
	if err != nil {
		return err
	}
	defer writer.stop()
	if err := writer.ready(30 * time.Second); err != nil {
		return bail("no-sqlite3: %v", err)
	}
	cmd := exec.Command("sh", script, root)
	cmd.Env = childEnv([]string{"PATH=" + minbin})
	out, errText, err := runCapture(cmd)
	writer.stop()
	if err != nil {
		return bail("no-sqlite3: the script failed (%v): %s", err, strings.TrimSpace(errText))
	}
	if !strings.Contains(out, "copy: ") {
		return bail("no-sqlite3: no copy in the output: %q", out)
	}
	if !strings.Contains(errText, "integrity_check was skipped") {
		return bail("no-sqlite3: the skipped check is not reported: %q", strings.TrimSpace(errText))
	}
	copyPath := strings.TrimSpace(strings.SplitN(out, "copy: ", 2)[1])
	copyPath = strings.SplitN(copyPath, "\n", 2)[0]
	if info, err := os.Stat(copyPath); err != nil || info.Size() == 0 {
		return bail("no-sqlite3: the copy %s is missing or empty (%v)", copyPath, err)
	}
	if err := assertCleanCopyDir("no-sqlite3", copyPath); err != nil {
		return err
	}
	if err := checkCopy(copyPath); err != nil {
		return bail("no-sqlite3: %v", err)
	}
	fmt.Fprintf(os.Stderr, "ok livedbcopy: no-sqlite3 (%s)\n", copyPath)
	return nil
}

func hasSQLite3() bool {
	_, err := exec.LookPath("sqlite3")
	return err == nil
}

// childEnv keeps the parent's environment minus every AIMEBU_* variable (AIMEBU_CONFIG_DIR and AIMEBU_URL must not point anywhere real)
// and appends the case's own entries.
func childEnv(extra []string) []string {
	var out []string
	for _, item := range os.Environ() {
		name, _, ok := strings.Cut(item, "=")
		if ok && strings.HasPrefix(name, "AIMEBU_") {
			continue
		}
		out = append(out, item)
	}
	return append(out, extra...)
}

func runCapture(cmd *exec.Cmd) (string, string, error) {
	stdout := &strings.Builder{}
	stderr := &strings.Builder{}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}
