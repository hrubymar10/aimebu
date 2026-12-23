package opencode

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/goccy/go-json"
	"github.com/hrubymar10/aimebu/v2/internal/adapter"
)

// compactServerUser is the basic-auth username the OpenCode server falls back
// to when OPENCODE_SERVER_USERNAME is unset. `opencode serve --help` offers
// --username/-u and --password/-p, and the password option's default is read
// from OPENCODE_SERVER_PASSWORD (1.19.6 server options).
const compactServerUser = "opencode"

// serverAuth is the basic-auth credential every compaction request carries.
type serverAuth struct {
	user     string
	password string
}

// compactTimeout bounds a whole explicit compaction: starting the headless
// server, the summarize request and its token measurement. Summarizing a long
// session is a model call, so it gets the same order as Claude's operation.
const compactTimeout = 3 * time.Minute

// Compact summarizes a started native session through the OpenCode server's
// session summarize endpoint. The `run` command leaves the session in the
// agent's private database; a headless server started with the same database,
// config document and provider keys summarizes it without running a turn.
// A server returns a boolean, so the token counts are measured from the
// session's messages before and after: the last assistant message's context
// before, and the retained summary's output after.
func (a *Adapter) Compact(ctx context.Context, spec adapter.TurnSpec) (adapter.Compaction, error) {
	if spec.NativeSessionHandle == "" || !spec.NativeSessionStarted {
		return adapter.Compaction{}, errors.New("explicit compaction needs a started native session")
	}
	if a.variant() == "docker" {
		return a.compactDocker(ctx, spec)
	}
	providerID, modelID := splitModel(spec.Agent.Model)
	if providerID == "" || modelID == "" {
		return adapter.Compaction{}, fmt.Errorf("OpenCode model %q must be provider/model", spec.Agent.Model)
	}
	runtimeDir, configHome, _, visibleCheckout, err := a.runtimeDirs(spec)
	if err != nil {
		return adapter.Compaction{}, err
	}
	config, keys, err := compactConfig(spec)
	if err != nil {
		return adapter.Compaction{}, err
	}
	configJSON, err := json.Marshal(config)
	if err != nil {
		return adapter.Compaction{}, err
	}
	dbPath := filepath.Join(runtimeDir, "opencode.db")
	env := adapter.LauncherEnv(childEnv(configHome, dbPath, string(configJSON), keys), spec.LauncherEnvRefs)
	env = adapter.QuietEnv(env, false)
	// A headless server on a loopback port is reachable by every local process,
	// so it must not run unauthenticated: the run carries the agent's provider
	// keys and its session database. The password goes through the environment
	// (not argv, which process listings expose), which `opencode serve` reads
	// as the default of its --password option.
	password, err := serverPassword()
	if err != nil {
		return adapter.Compaction{}, err
	}
	env = append(env, "OPENCODE_SERVER_PASSWORD="+password)
	auth := serverAuth{user: compactServerUser, password: password}

	ctx, cancel := context.WithTimeout(ctx, compactTimeout)
	defer cancel()
	port, err := freePort()
	if err != nil {
		return adapter.Compaction{}, err
	}
	command := a.Command
	if spec.LauncherPath != "" {
		command = spec.LauncherPath
	}
	args := adapter.LauncherArgs(spec, []string{"serve", "--pure", "--hostname", "127.0.0.1", "--port", strconv.Itoa(port)})
	cmd := exec.CommandContext(ctx, command, args...)
	cmd.Dir, cmd.Env = spec.CheckoutPath, env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return adapter.Compaction{}, err
	}
	var tail adapter.StderrTail
	cmd.Stderr = &tail
	if err := cmd.Start(); err != nil {
		return adapter.Compaction{}, err
	}
	defer stopServer(cmd)
	base, err := awaitServer(ctx, stdout, &tail)
	if err != nil {
		return adapter.Compaction{}, err
	}
	if err := requirePassword(ctx, base); err != nil {
		return adapter.Compaction{}, err
	}
	handle := spec.NativeSessionHandle
	pre, _ := contextBefore(ctx, base, handle, visibleCheckout, auth)
	if err := summarize(ctx, base, handle, visibleCheckout, providerID, modelID, auth); err != nil {
		return adapter.Compaction{}, err
	}
	post, _ := summaryAfter(ctx, base, handle, visibleCheckout, auth)
	return adapter.Compaction{PreTokens: pre, PostTokens: post}, nil
}

