// Command upgradesmoke smokes a real binary upgrade with a scratch Claude protocol stub.
//
// usage: go run ./scripts/upgradesmoke OLD_BINARY NEW_BINARY SCRATCH_DIR
//
// It starts the old binary's server and supervisor, seeds projects, rooms, messages, agents, an attachment, a turn and a command that are still
// running, swaps in the new binary, and checks that every seeded row survived, that the old supervisor drained and exited only after its job
// finished, and that `doctor` and the logs are clean. The binaries run natively, on whatever OS runs the test.
//
// The stand-in `claude` the server executes is this same program: it copies itself to <scratch>/bin/claude, and when it is started under that
// name it plays the harness protocol (see stub.go) instead of running the smoke.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/textproto"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	json "github.com/goccy/go-json"
)

func main() {
	if filepath.Base(os.Args[0]) == "claude" {
		runStub()
		return
	}
	if len(os.Args) != 4 {
		fmt.Fprintf(os.Stderr, "usage: %s OLD_BINARY NEW_BINARY SCRATCH_DIR\n", os.Args[0])
		os.Exit(2)
	}
	if !isFile(os.Args[1]) || !isFile(os.Args[2]) || !isDir(os.Args[3]) {
		fmt.Fprintln(os.Stderr, "old binary, new binary, and an existing scratch directory required")
		os.Exit(1)
	}
	failure := (&smoke{}).run()
	if failure != nil {
		fmt.Fprintln(os.Stderr, failure)
		os.Exit(1)
	}
}

func isFile(p string) bool { s, err := os.Stat(p); return err == nil && s.Mode().IsRegular() }
func isDir(p string) bool  { s, err := os.Stat(p); return err == nil && s.IsDir() }

func stamp() string { return time.Now().UTC().Format("2006-01-02T15:04:05Z") }

func logf(args ...any) { fmt.Println(args...) }

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// smoke is one run: the scratch tree, the two binaries, the environment they share and the HTTP session with the server.
type smoke struct {
	oldBin, newBin, stub string
	tree, config         string // the scratch tree T and the config directory C of the JS version
	env                  []string
	base                 string
	client               *http.Client
	csrf                 string
	oldPID               int
}

func (s *smoke) touch(name string) error {
	return os.WriteFile(filepath.Join(s.tree, name), nil, 0o644)
}
func (s *smoke) exists(name string) bool {
	_, err := os.Stat(filepath.Join(s.tree, name))
	return err == nil
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

func (s *smoke) setEnv(key, value string) {
	prefix := key + "="
	for i, entry := range s.env {
		if strings.HasPrefix(entry, prefix) {
			s.env[i] = prefix + value
			return
		}
	}
	s.env = append(s.env, prefix+value)
}

// cli runs one of the binaries with the smoke's environment, logs it, and returns its standard output; a non-zero exit fails the smoke.
func (s *smoke) cli(which string, args ...string) (string, error) {
	binary := s.newBin
	if which == "old" {
		binary = s.oldBin
	}
	out, errOut, code := runCommand(binary, args, s.env, 120*time.Second)
	fields := append([]any{"CLI", stamp(), which}, toAny(args)...)
	fields = append(fields, "exit", code, quote(strings.TrimSpace(out)), quote(strings.TrimSpace(errOut)))
	logf(fields...)
	if code != 0 {
		return "", fmt.Errorf("CLI failed")
	}
	return out, nil
}

func toAny(in []string) []any {
	out := make([]any, len(in))
	for i, v := range in {
		out[i] = v
	}
	return out
}

func quote(s string) string { b, _ := json.Marshal(s); return string(b) }

// runCommand runs a binary with a timeout; it returns its output, its error output and its exit code (-1: could not start, or timed out).
func runCommand(binary string, args []string, env []string, timeout time.Duration) (string, string, int) {
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		return "", err.Error(), -1
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		code := 0
		if err != nil {
			code = -1
			if exit, ok := err.(*exec.ExitError); ok {
				code = exit.ExitCode()
			}
		}
		return stdout.String(), stderr.String(), code
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return stdout.String(), stderr.String(), -1
	}
}

