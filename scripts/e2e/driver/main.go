// The host side of make e2e: build and start an isolated scratch server, then
// run the browser checks in the pinned container. It needs Go and Docker only.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/hrubymar10/aimebu/v2/internal/gitenv"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "e2e:", err)
		os.Exit(1)
	}
}

func run() error {
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("/tmp", "aimebu-e2e-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	for _, name := range []string{"home", "config", "project"} {
		if err := os.MkdirAll(filepath.Join(tmp, name), 0700); err != nil {
			return err
		}
	}
	project := filepath.Join(tmp, "project")
	git := exec.Command("git", "init", "-q", project)
	git.Env = cleanEnv()
	if output, err := git.CombinedOutput(); err != nil {
		return fmt.Errorf("git init: %w: %s", err, output)
	}
	build := exec.Command("go", "build", "-o", filepath.Join(tmp, "aimebu"), "./cmd/aimebu")
	build.Env = append(cleanEnv(), "HOME="+filepath.Join(tmp, "home"), "CODEX_HOME="+filepath.Join(tmp, "home", ".codex"),
		"CLAUDE_CONFIG_DIR="+filepath.Join(tmp, "home", ".claude"), "AIMEBU_CONFIG_DIR="+filepath.Join(tmp, "config"), "TMPDIR="+tmp, "AIMEBU_SENTRY_DSN=off")
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return fmt.Errorf("build scratch server: %w", err)
	}
	address, err := freeAddress()
	if err != nil {
		return err
	}
	_, port, _ := net.SplitHostPort(address)
	browserImage, err := browserImage(root)
	if err != nil {
		return err
	}
	probeListener, peer, release, err := startProbe()
	if err != nil {
		return err
	}
	probe := probeListener.(*net.TCPListener)
	defer probe.Close()
	hostGateway, err := dockerHostGateway()
	if err != nil {
		return err
	}
	start := time.Now()
	args := []string{"run", "--rm", "--init", "--add-host=host.docker.internal:" + hostGateway,
		"--mount", "type=bind,src=" + filepath.Join(root, "scripts", "e2e") + ",dst=/work,readonly", "-w", "/work",
		"--mount", "type=bind,src=" + filepath.Join(root, "scripts") + ",dst=/mocks,readonly",
		"-e", "AIMEBU_E2E_BASE_URL=http://host.docker.internal:" + port,
		"-e", "AIMEBU_E2E_PROBE_URL=http://host.docker.internal:" + fmt.Sprint(probe.Addr().(*net.TCPAddr).Port),
		"-e", "AIMEBU_E2E_PROJECT_FOLDER=" + project,
		"-e", "AIMEBU_E2E_BROWSER=" + os.Getenv("AIMEBU_E2E_BROWSER"),
		"-e", "AIMEBU_E2E_SPEC=" + os.Getenv("AIMEBU_E2E_SPEC"),
		browserImage}
	args = append(args, browserCommand()...)
	browserContext, stopBrowser := context.WithCancel(context.Background())
	defer stopBrowser()
	browserDone := make(chan error, 1)
	go func() { browserDone <- runDocker(browserContext, args, os.Stdout, os.Stderr) }()
	var dockerIP string
	if err := awaitScratchContact(peer, browserDone, hostGateway, probe, browserImage, &dockerIP, nil); err != nil {
		return err
	}
	fmt.Printf("e2e browser contacted the scratch host: %s\n", time.Since(start).Round(time.Millisecond))
	ip := net.ParseIP(dockerIP)
	if ip == nil || ip.To4() == nil {
		return fmt.Errorf("unexpected Docker peer address %q", dockerIP)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	server := exec.CommandContext(ctx, filepath.Join(tmp, "aimebu"), "server")
	server.Env = append(cleanEnv(),
		"HOME="+filepath.Join(tmp, "home"), "CODEX_HOME="+filepath.Join(tmp, "home", ".codex"),
		"CLAUDE_CONFIG_DIR="+filepath.Join(tmp, "home", ".claude"), "AIMEBU_CONFIG_DIR="+filepath.Join(tmp, "config"),
		"TMPDIR="+tmp, "AIMEBU_BIND=0.0.0.0", "AIMEBU_PORT="+port,
		"AIMEBU_ALLOW="+ip.String()+"/32,127.0.0.0/8,::1/128", "AIMEBU_ALLOWED_HOSTS=host.docker.internal",
		"AIMEBU_OWNER_LOGIN=owner", "AIMEBU_OWNER_PASSWORD=test-password-123", "AIMEBU_USAGES=0",
		"AIMEBU_EMBEDDED_SUPERVISOR=0", "AIMEBU_SENTRY_DSN=off")
	server.Stdout, server.Stderr = os.Stdout, os.Stderr
	if err := server.Start(); err != nil {
		return fmt.Errorf("start scratch server: %w", err)
	}
	defer func() { cancel(); _ = server.Wait() }()
	if err := waitServer(port); err != nil {
		return err
	}
	close(release)
	err = <-browserDone
	fmt.Printf("e2e browser run: %s\n", time.Since(start).Round(time.Millisecond))
	if err != nil {
		return fmt.Errorf("browser checks: %w", err)
	}
	return nil
}

