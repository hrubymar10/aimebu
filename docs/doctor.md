# Doctor

`aimebu doctor` runs health checks on the server installation and
prints a table; `aimebu doctor --json` prints the same results as JSON. A
warning or failure carries a one-line hint on fixing it (printed under the row,
and as `hint` in JSON). The exit code is 0 when no check fails, 1 when at least
one fails, 2 on a usage error. Warnings do not fail the run unless
`--strict` is given, which makes them exit 1 too (for scripts that gate on a
clean report). While the server runs, doctor gets database findings from its
authenticated `GET /api/doctor` route and never opens the live database in the
CLI. With the server stopped, doctor takes the server's startup lock before
opening the database through the store; when the lock is held but no server
answers, it skips the database check with a warning. A stopped-server check
may apply pending store migrations. The TLS files are parsed locally, and an
unauthenticated `GET /api/me` first identifies a running server.

The JSON is `{"version", "generated_at", "checks": [{"name", "status",
"description", "hint", "scope"}], "exit_code"}`. `scope` says where a fact was
read: `server` (this host's config root and database), `live` (the running
server) or `machine` (a supervisor host).

## Modes

- **default** — the server installation: this host's config root and database,
  plus a probe of the server (the checks below).
- **`--machine`** — a host that runs only the supervisor, with no server or
  database of its own (`--live` does not combine with it). It runs the config
  dir check and the [machine checks](#machine-checks) and skips every
  server-owned one.
- **`--live`** — the default checks plus what only the running server knows
  (the [live checks](#live-checks)).

## Checks

- **config dir** — ok when it exists and is not world-writable; warn when
  world-writable; fail when missing or unreadable.
- **older v2 data** — warns when the default root is selected and a previous
  development install has data under `~/.aimebu2`. Set
  `AIMEBU_CONFIG_DIR=~/.aimebu2` to keep using it, or move that data into the
  default root. The warning also appears on stderr for ordinary CLI commands.
- **sqlite database** — checked by the running server, or opened under the
  startup lock while stopped (read-only: doctor never migrates, switches the
  journal mode, or writes a backup there), then `PRAGMA integrity_check` and
  the stored schema version compared against the newest migration this binary
  applies. A missing or empty database warns (the server may not have started
  yet); a schema older than the binary warns (doctor leaves it as it is; the
  server forward-migrates it on its next start); a stopped root that still
  holds v1's data, or an interrupted v1 move, warns and is not opened (start the
  v2 server to finish cutover first); a failed integrity check or a schema
  newer than the binary fails.
  It also fails when the v2 database holds v1's `schema_meta` table, which
  means a v1 server was started on the folder after v2 moved v1's files into
  `.old-v1-bkp` (see [migrating from v1](migrating-from-v1.md)). CLI commands
  that write to the data root refuse this mixed state until the v1 server is
  stopped and the backup is restored into a new folder; when the backup no
  longer exists the database holds both schemas and writes stay refused all
  the same. Stopped doctor still
  reports the failure without changing the database.
- **disk space** — free space on the filesystem holding the config root, with
  the database and WAL sizes. Warns under 2 GiB, fails under 200 MiB: SQLite
  writes start failing on a full disk.
- **backups** — the server writes a verified copy to `server/backups/` before
  every schema migration, after checking free space up front (the database and
  WAL size plus a margin) and stopping with a message naming the directory, the
  reason and the space it needs if the disk is too full; `AIMEBU_SKIP_PREMIGRATE_BACKUP=1`
  starts once without the backup and logs a warning. Once its own
  `PRAGMA integrity_check` has
  passed, records that verification in a `<backup>.verified` sidecar (file
  name, size, SHA-256, check and result, verification time, schema range). No
  backups yet is ok (nothing has migrated). Doctor counts them, shows the age
  of the newest, and accepts the newest one without a re-check, at any size,
  when its sidecar exists and still matches the file: it then reports
  "verified by the server at <time> (integrity_check ok)". A sidecar whose
  size or SHA-256 no longer matches fails ("the backup changed after the
  server verified it"), as does an unreadable record; an orphan sidecar whose
  backup is gone is ignored. Without a sidecar — backups written by older
  builds — doctor runs `PRAGMA quick_check` on the newest backup through a
  read-only open; the check is skipped (warn, "not verified") for a file over
  512 MiB or one that takes over 10 seconds. A corrupt newest backup fails;
  leftover `.partial` files from an interrupted backup, or a backups directory
  readable by others, warn.
- **db quick_check** — the server runs `PRAGMA quick_check` on a read
  connection itself: two minutes after it starts, then every
  `db_check_interval` (`AIMEBU_DB_CHECK_INTERVAL`, default `1h`, `0` turns it
  off). Doctor reads the record it writes, `server/db-check.json` (`at`,
  `result`, `duration_ms`, mode 0600), and never opens the live database for
  this. No record yet is ok (the first check is two minutes away); a fresh `ok`
  is ok; any other result fails, naming SQLite's own finding, and means the
  database needs the newest verified backup restored; a healthy record older
  than two hours warns "no recent check" while the server answers, because the
  check should have run again by then. A failed check also reaches the owner:
  an error to Sentry, an error line in the log, and a `db_check_failed` system
  event in the notices; a check that outlives its ten-minute budget only warns.
- **foreign keys** — `PRAGMA foreign_key_check`; fails when rows point at rows
  that no longer exist, naming the child→parent relations.
- **seq counter** — compares `seq_counter` with the highest sequence number
  stored in `event` and `message`; fails when the counter sits behind them (a
  rolled-back or restored database would hand out sequence numbers the stored
  rows already use, so the server refuses to start on it), naming the counter
  value, the highest stored seq and the table that holds it.
- **machines** — approved, awaiting-approval and revoked counts. While the
  server answers, an approved machine not seen for 10 minutes (or never
  connected) warns. With the server down liveness is not judged. **revoked
  machines** warns when a revoked machine still owns live agents. No machines is
  ok.
- **pending stops** — stop controls no machine has applied yet, with exactly
  the condition project deletion uses: an agent that is not revoked, on a
  machine that is not revoked, wanted stopped, whose stop the machine has not
  confirmed. They make deleting a project return 409 until the machine applies
  them. Warns for an approved machine that is not connected while the server is
  up; a connected machine with a few in flight is ok. A revoked machine's stops
  do not block deletion and are not listed.
- **launchers** — warns for an enabled launcher with no models, or a model list
  with no default. No launchers yet is ok.
- **login and agent names** — warns for each person login that equals (any
  case) the slug of a live agent in any project: new ones are refused, old ones
  stay and a bare `@name` addresses both. Nothing is renamed or removed.
- **provider limits** — warns while agents are held by a provider usage limit
  that has not reset (with the latest reset time per tool).
- **closed-room worktrees** — warns for each closed task room whose worktree is
  kept for a person (`preserved`, with the reason the close sweep kept it: a
  dirty or unmerged worktree, or a path it could not prove safe to remove, such
  as one on another branch), with where to remove it.

  All of the above read the database, so they run only when the sqlite check
  passed its integrity check; an empty or new install answers ok or warn, never
  fail.
- **server** — ok when `GET /api/me` answers 401 at the configured
  `AIMEBU_BIND`:`AIMEBU_PORT`; any other HTTP answer warns; a refused
  connection or timeout fails. The plain-HTTP listener stays up when TLS is
  enabled, so HTTP is always the right probe.
- **tls** — uses the same resolution as `aimebu server`: both
  `AIMEBU_TLS_CERT` and `AIMEBU_TLS_KEY` must be set, readable, and form a
  parseable pair, and `AIMEBU_TLS_PORT` must differ from `AIMEBU_PORT`.
  Not configured is ok; a certificate expiring in less than 14 days warns;
  an expired or broken pair fails.
- **bind/allow** — reports the effective bind address and allowlist (already
  validated while resolving the config) and warns when the bind is
  non-loopback without TLS.
- **proxy** — shown only when `AIMEBU_PUBLIC_URL` is set. A value the
  server would refuse fails. It warns when `AIMEBU_TRUSTED_PROXIES` is
  empty: every client behind the proxy then shares the proxy's IP as one
  login, invitation and pairing throttle identity, so one client's failures
  can delay everyone's sign-in.
- **switcher** — shown only when `switcher/state.json` exists under the config
  root. A state file that does not parse fails; a disabled switcher is ok.
  When enabled, each tool (`switcher/claude`, `switcher/codex`) is ok with no
  active profile or a healthy one, and warns when the active profile's
  directory is missing (stale pointer), it has neither stored nor live
  credentials, or the live credential file is missing while only a stored
  copy remains (login required; the newest backup of that profile is named
  when one exists).
  The check only reads files; the live credential path honours
  `CLAUDE_CONFIG_DIR` and `CODEX_HOME`.
- **credential \<tool\>/\<profile or live\>**, **credential targets**,
  **credential refresher**, **claude account files** — shown only on a
  token-copy install (`switcher/token-copies.json` lists a migrated tool, see
  [switcher](switcher.md#token-only-credential-model-migrate-copies)) and only
  for the migrated tools. They read files only, so they work with the server
  stopped, which is when they matter: with no refresh token in the live files
  nothing renews them. Each stored profile and live file is judged by its
  expiry: expired or a parked account (`reauth_required`, `needs_relogin_soon`)
  fails; under 15 minutes left or `refresh_failed` warns; healthy ones fold into
  one `credential targets` ok line with the next live expiry. `credential
  refresher` warns when `harness-docker-ctrl` is not on this command's `PATH` or
  when the `docker` CLI is missing or its daemon does not answer (`docker info`
  fails as seen by this command); the refresher runs its CLI in a container, so
  it needs both, and the server needs them on its own `PATH`. `claude account files` warns when claude-code's
  `.claude.json` files name different accounts, which could file a login under
  the wrong profile.
- **v1 credential targets** — warns if the v1 backup contains an external
  `server/credential-targets.json` but the new server directory does not. V2
  copies this registry on startup before loading the switcher.
- **credential refresher ownership** — fails when the switcher root cannot be
  opened or the other default roots cannot be checked for token-copy claims
  (the message carries the error).
- **credential refresher \<tool\>** — fails when another default switcher root
  marks the same tool as token-only and resolves to the same live credential
  file. This doctor check only looks at `~/.aimebu` and `~/.aimebu2`; the server
  does not depend on it. The server holds a lock file next to each live
  credential file it refreshes (`<live file>.aimebu-refresher.lock`, held for the
  process lifetime), takes it at once when a tool is migrated, and re-checks it every 30 seconds; a tool refreshes only while its claim is actually held, so a second refresher
  anywhere, in any config directory, is refused for that tool and reported as a
  `refresher_conflict` alert in `GET /api/credentials/targets` and as a system
  event. When the other refresher exits the next check takes the tool over. If
  token auto-refresh is off, Settings still shows that tool as `off`; the alert
  signals the ownership conflict.

## Machine checks

`aimebu doctor --machine` reads what lives on the supervisor's host. Findings
carry the scope `machine`. It never writes: the journal is opened read-only and
its lock is only tested, not taken.

- **machine credential** — the pairing credential, `supervisor/machine.key` (or
  `server/host-machine.key` on the server's own host). Fails when the file is
  not mode 0600 (the supervisor refuses it too) or does not parse; warns when
  there is none (this host is not paired). The key itself is never printed.
- **supervisor journal** — `supervisor/journal.sqlite`: size, WAL size, whether
  a supervisor holds its lock right now (with its pid), and a read-only
  `quick_check` bounded like the backup one (512 MiB, 10 seconds). A damaged
  journal fails.
- **agent tools config** — agent keys are kept in the supervisor's memory
  only. An `agent-tools/` folder in `supervisor/` is what an older supervisor
  left (a config per agent, each holding a key); the check warns when it still
  has files, and starting the supervisor deletes it.
- **agent logs** — the size of the captured agent output and conversation logs in
  `supervisor/agent-logs/` against the daily sweep's 256 MiB cap; warns at 80%.
- **harnesses** — the native `claude`, `codex`, `pi`, `opencode` and `vibe`
  executables the supervisor finds (the same search as Settings → Agents → Harnesses & models
  auto-detect), with versions. None warns.
- **docker** — the Docker CLI and daemon (`docker info`). A missing daemon only
  warns when a `*-docker` launcher is installed.
- **launcher \<name\>-docker** — for each Docker launcher found whose tool
  depends on a launcher feature (opencode and vibe need `forward_env`),
  `HARNESS_DOCKER_PRINT_FEATURES=1 <launcher> --version`, which a current
  launcher answers before it touches Docker. A launcher that predates the probe
  ignores it and would start a container running `<harness> --version`, so only
  those tools are probed (the supervisor refuses an old launcher for them
  anyway), from a fresh empty temporary folder rather than the caller's
  directory, with a 10-second limit. The features are listed; a launcher
  without `forward_env` warns "too old" (update harness-docker). Docker
  launchers of other tools are not run.
- **custom provider keys** — shown when this machine's own OpenCode config declares a custom
  provider (the OpenAI-compatible package with a base URL) that names a key variable. Doctor reads
  that config where it runs (`$XDG_CONFIG_HOME` or `~/.config/opencode`, `opencode.json` or
  `.jsonc`) and warns about each name that has no value where a turn through this machine's enabled
  OpenCode launchers would resolve it, where a turn on that provider would be refused up front.
  Doctor asks the paired server for those launchers' environment references (`env_refs`, variable
  names only) and resolves each variable through them exactly as a turn does (the mapping wins
  over the variable's own name); a key that resolves on some launchers but not others names the
  launcher that would refuse it. When the paired server cannot be asked, doctor checks only the
  direct variable in its own shell. Doctor sees the shell it runs in, so a supervisor started
  by a service manager may have another environment: the Settings → Agents → Harnesses & models key
  status shows what the running supervisor sees. Only whether a variable is set is reported, never a
  value.
- **provider context windows** — aimebu keeps only the ids of an OpenCode harness's custom
  providers; the models and their limits are in the same config file. For every
  saved provider of an OpenCode harness on this machine, doctor fails when the config does not
  declare the provider (a turn on one of its models fails to start) and for every model the config
  declares no context limit for: such a turn fails to start too, and the check names the keys to
  set (`limit.context`, and `limit.output` too when the config declares none either), the same
  ones the supervisor's refusal and the Providers page name.
- **paired server** — asks the paired server (`AIMEBU_URL`, else the URL in
  the credential) whether it knows this machine and has approved it, with the
  machine's own key as the bearer token, exactly as the supervisor does at
  start. Fails when the server is unreachable or rejects the key (revoked, or
  paired with another server); warns while approval is pending.

## Live checks

`aimebu doctor --live` adds findings with the scope `live`, read from the
running server through `GET /api/doctor`: the capability flags each connected
supervisor announced in its hello, what each machine's launchers last reported,
and the resource retry count from the database. The live supervisor status is
not in the database, so the offline checks cannot see it.

The endpoint needs no login. At start the server writes a fresh random key to
`server/doctor.key` (mode 0600, replaced at every start, removed at shutdown)
and accepts it as `Authorization: Bearer <key>` only from a same-host connection
that carries no forwarding header (`X-Forwarded-For`, `Forwarded`, `Via` and
the like), so a reverse proxy on the same host cannot relay it. Same-host means
the peer address is loopback, or is the very address the connection was
accepted on: with `AIMEBU_BIND` set to a VPN or LAN address the CLI dials that
address and the kernel uses it as the source too, and a remote host cannot fake
it (the handshake's reply goes to the source address). Anything else gets 403. Doctor reads the file only when it is a regular file, owned by the
running user, with no group or other permission bits; being able to read the
config directory is the credential. The answer holds no secrets: no keys,
environment or launcher arguments.

- **doctor key** — whether the key file exists and is usable. Missing means the
  server is not running from this build or could not write it; `--live` then
  reports it as a warning and nothing more.
- **live server** — warns when the server does not take the key: 403 means the
  key file belongs to another start of the server (it is replaced at every
  start) or the request did not reach it from this host directly; 404 means an
  older build without `/api/doctor`.
  `aimebu self-test` ([eval](eval.md#aimebu-self-test)) uses the same key and guard through `GET /api/doctor/self-test`.
- **machine \<name\>** — a connected machine whose supervisor lacks a
  capability flag warns, naming each flag and what degrades without it (for
  example `supports_session_attribution`: an imported v1 sender's session is not
  matched to its messages by reading transcripts; `supports_session_fork`: a Claude Code session can only be continued
  in place, not as a copy; `supports_session_copy`: a session cannot be worked on as a copy in a worktree of its own;
  `supports_legacy_session_copy`: a v1 Codex, Pi, OpenCode or Vibe session cannot be continued there;
  `supports_launch_path`: a session made under a link
  to its folder cannot be continued there, its turns are held; `supports_providers`: an OpenCode agent on a
  custom provider cannot run there, its turns are held; `supports_provider_ids`: an OpenCode agent on a
  custom provider cannot run there until its supervisor is updated, its turns are held; `supports_worktree`: room worktrees cannot be created
  on that machine; `supports_worktree_ensure_guard`: a clean room worktree left
  on another branch cannot be returned to the room branch by a spawn there, so
  the spawn stays refused with `branch_conflict` until the supervisor is
  updated; `supports_stop_replay`: a stop sent while the machine was
  offline is applied by a fallback that can kill a live process early;
  `supports_turn_interrupt`: a turn cannot be cut without stopping its agent,
  so interrupting an agent a team flow change waits for stops it and starts
  it again). A
  machine that is not connected right now is ok here; the offline `machines`
  check judges how long it has been gone.
- **connected machines** — warns when no approved machine is connected.
- **machine \<name\> multiple active instances** — warns when the server still
  records more than one active supervisor instance for the machine and one of
  them has not connected for about ten minutes. The warning names the leftover
  journal ids: such an instance keeps the journal and the turns it owns, and a
  remote one can be marked gone under Settings → Machines.
- **machine \<name\> resource retries** — counts the resource-exhaustion
  retries scheduled on that machine during the previous hour.
- **launcher \<label\> on \<machine\>** — for each *enabled* launcher of a
  connected machine: not yet reported by the supervisor, unavailable (with the
  supervisor's reason, such as "command not found on this machine"), or a Docker
  launcher whose feature probe failed or that is too old for its tool all warn.
  The supervisor asks a Docker launcher for its features
  (`HARNESS_DOCKER_PRINT_FEATURES=1 <launcher> --version`) once when it inspects
  the launcher in a project folder of the machine (like the launcher's own
  `--version` check, never in an arbitrary directory), only for tools whose Docker turns depend on one (opencode and
  vibe need `forward_env`), and reports them with the launcher. The row stays
  available: the turn's own preflight still refuses a too-old launcher with its
  own message.

## Configuration

`--live` talks to `AIMEBU_BIND`:`AIMEBU_PORT` over plain HTTP, never through
a proxy from the environment and without following redirects, and sends the key
only after the server check got the 401 an aimebu server answers (any other
answer from that port, such as another program's 200, ends the live checks
before the key leaves the process).
Doctor reads the same environment as `aimebu server`: `AIMEBU_CONFIG_DIR`
(default `~/.aimebu`; an override must be absolute or begin with `~`),
`AIMEBU_BIND`, `AIMEBU_PORT`, `AIMEBU_ALLOW`,
`AIMEBU_TRUSTED_PROXIES`, `AIMEBU_PUBLIC_URL`,
`AIMEBU_TLS_CERT`/`AIMEBU_TLS_KEY`, and `AIMEBU_TLS_PORT`. An invalid
value is reported on stderr and exits 1.

Commands that open the data root — `server`, `supervisor`, `doctor`,
`backup`, `restore`, `import-v1`, `prune`, `prune-branches`,
`sessions`, `usages`, `self-test`, `fe` — refuse the default root
inside an agent environment: when an agent marker (`AIMEBU_AGENT_KEY`
or `AIMEBU_GUARD_CHECKOUT`) is set and `AIMEBU_CONFIG_DIR`
is unset or resolves to the default `~/.aimebu`, the command exits 1
with a refusal that names the cause and the fix. This is the guard
against a second server on the machine's real data root from an agent
checkout (a second server corrupts the live database). An explicit
non-default `AIMEBU_CONFIG_DIR` — the escape hatch — runs the command
as usual: tests and scripts that need the markers, `internal/testenv`
among them, set their own `AIMEBU_CONFIG_DIR`, and
`scripts/scratch-server.cjs` sets a temporary one; agent values are
never read beyond whether a marker is non-empty, and never printed.
`AIMEBU_URL` is not a marker on purpose: the server starts its
detached local supervisor with `AIMEBU_URL` set on the default root.
