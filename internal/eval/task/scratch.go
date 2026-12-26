package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/goccy/go-json"
)

// The isolated bus of one case: a real aimebu-server and aimebu-supervisor
// against a temporary configuration root, the way scripts/scratch-server.cjs
// prepares a scratch server for the page tests and cmd/aimebu starts the
// detached supervisor. Nothing here reads or writes the real data root: the
// environment the two processes run under is the clean one (the agent
// guard's variables and the git config overrides gone, the homes redirected),
// Sentry is off, the embedded supervisor is off because the supervisor is
// this case's own process, and every exit path stops both.
//
// The bus client speaks the server's HTTP API as the case's owner: it seeds
// the project, the team flow, the task room with its worktree, the stand-in
// launcher and the worker, posts the brief and the reviewer's finding, and
// reads the room back as the records the event grader grades.

// scratchEnv is the environment a case's server and supervisor run under:
// the clean environment with the scratch homes and the server's own settings.
// AIMEBU_URL is absent until the supervisor's copy adds it, so no process
// here can reach a real bus.
func scratchEnv(root string, port int) []string {
	home := filepath.Join(root, "home")
	env := append([]string{},
		"HOME="+home,
		"CODEX_HOME="+filepath.Join(home, ".codex"),
		"CLAUDE_CONFIG_DIR="+filepath.Join(home, ".claude"),
		"AIMEBU_CONFIG_DIR="+filepath.Join(root, "config"),
		"AIMEBU_COMMIT_GUARD_PATTERNS="+filepath.Join(root, "commit-guard-patterns"),
		"TMPDIR="+filepath.Join(root, "tmp"),
		"AIMEBU_PORT="+strconv.Itoa(port),
		"AIMEBU_BIND=127.0.0.1",
		"AIMEBU_SENTRY_DSN=off",
		"AIMEBU_EMBEDDED_SUPERVISOR=0",
		"AIMEBU_USAGES=0",
		"AIMEBU_OWNER_LOGIN="+scratchOwner,
		"AIMEBU_OWNER_PASSWORD="+scratchPassword,
	)
	return append(cleanEnv(), env...)
}

const (
	scratchOwner     = "owner"
	scratchPassword  = "task-eval-scratch-password"
	scratchLoginName = "owner"
)

