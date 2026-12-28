# Contributing to aimebu v2

This guide gets you from a fresh clone to a running, tested change, starting
with the web UI. It is about workflow; behaviour and APIs live in
[README.md](README.md), [docs/reference.md](docs/reference.md), [AGENTS.md](AGENTS.md) (the rules for agents working
in this repo, which apply to people too) and [docs/](docs/). If a command here
stops working, fix this file in the same commit as the change that broke it.

## Prerequisites

- **Go**: the version in `go.mod` (`go 1.27.0` or newer). Dependencies are the
  standard library plus the ones `AGENTS.md` approves (go-json, the websocket
  and sqlite libraries, go-toml, esbuild and the telemetry set; `air` is a
  `make dev` tool only); ask before adding, removing or updating any other.
- **Docker**, for `make test-web`, `make test-eval-task`, `make test-full` and `make e2e`: the web unit tests run in a pinned `node`
  image (see "The web tests in Docker" below), so a machine needs no node of its own for them, and the
  task-eval lane runs `internal/eval/task`'s toolchain-dependent tests in a pinned image that carries go,
  cargo and node with tsc (docs/eval.md, "The task test"), so a machine needs no cargo or global tsc for
  them. The
  upgrade smoke, the backup restore check and the release checks are Go programs (`go run ./scripts/<name>`),
  so `make test-full` needs no host node either: Docker, Go, make, git, a POSIX shell and, where the test
  lock has no `flock(1)` (macOS), python3.
  `WEB_TEST_RUNNER=local` runs them with a local **Node.js** instead (a current release; the tests are
  plain `node` scripts with no `npm install` step and no `package.json`, verified on Node 24). The
  browser scripts (`make test-ui`, the audits) always use the local node, so the gate's UI lane needs
  it and Chromium. Nothing the `Makefile` reads when it
  starts may need node (not even to count CPUs, which is `getconf`, then `sysctl`, then 1): a machine without
  node must be able to run `make test-full`, and `scripts/gotestprogress/makefile_test.go` checks that with a
  PATH that has no node.
  `make e2e` builds a scratch server with the host Go toolchain and runs the
  browser checks in a pinned Playwright image with `playwright@1.65.2` installed
  into a local Docker layer; it needs no host Node, browser or `node_modules`.
  For a focused repeat, set `AIMEBU_E2E_BROWSER=firefox` and
  `AIMEBU_E2E_SPEC=01-signin.cjs` on `make e2e`. An e2e failure prints the
  page's API request sequence and the visible shell state alongside console
  errors, so a timed-out sign-in can be distinguished from delayed startup.
- **Chromium and `puppeteer-core`**, for `make test-ui`, the audit scripts,
  and icon builds. Install `puppeteer-core` globally
  (`npm install -g puppeteer-core`);
  the scripts find it on the normal module path or in
  `/usr/local/lib/node_modules`. The browser scripts use Chromium or Chrome
  from `/Applications` on macOS and common `/usr/bin` paths on Linux. Set
  `CHROMIUM_PATH` to the executable when it lives elsewhere. They run headless
  with `--no-sandbox`.
- `git`, and `make`.

## Run it locally with an isolated environment

Never develop against your real config directory or credentials. The server
and some tests read `~/.codex`, `~/.claude` and the v2 config root, so give
every session its own:

```sh
T=$(mktemp -d)
mkdir -p "$T/home"
export HOME="$T/home" CODEX_HOME="$T/codex" CLAUDE_CONFIG_DIR="$T/claude" \
       AIMEBU_CONFIG_DIR="$T/cfg" AIMEBU_PORT=9885
make dev
```

If you change `HOME`, keep your Go caches by exporting `GOPATH`, `GOCACHE` and
`GOMODCACHE` from `go env` first, or the build starts from scratch.

`make dev` runs the server under `air` (`.air.toml`). It rebuilds `./tmp/aimebu`
when a `.go`, `.html`, `.css`, `.js`, `.mjs` or `.json` file changes and restarts the
server, so edit a file under `web/`, wait a second or two, and reload the
browser. Ctrl-C stops it. If you start it without a terminal, stop it by its
process ID, never with `pkill -f`: that pattern also matches your own shell.
The build carries the checkout's `git describe` as its version, which the page header shows
(`GET /api/buildinfo`), so you can tell which build you are looking at.

Pick a free port with `AIMEBU_PORT` so you do not collide with another
instance. `AIMEBU_BIND` (default `127.0.0.1`) and `AIMEBU_ALLOW` control who
can connect; `aimebu help` lists every `AIMEBU_*` variable.

### First run: the setup token

A fresh config directory has no owner. Unless you set both
`AIMEBU_OWNER_LOGIN` and `AIMEBU_OWNER_PASSWORD`, the server prints a
single-use setup token, a shortcut link and the token file's path:

```
No owner exists yet. Open the setup page and enter this setup token (...):
  setup_...
The token is also in /tmp/tmp.XXXX/cfg/.setup_token
Shortcut that fills the token in for you:
  http://127.0.0.1:9885/setup#token=setup_...
```