// serverPassword makes a fresh basic-auth password for one headless server.
func serverPassword() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", fmt.Errorf("generate a compaction server password: %w", err)
	}
	return hex.EncodeToString(raw[:]), nil
}

// requirePassword proves the running server rejects an unauthenticated
// request. A server that predates the password option, or that ignores it,
// would otherwise expose the session database and the provider keys, so
// compaction refuses instead of falling back to an open server.
func requirePassword(ctx context.Context, base string) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/app", nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	response, err := client.Do(request)
	if err != nil {
		return fmt.Errorf("OpenCode compaction server did not answer the password check: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode != http.StatusUnauthorized {
		return errors.New("OpenCode compaction server answered without a password; explicit compaction refuses to run against an unauthenticated server")
	}
	return nil
}

// compactConfig is the private document the compaction server reads: the base
// config, the turn's custom providers, and the compaction reserve a turn with
// custom providers pins. It carries no toolbox or permission block, since no
// model turn runs.
func compactConfig(spec adapter.TurnSpec) (map[string]any, []string, error) {
	config := baseConfig()
	keys, err := addCustomProviders(config, spec)
	if err != nil {
		return nil, nil, err
	}
	if len(spec.Providers) > 0 {
		config["compaction"] = map[string]any{"auto": true, "reserved": opencodeReservedTokens(spec.Providers)}
	}
	return config, keys, nil
}

// splitModel splits OpenCode's provider/model id at the first slash. The
// provider id never contains one; a model id may.
func splitModel(model string) (providerID, modelID string) {
	providerID, modelID, _ = strings.Cut(model, "/")
	return providerID, modelID
}

// freePort asks the kernel for one loopback port the server can bind.
func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port, nil
}

// awaitServer reads the server's startup line and keeps draining its output so
// it never blocks on a full pipe. A start that fails reports what it wrote.
func awaitServer(ctx context.Context, stdout io.Reader, tail *adapter.StderrTail) (string, error) {
	found := make(chan string, 1)
	done := make(chan struct{})
	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 1024*1024)
	go func() {
		defer close(done)
		sent := false
		for scanner.Scan() {
			if !sent {
				if base, ok := serverURL(scanner.Text()); ok {
					sent = true
					found <- base
				}
			}
		}
		if !sent {
			found <- ""
		}
	}()
	return awaitServerWait(ctx, found, done, tail)
}

// awaitServerWait waits for the server's address, its end, or the context.
// The server's end can be observed while the context is already done (an
// exec.CommandContext deadline kills the server): the context's own cause is
// what the caller classifies, so it wins over the end.
func awaitServerWait(ctx context.Context, found <-chan string, done <-chan struct{}, tail *adapter.StderrTail) (string, error) {
	select {
	case base := <-found:
		if base == "" {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			return "", fmt.Errorf("OpenCode compaction server did not report its address: %s", strings.TrimSpace(tail.String()))
		}
		return base, nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-done:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return "", fmt.Errorf("OpenCode compaction server ended before it listened: %s", strings.TrimSpace(tail.String()))
	}
}

// serverURL finds the address in the server's startup line.
func serverURL(line string) (string, bool) {
	const marker = "opencode server listening on "
	index := strings.Index(line, marker)
	if index < 0 {
		return "", false
	}
	return strings.TrimSpace(line[index+len(marker):]), true
}