// req is one JSON request to the server: the session cookie and CSRF token ride along, a key becomes the Idempotency-Key header.
func (s *smoke) req(method, path string, data any, key string) (any, error) {
	var body io.Reader
	if data != nil {
		raw, err := json.Marshal(data)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	request, err := http.NewRequest(method, s.base+path, body)
	if err != nil {
		return nil, err
	}
	if data != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if s.csrf != "" && method != "GET" {
		request.Header.Set("X-CSRF-Token", s.csrf)
	}
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := s.client.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	text, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		logf("HTTP_ERROR", stamp(), method, path, response.StatusCode, truncate(string(text), 700))
		return nil, fmt.Errorf("HTTP %d", response.StatusCode)
	}
	var result any
	if err := json.Unmarshal(text, &result); err != nil {
		return nil, err
	}
	if (method != "GET" && path != "/api/login") || path == "/api/buildinfo" || path == "/api/machines" {
		encoded, _ := json.Marshal(result)
		logf("HTTP", stamp(), method, path, response.StatusCode, truncate(string(encoded), 700))
	}
	return result, nil
}

// until polls a predicate every 200 ms for 60 seconds; the first truthy value is logged as a PASS line and returned.
func until(label string, predicate func() (any, error)) (any, error) {
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		v, err := predicate()
		if err != nil {
			return nil, err
		}
		if truthy(v) {
			logf("PASS", stamp(), label, v)
			return v, nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return nil, fmt.Errorf("timeout: %s", label)
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	}
	return true
}

// alive says whether the process exists and is not a zombie. It reads the whole process table (`ps -axo pid=,stat=`, the same on Linux and
// macOS) and requires the listing to succeed and to be non-empty: `ps -p <pid>` exits 1 both for "no such process" and for a broken ps, so a
// failing ps would be read as "the process is gone". A listing that fails is an error, never "not alive".
func alive(pid int) (bool, error) {
	out, errOut, code := runCommand("ps", []string{"-axo", "pid=,stat="}, os.Environ(), 10*time.Second)
	if code != 0 || strings.TrimSpace(out) == "" {
		return false, fmt.Errorf("cannot list processes: ps exited %d: %s", code, strings.TrimSpace(errOut))
	}
	return aliveIn(out, pid)
}

// aliveIn looks for pid in a `pid stat` listing; a row whose stat starts with Z is a zombie, which counts as gone. A row that begins with the
// pid but has no stat is a listing this function cannot read, and is an error rather than "gone".
func aliveIn(listing string, pid int) (bool, error) {
	for _, line := range strings.Split(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != strconv.Itoa(pid) {
			continue
		}
		if len(fields) < 2 {
			return false, fmt.Errorf("malformed ps row for pid %d: %q", pid, line)
		}
		return !strings.HasPrefix(fields[1], "Z"), nil
	}
	return false, nil
}

func pyBool(v bool) string {
	if v {
		return "True"
	}
	return "False"
}

// Generic JSON access: the API's answers are decoded into maps and slices. asMap, asList and asString answer "nothing" for a value of
// another type, which is right inside a predicate that is only asking "is this the row I wait for" (a row that does not match fails the
// wait by timeout). Wherever the ABSENCE of a value must fail the check, use field, getString, getList or needList: they return an error.
func asMap(v any) map[string]any { m, _ := v.(map[string]any); return m }
func asList(v any) []any         { l, _ := v.([]any); return l }
func asString(v any) string      { s, _ := v.(string); return s }

// field follows a path of object keys and fails when a step is missing or not an object (a JS `a.b.c` on undefined threw).
func field(v any, path ...string) (any, error) {
	for i, key := range path {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("answer has no object at %s", strings.Join(path[:i], "."))
		}
		next, ok := m[key]
		if !ok || next == nil {
			return nil, fmt.Errorf("answer has no %s", strings.Join(path[:i+1], "."))
		}
		v = next
	}
	return v, nil
}

func getString(v any, path ...string) (string, error) {
	found, err := field(v, path...)
	if err != nil {
		return "", err
	}
	text, ok := found.(string)
	if !ok || text == "" {
		return "", fmt.Errorf("answer has no text at %s", strings.Join(path, "."))
	}
	return text, nil
}

func needList(v any, what string) ([]any, error) {
	list, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s is not a list", what)
	}
	return list, nil
}