Open the shortcut (or open `http://127.0.0.1:9885/`, paste the token), then
create the owner with a login and a password of at least 12 characters. The
token is valid until the server restarts. To skip the page in a scratch
environment, start with `AIMEBU_OWNER_LOGIN` and `AIMEBU_OWNER_PASSWORD`
set. See [docs/auth.md](docs/auth.md).

For UI work without agents, the web app has mock switches such as
`/?mock_inbox=1`, `/?mock_agents=1` and `/?mock_recovery=1`; grep `mock_` in
`web/js` for the full set.

## Which test command to run

| Command | What it runs | Use it |
| --- | --- | --- |
| `make test` | `go test ./...`, with progress output | while iterating on Go code |
| `make test-web` | the browser-free web unit tests (`scripts/test-*.cjs`, run in Node's `vm` over the module source), in Docker (`WEB_TEST_RUNNER=local` for the local node), plus the bundle-ceiling Go test (`go test ./internal/server -run TestTheBundleStaysWithinItsCeilings`, under the test lock, before the scripts) | while iterating on `web/js`; fast, no browser |
| `make test-ui` | the scripts listed in `scripts/ui-tests.list`, a few at a time (`UI_JOBS=n`): the v1 CSS check, the smoke that builds the server, starts a scratch one and drives Chromium through the UI, and a page test for each Preact page | after any visible UI change; needs Chromium and `puppeteer-core` |
| `make e2e` | one short smoke per page in Chromium, Firefox and WebKit, against an isolated scratch server | before a browser-facing change ships; needs Go and Docker |
| `make test-race` | `go test -race ./...`, with progress output; `AIMEBU_EVAL_TASK_LANE_HANDOFF` is exported for its go test, so `internal/eval/task`'s five toolchain-dependent tests hand themselves to the eval lane (`make test-eval-task`) when the host lacks a fixture toolchain, and fail with the lane's guidance otherwise | after touching concurrency, the store, WebSocket or supervisor code |
| `make test-eval-task` | `internal/eval/task`'s tests in the pinned eval-lane image (built from `scripts/eval-lane/Dockerfile`, digest-pinned bases, content-hash tag): no network, read-only source, the host's module cache mounted read-only (docs/eval.md, "The task test") | after touching the task eval or its fixtures; needs Docker, and runs for real on a host that has no cargo, tsc or node |
| `make test-full` | `fmt-check`, `vet`, `test-race`, `test-web`, `test-eval-task`, previous-release upgrade smoke, three-browser `e2e`, release archive and standalone checks | before every commit; it is also what CI runs; needs Docker and a local release tag |
| `make gate` | `test-full` and `test-ui` as two lanes side by side (`GATE_UI_RUNS=2` runs of `test-ui` in its lane), a log for each under `tmp/` | on the tip that is about to be pushed |

`make test` runs Go with `-timeout 25m` per package; `make test-race` (also
used by `make test-full` and CI) uses 45m. On CI's two CPUs, the
`internal/server` race package exceeded 25m without a stuck test. Set
`GO_TEST_TIMEOUT=10m` to restore Go's limit. The `HANG?` line described
below identifies a stuck individual test before the package timeout.

### Running tests side by side

Every test owns its ports (an ephemeral one, asked for when it starts) and its temporary directories (`testenv`
for Go, `mkdtemp` for the scripts), so two runs, or the parts of one run, can share a machine without sharing a
path. That is what the parallel runs rely on, so a new test must keep it: no fixed port, no fixed path.
A port is never picked by listening on `:0`, closing and passing the number on: another run can take it in between.
In Go, a test that starts the in-process server asks for `holdPort(t)` (`cmd/aimebu/heldports_test.go`): it keeps the
listener open and hands that very socket to the server. A script that starts a server process uses `startServer`
(`scripts/server-start.cjs`), which starts it again on a new port if the port was taken. The detached server of
`daemonFixture` and the port a test wants to be closed (`doctor_test.go`'s `downPort`) still have a gap of microseconds.

- **`make test-ui`** runs the lines of `scripts/ui-tests.list` through `scripts/run-jobs.cjs`, `UI_JOBS` of them at
  once (default: a quarter of the CPUs, at most 4; `UI_JOBS=1` is the old one-after-the-other run). Each job has a
  `TMPDIR` of its own, its output is printed whole when it ends, and a failure does not stop the jobs that have not
  started (`--keep-going`, which `make test-ui` passes): every job runs, the end summary lists every failed job by
  name, and the exit status is non-zero when anything failed. The end
  says how long the run took against the sum of the jobs, and `tmp/ui-report-<pid>.json` has every job's result and
  duration. `node scripts/run-jobs.cjs --only chat --label ui scripts/ui-tests.list` runs part of the list, and
  `--shard i/n` takes every n-th line, for splitting a list over machines. The slowest jobs are `test-ui.cjs` itself
  (one long smoke over one server, which cannot be split without a rewrite) and `test-chat-page.cjs`; the run is as
  long as the smoke.
- **`make gate`** runs `make test-full` and `make test-ui` (twice, as `AGENTS.md` asks of a tip that is pushed) as two lanes
  at the same time. Upgrade smoke and e2e run once, inside the full lane.

No CI-only tests: `make test-full` runs every test CI runs. The macOS CI job is
the one platform-lane exception: it repeats a subset of the Go race tests on
another OS; every test in that job also runs in the Linux suite. The release
workflow verifies its archives with `make test-release`; `test-full` builds
and verifies the same four archives using the previous release tag as a
version label. The upgrade smoke builds both refs in disposable worktrees and
removes them on exit. It needs the release tags locally; CI checks out full
history. Docker is required for the web tests and e2e. A missing Docker
executable or daemon fails with a prerequisite message.
- **`make test-race` and `make test`** split the biggest Go packages over several `go test` processes
  (`GO_TEST_SHARDS=internal/server=4,internal/store=3,cmd/aimebu=2`, the default on a machine with 8 or more CPUs;
  `GO_TEST_SHARDS=` runs every package in one piece, as CI does on its two CPUs, where sharding does not help). A
  shard runs `-run '^(A|B|...)$'` for its share of the package's top-level tests and shows as its own package
  (`internal/server [shard 2/4]`). The groups are balanced with the durations in `scripts/shard-weights.json`; a test it
  does not list counts as the package's average, so a stale file only balances worse. Regenerate it from any run:
  `go test -race -json ./internal/server ./internal/store ./cmd/aimebu > /tmp/events.json; node scripts/shard-weights.cjs
  /tmp/events.json > scripts/shard-weights.json`.

### The macOS lane

The `macos` job of `.github/workflows/test.yml` runs `go test -race ./internal/supervisor ./cmd/aimebu ./internal/adapter/...` on
`macos-latest`, with `HOME`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `AIMEBU_CONFIG_DIR` and `TMPDIR` pointed at a throwaway directory (the Go
caches stay put). It exists because a darwin-only failure (a `run_command` cwd opened through `/dev/fd/N`, which gives `ENOTDIR` on macOS)
passed the whole Linux gate. A platform-specific code path therefore needs a test the Linux lane can also run: put the
`runtime.GOOS` check, or the OS call that differs, behind an injectable switch (a package variable or a field a test sets), and test
both branches from the Linux lane through it. The macOS job then checks the real thing, not the only copy of the test.

The separate `.github/workflows/e2e.yml` runs `make e2e` by manual dispatch;
the same target is included in `make test-full`.
Enable its `master` push trigger after the first green manual run. The host
driver discovers the container's peer address with a probe, admits only that
address to its scratch server, and removes the server and fixture when done.
When the checkout itself runs inside a container, set
`AIMEBU_E2E_DOCKER_HOST` to that container's IPv4 address so the sibling
browser container reaches it. On a normal macOS or Linux host the default
Docker host gateway needs no override.

`test-ui` is not part of `test-full`, so run it yourself for UI changes. Two
more scripts check the UI without a server and exit non-zero on findings:
`node scripts/phone-audit.cjs` (tap targets, overlap and reachability at phone
and tablet sizes) and `node scripts/a11y-audit.cjs` (accessible names,
contrast, focus rings).

A new web unit test is a `scripts/test-<name>.cjs` file; add it to the
`WEB_TESTS` list in the `Makefile`, or it never runs.
A new page test (one that starts Chromium) is added as a line of `scripts/ui-tests.list`.

### Reading the test output

`make test` and `make test-race` run `go test -json` through
`scripts/gotestprogress` (the standard library and the JSON package the repo already
uses, no new dependency; `make` builds it into `tmp/<gohostos>-<gohostarch>/`, so a
Mac build and a Linux build of one checkout never collide).
Plain `go test ./...` prints nothing for a package until the whole package is
done, so a stuck test looks like silence. The runner prints:

```
[12:00:01] start  github.com/hrubymar10/aimebu/v2/internal/store
[12:03:10] ok     github.com/hrubymar10/aimebu/v2/internal/store (3m09s)  [4/23 packages]
[12:03:10] slow   github.com/hrubymar10/aimebu/v2/internal/server TestSomething (41s)
[12:03:40] still running after 3m39s, nothing new for 30s  [4/23 packages]
         running github.com/hrubymar10/aimebu/v2/cmd/aimebu TestServerFoo for 2m10s
[12:08:01] HANG?  github.com/hrubymar10/aimebu/v2/cmd/aimebu TestServerFoo has been running for 5m00s
           kill -QUIT 12345    # aimebu.test
```

- `start` / `ok` / `FAIL` per package, with its duration and an `X/Y packages` count
  (`cached` marks a result that was not re-run). A package with no test files only counts.
- A failing test prints right away with everything it logged, and a package that fails
  without a failing test of its own (a build error, a timeout, a crash) prints its output
  and names the tests that never finished. The end of the run lists every failure again,
  the three slowest packages, and the exit status, which is `go test`'s (non-zero on any failure).
- `slow` names a passing top-level test that took 30 s or more (`-slow`).
- **`still running`** appears whenever nothing has happened for 30 s and lists what is running
  and for how long. A package that is only compiling or between tests says so. This is the line
  that tells you where a hung run is stuck.
- **`HANG?`** appears once for a test that has been running for 5 minutes (a normal
  package takes about 5 to 10 minutes under `-race`, but one test should not). It prints the
  `kill -QUIT <pid>` command for the test binary: `SIGQUIT` makes a Go program print the stack
  of every goroutine and exit, the dump appears in that package's FAIL output, and the
  goroutine that is waiting (on a channel, a lock, a socket) shows what the test is waiting for.
  `kill -USR1 <pid of gotestprogress>` does the same for every package that has a test running for
  30 s or more; `-quit-on-hang` does it by itself when the 5 minutes pass.

Flags go in `PROGRESS_FLAGS`, for example `make test-race PROGRESS_FLAGS='-quiet 10s -hang 2m'`
(`-quiet`, `-slow`, `-hang`, `-quit-on-hang`). `make test PLAIN=1` runs plain `go test`.
`make test-web` prints a `[web n/N]` start and end line with the duration for each script, and runs the
bundle-ceiling Go test first: a web change that adds bytes can pass every node script and still fail
`test-full`'s `TestTheBundleStaysWithinItsCeilings` (internal/server/web_bundle_test.go), so `make
test-web` runs it on the host, under the shared test lock (a slot, or the hold it is already inside
when `test-full` runs it), before any script starts.

Tests wait on servers, subprocesses and channels, and a wait with no deadline is how a
test hangs without a word. `cmd/aimebu/testwait_test.go` has the helpers: `receive` waits on
a channel for a limit and dumps the goroutines when it gives up, and `testHTTP` is a client
whose requests have a deadline (`http.DefaultClient` has none). Use them for a new wait, and
make the limit generous: it is for a hang, not for a slow machine.
Assert that an event or state change occurred, using a deadline only to detect a
hang. Do not fail a test because a wall-clock latency crossed a short threshold
on a busy runner; record latency separately when it matters.

Run tests in the isolated environment above. When several people or agents
share one machine, run the slow commands (`test-ui`, `test-full`) one at a
time; the shared workspace gate is `scripts/test-lock.sh <command>`, a first-come-first-served queue on the lock
`/tmp/aimebu-test.lock` that lets up to three commands hold it at once
(`AIMEBU_TEST_LOCK_SLOTS` overrides the count) while keeping the order the
callers asked in across the slots. While it waits it prints "waiting for
the test lock (position N, held by K of M slots: …)" — who holds each slot,
or, when the lock file is held exclusively, "held by X since T" — on
arrival, when the queue position or the holders change, and once every 60
seconds while neither changes. After ten minutes of waiting
(`AIMEBU_TEST_LOCK_WARN`, default 600) it warns once, on stderr, that a
long wait belongs in `run_command`, which wakes the agent when the command
ends, instead of waiting inside a turn. For a `run_command` those lines are in `command_log`.
Per-machine quiet hours with weekday subsets, custom core limits or multiple
rows require a checkout with the current `scripts/test-lock.sh`. Older
checkouts accept only one daily `HH:MM-HH:MM` window with the two-core default.
A run that needs the whole machine — `make test-full`, `make test-ui`, `make gate`,
and anything that needs every core — takes the lock exclusively:
`scripts/test-lock.sh --exclusive <command>` waits until every slot is free,
and while it waits every new queued caller waits behind it, so it cannot be
starved by later slot holders. `make gate` takes one such hold around both
of its lanes. Run `make test-full`, `make gate`, `make test-ui` and `make e2e` directly; they take the lock
themselves and must not be wrapped in `scripts/test-lock.sh`. The gate's
two lanes run side by side inside that hold. Every exclusive hold exports
`AIMEBU_TEST_LOCK_HELD=exclusive` to its children, so nested lock calls reuse
the hold; the `test-full` and `test-ui` recipes skip their own lock when the
marker is set. Standalone runs still lock. A slot holder cannot start a nested
exclusive hold. Plain `flock /tmp/aimebu-test.lock <command>`
and the test-lock script of an older checkout still work: both hold the lock
file exclusively, so they exclude every slot and every exclusive run, and
the other way round; a plain flock just stays unfair and shows an unknown
holder. macOS has no `flock(1)`: there the script takes the same `flock(2)`
locks through python3 (`fcntl.flock`), so the queue, the fairness, the slot
count and the stale-lock rule behave exactly as with the real command, and
with neither `flock` nor a working `python3` on PATH it fails fast with a
message instead of looping.
Tickets are owned by a flock, not a pid, so the queue works across PID namespaces and containers on a shared `/tmp`.
A release gate (the squashed-tip `make gate`) may set `AIMEBU_TEST_LOCK_PRIORITY=1`: it then queues ahead of every normal waiter, though never ahead of the holders that already run, priority callers stay first come first served among themselves, and the wait line reads "(position N, priority lane, held by …)". Normal test runs must not set it; a priority lane everyone uses is no lane.
Quiet hours: `AIMEBU_TEST_LOCK_QUIET='22:00-09:00;Mon-Fri 09:00-18:00/4'`
is a semicolon-separated list of `[days ]HH:MM-HH:MM[/cores]` schedules.
Days may be names, comma sets or inclusive ranges; omitted days mean every
day and omitted cores mean 2. A crossing window belongs to its start day.
`AIMEBU_TEST_LOCK_QUIET_TZ` selects the IANA zone (default local). The lock
holds one slot inside any active window and caps each child at the lowest
active core limit (`GOMAXPROCS`; go test also gets `-p` through `GOFLAGS`, which non-go
commands ignore), and an `--exclusive` run needs every core, so it waits
for the window to end and says so while it waits — whole-machine commands
like `make test-full`, `make gate` and `make test-ui` take the lock exclusively and therefore
wait too.
The owner or an admin can set the same schedules per machine in Settings →
Agents → Machines; the supervisor passes it to new turns and commands. An
explicit `AIMEBU_TEST_LOCK_QUIET` or `AIMEBU_TEST_LOCK_QUIET_TZ` in the
supervisor's own environment wins over the saved value.
Redirect long output to a file and search that, rather than re-running.

Every Go package with tests needs a `TestMain` that calls `testenv.Main(m)`;
packages with custom setup call `testenv.Isolate()` before any test work.
The helper moves home and credential directories to a temporary root and
sets `XDG_CONFIG_HOME`, `XDG_DATA_HOME`, `XDG_CACHE_HOME`, and `XDG_STATE_HOME`
under that root. It clears inherited variable names ending in `_KEY`,
`_TOKEN`, `_SECRET`, `_PASSWORD`, or `_CREDENTIALS`, and names
starting with `OLLAMA_`, `OPENAI_`, `ANTHROPIC_`, `MISTRAL_`, `GEMINI_`,
`XAI_`, `OPENROUTER_`, `OPENCODE_`, `AZURE_`, `AWS_`, `GOOGLE_`, or `GCP_`.
An explicitly set `AIMEBU_LIVE_*` variable opts that process into a live run
and keeps its credential variables; HOME and XDG homes still point to the
temporary root. The helper also removes `AIMEBU_TEST_LOCK_QUIET`,
`AIMEBU_TEST_LOCK_QUIET_TZ` and `AIMEBU_TEST_LOCK_HELD`, in a live run too: the
test lock has already applied them and a run_command environment carries them,
so a test must not inherit them (a test that needs one sets it itself).
Ordinary tests that need a credential set a fixture value.
The helper preserves PATH, TMPDIR, and the effective Go cache paths. The
`internal/testenv` guard fails when a package has tests but its TestMain does
not call `testenv.Main` or `testenv.Isolate`. Tests in the
adapter, supervisor, server, and command packages also call
`testenv.RestrictPATH` after isolation. It exposes only basic tools and skips
machine-wide harness install directories during discovery. Put a fake
executable on the test's
`PATH` when a case needs a harness; never run a real login or launcher.

### The cross-project authorization test

`internal/server/cross_project_authz_test.go` builds two projects, a person who belongs to the first
only, and an agent of the first, and calls every route of the server with the ids of the second
project's objects (project, room, agent, message, attachment, inbox item, command, memory, schedule,
...). Each answer must be a 403 or 404 that carries nothing of the second project; a route that has
a parent id and a child id is also called with the first project's parent and the second's child.
The agent MCP tools that take an id are called the same way, as the first project's agent.

The route list is not written by hand: the test reads every `mux.Handle` and `mux.HandleFunc` call
of the package's sources from the syntax tree (a pattern that is not a string literal fails it). A
route with an id in its path is checked without anyone touching the test, provided the id's kind is
known (`valueFor`); a route **without** an id must be on `crossProjectAllowlist` with the reason it
needs no such check, an MCP tool without an id on `mcpToolsWithoutObjectID`, and an answer that is
not a 403 or 404 on purpose on `crossProjectStatusExceptions`, each with a reason. So a new route
that is neither checked nor allowlisted fails the test. When it does: if the route takes an object
id, make sure its handler checks the caller's access to the object's project and add the id's kind
to `valueFor`; if it takes none, add it to the allowlist with the reason.

### The web tests in Docker

`make test-web` runs the scripts in Docker by default, so every machine uses the same toolchain, and
says so on its first line. The bundle-ceiling Go test that precedes the scripts runs on the host,
not in the container: it needs the Go toolchain and esbuild (internal/server/web_bundle.go), which
the node image does not carry. It is one container for all the scripts, from the digest-pinned image
`WEB_TEST_NODE_IMAGE` (`node:24.22.1-alpine3.24@sha256:06d7adf3…`; override the variable to change it;
the first run pulls it, the only time it needs the network). The repository is mounted read-only at
`/src` and copied (without `.git` and `tmp/`) to a tmpfs at `/work`, where the scripts
run, so nothing can be written back to the checkout. The container has no network, a read-only root
file system, no capabilities, and your user id. The scripts have no npm dependencies and only read
the repository (a script that needs a scratch file uses `os.tmpdir()`). The repository must be in a
folder Docker may share: Docker Desktop and OrbStack share paths under `$HOME`, not `/tmp`.

Before the scripts, the container runs `scripts/check-node-ca.cjs`, which fails when node's bundled store or
the image's system store holds one of the compromised CA roots (2026-10) it names by SHA-256 fingerprint:
a new pin of `WEB_TEST_NODE_IMAGE` must pass it.

`WEB_TEST_RUNNER=local` runs `scripts/test-web.sh` with the `node` on `PATH` instead. There is no
automatic fallback in either direction: with Docker missing or not running, `make test-web` (and
`make test-full`) stops with a message naming `WEB_TEST_RUNNER=local`; with `local` and no node, it
says to install node or drop the variable. `test-ui` and the audits are not affected: they need
Chromium and the local node.

## The `web/` layout

The UI is ES modules with no build step of your own: you edit `web/js` and
reload. Most of it is hand-written DOM code; pages are moving to Preact + htm
one at a time (see [docs/design/frontend-preact.md](docs/design/frontend-preact.md)).
`web/` is embedded into the Go binary (`embed.go`). When the server starts it
bundles the ~240 modules into one script with esbuild, used as a Go library
(`internal/server/web_bundle.go`; no node, no npm, no generated file): the
page loads `/bundle/app.js?v=<content version>` (minified, gzipped, cached for
a year under its version, with a source map beside it) instead of 240 modules,
which is about 290 requests and 1.9 MB down to about 50 and 0.7 MB. The bundle
is made in memory in about 60 ms, once per process, so `make dev` (which
rebuilds and restarts the binary when a web file changes) gets a fresh one with
it. The page itself and the few large text files a load always fetches (the
stylesheets and the vendored Sentry SDK) are gzipped once at start-up too, and
served by `Accept-Encoding`, each encoding under its own ETag with
`Vary: Accept-Encoding`. The modules are still served as files, with a content
version on every
relative import (`./x.js`, `../x.js`) and on the import map, so each module has
exactly one URL. To debug in a browser against the separate modules, start the
server with `AIMEBU_WEB_BUNDLE=off`; the page then starts from `/js/app.js`
with `modulepreload` hints, as it did before the bundle. The bundle is an
optimisation, so when it cannot be made (a file imports something that is not
there) the server logs a WARNING, reports it to Sentry when telemetry is on, and
serves the modules: a broken bundler never makes a broken page. The version in
the page's URLs (`?v=`) includes the bundle's bytes, so a different esbuild
bundling the same sources is not taken for the cached file, and the bundle and its
map carry an ETag for revalidation. The bundle is made when the handler is built at
start, never on a first request.

Tests: the page tests that reach into the app's own modules (`import('/js/chat.js')`,
a dialog or a page class; `test-ui`, the fixture page tests) run on the modules,
because a bundle has no module URLs and a second copy of a module would be a second
instance (their scratch server gets `env: MODULES`, see `scripts/scratch-server.cjs`).
The other page tests drive the page and run on the bundle, which is what people get,
and `scripts/test-bundle-page.cjs` checks the bundle itself: one script and no module of
the app fetched, gzip and cache headers, the dialogs working from it, the source map, and
the switch.

- `web/index.html`: the page shell and the static markup of dialogs and
  panels. Its import map names the vendored Preact runtime; then it loads
  `js/app.js` as a module.
- `web/js/`: one module per concern. `app.js` boots the page and wires the
  rest; `api.js` holds the session (CSRF token, current user, rights) and the
  `request` helper every call uses; `events.js` is the live event stream.
  Main areas: `chat.js` and `composer*.js` (messages and input), `inbox*.js`
  (the Inbox), `settings*.js` and the `*-settings.js` pages (Settings),
  `preferences.js` (per-user preferences saved through
  `/api/me/preferences`). A page of the app lives in `web/js/pages/<page>/`
  (`sidebar` for rooms, `agents` for the agent cards, `members` for room
  members and profiles, `setup` and `onboarding` for first run, `mobile-tabs`,
  and so on).
  Shared UI pieces: `dialogs.js`, `settings-row.js`,
  `popover-focus.js`, `dialog-focus.js`, `notice.js`, `live-region.js`; the
  Preact `IconButton` is `web/js/components/icon-button.js`.
  Logic that can run without a DOM (`*-format.js`, `settings-backup-format.js`,
  `preferences.js` and similar) is loaded straight into Node's `vm` by the
  `scripts/test-*.cjs` tests, so keep browser APIs out of those modules.
- Preact code: `web/js/ui.js` is the only module that imports Preact, htm and signals
  (`scripts/test-preact-vendor.cjs` checks it); components import `html`,
  `render`, the hooks and the signals from it. A page's shared state is
  signals the page owns (see the design doc's State section). `web/js/components/` holds shared pieces
  (`IconButton`, `SettingsRow`, `SettingsGroup`: the same markup as
  `settings-row.js` and the retired raw-DOM `icon-button.js`), `web/js/hooks/` shared hooks, and
  `web/js/pages/<page>/` one page each: its components, a `model.js` with the
  page's pure logic (import-free, tested in `vm`), and a `page.js` adapter that
  gives the settings shell its tab and section.
  Raw DOM writes are forbidden outside the counted allowlist
  `scripts/test-dom-rule.cjs` (in `WEB_TESTS`) enforces; the rule, the
  allowlist and its pending entries are in
  docs/design/frontend-preact.md, "The raw-DOM rule". A page script's long
  async boot evaluate (its body awaits a dynamic `import()`) goes through
  `rootedEvaluate` (`scripts/page-goto.cjs`) instead of a bare `page.evaluate`,
  so the renderer cannot collect the boot promise between fulfillment and the
  delivery of the CDP response ("Promise was collected"); the counted
  allowlist `scripts/test-boot-root-rule.cjs` (also in `WEB_TESTS`) enforces
  it — see "The boot-root rule" in the same doc.
  Markup is written with `html` tagged templates:
  ``html`<button class="btn" onClick=${save}>Save</button>` ``. A container
  belongs to Preact or to hand-written code, never both. A Preact page keeps
  the ids, classes and text the page it replaced had, so `test-ui` and the
  stylesheet keep working.
- Styles are the ten files of `web/css/` (plus a component's own `.css` beside it under `web/js/`), linked by `web/index.html` in this
  order, each putting all of its rules in a named cascade layer (declared in
  `layers.css`, lowest first: `reset`, `tokens`, `base`, `layout`,
  `components`, `themes`, `utilities`). A layer beats the one before it
  whatever the selectors, so what wins is decided by the layer first and by
  specificity and source order only inside one layer. `scripts/test-css-layers.cjs`
  (in `make test-web`) fails on a rule outside a layer, a file `index.html`
  does not link, and a custom-property layer (`tokens.css`, `themes.css`) that
  sets anything but custom properties. The server stamps every
  `/css/*.css` link with the asset version and packs the files; a new file
  needs a `<link>` in `index.html` and nothing else.
  `reset.css` is what every element starts from; `tokens.css` is the dark
  theme's custom properties (palette, type, radius, motion, panel sizes);
  `base.css` is element defaults in three sub-layers (`base.legacy` the first
  stylesheet and the one button system, `base.scoped` v1's reset inside the
  areas already on v1's classes, `base.document` the page font and colours);
  `layout.css` is the page grid; `components-v1.css` (layer `components.v1`,
  the stylesheet v2 took over from v1; since the cutover it is this repo's own
  source of truth, edited directly) and `components-app.css` and
  `components-extra.css` (both `components.app`, loaded in that order, v2's rules over v1's:
  the room, inbox and settings areas, the high-contrast restyles, and what v1
  never had: floating message toolbar, the rich composer, and so on);
  `themes.css` is one `[data-theme]` block per named palette, overriding
  tokens only; `utilities.css` is single-purpose helpers.
  Tokens: colour comes from the palette properties (`--bg-*`, `--text-*`,
  `--accent*`, `--green*`, `--red*`, ...), and a new rule uses the scales in
  `tokens.css` instead of a literal: `--space-1..8` (2 to 20px) for padding,
  margin and gap, `--radius-xs/-sm/--radius/-lg/-xl/-pill/-round`,
  `--font-xs..xl` (10 to 14px), `--duration` and `--shadow-*`. A value that is on
  no step stays a literal until a second use makes it one. A theme in
  `themes.css` sets custom properties and nothing else (the test checks it);
  a component never names a theme, it reads a token, and a look that only one
  theme needs becomes a token that theme sets (`--button-text` is the model).
  The `[data-theme]` rules that still restyle components (the high-contrast
  outlines and button fills in `components-app.css` and
  `components-extra.css`) predate this rule and move to tokens when their
  component is migrated; do not add new ones.
  Naming, for a new component: one root class named for the component
  (`.thing`), its parts `.thing__part`, and its states and variants as
  modifiers on the root (`.thing--compact`, or an ARIA or `data-` attribute
  where one exists: `[aria-pressed=true]`, `[data-state=open]`). Select by that
  class, never by an id or a long chain of tags and ancestors. Write the
  component's rules once, with native nesting (`.thing { & .thing__part { ... }
  &:hover { ... } }`), and put them in a file beside the component in
  `web/js/components/` or the page's folder; its `<link>` goes in `index.html`
  and its rules in `@layer components.app`. Where a component's layout depends
  on the room it sits in rather than on the window, declare it a container
  (`container-type: inline-size`) and use `@container` instead of `@media`.
  Existing classes keep their names until their page moves to Preact.
  The rule for a class v1 also has is v1's: name v2's markup the way v1 does
  (`docs/design/css-v1-class-map.md` lists every rename) rather than restyle
  it. Put a new style in `components-extra.css` when v1 has nothing like it,
  using variables rather than fixed colours so every theme keeps working.
  Contrast against WCAG AA is a printed report in `test-ui` (v1's palette is
  the owner's choice), and `node scripts/a11y-audit.cjs --strict` still
  enforces it. To prove a CSS refactor changed nothing, run
  `node scripts/css-snapshot.cjs` before and after and compare the output.
- `web/icons/`: SVG icons plus the app and favicon images. An icon is drawn
  through a CSS mask in the current text colour: add the file, add an
  `.icon-mask-<name>` rule next to the others in `components-app.css`, and use it
  with `iconButton('<name>', 'Label')`. Raster icons are built by
  `node scripts/build-icons.cjs` from the masters in `assets/`.
- `web/vendor/`: third-party files (Mermaid, the emoji database, syntax
  highlighting, the editor, Preact, htm and signals). Never edit them by hand. `web/vendor/README.md`
  records each file's source, version, checksum and licence; update it in the
  same commit as any change here, including when a new icon comes from a
  catalogue. `scripts/test-svg-headers.cjs` fails if an SVG still carries a
  catalogue's download header.
- `web/sounds/` and `web/manifest.webmanifest`: built-in notification sounds
  and the installable-app manifest.

## UI conventions

- **Icon buttons, never text buttons.** An action is an SVG icon with a
  tooltip (`title`) and an accessible name (`aria-label`). In Preact use the
  shared `IconButton` (`web/js/components/icon-button.js`), which sets all
  three. Reuse an existing
  glyph from `web/icons/` before asking for a new one. Text appears only on
  dialog actions (Cancel, OK) and in places that already use labelled buttons.
- **In-app dialogs, never the browser's.** Do not call `confirm()`, `prompt()`
  or `alert()`. Use `confirmDialog`, `promptDialog`, `formDialog` and
  `noticeDialog` from `dialogs.js`; they return promises, queue one at a time,
  and handle focus and Escape. Destructive confirmations pass `danger: true`.
- **One spacing system in Settings.** Build settings pages from the shared
  row: `settingsRow({ label, desc, control })` in `settings-row.js` produces
  `.settings-group > .settings-row`, and one block of CSS styles it (see the
  `#settings-dialog` rules in `components-app.css`). Do not add one-off margins or
  paddings to a single page; change the shared rule if the spacing is wrong.
- **Phone layouts.** The phone breakpoint is `max-width: 700px`, and phone
  navigation is the bottom tab bar from `web/js/pages/mobile-tabs/`. Tap targets must be
  at least 40 px; run `node scripts/phone-audit.cjs` after any layout change.
  Controls that appear on hover must also appear on focus and always on touch
  screens.
- **Accessibility.** Every control has an accessible name, every focusable
  element a visible focus ring, and text keeps its contrast in every theme;
  `node scripts/a11y-audit.cjs` checks all three, and also that every button
uses one of the shared classes (`.btn`, `.btn-icon`, `.row-btn`).
- **Plain words for users.** Say "Not responding", not an internal state name,
  and never show raw JSON.
- **Experiments.** A/B questions run behind the top-bar pill in
  `ui-variant.js`; its header comment explains how to define one. None runs
  now, and a page moved to Preact is not one: it replaces its legacy module in
  the same change.

## Commits

Use [Conventional Commits](https://www.conventionalcommits.org/):
`type(scope): short imperative summary` (types `feat`, `fix`, `refactor`,
`perf`, `test`, `docs`, `build`, `ci`, `chore`; keep the subject near 72
characters, no trailing period), then a blank line, then a body wrapped at about
72 characters that explains why: the failure, the choice you made, the
trade-off. A subject-only message is not enough for a non-trivial change.
Write the message through a heredoc so the wrapping survives.

Update the documentation in the same commit as the change that makes it stale:
README, `docs/`, this file, `web/vendor/README.md`. Never commit a red tree:
run `make test-full` first (and `make test-ui` for UI changes). Commit as
yourself with plain `git commit`; do not override the author.

## The pre-push hook

The shared pre-push guard runs on `git push`. It is installed into the clone's
`.git/hooks`, so it is not part of the repository; a clone without it simply
skips these checks. It checks, for every commit that is not on a remote yet:

1. **Identity**: author and committer both match the repository's configured
   `user.name` and `user.email`.
2. **Signature**: the commit carries a good GPG signature (status `G` or `U`).
3. **Forbidden words**: the commit message and every added line or path are
   matched against a list of private names kept in the hook; a match asks you
   to confirm at the terminal, so keep such names out of commits and docs.

The hook does not run tests. `make test-full` before committing is on you, and
CI runs it again on every push and pull request. A repository can add its own
extra checks in an executable `.git/hooks/pre-push.local`.