// stopServer ends the headless server and its group, escalating when it does
// not stop on the terminate.
func stopServer(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pid := cmd.Process.Pid
	_ = syscall.Kill(-pid, syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = syscall.Kill(-pid, syscall.SIGKILL)
		<-done
	}
}

// sessionMessage is one entry of GET /session/{id}/message.
type sessionMessage struct {
	Info struct {
		Role    string `json:"role"`
		Summary bool   `json:"summary"`
		Tokens  struct {
			Input     int64 `json:"input"`
			Output    int64 `json:"output"`
			Reasoning int64 `json:"reasoning"`
			Cache     struct {
				Read  int64 `json:"read"`
				Write int64 `json:"write"`
			} `json:"cache"`
		} `json:"tokens"`
	} `json:"info"`
}

// contextSize is what the next request of the session would carry: the last
// assistant message's input, output and reasoning plus its cache reads and
// writes, the same figure OpenCode's own interface shows.
func (m sessionMessage) contextSize() int64 {
	t := m.Info.Tokens
	return t.Input + t.Output + t.Reasoning + t.Cache.Read + t.Cache.Write
}

// contextBefore measures the context a compaction starts from: the last
// assistant message that produced output and is not itself a summary.
func contextBefore(ctx context.Context, base, sessionID, directory string, auth serverAuth) (int64, error) {
	messages, err := listMessages(ctx, base, sessionID, directory, auth)
	if err != nil {
		return 0, err
	}
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Info.Role != "assistant" || message.Info.Summary || message.Info.Tokens.Output == 0 {
			continue
		}
		return message.contextSize(), nil
	}
	return 0, nil
}

// summaryAfter measures what a compacted session keeps: the summary message's
// output, whose text is the retained conversation. A server that reports no
// summary leaves the count unknown (zero).
func summaryAfter(ctx context.Context, base, sessionID, directory string, auth serverAuth) (int64, error) {
	messages, err := listMessages(ctx, base, sessionID, directory, auth)
	if err != nil {
		return 0, err
	}
	for i := len(messages) - 1; i >= 0; i-- {
		message := messages[i]
		if message.Info.Role == "assistant" && message.Info.Summary {
			return message.Info.Tokens.Output, nil
		}
	}
	return 0, nil
}

func listMessages(ctx context.Context, base, sessionID, directory string, auth serverAuth) ([]sessionMessage, error) {
	query := url.Values{}
	if directory != "" {
		query.Set("directory", directory)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet,
		base+"/session/"+url.PathEscape(sessionID)+"/message?"+query.Encode(), nil)
	if err != nil {
		return nil, err
	}
	var messages []sessionMessage
	if err := doJSON(request, &messages, auth); err != nil {
		return nil, err
	}
	return messages, nil
}

// summarize asks the server to compact the session. The endpoint takes the
// provider and model ids the compaction call would use and answers true once
// the session carries a summary.
func summarize(ctx context.Context, base, sessionID, directory, providerID, modelID string, auth serverAuth) error {
	query := url.Values{}
	if directory != "" {
		query.Set("directory", directory)
	}
	body, err := json.Marshal(map[string]any{"providerID": providerID, "modelID": modelID})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost,
		base+"/session/"+url.PathEscape(sessionID)+"/summarize?"+query.Encode(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	var summarized bool
	if err := doJSON(request, &summarized, auth); err != nil {
		return err
	}
	if !summarized {
		return errors.New("OpenCode summarize did not confirm the compaction")
	}
	return nil
}

// doJSON performs one request and decodes a bounded successful answer. A
// refusal keeps the server's own sentence in the error.
func doJSON(request *http.Request, out any, auth serverAuth) error {
	request.SetBasicAuth(auth.user, auth.password)
	client := &http.Client{Timeout: compactTimeout}
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4*1024*1024))
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return fmt.Errorf("OpenCode server answered %s: %s", response.Status, strings.TrimSpace(string(data)))
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	return json.Unmarshal(data, out)
}
