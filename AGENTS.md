# aimebu v2 contributor instructions

## Documentation

Before changing code, read this file, README.md, and the relevant files in
docs/. Update documentation in the same change whenever behavior, commands,
or the public contract change. `docs/contract.md` is the implementation
contract; changing it requires the room leader's approval.
Name the parts of the system with the component names in the README's Components section (aimebu-server, aimebu-supervisor,
aimebu-app, aimebu-app-ios, aimebu-app-mac) in docs, comments, commit messages and conversation; do not rename existing code or files.
The web UI draws with Preact: raw DOM writes are forbidden outside the
counted allowlist `scripts/test-dom-rule.cjs` enforces (the rule and the
allowlist are in docs/design/frontend-preact.md, "The raw-DOM rule").

## Dependencies

Use the Go standard library by default. The only preapproved external
dependencies are `github.com/goccy/go-json`, `github.com/coder/websocket`,
`modernc.org/sqlite` and `github.com/pelletier/go-toml/v2` (MIT; it reads the person's
Codex `config.toml`), and add each only when implementation needs it.
`github.com/air-verse/air` is approved for `make dev` only, run with
`go run github.com/air-verse/air@<version>` (GPL-3.0). It never belongs in
go.mod and is never imported or linked into aimebu.
`github.com/getsentry/sentry-go` and `.../sentry-go/otel` (MIT) and `go.opentelemetry.io/otel`, `.../otel/sdk` and `.../otel/trace` (Apache-2.0) are
approved for `internal/telemetry` only (owner approval 2026-11-06), with the vendored Sentry browser bundle in `web/vendor/sentry/`.
`github.com/evanw/esbuild` (MIT, v0.28.2) is approved for `internal/server/web_bundle.go`: the server bundles the web UI with it, as a library, when it starts
(owner approval 2026-11-07).
`mcr.microsoft.com/playwright:v1.65.2-noble@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5` (Apache-2.0) is approved for `make e2e` only
(owner approval 2026-12-07 for the 1.65.2 update).
`golang:1.27.5-bookworm@sha256:d545147393d9f53226bb60624f0f53a6173493c9d3eb456ec800e15b9152036e` and
`rust:1.100.1-slim-bookworm@sha256:47145dcd375f5f2a29b245a79009b5a341c6001cf42e9bff5f5e5ab9f4abf16a` (Apache-2.0/MIT, the images' own licenses)
and `node:24.22.1-bookworm-slim@sha256:be8204d4bd327363357f532187b752ff62759c31bedf98e9e18fc08c9cbd605c`,
built into the eval-lane image by `scripts/eval-lane/Dockerfile` with `npm typescript@7.1.2` installed
into it, for the `make test-full` eval lane only (owner approval 2026-12-28; the rust base is
1.100.1 because 1.101.0 has no Docker Hub tag, same-date owner approval for that substitute).
`playwright` npm 1.65.2 (Apache-2.0) is approved only inside the `make e2e` image (owner approval 2026-11-28; owner approval 2026-12-07 for the 1.65.2 update).
`github.com/getsentry/sentry-cocoa` (MIT) pinned exactly to 9.36.1 via SwiftPM is approved for the aimebu-app-mac target only
(owner approval 2026-12-02; owner approval 2026-12-07 for the 9.36.1 update).
Ask before adding, removing, or updating any other dependency.

For JSON, always import `github.com/goccy/go-json` (package `json`), never
`encoding/json`. Keep it in the third-party import group.

## Tests and commits

Never commit a red tree. No CI-only tests: `make test-full` runs every test CI
runs, including the previous-release upgrade smoke, release archive and
standalone checks, and three-browser `make e2e`. Standalone `make e2e` holds the
test lock exclusively; the gate's lock marker lets its child reuse the hold.
Docker is required for the web,
e2e and task-eval tests; an unavailable Docker daemon fails the run. `make test-full` needs no node or cargo on the host (macOS has
none): the web tests run in the pinned node image, the task-eval lane runs
`internal/eval/task`'s five toolchain-dependent tests in the pinned eval-lane
image (`make test-eval-task`, built from `scripts/eval-lane/Dockerfile`;
docs/eval.md, "The task test"), and the upgrade, backup and release checks are Go programs
(`go run ./scripts/<name>`) that run the binaries natively. The toolchain-dependent tests of `internal/eval/task` hand themselves to that lane from `make test-race`, which exports `AIMEBU_EVAL_TASK_LANE_HANDOFF` for its go test; the lane's container sets `AIMEBU_EVAL_TASK_LANE`, and a bare `go test` on a host without the toolchains still fails with the lane's guidance — no marker, no handover, no skip. The gate's UI lane (`make test-ui`) still uses the host's node and Chromium. The macOS CI job is
the one platform-lane exception: it repeats a subset of the Go race tests on
another OS; the Linux suite still contains those tests. Test in proportion
while iterating: run `go test -race` on the changed packages, `make test-web` (which also runs the
bundle-ceiling Go test `TestTheBundleStaysWithinItsCeilings` under the test lock, so a web change
that adds bytes fails there and not only in `test-full`), and the
`scripts/test-*-page.cjs` for the touched area; run `scripts/test-ui.cjs`
only when a change touches the chat or app-wide flows it covers. The full
gate — `make gate`, which is `make test-full` plus `make test-ui` twice as two
lanes side by side — runs once, on the squashed tip, before it is pushed.
Whoever adds a package's first `_test.go` also runs `go test ./internal/testenv`.
Commit messages must use a conventional subject, a blank line, and a wrapped
body explaining the reason and tradeoffs. Do not add AI attribution or
override the configured Git author.

For concurrent agent work, use only your assigned worktree. Agent processes (leads excepted) carry a git guard that refuses to move HEAD or a branch in the project's main checkout, even when that main checkout is their own checkout (a dispatcher has no worktree; only a linked worktree is exempt), and refuses the tree-writing git subcommands (`checkout`, `switch`, `restore`, `reset`, `commit`, `add`, and the rest) in the main checkout before git runs, so its working files and index stay untouched too, and never lets an agent delete, rename, move or force-update an existing `held/*` branch or tag of the project (creating a new one is fine; the one gap is a rename into `held/*` under a fresh name, which git's rename creates without a reference-transaction event); see docs/adapter.md, "Main-checkout guard". Never `git stash` (the guard refuses every stash subcommand in every checkout, your own worktree included): the stash is shared by every worktree of the repo; commit a WIP on your own branch instead, or take a pristine copy with `git archive <rev> | tar -x -C <scratch dir>`.
Run test commands
under the shared test lock for their full duration: `scripts/test-lock.sh
<command>`, which lets up to three commands hold the lock at once
(`AIMEBU_TEST_LOCK_SLOTS` overrides the count), queues first come first
served across the slots, and prints who holds each slot and your position
while it waits. Whole-machine runs — `make test-full`, `make test-ui`, `make gate`,
and anything that needs every core — take the lock exclusively:
`scripts/test-lock.sh --exclusive <command>` waits until every slot is free.
One leading `--` is accepted after the flags as the end of options
(`scripts/test-lock.sh [--exclusive] [--] <command>`), so a command that begins
with `-` still runs, and a bare `--` with no command is a usage error.
Run `make test-web`, `make test-full`, `make gate`, `make test-ui` and `make e2e` directly: they take
the lock themselves (`test-web` around its bundle-ceiling Go test) and must not be wrapped
in `scripts/test-lock.sh`.
Quiet hours: `AIMEBU_TEST_LOCK_QUIET` accepts semicolon-separated schedules
`[days ]HH:MM-HH:MM[/cores]`, for example
`22:00-09:00;Mon-Fri 09:00-18:00/4`. Days are names, comma sets or inclusive
ranges; omitted days mean every day and omitted cores mean 2. A crossing
window belongs to the day it starts. The zone is `AIMEBU_TEST_LOCK_QUIET_TZ`
(default the local zone). The lock holds one command at a time inside any
active window and caps each child at the lowest active core limit
(`GOMAXPROCS` and `-p` for go test through `GOFLAGS`, which
non-go commands ignore), while `--exclusive` runs need every core and so
wait for the window to end, saying so while they wait — whole-machine
commands like `make test-full`, `make gate` and `make test-ui` take the lock
exclusively and therefore wait too.
Extended schedules (weekday subsets, custom core limits or multiple rows)
require a checkout with the current `scripts/test-lock.sh`; an older checkout
accepts only one daily `HH:MM-HH:MM` window with the two-core default.
Settings → Agents → Machines can also set these schedules and their IANA time zone
per machine. New agent turns and `run_command` jobs receive the saved values
without a supervisor restart. Explicit variables in the supervisor's launch
environment take precedence, and the Machines page shows that override.
`make gate` takes one such hold around both of its lanes, which then run
side by side inside it. Every hold exports
`AIMEBU_TEST_LOCK_HELD` to its children (`exclusive` for an exclusive hold,
`slot` for a slot), so nested lock calls reuse the hold instead of queueing
for a second slot behind their own parent; the `test-full` and `test-ui`
recipes also skip their own lock when the marker is set. Standalone runs still
lock. A slot holder cannot start a nested exclusive hold: the nested call
fails fast with a usage error, it never waits. Do not export the marker by
hand without a hold: child lock calls would run unlocked. The gate runs upgrade smoke and e2e
once in its `test-full` lane; its UI lane contains only `test-ui`.
Plain `flock /tmp/aimebu-test.lock <command>` still works, on the same lock,
and so does the test-lock script of an older checkout: both hold the lock
file exclusively, so they exclude every slot and every exclusive run, and
the other way round — but a plain flock is not fair and shows nothing.
macOS has no `flock(1)`; there the script takes the same `flock(2)` locks
through python3 (`fcntl.flock`), so the queue, the fairness, the slot count
and the stale-lock rule behave exactly as with the real command, and with
neither `flock` nor a working `python3` on PATH it fails fast with a message
instead of looping. The fallback probe of the interpreter is bounded by
`AIMEBU_TEST_LOCK_PROBE_SECONDS` (default 30; a value that is not a positive
whole number falls back to 30): macOS's `/usr/bin/python3` shim may sit on a
command line tools install dialog longer than the 5 s the probe once
hard-coded, and a slow but working interpreter must still lock. Run
anything under `scripts/test-lock.sh` that may queue or take minutes through
the agent's run_command tool, not inside one turn. When an inline turn command
(an agent key set, no `AIMEBU_RUN_COMMAND=1`) has to queue, the script prints
the run_command guidance at once: the wait blocks the whole turn, and nothing
wakes you when it ends. A `run_command` job carries `AIMEBU_RUN_COMMAND=1` and
wakes you when it ends. A quick build, vet, gofmt and the guard regex need no lock. Use an
isolated temporary `HOME`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, and
`AIMEBU_CONFIG_DIR` so tests cannot alter real credentials or bus state;
preserve `GOPATH`, `GOCACHE`, and `GOMODCACHE` from the host environment.
Never open `~/.aimebu*/server/*.sqlite*` through sqlite, not even read-only
(a second connection on the live database once crashed the server through
its WAL): inspect real data only through a copy made with
`scripts/live-db-copy.sh`, and run checks against that copy.
Every Go test package calls `testenv.Main` or `testenv.Isolate` from TestMain.
That helper redirects HOME, all XDG homes, and harness and server config homes
to a fresh temporary root; the agent-environment data-root guard (see
docs/doctor.md, Configuration) never trips in it: the helper strips the guard
markers (an inherited `AIMEBU_AGENT_KEY` stays, but every
test sets its own temporary `AIMEBU_CONFIG_DIR`, which is the escape hatch the
refusal names, and a test that needs the markers sets them itself). It removes
inherited names ending in `_KEY`,
`_TOKEN`, `_SECRET`, `_PASSWORD`, or `_CREDENTIALS`, plus names
starting with `OLLAMA_`, `OPENAI_`, `ANTHROPIC_`, `MISTRAL_`, `GEMINI_`,
`XAI_`, `OPENROUTER_`, `OPENCODE_`, `AZURE_`, `AWS_`, `GOOGLE_`, or `GCP_`.
An explicitly set `AIMEBU_LIVE_*` variable opts that process into a live run:
the helper keeps its credentials, but still redirects HOME and XDG homes.
Ordinary Go tests also use a loopback-only HTTP transport: a dial to a
non-loopback host fails with an error naming the host, before DNS lookup, and
the resolved peer is checked again. Inherited proxy settings are removed so a
local proxy cannot relay a request out. Tests needing remote access must set
`AIMEBU_LIVE_*` before their own `testenv.Isolate` call. A package that uses
`testenv.Main` makes that call in `TestMain`, so its live variable must be set
before starting `go test`. New raw HTTP transports
and direct dialers must be reviewed in the counted source guard in
`internal/testenv/testenv_test.go`; test clients with custom settings clone
`http.DefaultTransport`. A child process does not inherit the in-process
transport guard; tests that start one must isolate its credentials and use
local endpoint fixtures.
It also removes `AIMEBU_TEST_LOCK_QUIET`, `AIMEBU_TEST_LOCK_QUIET_TZ`,
`AIMEBU_TEST_LOCK_HELD` and `AIMEBU_RUN_COMMAND`, in a live run too: the test
lock has already applied them, and a run_command environment carries them, so
a test must not inherit them (a test that needs one sets it itself). It also removes the
agent's own git guards — `GIT_CONFIG_COUNT` with its numbered `GIT_CONFIG_KEY_n` and
`GIT_CONFIG_VALUE_n`, `GIT_CONFIG_PARAMETERS`, `AIMEBU_GUARD_CHECKOUT` and
`AIMEBU_COMMIT_GUARD_URL` — plus the git shim's `AIMEBU_GUARD_SHIMDIR`,
`AIMEBU_GUARD_REVIEWER` and `AIMEBU_GUARD_DEPTH`, and the guard's
own-worktree fact `AIMEBU_GUARD_OWN_WORKTREE` (the server exports it into
every job's environment; a test must not inherit a fact that is not its own),
and it removes every PATH
entry that is a git shim directory (the one `AIMEBU_GUARD_SHIMDIR` named, and
any directory whose `git` carries the shim's `aimebu_git_shim()` marker line) —
in a live run too: otherwise a test that commits in its temporary repository
inherits whoever runs the tests' guard, whose hooks refuse the commit or post to
the real server, and a test's git runs the shim first on PATH, which without
its guard environment refuses with a message that names no line of the test.
The shim's own lookup skips every directory whose `git` carries that marker
line, not only its own, and the shim hands its children `AIMEBU_GUARD_DEPTH`
one level higher and refuses with a recursion message at 16 or more (or a
non-numeric value) before git runs, so two guard directories on PATH (a smoke
test once left one behind) never call each other in a loop and a forged value
can only cause a refusal, never a bypass; `gitShimEnv` also drops stale
guard directories from PATH and adds exactly one. The shim itself fails
closed when `AIMEBU_GUARD_CHECKOUT` is missing (docs/adapter.md, "Main-checkout
guard"), so a process that keeps the shim but loses the guard environment gets
an explicit refusal, not an unguarded git.
It also removes all 15 git repository-local environment variables —
`GIT_DIR`, `GIT_WORK_TREE`, `GIT_IMPLICIT_WORK_TREE`, `GIT_INDEX_FILE`,
`GIT_COMMON_DIR`, `GIT_OBJECT_DIRECTORY`, `GIT_ALTERNATE_OBJECT_DIRECTORIES`,
`GIT_CONFIG`, `GIT_CONFIG_PARAMETERS`, `GIT_CONFIG_COUNT`, `GIT_GRAFT_FILE`,
`GIT_NO_REPLACE_OBJECTS`, `GIT_REPLACE_REF_BASE`, `GIT_PREFIX` and
`GIT_SHALLOW_FILE` — in a live run too: a git hook exports `GIT_DIR` to the
process, and a temporary test repository must never write into the repository
the hook named. `internal/gitenv` fixes two lists: `LocalVars` is all 15,
compared with `git rev-parse --local-env-vars` by `internal/testenv`, and is
what `testenv.Isolate`/`Check` and `internal/eval/task`'s seed `cleanEnv` clear
because `Isolate` drops the agent guard on purpose. Outside `testenv`, the
Makefile test targets, `scripts/test-*.sh`, `scripts/test-lock.sh`,
`scripts/gate.sh`, `scripts/run-jobs.cjs`, the e2e driver and product code that
runs git against a named checkout (`internal/worktree`, `internal/eval/live`,
`internal/updatecheck` and `cmd/aimebu/prune_branches.go`) clear only
`RepositoryVars`, the 13 of the 15 that can point git at another repository;
they keep `GIT_CONFIG_COUNT` and `GIT_CONFIG_PARAMETERS` so caller git config
(the guard hook protecting `held/*` branches and the main checkout,
`safe.directory`) still applies. `internal/eval/live` also refuses branch
deletion when the inherited environment resolves git to a repository other than
the checkout's own. A test that sets `GIT_DIR` on purpose after `Isolate` still
works.
Ordinary tests needing a login set a fixture value themselves. The helper
preserves the effective Go cache paths, PATH, and the temporary root.
Write substantive commit messages through a shell heredoc. Before committing,
check added lines and the message against the workspace prohibited-substring
list. Report the exact test command and result, branch, commit SHA, and parent
SHA in the handoff.

## Live-reload dev server

`make dev` runs `go run github.com/air-verse/air@<version>`; the first run
downloads air through the module proxy. It rebuilds `./tmp/aimebu` on Go or
web changes and restarts `scripts/dev-run.sh`, which runs `aimebu server`. The server starts
or adopts its local supervisor, a detached process of its own that keeps
running across the restarts air makes. Environment variables
(`AIMEBU_BIND`, `AIMEBU_OWNER_LOGIN`, …) pass through from the shell.
`make dev` exports `AIMEBU_SENTRY_DSN=off`: a sandbox run can never report to
Sentry unless `AIMEBU_DEV_SENTRY_DSN` sets a DSN explicitly (then the
`development` environment tag applies). Scripts that start a scratch server set
it too; `scripts/test-sentry-off.cjs` fails when one does not.
Point it at a deploy worktree that only moves when a reviewed commit is
checked out, never at a worktree with work in progress.