// A content tag keeps the approved package layer local and rebuilds it only
// when its Dockerfile changes. Nothing is installed in the checkout or host.
func browserImage(root string) (string, error) {
	file := filepath.Join(root, "scripts", "e2e", "Dockerfile")
	contents, err := os.ReadFile(file)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(contents)
	tag := fmt.Sprintf("aimebu-e2e-playwright:%x", digest[:8])
	check := exec.Command("docker", "images", "-q", tag)
	output, err := check.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("inspect e2e image: %w: %s", err, output)
	}
	if strings.TrimSpace(string(output)) != "" {
		fmt.Println("e2e: cached browser image", tag)
		return tag, nil
	}
	fmt.Println("e2e: building browser image", tag)
	build := exec.Command("docker", "build", "-f", file, "-t", tag, filepath.Dir(file))
	build.Stdout, build.Stderr = os.Stdout, os.Stderr
	if err := build.Run(); err != nil {
		return "", fmt.Errorf("build e2e browser image: %w", err)
	}
	return tag, nil
}

func browserCommand() []string {
	return []string{"sh", "-c", "node -e \"fetch(process.env.AIMEBU_E2E_PROBE_URL).then(r => { if (!r.ok) process.exit(1) }).catch(e => { console.error(e); process.exit(1) })\" && node run.cjs"}
}

// scratchContactWait is how long the single browser container has to reach the scratch host's probe. The
// old bound was a literal 45 seconds (main.go:94 on the base), under which a cold Docker on the owner's Mac
// never started the container (an image pull after a daemon restart, the first run's cold caches), and
// make e2e died before any browser test with a one-line message that said nothing about why. The bound is
// now a conservative 4x that old bound: 3 minutes. It is not a measured Mac number; nothing here measured
// one. AIMEBU_E2E_CONTACT_WAIT overrides it (seconds), so a runner with a demonstrably slower cold start
// can raise it without an edit. A value that is not a positive integer is ignored with a log line, so a
// typo does not silently shorten or lengthen the wait.
const scratchContactWait = 3 * time.Minute

// scratchContactWaitOrDefault resolves the wait from the environment; wait, when not nil, wins (tests use
// it to make the deadline exact instead of wall-clock racing the fake).
func scratchContactWaitOrDefault(wait *time.Duration) time.Duration {
	if wait != nil {
		return *wait
	}
	if seconds := os.Getenv("AIMEBU_E2E_CONTACT_WAIT"); seconds != "" {
		if n, err := strconv.Atoi(seconds); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
		log.Printf("e2e: AIMEBU_E2E_CONTACT_WAIT=%q is not a positive number of seconds; using the default %v", seconds, scratchContactWait)
	}
	return scratchContactWait
}

// diagnosticDockerWait bounds each diagnostic docker command: a daemon that is slow or wedged must not turn
// the timeout's error into a hang. 10 seconds answers `docker ps` and `docker logs` on any daemon that can
// answer at all; a wedged one fails the command and the failure text says so inline. A var, not a const, so
// the tests can shrink it and prove the bound is enforced (a fake command that blocks until its context is
// done fails within it).
var diagnosticDockerWait = 10 * time.Second