func getList(v any, path ...string) ([]any, error) {
	found, err := field(v, path...)
	if err != nil {
		return nil, err
	}
	return needList(found, strings.Join(path, "."))
}

// lostEvents returns the kinds of the system events that name a lost or interrupted turn; the answer must carry an events list.
func lostEvents(systemEvents any) ([]string, error) {
	events, err := getList(systemEvents, "events")
	if err != nil {
		return nil, fmt.Errorf("system-events: %v", err)
	}
	lost := []string{}
	for _, e := range events {
		kind := asString(asMap(e)["kind"])
		if strings.Contains(kind, "lost") || strings.Contains(kind, "interrupt") {
			lost = append(lost, kind)
		}
	}
	return lost, nil
}

// sqliteChecks returns the doctor's "sqlite database" checks; the output must be JSON with a checks list.
func sqliteChecks(doctorOut string) ([]map[string]any, error) {
	var doctor struct {
		Checks []map[string]any `json:"checks"`
	}
	if err := json.Unmarshal([]byte(doctorOut), &doctor); err != nil {
		return nil, fmt.Errorf("doctor output: %v", err)
	}
	if doctor.Checks == nil {
		return nil, fmt.Errorf("doctor output has no checks list")
	}
	schema := []map[string]any{}
	for _, check := range doctor.Checks {
		if asString(check["name"]) == "sqlite database" {
			schema = append(schema, check)
		}
	}
	return schema, nil
}

func (s *smoke) messages(room string) ([]any, error) {
	v, err := s.req("GET", "/api/rooms/"+room+"/messages", nil, "")
	if err != nil {
		return nil, err
	}
	return needList(v, "messages")
}

func (s *smoke) answered(room, body string) (any, error) {
	list, err := s.messages(room)
	if err != nil {
		return nil, err
	}
	for _, m := range list {
		if asString(asMap(m)["body"]) == body && asString(asMap(m)["author_kind"]) == "agent" {
			return true, nil
		}
	}
	return false, nil
}

func (s *smoke) journals() []string {
	var found []string
	root := filepath.Join(s.config, "supervisor")
	_ = filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(path, ".sqlite") {
			found = append(found, path)
		}
		return nil
	})
	if found == nil {
		found = []string{}
	}
	return found
}

// scratchTree creates the scratch root and resolves it through every symlink
// on its way (on macOS $TMPDIR is a symlink to /private/var/folders): the
// smoke builds every path, including the launcher's visible roots, from the
// returned root, and the server refuses a launcher whose visible root is not
// canonical (internal/supervisor/launcher.go validateLauncher).
func scratchTree(parent string) (string, error) {
	tree, err := os.MkdirTemp(parent, "upgrade-")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(tree)
}

func (s *smoke) run() (failure error) {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	var parent string
	if s.oldBin, err = filepath.Abs(os.Args[1]); err != nil {
		return err
	}
	if s.newBin, err = filepath.Abs(os.Args[2]); err != nil {
		return err
	}
	if parent, err = filepath.Abs(os.Args[3]); err != nil {
		return err
	}
	s.tree, err = scratchTree(parent)
	if err != nil {
		return err
	}
	for _, name := range []string{"bin", "home", "codex", "claude", "project"} {
		if err := os.Mkdir(filepath.Join(s.tree, name), 0o755); err != nil {
			return err
		}
	}
	s.stub = filepath.Join(s.tree, "bin", "claude")
	program, err := os.ReadFile(self)
	if err != nil {
		return err
	}
	if err := os.WriteFile(s.stub, program, 0o700); err != nil {
		return err
	}
	s.config = filepath.Join(s.tree, "config-"+strconv.Itoa(os.Getpid()))
	jar, err := cookiejar.New(nil)
	if err != nil {
		return err
	}
	s.client = &http.Client{Jar: jar, Timeout: 15 * time.Second}

	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "AIMEBU_URL=") {
			s.env = append(s.env, entry)
		}
	}
	for key, value := range map[string]string{
		"HOME": filepath.Join(s.tree, "home"), "CODEX_HOME": filepath.Join(s.tree, "codex"), "CLAUDE_CONFIG_DIR": filepath.Join(s.tree, "claude"),
		"AIMEBU_CONFIG_DIR": s.config, "AIMEBU_SENTRY_DSN": "off", "AIMEBU_BIND": "127.0.0.1",
		"AIMEBU_OWNER_LOGIN": "owner", "AIMEBU_OWNER_PASSWORD": "correct horse battery staple",
		"AIMEBU_WEB_BUNDLE": "off", "AIMEBU_USAGES": "0", "AIMEBU_ALLOW_NATIVE": "1", "AIMEBU_WARM_IDLE": "0",
		"PATH": filepath.Join(s.tree, "bin") + ":" + os.Getenv("PATH"),
	} {
		s.setEnv(key, value)
	}

	defer func() {
		if cleanupErr := s.cleanup(); cleanupErr != nil {
			fmt.Fprintln(os.Stderr, cleanupErr)
			if failure == nil {
				failure = cleanupErr
			}
		}
	}()
	if err := s.main(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return err
	}
	return nil
}

