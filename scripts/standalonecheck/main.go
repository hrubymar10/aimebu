// Command standalonecheck serves the embedded UI and starts a detached supervisor from an empty directory.
//
// usage: go run ./scripts/standalonecheck /path/to/aimebu
package main

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/standalonecheck /path/to/aimebu")
		os.Exit(2)
	}
	if _, err := os.Stat(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, "usage: go run ./scripts/standalonecheck /path/to/aimebu")
		os.Exit(2)
	}
	if err := run(os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

// command runs the binary for at most 20 seconds and returns its standard output, its error output and its exit code (-1 when it could not
// run or was killed by the timeout).
func command(binary string, args []string, dir string, env []string) (string, string, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir, cmd.Env = dir, env
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok && ctx.Err() == nil {
			return stdout.String(), stderr.String(), exit.ExitCode()
		}
		return stdout.String(), stderr.String() + err.Error(), -1
	}
	return stdout.String(), "", 0
}

type supervisorAnswer int

const (
	supervisorFailure supervisorAnswer = iota // the status could not be read: the check fails
	supervisorRunning                         // a supervisor is up
	supervisorGone                            // the status says that none runs
)

// supervisorState reads one `supervisor status` run. The supervisor is gone ONLY when the command exited with exactly 1 and said "supervisor is
// not running" on standard output (what it prints and returns for that case, and the only one); it is running when it exited 0 saying so.
// Every other outcome (could not start, killed by the timeout, exit 2, exit 1 with an error on standard error or without the line, no output)
// is a failure of the check, never "gone": status also exits 1 when it cannot read the supervisor files or the server configuration.
func supervisorState(code int, stdout, stderr string) supervisorAnswer {
	if strings.TrimSpace(stderr) != "" {
		return supervisorFailure
	}
	switch {
	case code == 1 && strings.Contains(stdout, "supervisor is not running"):
		return supervisorGone
	case code == 0 && strings.Contains(stdout, "supervisor is running"):
		return supervisorRunning
	}
	return supervisorFailure
}

func get(url string, timeout time.Duration) (int, []byte, error) {
	client := http.Client{Timeout: timeout}
	response, err := client.Get(url)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	return response.StatusCode, body, err
}

// scratchRoot creates the scratch root and resolves it through every symlink
// on its way (on macOS $TMPDIR is a symlink to /private/var/folders): the
// server's HOME, config homes and working directory all live under the
// returned root, and the server refuses a launcher whose visible root is not
// canonical (internal/supervisor/launcher.go validateLauncher).
func scratchRoot(parent string) (string, error) {
	root, err := os.MkdirTemp(parent, "aimebu-standalone-")
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(root)
}