// awaitScratchContact waits for the one browser container to reach the scratch host's probe, the same
// single container and the same select the base code had: the container's request on peer, the docker
// command's end on browserDone, or the deadline. Only the deadline is new (4x the old 45 s, see
// scratchContactWait), and only on the deadline do the diagnostics run: what Docker reports about the
// container (its state, or that Docker never started one) and a tail of the container's logs, so a Mac
// that spent its budget on a cold start says why instead of dying with a bare sentence.
func awaitScratchContact(peer <-chan string, browserDone <-chan error, hostGateway string, probe *net.TCPListener, browserImage string, dockerIP *string, wait *time.Duration) error {
	var dockerIPValue string
	bound := scratchContactWaitOrDefault(wait)
	select {
	case dockerIPValue = <-peer:
	case err := <-browserDone:
		if err == nil {
			err = fmt.Errorf("the browser command ended without reaching the scratch host")
		}
		return fmt.Errorf("browser container did not reach scratch host: %w", err)
	case <-time.After(bound):
		return fmt.Errorf("browser container did not reach scratch host within %v; the probe waited on gateway address %s, port %d; docker reports about the browser container: %s; docker logs tail of the last browser container: %s",
			bound, hostGateway, probe.Addr().(*net.TCPAddr).Port,
			dockerContainerReport(browserImage), dockerLogsTail(browserImage))
	}
	if dockerIP != nil {
		*dockerIP = dockerIPValue
	}
	return nil
}

// dockerContainerReport says what Docker itself reports about the browser container at the moment the wait
// gave up: its state and status, or a short reason when Docker answers nothing (a daemon that never started
// the container reports no container at all, which is itself the answer).
func dockerContainerReport(browserImage string) string {
	ctx, cancel := context.WithTimeout(context.Background(), diagnosticDockerWait)
	defer cancel()
	var out bytes.Buffer
	err := runDocker(ctx, []string{"ps", "-a", "--filter", "ancestor=" + browserImage,
		"--format", "{{.ID}} {{.Status}} {{.Image}}"}, &out, nil)
	if err != nil {
		return fmt.Sprintf("(docker ps failed within %v: %v)", diagnosticDockerWait, err)
	}
	if lines := strings.TrimSpace(out.String()); lines != "" {
		return lines
	}
	return "(no container of the browser image is listed; Docker never started it)"
}

// dockerLogsTail shows the last lines the most recent browser container wrote, so a probe that started and
// failed inside the container (a bad resolve, a refused connection) says so instead of the wait dying
// silently.
func dockerLogsTail(browserImage string) string {
	ctx, cancel := context.WithTimeout(context.Background(), diagnosticDockerWait)
	defer cancel()
	var id bytes.Buffer
	if err := runDocker(ctx, []string{"ps", "-a", "-q", "--latest",
		"--filter", "ancestor=" + browserImage}, &id, nil); err != nil || id.Len() == 0 {
		return "(none)"
	}
	var logs bytes.Buffer
	if err := runDocker(ctx, []string{"logs", "--tail", "20",
		strings.TrimSpace(id.String())}, &logs, nil); err != nil {
		return fmt.Sprintf("(docker logs failed within %v: %v)", diagnosticDockerWait, err)
	}
	return strings.TrimSpace(logs.String())
}

func dockerHostGateway() (string, error) {
	value := os.Getenv("AIMEBU_E2E_DOCKER_HOST")
	if value != "" {
		return deriveDockerHost(value, false, "")
	}
	if _, err := os.Stat("/.dockerenv"); os.IsNotExist(err) {
		return "host-gateway", nil
	} else if err != nil {
		return "", fmt.Errorf("check container environment: %w", err)
	}
	// A UDP dial chooses the IPv4 interface for the container's default route
	// without sending a packet. Docker uses this address to reach the server.
	connection, err := net.Dial("udp4", "192.0.2.1:80")
	if err != nil {
		return "", fmt.Errorf("determine container IPv4 address: %w", err)
	}
	defer connection.Close()
	return deriveDockerHost("", true, connection.LocalAddr().(*net.UDPAddr).IP.String())
}