func (s *smoke) main() error {
	port, err := freePort()
	if err != nil {
		return err
	}
	s.setEnv("AIMEBU_PORT", strconv.Itoa(port))
	s.base = fmt.Sprintf("http://127.0.0.1:%d", port)
	oldOut, err := s.cli("old", "version")
	if err != nil {
		return err
	}
	newOut, err := s.cli("new", "version")
	if err != nil {
		return err
	}
	oldVersion, newVersion := strings.TrimSpace(oldOut), strings.TrimSpace(newOut)
	// The server swaps instances by comparing this string, so two builds that print the same one cannot be told apart: the new server then
	// takes the old supervisor for its own, never retires it, and every later check passes on the wrong process.
	if oldVersion == newVersion {
		return fmt.Errorf("old and new binaries report the same version (%s); build them with distinct -X main.version values", oldVersion)
	}
	if _, err := s.cli("old", "server", "start"); err != nil {
		return err
	}
	login, err := s.req("POST", "/api/login", map[string]any{"login": "owner", "password": "correct horse battery staple"}, "")
	if err != nil {
		return err
	}
	if s.csrf, err = getString(login, "csrf_token"); err != nil {
		return fmt.Errorf("login: %v", err)
	}
	projectDir := filepath.Join(s.tree, "project")
	project, err := s.req("POST", "/api/projects", map[string]any{"name": "upgrade-probe", "folder": projectDir}, "")
	if err != nil {
		return err
	}
	projectID, err := getString(project, "id")
	if err != nil {
		return fmt.Errorf("project: %v", err)
	}
	roomsAnswer, err := s.req("GET", "/api/projects/"+projectID+"/rooms", nil, "")
	if err != nil {
		return err
	}
	rooms, err := needList(roomsAnswer, "rooms")
	if err != nil {
		return err
	}
	room := ""
	for _, r := range rooms {
		if asString(asMap(r)["kind"]) == "task" {
			room = asString(asMap(r)["id"])
			break
		}
	}
	if room == "" {
		return fmt.Errorf("the project has no task room")
	}
	machines := func() ([]any, error) {
		v, err := s.req("GET", "/api/machines", nil, "")
		if err != nil {
			return nil, err
		}
		return getList(v, "machines")
	}
	connected := func(version string) func() (any, error) {
		return func() (any, error) {
			list, err := machines()
			if err != nil {
				return nil, err
			}
			for _, m := range list {
				if asMap(m)["connected"] == true && asString(asMap(m)["supervisor_version"]) == version {
					return true, nil
				}
			}
			return false, nil
		}
	}
	if _, err := until("old machine connected", connected(oldVersion)); err != nil {
		return err
	}
	list, err := machines()
	if err != nil || len(list) == 0 {
		return fmt.Errorf("no machine: %v", err)
	}
	machine, err := getString(list[0], "id")
	if err != nil {
		return fmt.Errorf("machine: %v", err)
	}
	created, err := s.req("POST", "/api/machines/"+machine+"/launchers", map[string]any{
		"tool": "claude", "name": "scratch", "command": s.stub, "enabled": true, "supports_toolbox": true, "visible_roots": []string{projectDir}}, "")
	if err != nil {
		return err
	}
	launcher, err := getString(created, "config", "id")
	if err != nil {
		return fmt.Errorf("launcher: %v", err)
	}
	if _, err := s.req("PUT", "/api/machines/"+machine+"/launchers/"+launcher+"/models", map[string]any{
		"models": []any{map[string]any{"slug": "haiku", "label": "Haiku", "default": true}}}, ""); err != nil {
		return err
	}
	launcherReady := func() (any, error) {
		v, err := s.req("GET", "/api/machines/"+machine+"/launchers", nil, "")
		if err != nil {
			return nil, err
		}
		rows, err := getList(v, "launchers")
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if asString(asMap(asMap(row)["config"])["id"]) == launcher && asMap(row)["available"] == true {
				return true, nil
			}
		}
		return false, nil
	}
	if _, err := until("scratch launcher available", launcherReady); err != nil {
		return err
	}
	if _, err := s.req("POST", "/api/rooms/"+room+"/agents", map[string]any{
		"name": "oldwork", "role_key": "worker", "tool": "claude", "variant": "native", "launcher_id": launcher, "model": "haiku"}, "old-agent"); err != nil {
		return err
	}
	attachment, err := s.seed(room)
	if err != nil {
		return err
	}
	if _, err := s.req("POST", "/api/rooms/"+room+"/messages", map[string]any{"body": "@oldwork old-release-probe"}, ""); err != nil {
		return err
	}
	if _, err := until("old job started", func() (any, error) { return s.exists("job.id"), nil }); err != nil {
		return err
	}
	jobID, err := os.ReadFile(filepath.Join(s.tree, "job.id"))
	if err != nil {
		return err
	}
	oldTurn, err := os.ReadFile(filepath.Join(s.tree, "old.turn"))
	if err != nil {
		return err
	}
	logf("OLD_TURN", string(oldTurn), "JOB", string(jobID))
	status, err := s.cli("old", "supervisor", "status")
	if err != nil {
		return err
	}
	pidMatch := regexp.MustCompile(`pid (\d+)`).FindStringSubmatch(status)
	if pidMatch == nil {
		return fmt.Errorf("no supervisor pid in %q", status)
	}
	if s.oldPID, err = strconv.Atoi(pidMatch[1]); err != nil {
		return err
	}
	if err := s.mustBeAlive(); err != nil {
		return err
	}
	snapshotFile := filepath.Join(s.tree, "seed-state.json")
	if err := s.snapshot(projectID, room, attachment, snapshotFile); err != nil {
		return err
	}
	logf("PASS seeded projects rooms messages agents attachments and in-flight turn")
	if _, err := s.cli("old", "server", "stop"); err != nil {
		return err
	}
	if err := s.mustBeAlive(); err != nil {
		return err
	}
	if _, err := s.cli("new", "server", "start"); err != nil {
		return err
	}
	buildinfo, err := s.req("GET", "/api/buildinfo", nil, "")
	if err != nil {
		return err
	}
	encoded, _ := json.Marshal(buildinfo)
	logf("BUILD", string(encoded))
	if err := s.compare(projectID, room, attachment, snapshotFile); err != nil {
		return err
	}
	if _, err := until("new machine connected", connected(newVersion)); err != nil {
		return err
	}
	if err := s.logAlive("OLD_ALIVE_DURING_NEW"); err != nil {
		return err
	}
	if err := s.mustBeAlive(); err != nil {
		return err
	}
	overlap, _ := json.Marshal(s.journals())
	logf("JOURNALS_DURING_OVERLAP", string(overlap))
	if _, err := until("scratch launcher available after swap", launcherReady); err != nil {
		return err
	}
	if _, err := s.req("POST", "/api/rooms/"+room+"/agents", map[string]any{
		"name": "newwork", "role_key": "reviewer", "tool": "claude", "variant": "native", "launcher_id": launcher, "model": "haiku"}, "new-agent"); err != nil {
		return err
	}
	if _, err := s.req("POST", "/api/rooms/"+room+"/messages", map[string]any{"body": "@newwork new-release-probe"}, ""); err != nil {
		return err
	}
	if _, err := until("new answer", func() (any, error) { return s.answered(room, "new-answered") }); err != nil {
		return err
	}
	if err := s.mustBeAlive(); err != nil {
		return err
	}
	if err := s.logAlive("OLD_STILL_RUNNING"); err != nil {
		return err
	}
	if err := s.touch("turn.release"); err != nil {
		return err
	}
	if _, err := until("old answer", func() (any, error) { return s.answered(room, "old-answered") }); err != nil {
		return err
	}
	if err := s.mustBeAlive(); err != nil {
		return err
	}
	if err := s.logAlive("OLD_ALIVE_WITH_JOB"); err != nil {
		return err
	}
	if err := s.touch("job.release"); err != nil {
		return err
	}
	if _, err := until("job exit 0 note", func() (any, error) {
		list, err := s.messages(room)
		if err != nil {
			return nil, err
		}
		for _, m := range list {
			body := asString(asMap(m)["body"])
			if asString(asMap(m)["author_kind"]) == "system" && strings.HasPrefix(body, "Command upgrade-job: finished (exit 0") {
				return body, nil
			}
		}
		return nil, nil
	}); err != nil {
		return err
	}
	if _, err := until("old supervisor exited", func() (any, error) {
		running, err := alive(s.oldPID)
		return !running, err
	}); err != nil {
		return err
	}
	if _, err := until("old journal removed", func() (any, error) {
		_, err := os.Stat(filepath.Join(s.config, "supervisor", "journal.sqlite"))
		return os.IsNotExist(err), nil
	}); err != nil {
		return err
	}
	final, err := s.messages(room)
	if err != nil {
		return err
	}
	encoded, _ = json.Marshal(final)
	logf("FINAL_MESSAGES", string(encoded))
	agents, err := s.req("GET", "/api/rooms/"+room+"/agents", nil, "")
	if err != nil {
		return err
	}
	encoded, _ = json.Marshal(agents)
	logf("FINAL_AGENTS", string(encoded))
	systemEvents, err := s.req("GET", "/api/system-events", nil, "")
	if err != nil {
		return err
	}
	lost, err := lostEvents(systemEvents)
	if err != nil {
		return err
	}
	encoded, _ = json.Marshal(lost)
	logf("LOST_OR_INTERRUPTED_EVENTS", string(encoded))
	if len(lost) != 0 {
		return fmt.Errorf("assertion failed: lost or interrupted events")
	}
	finalJournals, _ := json.Marshal(s.journals())
	logf("FINAL_JOURNALS", string(finalJournals))
	doctorOut, _, doctorCode := runCommand(s.newBin, []string{"doctor", "--json"}, s.env, 30*time.Second)
	logf("DOCTOR_EXIT", doctorCode)
	schema, err := sqliteChecks(doctorOut)
	if err != nil {
		return err
	}
	encoded, _ = json.Marshal(schema)
	logf("DOCTOR_SCHEMA", string(encoded))
	if doctorCode != 0 {
		return fmt.Errorf("assertion failed: doctor exit %d", doctorCode)
	}
	if out := os.Getenv("AIMEBU_UPGRADE_BACKUP_OUT"); out != "" {
		if _, err := s.cli("new", "backup", "--out", out); err != nil {
			return err
		}
		logf("PASS seeded backup archive")
	}
	logf("LOG_EXCERPTS")
	for _, name := range []string{"server/aimebu.log", "supervisor/aimebu.log"} {
		raw, err := os.ReadFile(filepath.Join(s.config, name))
		if err != nil {
			return err
		}
		text := string(raw)
		for _, bad := range []string{"unexpected machine frame", "turn_lost", "agent_keys"} {
			if strings.Contains(strings.ToLower(text), bad) {
				return fmt.Errorf("assertion failed: %s mentions %s", name, bad)
			}
		}
		logf(name)
		for _, line := range strings.Split(text, "\n") {
			lower := strings.ToLower(line)
			for _, word := range []string{"supervisor", "migration 14", "turn answered", "turn_lost", "unexpected machine frame", "agent_keys", "command"} {
				if strings.Contains(lower, word) {
					logf(truncate(line, 700))
					break
				}
			}
		}
	}
	return nil
}