func run(source string) (failure error) {
	root, err := scratchRoot("")
	if err != nil {
		return err
	}
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		return err
	}
	binary := filepath.Join(empty, "aimebu")
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	if err := os.WriteFile(binary, data, 0o755); err != nil {
		return err
	}
	for _, name := range []string{"home", "codex", "claude", "config"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			return err
		}
	}
	port, err := freePort()
	if err != nil {
		return err
	}
	path := "/usr/bin:/bin"
	if runtime.GOOS == "darwin" {
		path = "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin"
	}
	env := []string{
		"HOME=" + filepath.Join(root, "home"),
		"CODEX_HOME=" + filepath.Join(root, "codex"),
		"CLAUDE_CONFIG_DIR=" + filepath.Join(root, "claude"),
		"AIMEBU_CONFIG_DIR=" + filepath.Join(root, "config"),
		"AIMEBU_SENTRY_DSN=off",
		fmt.Sprintf("AIMEBU_PORT=%d", port),
		"AIMEBU_BIND=127.0.0.1",
		"AIMEBU_OWNER_LOGIN=owner",
		"AIMEBU_OWNER_PASSWORD=standalone test password",
		"AIMEBU_USAGES=0",
		"PATH=" + path,
	}
	logPath := filepath.Join(root, "server.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		return err
	}
	server := exec.Command(binary, "server")
	server.Dir, server.Env, server.Stdout, server.Stderr = empty, env, logFile, logFile
	if err := server.Start(); err != nil {
		return err
	}
	exited := make(chan struct{})
	go func() { _ = server.Wait(); close(exited) }()
	hasExited := func() bool {
		select {
		case <-exited:
			return true
		default:
			return false
		}
	}
	// The cleanup is part of the check, and what it checks is the outcome: after `server stop --with-supervisor` the supervisor must be gone
	// (`supervisor status` exits non-zero when none runs), and the scratch directory must be removable. A supervisor that survives the stop
	// is a failure. The stop's own exit code is not: measured on Linux it is 0 in every state (server running, server already ended by
	// SIGTERM with the supervisor up, everything already stopped), but "already stopped" is the one case another platform could report
	// differently, and the survivor check below is what the exit code stood for. An earlier failure stays the one reported.
	defer func() {
		_ = server.Process.Signal(syscall.SIGTERM)
		select {
		case <-exited:
		case <-time.After(10 * time.Second):
			_ = server.Process.Kill()
			<-exited
		}
		var cleanup []string
		stopOut, stopErr, stopCode := command(binary, []string{"server", "stop", "--with-supervisor"}, empty, env)
		stopped := fmt.Sprintf("`server stop --with-supervisor` exit %d: %s %s", stopCode, strings.TrimSpace(stopOut), strings.TrimSpace(stopErr))
		gone := false
		for deadline := time.Now().Add(5 * time.Second); ; {
			out, errOut, code := command(binary, []string{"supervisor", "status"}, empty, env)
			answer := supervisorState(code, out, errOut)
			if answer == supervisorGone {
				gone = true
				break
			}
			if answer == supervisorFailure {
				cleanup = append(cleanup, fmt.Sprintf("`supervisor status` could not be read (exit %d: %s %s) after %s", code, strings.TrimSpace(out), strings.TrimSpace(errOut), stopped))
				gone = true // reported above; not also reported as a survivor
				break
			}
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if !gone {
			cleanup = append(cleanup, "the supervisor is still running after "+stopped)
		}
		if err := logFile.Close(); err != nil {
			cleanup = append(cleanup, "server log: "+err.Error())
		}
		logged, _ := os.ReadFile(logPath)
		// A process that is still exiting may write into the tree while it is removed (and macOS reports "directory not empty" then): retry
		// for up to five seconds, and fail only if it still cannot be removed.
		var removeErr error
		for deadline := time.Now().Add(5 * time.Second); ; {
			if removeErr = os.RemoveAll(root); removeErr == nil || time.Now().After(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
		if removeErr != nil {
			cleanup = append(cleanup, "scratch directory: "+removeErr.Error())
		}
		if failure == nil && len(cleanup) > 0 {
			failure = fmt.Errorf("cleanup failed: %s", strings.Join(cleanup, "; "))
		}
		if failure != nil {
			fmt.Fprintf(os.Stderr, "standalone test failed: %v\n%s\n", failure, logged)
		}
	}()

	deadline := time.Now().Add(45 * time.Second)
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	ready := false
	for time.Now().Before(deadline) {
		if hasExited() {
			return fmt.Errorf("server exited %d", server.ProcessState.ExitCode())
		}
		status, body, err := get(base+"/", 2*time.Second)
		if err == nil && status >= 200 && status < 300 && strings.Contains(string(body), "/bundle/app.js") {
			ready = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !ready {
		return fmt.Errorf("web UI did not start with its embedded bundle")
	}
	status, body, err := get(base+"/bundle/app.js", 5*time.Second)
	if err != nil || status < 200 || status >= 300 || len(body) == 0 {
		return fmt.Errorf("embedded web bundle was empty")
	}
	supervisor := false
	for time.Now().Before(deadline) {
		out, _, code := command(binary, []string{"supervisor", "status"}, empty, env)
		if code == 0 && strings.Contains(out, "supervisor is running") {
			supervisor = true
			break
		}
		time.Sleep(250 * time.Millisecond)
	}
	if !supervisor {
		return fmt.Errorf("detached supervisor did not start")
	}
	fmt.Printf("standalone web UI and detached supervisor passed on port %d\n", port)
	return nil
}