func deriveDockerHost(explicit string, inContainer bool, routeIP string) (string, error) {
	if explicit == "" && !inContainer {
		return "host-gateway", nil
	}
	value := explicit
	if value == "" {
		value = routeIP
	}
	ip := net.ParseIP(value)
	if ip == nil || ip.To4() == nil || ip.IsUnspecified() || ip.IsLoopback() {
		if explicit != "" {
			return "", fmt.Errorf("AIMEBU_E2E_DOCKER_HOST must be a usable IPv4 address")
		}
		return "", fmt.Errorf("cannot determine a usable container IPv4 address; set AIMEBU_E2E_DOCKER_HOST")
	}
	return ip.String(), nil
}

func freeAddress() (string, error) {
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		return "", err
	}
	address := listener.Addr().String()
	return address, listener.Close()
}

func startProbe() (net.Listener, <-chan string, chan struct{}, error) {
	listener, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		return nil, nil, nil, err
	}
	peer := make(chan string, 1)
	release := make(chan struct{})
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, _ := net.SplitHostPort(r.RemoteAddr)
		peer <- host
		<-release
		_, _ = io.WriteString(w, "ok")
	})}
	go server.Serve(listener)
	return listener, peer, release, nil
}

func waitServer(port string) error {
	client := &http.Client{Timeout: time.Second}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		response, err := client.Get("http://127.0.0.1:" + port)
		if err == nil {
			response.Body.Close()
			if response.StatusCode == 200 {
				return nil
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("scratch server did not answer on verified-free port %s", port)
}

// cleanEnv is the environment of the scratch server build and run. It drops the AIMEBU_* variables and the agent's
// home and temporary directories, and it drops the agent's git shim directories from PATH. An agent process has the
// shim first on PATH (internal/adapter/checkoutguard.go); the shim fails closed without the guard environment that
// was just dropped, so the build's VCS stamping would die with "error obtaining VCS status". This mirrors
// internal/testenv's dropGitShimFromPath, which this non-test package cannot import (testenv imports testing).
func cleanEnv() []string {
	shimDir := os.Getenv("AIMEBU_GUARD_SHIMDIR")
	var env []string
	for _, item := range gitenv.WithoutRepository(os.Environ()) {
		if strings.HasPrefix(item, "AIMEBU_") || strings.HasPrefix(item, "AIMEBU2_") ||
			strings.HasPrefix(item, "HOME=") || strings.HasPrefix(item, "CODEX_HOME=") ||
			strings.HasPrefix(item, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(item, "TMPDIR=") {
			continue
		}
		if path, ok := strings.CutPrefix(item, "PATH="); ok {
			item = "PATH=" + dropGitShimFromPath(path, shimDir)
		}
		env = append(env, item)
	}
	return env
}

// dropGitShimFromPath removes every PATH entry that is a git shim directory: the one AIMEBU_GUARD_SHIMDIR named, and
// any directory whose git script carries the shim's aimebu_git_shim() marker line.
func dropGitShimFromPath(path, shimDir string) string {
	if resolved, err := filepath.EvalSymlinks(shimDir); err == nil {
		shimDir = resolved
	}
	var kept []string
	for _, dir := range filepath.SplitList(path) {
		if isGitShimDir(dir, shimDir) {
			continue
		}
		kept = append(kept, dir)
	}
	return strings.Join(kept, string(filepath.ListSeparator))
}

// isGitShimDir says whether dir is a git shim directory. A directory with no git, or with a real git binary (not a
// script carrying the marker), is not one.
func isGitShimDir(dir, shimDir string) bool {
	if dir == "" {
		return false
	}
	if shimDir != "" {
		if resolved, err := filepath.EvalSymlinks(dir); err == nil {
			dir = resolved
		}
		if filepath.Clean(dir) == filepath.Clean(shimDir) {
			return true
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "git"))
	if err != nil {
		return false
	}
	return strings.Contains(string(data), "aimebu_git_shim()")
}

// runDocker is every docker command the driver's wait and diagnostics run through, swappable in tests so
// none of them needs a daemon. The default is the plain exec.
var runDocker = func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	return cmd.Run()
}