// startServer starts the case's server on a free loopback port and waits
// until it answers, then starts the supervisor against it and waits until
// the machine is connected. The log file beside the processes is what a
// failed case reads; the processes are stopped by scratch.stop.
func (s *scratch) start(ctx context.Context) error {
	logFile, err := os.OpenFile(filepath.Join(s.root, "bus.log"), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	s.logFile = logFile
	port, err := freePort()
	if err != nil {
		return err
	}
	origin := "http://127.0.0.1:" + strconv.Itoa(port)
	// A port taken between the pick and the bind is the one race the start
	// can lose; one retry on the next free port covers it, the way the
	// scratch-server helper does.
	for attempt := 0; attempt < 2; attempt++ {
		env := scratchEnv(s.root, port)
		server := exec.Command(s.binary, "server")
		server.Env = env
		server.Stdout, server.Stderr = logFile, logFile
		if err := server.Start(); err != nil {
			return fmt.Errorf("starting the case server: %w", err)
		}
		s.cmd, s.origin = server, origin
		if err := awaitServer(ctx, origin); err == nil {
			break
		} else if attempt == 1 {
			return fmt.Errorf("the case server never answered: %w", err)
		} else {
			s.stop()
			if port, err = freePort(); err != nil {
				return err
			}
			origin = "http://127.0.0.1:" + strconv.Itoa(port)
		}
	}
	supervisor := exec.Command(s.binary, "supervisor", "--local")
	supervisor.Env = append(scratchEnv(s.root, port), "AIMEBU_URL="+s.origin)
	supervisor.Stdout, supervisor.Stderr = logFile, logFile
	if err := supervisor.Start(); err != nil {
		return fmt.Errorf("starting the case supervisor: %w", err)
	}
	s.supCmd = supervisor
	if err := s.awaitMachine(ctx); err != nil {
		return err
	}
	return nil
}

// awaitServer polls the server until it answers an unauthenticated request.
func awaitServer(ctx context.Context, origin string) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/api/setup/status", nil)
		if err != nil {
			return err
		}
		resp, err := http.DefaultClient.Do(req)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the server did not answer within 30s: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// awaitMachine polls the machine list until the host machine is connected
// (its row says so), so a launcher request has someone to ask and a spawn
// has someone to deliver to.
func (s *scratch) awaitMachine(ctx context.Context) error {
	b, err := newBus(s.origin)
	if err != nil {
		return err
	}
	if err := b.login(ctx); err != nil {
		// The login works once the server is up; keep trying until the
		// deadline before calling the start a failure.
		deadline := time.Now().Add(30 * time.Second)
		for {
			if err = b.login(ctx); err == nil {
				break
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("login on the case server: %w", err)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for {
		var out machineListReply
		err := b.get(ctx, "/api/machines", &out)
		if err == nil {
			for _, m := range out.Machines {
				if m.IsHost && m.Connected {
					s.machineID = m.ID
					return nil
				}
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the case supervisor did not connect within 30s (last list error: %v)", err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func freePort() (int, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port, nil
}

// bus is the owner's HTTP client of one case's server.
type bus struct {
	origin string
	client *http.Client
	csrf   string
}

// login signs in as the scratch owner and keeps the session in the jar.
func (b *bus) login(ctx context.Context) error {
	var out struct {
		CSRFToken string `json:"csrf_token"`
	}
	if _, err := b.raw(ctx, http.MethodPost, "/api/login",
		map[string]string{"login": scratchLoginName, "password": scratchPassword}, &out, nil); err != nil {
		return err
	}
	b.csrf = out.CSRFToken
	if b.csrf == "" {
		return errors.New("login returned no csrf token")
	}
	return nil
}

// get and post are the two calls the seeding needs; both speak JSON and
// both answer with the body decoded, or with the server's error text.
func (b *bus) get(ctx context.Context, path string, out any) error {
	_, err := b.raw(ctx, http.MethodGet, path, nil, out, nil)
	return err
}

func (b *bus) post(ctx context.Context, method, path string, body, out any) error {
	_, err := b.raw(ctx, method, path, body, out, nil)
	return err
}

// postKey is a post that carries an idempotency key, the way the spawn
// route demands one.
func (b *bus) postKey(ctx context.Context, method, path string, body, out any, key string) error {
	_, err := b.raw(ctx, method, path, body, out, map[string]string{"Idempotency-Key": key})
	return err
}

// raw performs one call. A non-2xx answer is an error carrying the server's
// own code and message, so a failed seeding step names its reason.
func (b *bus) raw(ctx context.Context, method, path string, body, out any, extra map[string]string) (http.Header, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = strings.NewReader(string(encoded))
	}
	req, err := http.NewRequestWithContext(ctx, method, b.origin+path, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, value := range extra {
		req.Header.Set(name, value)
	}
	if b.csrf != "" && method != http.MethodGet {
		req.Header.Set("X-CSRF-Token", b.csrf)
	}
	resp, err := b.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var failure struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		_ = json.Unmarshal(data, &failure)
		return resp.Header, fmt.Errorf("%s %s: %d %s: %s", method, path, resp.StatusCode, failure.Error, failure.Message)
	}
	if out != nil && len(data) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp.Header, fmt.Errorf("%s %s: decoding the answer: %w", method, path, err)
		}
	}
	return resp.Header, nil
}

func mustURL(raw string) *url.URL {
	parsed, err := url.Parse(raw)
	if err != nil {
		panic(err)
	}
	return parsed
}

// newBus is the owner's client of a running case server: its jar keeps the
// login session.
func newBus(origin string) (*bus, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return nil, err
	}
	return &bus{origin: origin, client: &http.Client{Jar: jar}}, nil
}
