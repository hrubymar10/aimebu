# Upgrade notes

## Custom providers live only in the machine's OpenCode config

Migration 199 rebuilds `harness_provider` to the provider id alone: the endpoint, the key variable's name and the
token limits aimebu used to store for a custom provider are dropped, because the supervisor now reads all of them
from the machine's own `opencode.json[c]` at the start of every turn. Before the drop the server log names each
dropped provider (its id, endpoint and the NAME of its key variable, never a key value). A provider that existed
only in aimebu — automatic import never touched a provider that was already saved — must be added to the machine's
OpenCode config after the upgrade, or turns on its models fail to start naming the file; the pre-migration backup
holds the original rows if it is needed to reconstruct one. A model the config gives no `limit.context` fails the
start as well (no fallback compaction point), which the Providers page and `aimebu doctor` name with the keys to
set. See [Adapter](adapter.md) and [Reference](reference.md).

## Automatic HTTPS listener

After this upgrade, every aimebu-server instance without an owner-provided
certificate generates one under its config directory and starts an HTTPS
listener on port 9996. Make sure that port is free. HTTP remains available;
redirecting other machines to HTTPS defaults off for the generated certificate.
The owner can change the redirect in Settings → Server → Network & HTTPS.

What changes for a running install when it is upgraded to a build with the security hardening of this series, and what to do about it.
Each item names the document that describes the behaviour in full.

## The config file does not reach a supervisor that has not restarted

