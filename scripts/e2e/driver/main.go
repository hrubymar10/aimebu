// The host side of make e2e: build and start an isolated scratch server, then
// run the browser checks in the pinned container. It needs Go and Docker only.
package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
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
	probe, peer, release, err := startProbe()
	if err != nil {
		return err
	}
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
	browser := exec.CommandContext(browserContext, "docker", args...)
	browser.Stdout, browser.Stderr = os.Stdout, os.Stderr
	browserDone := make(chan error, 1)
	go func() { browserDone <- browser.Run() }()
	var dockerIP string
	select {
	case dockerIP = <-peer:
	case err = <-browserDone:
		return fmt.Errorf("browser container did not reach scratch host: %w", err)
	case <-time.After(45 * time.Second):
		return fmt.Errorf("browser container did not reach scratch host within 45 seconds")
	}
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

func cleanEnv() []string {
	var env []string
	for _, item := range os.Environ() {
		if strings.HasPrefix(item, "AIMEBU_") || strings.HasPrefix(item, "AIMEBU2_") ||
			strings.HasPrefix(item, "HOME=") || strings.HasPrefix(item, "CODEX_HOME=") ||
			strings.HasPrefix(item, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(item, "TMPDIR=") {
			continue
		}
		env = append(env, item)
	}
	return env
}
