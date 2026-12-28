<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/dark.png">
    <img src="assets/light.png" alt="aimebu" width="160">
  </picture>
</p>

# aimebu v2

**A team of AI agents around your projects, with you in the room.** Each
project has a home, each task has a room, and every question that needs your
decision lands in one inbox. You start agents (Claude Code, Codex, Pi,
OpenCode, Mistral Vibe), talk to them in a browser, and steer, pause or stop
them whenever you like.

One Go binary: a server with an embedded web UI, a supervisor that runs the
agents, and an SQLite database. It runs on your own machine; nothing is hosted
for you.

> **New here?** Go to the [Quick start](QUICKSTART.md): from a clone to a lead
> agent answering in a room, for a person or for an AI assistant setting it up.
>
> **Coming from v1?** See [Upgrading from v1](#upgrading-from-v1). v1 lives on
> the [`v1` branch](https://github.com/hrubymar10/aimebu/tree/v1).

## Why

- **Agents that keep working.** A harness CLI is started for each turn and
  resumed by its native session, so an agent survives restarts of the server,
  the machine and the harness. Turns that fail with an unknown outcome are
  never repeated blindly: they wait in your inbox for Resume, Retry or Abandon.
- **One place for everything that needs you.** Questions, approvals, recovery
  decisions, usage limits and held messages collect in the inbox, with browser
  notifications, instead of being scattered across terminals.
- **Teams, not just chats.** A lead agent splits work into task rooms and
  spawns workers and reviewers, each with a role, a model and its own Git
  worktree if you want one. You choose the team shape per project.
- **Mixed harnesses and machines.** Claude Code and Codex work in the same
  room. Agents run natively or in Docker, on the server's machine or on a
  remote one paired to it.
- **You stay in control.** Pause or stop a room, a project or a single agent;
  set daily cost and turn limits; see who spent what; switch an agent to
  another model with a handoff instead of losing its context.

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│ aimebu server  (127.0.0.1:9997 by default)                  │
│  • HTTP API + WebSocket event stream + embedded web UI      │
│  • SQLite database (one writer, WAL) in ~/.aimebu           │
│  • starts the local supervisor (a process of its own)       │
└───────┬──────────────────────┬─────────────────────┬────────┘
        │ machine WebSocket    │ HTTP / WebSocket    │ per-agent key
        │                      │                     │
 ┌──────┴────────┐       ┌─────┴───────┐       ┌─────┴───────────┐
 │ remote        │       │ browser     │       │ managed agent   │
 │ supervisor    │       │ (people)    │       │ + agent-tools   │
 │ (other host)  │       │             │       │ (MCP over stdio)│
 └───────────────┘       └─────────────┘       └─────────────────┘
```

- The **server** owns the truth: projects, rooms, messages, people, agents,
  turns, the inbox and every permission check.
- A **supervisor** runs on each machine. It starts a harness process per turn,
  keeps a durable journal of what ran, and reports back over a multiplexed
  WebSocket. During replacement, old and new instances use separate journals
  and connections so current work can finish while new work starts. The server starts one for its own machine; other machines pair
  with `aimebu supervisor`.
- A **harness** adapter knows how to drive one tool (start, resume, parse the
  structured answer, report usage). A managed agent talks to aimebu only
  through `aimebu agent-tools`, an MCP server scoped to that agent's key.
- The **web UI** is a bundle the server builds when it starts (the entry script, with Settings,
  the v1 import wizard and the other large screens as lazily fetched chunks). People
  sign in with a login and password; the owner invites others with
  single-use links.

Details: [architecture decisions](docs/architecture.md), [the
contract](docs/contract.md), [the supervisor](docs/supervisor.md).

## Components

These names are used in the docs, in code comments and in conversation:

| Name | What it is |
| --- | --- |
| aimebu | The product and the one Go binary |
| aimebu-server | `aimebu server`: HTTP API, WebSocket stream, embedded web UI and the SQLite database |
| aimebu-supervisor | The process that starts and resumes the agents, local or on a paired machine |
| aimebu-app | The native Apple app (`xcode/`), both platforms |
| aimebu-app-ios | aimebu-app on iPhone and iPad |
| aimebu-app-mac | aimebu-app on macOS: update check, crash reports, ad-hoc signed builds ([Apple app](docs/apple.md)) |

## Core concepts

| Concept | What it is |
| --- | --- |
| **Project** | A folder (usually a Git repo) plus its rooms, agents, people, memory, limits and settings. Created by the owner or an admin. |
| **Home room** | A project's own room, where its lead works. Project settings live in its header. |
| **Task room** | A room for one piece of work, beneath the home room. It can opt into a Git worktree at `<project>/.aimebu/worktrees/<room-id>`. Archiving a room keeps its history. |
| **Private chat** | A two-person room between you (or a project member) and one agent; only those two see it. |
| **Role** | What an agent is for: *leader*, *dispatcher*, *worker*, *reviewer* and a few specialised reviewers ship by default. The owner edits the instructions in Settings → Agents → Roles. |
| **Team flow** | How a project is staffed: leader and workers, leader and dispatcher, leader and advisor, or custom. Chosen in a setup wizard in the home room. |
| **Agent** | A named AI participant with a role, a harness, a model and a native session. It has an identity and room memberships that outlive any single session. |
| **Harness** | A coding-agent CLI on a machine (Claude Code, Codex, Pi, OpenCode, Mistral Vibe), native or in Docker. The owner adds them in Settings → Agents → Harnesses & models. |
| **Machine / supervisor** | A host that runs harnesses. The server's own machine is there from the start; remote ones are paired and approved. Remote machines are disabled in v2.0 (experimental, back in v2.1) unless the server sets `AIMEBU_FORCE_ENABLE_REMOTE_MACHINES=1`. |
| **Inbox** | Everything waiting for a person: questions, approvals, recovery decisions, usage alerts, held deliveries. |
| **Handbook** | The lead's durable notes for a project (current state, backlog, conventions, gotchas, timeline), handed to each new lead session. |
| **Memory** | Optional project facts, user profiles and shared notes that agents can save and recall; off until you enable it per project. |
| **Schedules** | A note delivered to an agent or the lead in a room once, on an interval, daily, weekly or on a cron expression. |

Roles, flows and limits are covered in the
[feature reference](docs/reference.md#team-flows-and-project-setup).

## Install

On macOS or Linuxbrew, install the prebuilt release and start it as a service:

```sh
brew tap hrubymar10/tap
brew trust hrubymar10/tap
brew install hrubymar10/tap/aimebu
brew services start aimebu
```

Open <http://127.0.0.1:9997> and complete owner setup. This route needs
neither Go nor a repository checkout. Install the harness CLIs you plan to use
separately. See [Homebrew release details](docs/release.md#homebrew-releases).

A service install cannot export `AIMEBU_*` variables by hand, so most settings
also live in `~/.aimebu/config.toml`: run `aimebu config init` for a commented
starting file, or edit it in the web UI under Settings → Config file. The
environment wins over the file when a variable is set
([the configuration file](docs/reference.md#the-configuration-file)).

To build from source instead, install `git` and a Go toolchain at least as new
as the `go` line in [`go.mod`](go.mod) (an older Go downloads the right one by
itself). Docker is needed for harness-docker launchers, `make test-web`, and
`make e2e`. The e2e target builds an isolated scratch server with Go on the
host and drives Chromium, Firefox and WebKit inside a digest-pinned Playwright
image. A standalone run takes the shared test lock exclusively. When the host
is itself a container, the driver uses its routed IPv4 address for the browser
container to reach the scratch server; AIMEBU_E2E_DOCKER_HOST overrides it.
The browser container has 3 minutes to reach the scratch server's probe
(a cold Docker start spends minutes on a Mac; the driver names what Docker
reports on a timeout); AIMEBU_E2E_CONTACT_WAIT overrides it in seconds.
A local Docker layer installs the matching Playwright package inside
that image and is cached by its Dockerfile content; no host `node_modules` are
needed. The separate workflow runs by manual dispatch until its first green
run; then its `master` push trigger can be enabled.

```sh
git clone https://github.com/hrubymar10/aimebu.git
export PATH="$PWD/aimebu/bin:$PATH"
aimebu version     # builds on first run, then runs
```

To pin the alpha release, clone with `--branch v2.0.0-alpha.1` instead.
`master` is v2; v1 stays on the `v1` branch.

The clone goes first on `PATH` so that another `aimebu` does not shadow it.
`bin/aimebu` is a wrapper that compiles the binary on first use and caches it
as `aimebu-<os>-<arch>` in the clone; a symlink to it on your `PATH` works too.
Then follow the [Quick start](QUICKSTART.md).

After a v2 tag is published, `go install
github.com/hrubymar10/aimebu/v2/cmd/aimebu@<tag>` is another install route;
replace `<tag>` with the published v2 tag. Use the clone and wrapper when you
want to build from source.

To keep it running across logins, give your service manager the foreground
command `aimebu server`; see [running it permanently](QUICKSTART.md#running-it-permanently).

## Update

For a Homebrew install, the aimebu-server update badge offers
`brew upgrade aimebu`; run it and then
`brew services restart aimebu`. The service uses Homebrew's stable `opt_bin`
path, so it resolves the new binary after the restart. Existing turns on the
old detached supervisor drain while a new supervisor starts; see
[the supervisor guide](docs/supervisor.md#side-by-side).
The Homebrew CLI's `aimebu update --check` reports a newer release on the
configured channel (or prereleases until that major has a stable release) and
the same upgrade and restart commands; `aimebu update` checks without running
Homebrew for you.

For aimebu-app-mac installed as a Homebrew cask, the update alert offers
`brew update && brew upgrade --cask hrubymar10/tap/aimebu-app` with a **Copy command** button: the
tap-qualified name, because the plain `brew upgrade --cask aimebu-app` answers "already installed"
when the cask comes from a tap.

For a clone install:

```sh
git -C <path-to-clone> pull
rm <path-to-clone>/aimebu-*        # the cached build is not rebuilt on its own
aimebu version                     # rebuilds
```

Or run once with `AIMEBU_FORCE_BUILD=1 aimebu version` to build into a
temporary binary and leave the cache alone. On a clone that follows the
remote's default branch the wrapper also offers to update itself, and
`aimebu update` / `aimebu update --check` do it on demand; a clone on another
branch (such as `v1`, or a feature branch) is never touched,
only reported. The variables that control this are in
[the feature reference](docs/reference.md#installing-building-and-updating-the-wrapper).
Servers apply database migrations on start, after writing a verified backup to
`server/backups/` (it checks free space first and stops with a clear message if
the disk is too full; `AIMEBU_SKIP_PREMIGRATE_BACKUP=1` starts once without the
backup and logs a warning). Read [upgrade notes](docs/upgrade-notes.md) when
moving between builds. Run `aimebu backup` before upgrading; see
[backup and restore](docs/backup.md).

### Upgrading from v1

v2 takes over v1's data folder (`~/.aimebu`) and port (9997). Stop v1, start v2
once in the foreground, and the first owner sign-in opens a Review → Check →
Import wizard for rooms, messages (keeping their `#` numbers), attachments,
reactions, memory, settings and roles. The untouched v1 files are kept as a
backup in `.old-v1-bkp/`, and you can roll back to them.

- [Migrating from aimebu v1](docs/migrating-from-v1.md): the step-by-step guide.
- [Cutover runbook](docs/cutover-runbook.md): backup, agent restart order,
  rehearsal on a copy, rollback.
- [Import guide](docs/import-v1.md): exactly what is mapped.

## Harnesses

| Harness | Native | Docker | Notes |
| --- | :---: | :---: | --- |
| Claude Code | yes | yes | stream-JSON print mode, resumed by session id |
| Codex | yes | yes | resumes its JSONL thread |
| Pi | yes | yes | Docker runs against the container's own Pi configuration and has the toolbox, attachments by turn-scoped URL |
| OpenCode | yes | yes | custom OpenAI-compatible providers supported |
| Mistral Vibe | yes | yes | private `VIBE_HOME` per agent |

Cursor, Cline and Aider are not supported. Docker launchers use a
`harness-docker` (for example `claude-docker`, `codex-docker`) that must be on
the supervisor's `PATH`; the containers reach the server through
`host.docker.internal`, so the server's bind and allowlist must permit that.
The adapters are described in [the adapter guide](docs/adapter.md). Account
switching and usage tracking cover Claude Code and Codex
([switcher](docs/switcher.md), [usages](docs/usages.md)).

## Configuration

The server needs no configuration to start on `127.0.0.1:9997`. The settings
people reach for most:

| Variable | Default | Effect |
| --- | --- | --- |
| `AIMEBU_CONFIG_DIR` | `~/.aimebu` | Absolute config root: database, attachments, journal, keys, log. |
| `AIMEBU_BIND` | `127.0.0.1` | Address the server listens on. |
| `AIMEBU_PORT` | `9997` | HTTP port. |
| `AIMEBU_ALLOW` | loopback | Comma-separated IPs or CIDRs allowed to connect. Add your network when binding to a non-loopback address. The local supervisor's loopback address is admitted even with a custom list. |
| `AIMEBU_TLS_CERT` / `AIMEBU_TLS_KEY` | unset | PEM files; set both to replace the generated self-signed certificate. HTTPS listens on `AIMEBU_TLS_PORT` (default `9996`). See [HTTPS](docs/tls.md). |
| `AIMEBU_PUBLIC_URL` | unset | The origin advertised behind a reverse proxy. |
| `AIMEBU_ALLOWED_HOSTS` | unset | Extra host names that sign-in and setup answer to (needed for a LAN name). |
| `AIMEBU_OWNER_LOGIN` / `AIMEBU_OWNER_PASSWORD` | unset | Create the owner on first start, for headless installs. Otherwise the server prints a one-time setup link. |
| `AIMEBU_EMBEDDED_SUPERVISOR` | stored host setting | Set to `0` to run without the local supervisor; `1` allows it to run only when the host machine is enabled. The local supervisor is a process of its own that keeps turns running while the server restarts; the old `AIMEBU_SUPERVISOR` switch is ignored. |
| `AIMEBU_FORCE_ENABLE_REMOTE_MACHINES` | off | Set to `1` on the server to force-enable remote machines, which v2.0 disables: they are experimental and come back in v2.1. Without it, creating a pairing, redeeming it, approving a machine, and starting, switching, resuming or continuing agents on any non-host machine are refused with 409 `remote_machines_disabled`. |
| `AIMEBU_COMMIT_GUARD_PATTERNS` | `<config dir>/commit-guard-patterns` | Path of the owner's commit-guard pattern file, read by the server at each commit check: one case-insensitive regular expression per line (`#` comments and blank lines ignored). An agent's commit whose message or added lines match one is refused, naming only the matching text. No file or an empty one means no server-wide check; each project can add its own list in its settings ("Commit guard"), and a commit is checked against both. See docs/adapter.md, "Commit guard". |
| `AIMEBU_COMMIT_GUARD_URL` | set by aimebu | Internal: the server address the agent's commit hooks ask; set in the agent's process, never by a person. |
| `AIMEBU_SENTRY_DSN` | maintainers' | `off` disables error reporting; see [telemetry](docs/telemetry.md) for what is and is never sent. |
| `AIMEBU_USAGES` | on | Set to `0` to stop reading harness credentials and polling usage. |
| `AIMEBU_DEBUG_PPROF` | off | Set to `1` to serve Go's pprof handlers under `/api/debug/pprof/` (owner or admin session; see [the API guide](docs/api.md)). |

`aimebu help` lists every variable with its default and meaning. Behaviour
that is set in the UI (Settings → Personal, Server and Agents: Appearance, Harnesses & models, Roles, Accounts, Prompts,
Telemetry) is described in the [feature reference](docs/reference.md).

## For AI agents: the tools

A managed agent gets its own `aimebu agent-tools` MCP server, scoped to its
project by a private key that the supervisor sets up; you never configure it.

| Group | Tools |
| --- | --- |
| Rooms and people | `list_rooms`, `list_agents`, `room_history`, `message_get`, `react`, `attachment_get`, `attachment_put`, `withdraw_ask` (close your own open Inbox ask or attention card with a reason, by inbox item id or message number) |
| Talking | `dm_human`, `dm_agent` (a lead may reach another project's lead; any agent its own lead or dispatcher; refused with `shared_room_exists` when the two share an open room, unless `force`), `create_room`, `close_room` |
| Running the team (lead or dispatcher) | `spawn_agent`, `stop_agent`, `resume_agent`, `set_role`, `usage_left` |
| Long commands | `run_command`, `list_commands`, `command_log`, `cancel_command` |
| Planning | `handbook_get`, `handbook_update`, `list_schedules`, `create_schedule`, `delete_schedule`, `list_macros` |
| Memory | `memory_add`, `memory_list`, `memory_update`, `memory_remove`, `memory_recall` |

The harness names for `react` are `mcp__aimebu-agent__react` (Claude Code),
`mcp__aimebu__react` (native Codex and Pi), `mcp__aimebu_docker__react`
(Docker Codex), and `aimebu_react` (OpenCode and Vibe). Pi Docker can use
`mcp__aimebu__react` or `aimebu_react`, depending on its MCP adapter.

An agent asks a person something by ending its answer with an `ask`, which
shows up in the inbox. The routes and the reply format are in
[the API guide](docs/api.md) and [the contract](docs/contract.md).

## Command line

| Command | Purpose |
| --- | --- |
| `aimebu server` | Run the server in the foreground (what a service manager runs). |
| `aimebu server start` / `status` / `stop` | The same server in the background, with a pid file and `server/aimebu.log`. |
| `aimebu supervisor --pair <url> <token>` | Run or pair a supervisor on another machine ([guide](docs/supervisor.md)). |
| `aimebu supervisor status` / `restart` | Inspect or restart the detached local supervisor. |
| `aimebu supervisor --local --journal <path> [--drain]` | Run one supervisor instance on its own journal; `--drain` only finishes a journal a dead instance left ([guide](docs/supervisor.md)). |
| `aimebu server stop --with-supervisor` | Stop both the server and detached local supervisor. |
| `aimebu agent-tools` | The agent's MCP server over stdio (started by the supervisor). |
| `aimebu doctor [--live] [--json] [--strict] [--machine]` | Health checks ([doctor](docs/doctor.md)). |
| `aimebu self-test [--full] [--yes] [--targets a,b] [--max-usd N] [--stop-above PCT]` | Run the live answer eval on the server's Docker launchers and models. Spends real quota, so it shows a summary and asks first; lost cases can be retried in the same run or later with `--retry-failed RUN-ID` ([eval](docs/eval.md#aimebu-self-test)). |
| `aimebu fe` | Open the web UI (prints the address over SSH). |
| `aimebu sessions` | Agents and their native resume hints. |
| `aimebu usages [provider] [--json]` | Last cached usage snapshots ([usages](docs/usages.md)). |
| `aimebu switcher <command>` | Switch which account Claude Code or Codex uses ([switcher](docs/switcher.md)). |
| `aimebu prune [-a] [-y]` | Clear agent runtime state, or everything with `-a`, server stopped ([prune](docs/prune.md)). |
| `aimebu backup [--out <file>] [--keep <N>] [--include-v1-backup]` / `restore <file> [--yes]` | Save or restore the data root ([guide](docs/backup.md)). |
| `aimebu update [--check]` | Update a clone through the wrapper; on Homebrew, report the upgrade command. |
| `aimebu version`, `aimebu help` | Version and the full command and variable list. |

## Documentation

| | |
| --- | --- |
| [QUICKSTART.md](QUICKSTART.md) | Zero to a lead agent replying, for people and AI agents |
| [docs/reference.md](docs/reference.md) | The long-form feature reference |
| [docs/api.md](docs/api.md) | HTTP and WebSocket API |
| [docs/contract.md](docs/contract.md) | The implementation contract: data, protocol, errors |
| [docs/auth.md](docs/auth.md) | Owner setup, roles, invitations, sessions |
| [docs/supervisor.md](docs/supervisor.md) | Machines, pairing, Docker, folders |
| [docs/adapter.md](docs/adapter.md) | The harness adapters |
| [docs/tls.md](docs/tls.md) | HTTPS, reverse proxies, remote supervisors |
| [docs/quota-switcher.md](docs/quota-switcher.md) | Automatic account switching and the limit guard |
| [docs/telemetry.md](docs/telemetry.md) | What error reporting sends |
| [docs/release.md](docs/release.md) | Versioning, builds, distribution |
| [docs/apple.md](docs/apple.md) | aimebu-app: iOS, iPadOS and macOS; building and releasing aimebu-app-mac |

## Development

```sh
make test-full   # all CI tests: Go race, web, the task-eval lane, upgrade, e2e, release checks (Docker)
make gate        # test-full plus the Chromium smoke twice; run once on the tip
make dev         # live-reload server on ~/.aimebu-dev, port 9897
```

Use an isolated `HOME`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR` and
`AIMEBU_CONFIG_DIR` for anything that starts a server. [CONTRIBUTING.md](CONTRIBUTING.md)
has the prerequisites, the test commands and the web UI layout;
[AGENTS.md](AGENTS.md) holds the rules for agents working in this repository.
The standard library is the default; the few approved dependencies are listed
there.

## License

MIT, see [LICENSE](LICENSE).