The new `config.toml` ([the configuration file](reference.md#the-configuration-file)) is read once at every process start: the
server reads it when it starts, and the detached supervisor when it starts. A supervisor that has been running since before the
upgrade keeps its old settings — it does not know about the file — until it is restarted. After upgrading, run
`aimebu supervisor restart` once (or restart the server with `--with-supervisor`); `aimebu doctor` warns when a running
supervisor started before `config.toml` was last written.

## Task rooms sit directly under the project's home room

Existing task rooms move directly under their project's home room on upgrade (migration 161); nested rooms become siblings. From then on every
task room is created there, whoever creates it, and a `parent_id` in a create request is ignored (the answer shows the home room as the parent).
Closing a room no longer closes, or waits for, rooms that were only created from it: a lead that closes a task room leaves the rooms it
created from it open (they are its siblings), `cascade` on a task room closes only that room, and `open_children` can no longer refuse the
close of a task room. The routing and general rooms of a flow still cannot be closed. `spawn_agent` no longer takes `join_parent`: a request that sends it is
refused with `invalid_request`. See the [contract](contract.md) and the [API](api.md).

## Built-in role instructions follow the running build

Migration 139 makes every built-in role use the instructions shipped with the
running build. It clears the saved body for each built-in role, including bodies
the owner edited. Each nonempty old body is copied first to
`builtin_role_body_archive` with its role ID and archive time, so it can be
recovered manually from the database. User-created roles and global or project
prompt extensions are left alone. After the upgrade, saving an edited body
creates an override; saving the shipped text or resetting the role uses the
running default again.

## Sign-in, setup, invites and pairing answer only expected host names

Sign-in, the first-run setup, invites and machine pairing now answer `421 unexpected_host` for a `Host` that is not `localhost` (or
`*.localhost`), an IP address, the host of `AIMEBU_PUBLIC_URL`, or a name listed in `AIMEBU_ALLOWED_HOSTS`. If you reach the server by a
LAN or VPN **name** (`studio.local`, a MagicDNS name), sign-in stops working until you list it:

```bash
export AIMEBU_ALLOWED_HOSTS=studio.local
```

A server reached by IP address, by `localhost` or through its public URL is not affected. See [HTTPS](tls.md#host-names).

## Remote supervisors paired over plain http

A supervisor on another machine that is paired against a plain-`http` server (not loopback) now refuses to run, and so does
`aimebu supervisor --pair` against one. Either serve the server over HTTPS and re-pair (or set `AIMEBU_URL` to the https address), or accept
the risk with `--insecure` (on the pairing command and on every later `aimebu supervisor`). The **Add machine** dialog shows a warning and the
`--insecure` command when the server is reached over plain http at such an address. The server's own local supervisor, which dials loopback, is not affected.
See [Supervisor](supervisor.md).

## Custom provider endpoints must use https unless they are private

A custom OpenCode provider whose base URL is plain `http` is now used only when its host is `localhost`, a `*.localhost` name,
`host.docker.internal`, or an IP literal that is loopback or private (RFC 1918, or IPv6 unique-local). Any other host, including a
LAN hostname such as `ollama.lan` and a Tailscale or other CGNAT address such as `100.101.102.103`, is refused at the start of a turn
and at model listing, with an error that asks for https. Before the upgrade such a provider ran unchanged. Either serve it over
https, or change its base URL to a private IP literal. See [Adapter](adapter.md) and [Supervisor](supervisor.md).

## Docker harnesses need a current harness-docker

Claude's and Codex's Docker variants now hand the agent's key to the harness by name (`HARNESS_DOCKER_FORWARD_ENV`) instead of putting it in
the harness's arguments, where `ps` showed it to every local user. A `harness-docker` that predates the `forward_env` feature is refused
with the way out (update harness-docker, then retry), as OpenCode's and Vibe's already were. The Settings → Harnesses row and
`aimebu doctor` say when a launcher is too old.

## What a machine runs is the owner's alone

Saving, changing or removing a launcher, a harness's models and providers, its path override, importing providers, auto-detecting which
harnesses are installed and detecting a harness's models are owner-only now; an admin the owner appointed gets 403 (the Settings controls are
disabled for them, with the reason). Listing the machines, their harnesses and a harness's launchers stays open to admins. See
[Auth](auth.md#global-admins).

## Sessions end after 30 days

A session now also has an absolute lifetime of 30 days from when it was made, on top of the sliding idle expiry, however often it is used.
Sessions that exist at the upgrade start their 30 days then (migration 94). Signing in again starts a new one. See [Auth](auth.md).

## Login throttling is per source

Wrong passwords are counted per (login, client) and per client, where a client is one IPv4 address or one IPv6 /64, so a guesser at one
address no longer locks the owner out from another. Behind a reverse proxy, set `AIMEBU_TRUSTED_PROXIES` so clients stay apart. See
[Auth](auth.md) and [HTTPS](tls.md#reverse-proxy).

## TLS: plain http redirects, and HSTS

With a certificate configured, the plain-http listener answers a request from another machine with a 308 to the same address on the HTTPS
port. Requests from this machine itself, the agents' toolbox calls (`/api/agent/...`) and the machine routes (`/api/machine...`) are served
as before. Responses served over HTTPS on port 443, or by a proxy for an `https` public URL, carry `Strict-Transport-Security` (never for
`localhost`, and not on another TLS port). See [HTTPS](tls.md#plain-http-next-to-https).

## Agent shared notes wait for the owner's approval

What an agent adds to the global shared notes (or changes in one) is stored inactive until the owner or an admin switches it on in the memory
viewer; until then it is in no agent's context and an agent cannot edit it. Agents can read and edit people's profiles only for members of
their own project, and their context carries only those members' profiles. Notes the owner or an admin writes, and imports, are active at
once. See [the contract](contract.md) (global memory).

## Native commands get the Go toolchain names from the project's setting

The Go toolchain names (`GOPATH`, `GOCACHE`, `GOMODCACHE`, `GOFLAGS`, `GOTOOLCHAIN`, `GOPROXY`, `GOPRIVATE`, `GONOSUMDB`, `GONOPROXY`) are no longer in the aimebu-supervisor's built-in list for a native `run_command` job: they come from the project's "Environment passed to commands" setting, which migration 179 seeds into every project that predates it, so nothing changes once the aimebu-server is upgraded. Upgrade the aimebu-server before the aimebu-supervisor. A new aimebu-supervisor under an older aimebu-server gets no `command_env_names` and its native jobs lose those names until the server is upgraded; list them in `AIMEBU_COMMAND_ENV_PASS` on that machine meanwhile if jobs need them. See [Supervisor](supervisor.md).

## Smaller changes

- Codex warm mode is on for everyone: it uses the shared **Keep agents warm (minutes)** window like Claude Code, and the Codex warm (experimental) switch is gone. The migration deletes the stored setting, and `PUT /api/agent-isolation` accepts and ignores a `codex_warm_enabled` field so an older client keeps working. The only off switch is a window of 0; without token auto-refresh or an API key a Codex agent still runs cold (see [Supervisor](supervisor.md)).

- Starting, pausing and stopping an agent, reacting to a message as an agent, and opening an attachment now refuse a caller who may not before
  doing any work, and answer the same for something that does not exist as for something they may not see.
- A person may have at most 20 unsent attachment uploads, 100 MB together; a draft opens only for its uploader.
- Harness output is redacted for more kinds of credential before it is stored (see [Adapters](adapter.md)).
- `.aimebu/` is added to a repository's `info/exclude` when an agent's runtime state is written there.
- The app page is served with a Content-Security-Policy ([HTTPS](tls.md#content-security-policy)); while error reporting is on it names the
  report host. Mermaid diagrams render in strict mode with their links removed.
- A viewer no longer sees absolute paths on the machine's disk (a room's worktree, an agent card's blocker and grants), and the `usages/`
  folder is private (0700).
- A paired machine must be admitted for a project before its folder is read or a worktree is made there; the project's owner (or an admin)
  admits it from the spawn dialog or with `POST /api/projects/{project}/machine-folders/{machine}/admit`.
- A Copilot sign-in only links an `https` verification address.

## Agent keys are kept in memory

A supervisor no longer writes an agent's key to disk. The `supervisor/agent-tools/` folder an older supervisor wrote (one config per agent, each
holding a key), and the keys in Codex's `config.toml` and Pi's `mcp.json` under the runtime directories, are deleted when the new supervisor
starts. A supervisor that restarts gets a **new** key before each agent's next delivery. The old key keeps working
while a process from the previous instance may still be finishing; issuing the new key then replaces it. This
needs the server and the supervisor both upgraded: an older supervisor keeps its
keys on disk and is sent none. Upgrade the server first. See [Supervisor](supervisor.md).

## "Only run agents in Docker" (opt-in)

Settings → General → Agents has a new switch, off by default, that refuses native launchers: no agent is started or switched onto one, and an
agent already on one gets no turns until it is moved to a Docker launcher. Turn it on for an install that others can spawn agents on. See
[Supervisor](supervisor.md).

## Role pools hold only explicit models

The default model is gone. Every harness model list loses its default flag, every
picker preselects an explicit choice (the role's pool in the Spawn dialog and the
team wizard, the agent's own model in the Switch dialog), and every spawn and
switch names its model: a request with a launcher but no model is refused
(`model_required`).

On upgrade, migration 180 clears `is_default` on every harness model and drops
every role-pool entry — instance and project level — whose model its launcher no
longer lists (such an entry could not start a spawn anyway). A pool left with
nothing counts as empty: the leader and worker roles must have a non-empty pool
(instance pool or project override), and so must every other role an open room of
a project uses (a live agent of the role in an open room, or the project's active
flow naming the role). A spawn into an empty pool is refused (`empty_pool`) with
the settings paths that fix it, a project cannot be created while its leader or
worker pool is empty, and a popup after login — and whenever a room starts using
a role with an empty pool — lists the empty roles with a picker and an
**Auto-decide** button that fills them from the recommended-models list
(Settings → Harnesses & models, editable, with Reset to built-in).

A model the owner removes from a harness is never replaced: the agent keeps the
model it has (previously it silently switched to the harness default on its next
turn, logged as `model_default`), and if the harness refuses it the turn fails
through the ordinary recovery path. The agent card shows `model_unlisted` while
its model is not on its harness's list.

## Reviewer agents default to off

The reviewer-agents defaults are off: on a new install the instance-wide switch
(Settings → Agents → Agent runtime) is seeded off at bootstrap, and a new
project's `reviewer_agents` setting is stored as `off`. The first-run setup's
team wizard asks about it in its own step (keep off, preselected and labelled
"(recommended)", or turn on, with the trade-off spelled out), and Project
settings shows the same trade-off beside the switch. Turning reviewers on makes
the reviewer role used, so the empty-pool popup asks for its pool. No migration
rewrites existing values: an install or project that already stored a reviewer
setting keeps exactly what it stored.