func (s *smoke) mustBeAlive() error {
	running, err := alive(s.oldPID)
	if err != nil {
		return err
	}
	if !running {
		return fmt.Errorf("assertion failed: old supervisor %d is not alive", s.oldPID)
	}
	return nil
}

// logAlive logs the old supervisor's state under the given label; a ps that cannot be read fails the smoke.
func (s *smoke) logAlive(label string) error {
	running, err := alive(s.oldPID)
	if err != nil {
		return err
	}
	logf(label, s.oldPID, pyBool(running))
	return nil
}

// ---- the API-only seed and content comparison (the former test-upgrade-state script) ----

// seed uploads an attachment, posts a message that carries it, reads the bytes back, and returns the attachment's id.
func (s *smoke) seed(room string) (string, error) {
	const content = "upgrade attachment content\n"
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="file"; filename="upgrade.txt"`)
	header.Set("Content-Type", "text/plain")
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err := part.Write([]byte(content)); err != nil {
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	request, err := http.NewRequest("POST", s.base+"/api/rooms/"+room+"/attachments", &form)
	if err != nil {
		return "", err
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("X-CSRF-Token", s.csrf)
	response, err := s.client.Do(request)
	if err != nil {
		return "", err
	}
	raw, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil {
		return "", err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return "", fmt.Errorf("POST attachments: HTTP %d %s", response.StatusCode, raw)
	}
	var uploaded any
	if err := json.Unmarshal(raw, &uploaded); err != nil {
		return "", err
	}
	id, err := getString(uploaded, "id")
	if err != nil {
		return "", fmt.Errorf("attachment upload: %v", err)
	}
	if _, err := s.req("POST", "/api/rooms/"+room+"/messages", map[string]any{"body": "seeded message", "attachments": []string{id}}, ""); err != nil {
		return "", err
	}
	got, err := s.rawGet("/api/attachments/" + id)
	if err != nil {
		return "", err
	}
	if string(got) != content {
		return "", fmt.Errorf("seeded attachment bytes differ")
	}
	return id, nil
}

func (s *smoke) rawGet(path string) ([]byte, error) {
	response, err := s.client.Get(s.base + path)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("GET %s: HTTP %d %s", path, response.StatusCode, raw)
	}
	return raw, nil
}

// selectRows keeps the named keys of every row, a missing key as null. The answer must be a list of objects: anything else is an error, as
// it was in the JS version, so that "projects, rooms and agents are unchanged" can never be an empty list compared with an empty list.
func selectRows(rows any, keys ...string) ([]any, error) {
	list, err := needList(rows, "rows")
	if err != nil {
		return nil, err
	}
	out := []any{}
	for _, row := range list {
		object, ok := row.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("a row is not an object")
		}
		picked := make([]any, len(keys))
		for i, key := range keys {
			picked[i] = object[key]
		}
		out = append(out, picked)
	}
	return out, nil
}

type state struct {
	Projects   []any  `json:"projects"`
	Rooms      []any  `json:"rooms"`
	Agents     []any  `json:"agents"`
	Messages   []any  `json:"messages"`
	Attachment string `json:"attachment"`
}

func (s *smoke) state(project, room, attachment string) (*state, error) {
	rows := func(path string, keys ...string) ([]any, error) {
		answer, err := s.req("GET", path, nil, "")
		if err != nil {
			return nil, err
		}
		picked, err := selectRows(answer, keys...)
		if err != nil {
			return nil, fmt.Errorf("GET %s: %v", path, err)
		}
		return picked, nil
	}
	bytesRead, err := s.rawGet("/api/attachments/" + attachment)
	if err != nil {
		return nil, err
	}
	result := &state{}
	if result.Projects, err = rows("/api/projects", "id", "name", "folder"); err != nil {
		return nil, err
	}
	if result.Rooms, err = rows("/api/projects/"+project+"/rooms", "id", "project_id", "kind", "title"); err != nil {
		return nil, err
	}
	if result.Agents, err = rows("/api/rooms/"+room+"/agents", "id", "slug", "role_key", "tool", "model"); err != nil {
		return nil, err
	}
	if result.Messages, err = rows("/api/rooms/"+room+"/messages", "id", "body", "author_kind", "attachments"); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(bytesRead)
	result.Attachment = hex.EncodeToString(sum[:])
	return result, nil
}

// snapshot records the state the old build serves, and requires the seeded message to be in it.
func (s *smoke) snapshot(project, room, attachment, file string) error {
	before, err := s.state(project, room, attachment)
	if err != nil {
		return err
	}
	seeded := false
	for _, m := range before.Messages {
		if asString(asList(m)[1]) == "seeded message" {
			seeded = true
		}
	}
	if !seeded {
		return fmt.Errorf("FAIL upgrade state: the snapshot has no seeded message")
	}
	raw, err := json.Marshal(before)
	if err != nil {
		return err
	}
	return os.WriteFile(file, raw, 0o644)
}

// compare checks that what the new build serves is what the snapshot holds.
func (s *smoke) compare(project, room, attachment, file string) error {
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	var before state
	if err := json.Unmarshal(raw, &before); err != nil {
		return err
	}
	after, err := s.state(project, room, attachment)
	if err != nil {
		return err
	}
	// Both sides go through JSON, so numbers and nulls compare in the same shape.
	normal := func(v any) any { raw, _ := json.Marshal(v); var out any; _ = json.Unmarshal(raw, &out); return out }
	for _, c := range []struct {
		name          string
		before, after []any
	}{{"projects", before.Projects, after.Projects}, {"rooms", before.Rooms, after.Rooms}, {"agents", before.Agents, after.Agents}} {
		if !reflect.DeepEqual(normal(c.after), normal(c.before)) {
			return fmt.Errorf("FAIL upgrade state: %s changed across migration", c.name)
		}
		fmt.Printf("PASS migrated %s count and content\n", c.name)
	}
	ids := map[string]bool{}
	for _, m := range before.Messages {
		ids[asString(asList(m)[0])] = true
	}
	survivors := []any{}
	for _, m := range after.Messages {
		if ids[asString(asList(m)[0])] {
			survivors = append(survivors, m)
		}
	}
	extra := 0
	if os.Getenv("AIMEBU_UPGRADE_CORRUPT_EXPECTED_MESSAGES") == "1" {
		extra = 1
	}
	if len(survivors) != len(before.Messages)+extra {
		return fmt.Errorf("FAIL upgrade state: messages changed across migration")
	}
	if !reflect.DeepEqual(normal(survivors), normal(before.Messages)) {
		return fmt.Errorf("FAIL upgrade state: messages changed across migration")
	}
	fmt.Println("PASS migrated messages count and content")
	if after.Attachment != before.Attachment {
		return fmt.Errorf("FAIL upgrade state: attachment changed across migration")
	}
	fmt.Println("PASS migrated attachment bytes")
	return nil
}

// ---- cleanup ----

// cleanup releases the held turn and job, stops both servers and supervisors, and requires that no process of the run is left.
func (s *smoke) cleanup() error {
	// A cleanup that cannot release the held turn and job still goes on to stop the processes, and then reports the failure.
	var failure error
	for _, name := range []string{"turn.release", "job.release"} {
		if err := s.touch(name); err != nil {
			failure = err
		}
	}
	for _, which := range []string{"new", "old"} {
		binary := s.newBin
		if which == "old" {
			binary = s.oldBin
		}
		out, errOut, code := runCommand(binary, []string{"server", "stop", "--with-supervisor"}, s.env, 30*time.Second)
		logf("CLEANUP_CLI", which, code, quote(strings.TrimSpace(out)), quote(strings.TrimSpace(errOut)))
	}
	var remaining []string
	for i := 0; i < 50; i++ {
		out, _, code := runCommand("ps", []string{"-axo", "pid,command"}, os.Environ(), 10*time.Second)
		if code != 0 || strings.TrimSpace(out) == "" {
			return fmt.Errorf("cannot list processes to check for leftovers: ps exited %d", code)
		}
		remaining = remaining[:0]
		for _, line := range strings.Split(out, "\n") {
			fields := strings.SplitN(strings.TrimSpace(line), " ", 2)
			if len(fields) < 2 || strings.TrimSpace(fields[1]) == "" {
				continue
			}
			command := strings.TrimSpace(fields[1])
			for _, prefix := range []string{s.oldBin, s.newBin, s.stub} {
				if strings.HasPrefix(command, prefix) {
					remaining = append(remaining, line)
					break
				}
			}
		}
		if len(remaining) == 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	encoded, _ := json.Marshal(append([]string{}, remaining...))
	logf("CLEANUP_PROCESS_LINES", string(encoded))
	if len(remaining) != 0 {
		return fmt.Errorf("assertion failed: processes of the run are left")
	}
	if failure != nil {
		return failure
	}
	return os.RemoveAll(s.tree)
}
