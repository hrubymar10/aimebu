# Account switcher

The v2 account switcher stores named Claude Code and Codex credential profiles
under `<AIMEBU_CONFIG_DIR>/switcher/` (default `~/.aimebu/switcher/`). It
starts disabled in a fresh root and keeps the existing enabled flag at
cutover. It uses credential files only; it never accesses the macOS
Keychain. A development instance can use a separate root with
`AIMEBU_CONFIG_DIR`. Both versions swap the same live credential files, so
when v1's `~/.aimebu/switcher/.lock` exists and is a different file from v2's
own lock, v2 takes the v1 lock first and then its own `switcher/.lock`. With a
separate root it never creates the v1 lock or changes v1 profiles or state.
With the default root, v2 uses the existing v1 switcher tree in place after
the server has finished cutover. The v2 switcher CLI refuses to operate on an
unmigrated v1 root or an interrupted move. Both
versions share the version-1 `state.json`, profile layout, active symlinks, backups, and
single `switcher/.lock` flock (the same file, so only one lock is taken). An
unsupported state version fails loudly;
there is no automatic profile conversion or merge between roots.

The automatic account switcher has one Session % and Weekly % limit per account.
The owner edits these in Settings → Server → Accounts; a limit of 0
leaves that window unbounded. Reaching either limit holds new turns on the
active account, while a running turn finishes. See [automatic account
switching](quota-switcher.md#account-limits-and-holds).

For a fresh root, enable the switcher in Settings → Server → Accounts, then **Import
current login** before switching. Import adopts the live login as a profile.
The Switch account confirmation lists affected agents by their own room, with a
count for each role. Each agent is counted once, even when it belongs to other
rooms. Agents without an own room appear under "Agents without a room".
Existing v1 profiles at cutover need no re-import. **Add profile** creates an
empty destination. Switching to an empty profile clears the live credential
file so the harness asks you to log in. You can also use the CLI with the
server stopped:

```bash
aimebu switcher enable
aimebu switcher import codex main
aimebu switcher add codex other
aimebu switcher use codex other
aimebu switcher use codex other --force
aimebu switcher rename codex other spare
aimebu switcher list
aimebu switcher status
aimebu switcher migrate-copies [--tool claude|codex] [--allow-running-codex]
```

`list` and `status` print aligned tables (`TOOL PROFILE ACTIVE CREDS EMAIL`
and `TOOL ACTIVE ELIGIBLE REASON`, `status` preceded by a `Switcher: enabled`
or `disabled` line); add `--json` for machine-readable output
(`{"profiles": [...]}` and `{"enabled": true, "eligibility": [...], "active": {...}}`).
`enable` and `disable` take no arguments; extra ones exit 2. `migrate-copies`
is the one-time move to the token-only credential model described below.
`aimebu switcher help` prints the command list.

Switching to an empty profile and removing the active profile both delete the
live login, so the CLI asks `Proceed? [y/N]` first. Pass `-y` / `--yes` to
skip the prompt; without a terminal on stdin the command refuses and asks for
`-y`. `aimebu switcher remove <tool> <profile>` deletes an inactive profile
without a prompt. In the UI, removing an active profile asks for confirmation.
The open Settings → Server → Accounts view refetches after a web removal. The server also
detects profile names changed by the CLI on its five-second usage scan and
notifies open views; a removed profile disappears without reloading the page.
Two buttons look alike and do different things. The **X** on a row of
Settings → Automatic account switching only takes the profile out of the
switching order (tooltip: "Remove from the switching order (the profile
stays)"); nothing on disk changes. The **trash** button on the profile's usage
card (tooltip: "Delete profile") deletes the profile.
A removal the server refuses or that fails (the trash icon on the profile's
usage card) keeps the profile listed and shows the reason on that profile's row
as a banner line (`Could not delete: <reason>`) until the next try. The
server logs every failed removal as `switcher: remove <tool>/<profile> failed:
class=<class> took=<duration>: <cause>`. The class is `not_found`,
`active_profile`, `target_copy_guard`, `switcher_disabled`, `invalid_name`,
`lock_unavailable` (the switcher lock file could not be opened or locked; a
lock another process holds is waited for, and shows as a long `took`) or
`unexpected`. The first five are expected refusals and stay in the log; the
last two go to Sentry as one error, under a fixed phrase that names the class
and no profile (docs/telemetry.md, "Caught failures").
Only the owner can change profiles through the web API; switcher status and
account profiles are owner-only too.

`switcher use <tool> <profile> --force` requires stored credentials and installs
them without refreshing the incoming profile. It still uses the normal safe
swap or token-only fan-out, never clears a credential because it is expired,
and may leave the selected account needing a fresh login. The CLI asks for
confirmation; `-y` skips the prompt. The owner can choose **Install anyway**
in Settings → Server → Accounts, or take the same way through from the
account card itself: on a stored account the server marks `needs_login`, the
card's switch offers that forced install inline (the Usage page and the side
panel alike) when the account is a parked one (`reauth_required` or
`needs_relogin_soon`), or an expired access token whose tool refresh path is
blocked (`refresher_conflict`), even when a `refresh_failed` alert is also
set. The profile store requires a full credential (every supported write path rejects a
token-only stored login), so an expired access token with no refresh token is
not a supported store state; it is covered only once the refresher parks the
account or the refresh path is blocked. An expired access token with a usable
refresh token keeps the ordinary switch (the switch refreshes it first), and a
transient `refresh_failed` without a blocked refresh path, an expiring or plain
expired warning, and an account with no stored credentials do not offer it.
The switch API accepts `{"name":"<profile>","force":true}`. Ordinary switches
still refresh due incoming profiles before installing them; when a parked account
or a blocked refresh path (`refresher_conflict`) refuses one, the error names
**Install anyway** in Settings → Server → Accounts and
`aimebu switcher use <tool> <profile> --force`, with the profile name
shell-quoted (single quotes, any quote in it written as `'\''`). A blocked
refusal keeps its prefix naming the other refresher and appends that hint.

Errors carry hints: a disabled switcher points at `aimebu switcher enable`,
and switching with no active profile points at `aimebu switcher import` first.
Usage mistakes exit 2; failed operations exit 1.

Renaming a profile (`POST /api/switcher/<tool>/profiles/<name>/rename` with
`{"name": "<new>"}`, or **Rename** on the profile card in Settings → Server → Accounts) is
allowed while the profile is active and while agents run: only the stored
profile moves, never the live credential file. The profile's backups and
rotated-credential rescue files move with it, and a destination name that
already exists is refused with 409. The profile directory also carries a
private opaque `usage-alert-id` file when needed for usage alerts; it moves on
rename and is deleted with the profile, so a reused name gets a new identity.

An explicit import or manual switch records the selected profile and time in
`switcher/manual-choice-<tool>.json`. The automatic quota switcher respects its
configured minimum dwell before it can switch away, including when the choice
was made through the CLI or the server restarted. Renaming the selected profile
keeps that time under the new name. A zero-minute dwell disables this wait.

Removing a profile first records a tombstone in `switcher/removed.json`: the
tool, profile name, removal time and the SHA-256 hash of its refresh token,
never the token. The last 50 are kept, the file is mode 0600 and
byte-compatible with v1, which shares this tree: a v1 maintenance run that
rotated the removed account's token checks `removed.json` under the switcher
lock and discards the rotation instead of resurrecting the account. v2 rotates
tokens only through the token-only refresher described below. A profile whose credentials are missing, unreadable or
have no refresh token is still removed; no tombstone can be written for it and
the reason is logged. A corrupt `removed.json` is logged and rewritten by the
next removal. Removal also deletes the profile's backups and rescue files.

`switcher/switched_away.json` records, per profile, when it last stopped being
the active one (a switch, or an import that moves the active pointer; rename
carries the entry, removal drops it). It is the v1 file, byte for byte: v1
background token maintenance leaves a profile alone for eight hours after that
time, because sessions started while it was active may still be refreshing the
token they hold. v2 refreshes tokens only on a token-only (migrated) install,
where it applies its own two-minute grace instead; it keeps the file current so a
v1 server sharing the tree sees switches made here. It is separate from
`state.json` and advisory: unreadable or missing means no grace. A file that
exists but cannot be parsed also holds other profiles' records, so a writer
moves it to `switched_away.json.corrupt` (a numbered suffix if one is already
there) and logs an error instead of replacing it with a one-entry file; listing
never touches it. Renaming the active profile drops stale entries under either
name. The profile
list reports it as `switched_away_at`.

The safe swap validates the live and stored credentials, captures the outgoing
login, backs it up, restores the incoming login, and links the active profile
to the live file. The link follows token rotation while the profile is active;
inactive profiles hold regular files. Backups remain under
`switcher/backups/<tool>/`. Rescue files
(`<name>-rotated-<UTC>.json`, written by v1 when a rotated token could not be
copied back safely) live there too; Add, Import and rename-to leave them
intact, Rename moves them to the new name, and only Remove deletes them. Credential files use mode 0600 and profile
directories 0700. A live credential file that is itself a symlink is written
through, never replaced: every live write, clear and rollback follows the link
and changes the file it resolves to, so the harness's path and every profile
link to it keep pointing at the one real file.

A missing live file or a parseable logged-out placeholder such as `{}` can be
switched away from without capturing it. Malformed JSON, partial tokens, and
other nonempty credential material block the switch. Expired but structurally
complete credentials remain valid to capture because the refresh token may
still work. A switch with no active profile is refused until you import the
current login.

**MCP logins follow the user, not the profile.** Claude keeps the OAuth logins of
the user's MCP servers in the `mcpOAuth` object of `.credentials.json`, next to
the account login. A switch carries the *live* `mcpOAuth` to the profile being
activated: on the link model the incoming credential is merged with it before the
live file is replaced (the union of both maps; the account login of the incoming
profile is untouched, so no refresh token of the outgoing account crosses over).
Where the same server key holds different content on both sides the **active (live)
entry wins** and the profile's own copy is written to its 0600 backups first; the
log names only the profile and the server keys, never a value. Freshness is not
guessed from expiry. A live `mcpOAuth` that cannot be read as an object is not
carried (logged; the live file is backed up as always), and a profile whose own
section is unreadable gets the live one in its place, backed up first. On a
migrated install the fan-out already rewrites only the token fields of the live
file, so the live `mcpOAuth` stays where it is. Switching to an **empty** profile
removes the account login but keeps `mcpOAuth`: the live file is reduced to that
section (deleted only when there is none), which reads as logged out, not corrupt,
and rides along to the next account. On the link model Claude's
`<configdir>/.storage-write.lock` is held from the first read of the live file to
the end of the swap, so an MCP refresh cannot land between the read and the
write; a switch that cannot take it within 3 seconds is refused with nothing
changed. Both Claude lock directories are ownership-pinned by metadata plus an
open descriptor — nothing is ever written inside a lock directory, so Claude's
proper-lockfile
(and any older aimebu) can clear a stale one with a bare rmdir exactly as it
clears its own: at acquisition the holder opens the lock directory itself and
pins the descriptor for as long as it holds the lock, and the directory
identity and its change time (ctime) — recorded at creation and re-read
through the pinned descriptor after each of the holder's own refreshes — are
re-checked through the descriptor and against the path before every mtime
refresh and before release. The
change time is what a filesystem that hands a removed directory's inode back to
the next mkdir of the same path (ext4 reuses it) cannot fool: a takeover's
directory was created later, so its ctime differs from the one recorded at
acquisition, while the dev+inode pair matches again; a ctime cannot be set
back, and a foreign holder's in-place refresh changes it too. The pinned
descriptor itself keeps the directory's inode referenced for as long as the
lock is held — a takeover's mkdir after it cannot be handed the same inode
back — so even a takeover whose identity and change time both pass the
recorded check is refused while the descriptor names a directory the path no
longer does. The mtime refresh itself goes through the pinned descriptor
(never through the path, which the kernel would resolve at syscall time and
could name a successor), and the verify, the refresh and the re-record run
under the lock's own mutex, so a concurrent check never sees the half of a
refresh where the change time has moved but the fresh one is not recorded yet.
Because a stale
holder must never delete a successor's directory in the moment between its last
check and its removal, both the takeover and the release rename the directory
aside under a private random name and re-judge the moved directory (identity
and mtime against the very directory the ownership check verified — the
takeover judges the stale directory through its own descriptor of it, an open
fd whose stat the path is cross-checked against, so the identity of what was
judged is sound by construction — which a rename preserves) before removing
it: only the directory
that was actually judged — stale, or verifiably ours — is ever removed. A
directory that fails the re-judgement is never moved back: a plain rename
would replace an *empty* directory a contender has already created at the path
(POSIX allows renaming a directory onto an empty directory), and no call the
standard library offers on every supported platform moves a directory without
that possibility, so it stays aside
under its private name — invisible to
every consumer of the lock — while its holder detects the loss at its next
check (its descriptor no longer names the directory at the path) and aborts
before it writes: a safe failure, not corruption; the rename itself changed
its directory's change time, so the change-time proof reports the loss as
well. A foreign holder that refreshes a stale directory in place between the
takeover's judgement and its rename aside loses that lock the same way: the
moved directory fails the re-judgement and stays aside, and that holder finds
its lock compromised at its next refresh instead of keeping a lock someone
else removed. The next acquisition of the lock
collects aside leftovers once they age past the stale window — a lock
directory carries nothing of ours, so an aside is removed with whatever stray
content sits inside it — which also
covers a holder that crashed between its rename aside and its removal. So a
stale holder
that lost its lock to a takeover never
touches or deletes the successor's lock, and the switcher aborts before writing
when a lock it holds is found lost before the swap (a loss discovered only
after the swap is reported as the swap being unverified). A Claude process that
rewrites a stale copy after the lock is released
is the same limitation as for the account login: switch with the sessions
stopped. A profile's own stored MCP logins come back with it, and a switch
carries them forward like any other: logging out of an MCP server while
another account is active does not remove it from a profile that still holds
it (there are no tombstones).

The UI lists host agents on the selected tool before a switch, for information.
**A switch never waits for agents**: a running turn keeps the token it holds and
finishes on it (a turn that then fails on the limit goes through the ordinary
failed/limit path, and the queue continues on the new login: each host turn
records the profile it started on, and a limit it meets counts only against that
profile, so it neither pauses the agent nor marks the new login limited). The swap keeps the
account lock, the incoming refresh and, for Claude, Claude's own
`.oauth_refresh.lock` and `.storage-write.lock` held across the file swap
(Claude re-reads the file before every refresh and saves compare-and-swap, so a
running session never writes the old account into the new one). After the swap
the warm processes and cache pings of the tool are retired in the background,
best effort; the next turn starts a fresh process on the new login. A running
codex may write the old account's tokens back into `auth.json` (an in-flight
write takes no lock), so after a Codex switch the live account id is checked at
about +5 s, +30 s and +2 min, and after that on every usage refresh and before
every Codex turn on the host, until the next Codex switch. The account expected
is the one the switch installed (taken from the stored profile it wrote, never
from re-reading the live file, which may already hold the old account). Each
check compares the account id only; when the file names another stored
profile's account instead, the active profile is installed again (with the
newest tokens a check saw for it) and one `switch_overwritten` owner event is
raised per switch. A login of an account no profile holds, or a logged-out
file, is left alone. The tokens written back may be a rotation of that other
profile's login (a running codex may have refreshed it), so before the active
profile is installed again they are saved into that profile when they are newer
than what it holds, by the rule the token refresher commits a rotation by
(another access token with a later `last_refresh`; older or token-only copies
are not saved, and the replaced file goes to the profile's backups). The active
profile's stored copy is never overwritten with them. On the token-copy model the
active profile is fanned out to the live file again (token-only). A standalone CLI switch should be made while the
server and any harness sessions using that login are stopped. Remote-machine
switching is not available in this slice.

Usage polling also covers inactive profiles, read-only: each refresh reads a
stored profile's credential copy (under the switcher lock, so a switch, rename
or removal cannot replace it mid-read) and asks the usage endpoint with its
access token. Nothing is refreshed or written. A stored login whose token has
expired shows `token_expired` with its last snapshot kept stale, until you
switch to it and run the CLI to renew it. A stored copy identical to the live
login is not polled again (`not_selected`, "Same login as the active
profile"). A stored profile whose request fails transiently (rate limit, 5xx, timeout)
backs off on its own: its snapshot keeps the last numbers, marked stale with
status `backing_off` and the next try time, the delay doubles per consecutive
failure from 2 minutes up to 30 minutes, a longer valid `Retry-After` extends
it beyond that cap, and any answer the endpoint gives on purpose resets it. The
live account backs off the same way: its deadline is respected before any
fingerprint or network work in automatic polling, credential rotation stays
pending until the deadline, concurrent fetches are guarded, and success or a
definitive rejection clears the wait. An owner-forced refresh bypasses the
current wait once; a repeated failure keeps doubling. A result is discarded
when the stored copy changed, the profile
became active, or the owner switched while the request was in flight. After a
web switch, the profile that stopped being active keeps the live snapshot it
had (marked stale, with its age) under its own name until its own stored poll
replaces it, and inherits any live back-off wait; the new login is refreshed
immediately because the switched provider's outgoing live wait is cleared,
while an incoming stored profile's own wait is carried onto the live row with
its snapshot. Other providers' waits are untouched. The live login is also
re-polled as soon as its file changes (a re-login or the harness rotating its
token) instead of waiting for the interval.

Claude's live file is `$CLAUDE_CONFIG_DIR/.credentials.json` when that variable
is set, otherwise `~/.claude/.credentials.json`. Its account-state file is
read only for the email label: `$CLAUDE_CONFIG_DIR/.claude.json` or
`~/.claude.json` respectively. Codex uses `$CODEX_HOME/auth.json` when set,
otherwise `~/.codex/auth.json`.

## Token-only credential model (`migrate-copies`)

The normal way to turn this on and off is the **Auto-refresh tokens** setting
(see [usages.md](usages.md#auto-refresh-tokens-account-maintenance)); the
`migrate-copies` command below is the advanced, manual path for an install whose
server is not running or that wants one tool at a time.

Links share one refresh token between every running session and the server,
and a refresh-token reuse revokes the whole family. The token-only model ends
that: **the profile store holds the only full credentials** (regular 0600
files, the active profile included) and the server is the only party that
spends refresh tokens. The live `~/.claude` and `~/.codex` files become
*targets*: copies with the access token (Codex: plus the account id) and **no
refresh token** (Claude: the `refreshToken` key is deleted; Codex:
`refresh_token` is `""` with `auth_mode: chatgptAuthTokens`). Sessions use the
access token until it expires. A rotation makes the provider revoke the access
token it replaced, and the tools differ in what a session then does: Codex
re-reads the live target on a 401 and answers with the newer access token for
its own account (supervisor.md, warm Codex); **Claude does not re-read the
file mid-turn**, so a Claude session that hits a just-rotated token ends its
turn with `Failed to authenticate: OAuth token revoked`. The supervisor
re-delivers the failed turn once on the same session when a newer login
reached the credentials file within 30 s of the failure (supervisor.md, the
login bullet). When no newer token arrives within the wait, the turn fails
with that named, and a `credential_alert` (`login_revoked`) goes to the
owner's feed.

Target writes carry a compare-and-swap guard: the writer snapshots the file
it read (whether it exists and the SHA-256 of its full contents; the file's
mode is not part of the signal) and publishes only while the file still
matches — re-checked after the new contents are written, synced and closed,
immediately before the rename. A running Codex session rewrites `auth.json` without
honouring any lock, so a write that finds the file changed re-reads it, rebuilds and tries
again — at most twice, three attempts in all — and abandons a target that
keeps changing with a target-changed error; an unimported login that appeared
is refused immediately, without a retry. A target that is a symlink is written
through, never replaced: the write and the clear follow the link and act on
the file it resolves to, and a clear removes that file and leaves the link.
Clearing a target is conditional the
same way: a clear that finds the file changed under it refuses and leaves the
file alone. The window between the re-check and the rename (for a clear,
between the re-check and the removal) is not closed (no Codex-side lock exists
to close it with); a change landing inside it can still publish or be removed.

- `aimebu switcher migrate-copies` converts an install, per tool, all or
  nothing. It **refuses with exit code 2** when a live access token has less
  than 15 minutes left, because a session may be refreshing it right then;
  rerun once the token is fresh. Logins still sitting in a registered
  external target are handled in a fixed order, all under the switcher lock.
  First, with nothing touched, the logins are grouped by refresh token (targets
  holding one login are one family and are filed once) and each group's
  destination is resolved: the profile its pinned member is pinned to, else
  the profile that already holds the token (every profile holding it counts;
  the pin is accepted if it is one of them), else a new `login-<time>`
  profile. One invariant covers the refusals: a destination profile is touched
  by at most one group, whether it is replaced by a pinned filing or is where
  another group's login is already stored. The whole run is refused (a login
  is waiting; nothing changed) for an unusable credential, an uncreatable
  rescue directory, members pinned to two different profiles, a token held
  only by profiles other than the pin, a pin on a profile that is still a link,
  or two groups resolving to one profile. Then the live file is converted. Then
  each group is filed after a rescue copy, resolved again against the store as
  it is by then (a profile planned for reuse must still hold the token). If a
  filing replaced the active profile's credential the live file is rewritten
  from it. Then the marker is written. Last, each target of a filed group is
  rewritten token-only; that write refuses a credential of another refresh-token
  family and checks, under the writer's own lock, that the target still holds
  exactly the filed login (a removed target stays removed, its directory is not
  recreated, and a newer pair is left for the reconciler).
  It backs up the live file, writes the full
  credential into the profile as a regular file, strips the live file and
  writes `token-copies.json` last (version 2: a `migrated` map of tool to
  migration time; a version-1 file means both tools). A second run is a no-op
  for tools already migrated. Start or restart
  the server afterwards. It also **refuses while a `codex` process is
  running** (it lists them; `--allow-running-codex` overrides). The check covers
  host processes and, best effort, the processes inside running docker
  containers (`docker ps` then `docker top`; the fleet's codex workers run in
  `harness-docker` containers that mount `~/.codex`). When docker is missing
  or unreachable it says so and the containers must be stopped by hand;
  the success output always states what was checked. Codex
  caches `auth.json`, refreshes shortly before expiry with the refresh token it
  cached and writes a full credential back, which would spend the token the
  server is refreshing. Warm Codex requires token-only credentials (or an API
  key without refresh credentials); a full login stays on cold exec. An idle
  Codex app-server is a running Codex process for
  this check. The server's automatic migration first asks its supervisor to
  retire those warm processes; the manual command still refuses them. The refresher leaves codex profiles alone for 10
  minutes after the migration. Restarting running claude sessions is optional
  (claude re-reads the file before it refreshes and finds no refresh token).
- A **switch** no longer captures, restores or links anything. It refreshes
  the incoming profile if it is due (a failed refresh refuses the switch with
  409), rewrites the live targets from the profile, and moves the active
  pointer. While a login is waiting in the live file it refuses (retry in a
  minute; see Login import below). A switch holds maintenance locks for both
  the outgoing and incoming accounts until it finishes. It takes distinct
  account locks in a fixed order before the switcher lock, so a background
  refresh or warm-up on either account must finish before the switch proceeds.
  If another switch changes the active profile during that wait, a manual
  switch retries with the new active profile; an automatic switch refuses its
  stale decision and evaluates again.
  An explicit forced switch skips only the incoming refresh; it still requires
  stored credentials and runs the same locks, validation, fan-out and state
  update. An account parked in `reauth_required` or `needs_relogin_soon`, or a
  tool whose refresh path another refresher blocks (`refresher_conflict`),
  refuses an ordinary switch with 409; the error keeps its original text and
  then names **Install anyway** in Settings → Server → Accounts or
  `aimebu switcher use <tool> <profile> --force`, with the profile name
  shell-quoted. A blocked refusal keeps the sentence naming the other refresher.
  A parked account does not receive retry advice because that state requires a
  new login.
- The **server** keeps targets current. Every live-target write takes the
  switcher lock and re-reads the active profile under it, so a switch landing
  meanwhile is never overwritten. `server/credential-targets.json` lists extra
  targets (a profile-pinned or follow-the-active file elsewhere); the two live
  files are implicit. Every manager built by `switcher.New` (the server and
  the CLI alike) carries the same fan-out, so `aimebu switcher use` works on a
  migrated install. At a same-root v1 cutover, startup copies the backed-up
  external-target registry into the new `server/` directory before loading it.
- v2 reports credential alerts as `credential_alert` system events (owner
  only; they appear in the system-events feed), not as room messages. The
  alert text can carry CLI output or file errors, so the server redacts it
  (`usages.RedactDetail`: JWTs, `sk-` keys, bearer values, token and secret
  fields, long opaque runs, the home directory shown as `~`) before it is
  logged or stored.
- Before the migration, a token-only live file is refused (`switch`,
  `import`, `rename`, `remove`: "token-only copy", HTTP 409): another install
  owns it, and capturing it would overwrite the only full credential with a
  copy that cannot refresh. `import` on a migrated install stores the live
  login as the profile's own regular file and strips the live file.
- On a migrated install the v2 server runs the refresher (next section), so it
  can be the only refresher of the tree. A v1 server must not share a migrated
  tree with a running v2 server: two refreshers would spend the same token. A
  process with no refresher (the `aimebu switcher use` CLI) still refuses a
  switch to a profile inside its refresh lead; the refusal names only the
  shell-quoted CLI `aimebu switcher use <tool> <profile> --force` as the way to
  install the stored credential without refreshing, because an unexpired due
  profile has no parked state or `needs_login` and the UI offers no Install
  anyway button for it.

## Returning a tool to the link model (un-migrate)

`Manager.UnmigrateTokenCopies(tool)` undoes `migrate-copies` for one tool; the
server calls it when the token auto-refresh setting is turned off (see Usages).
Under the active profile's account lock it: refuses while a login is waiting in
the live file that is not the stored credential (`ErrLoginPending`, retry once the
reconciler imported it); refreshes the active profile first if it is due; merges
the stored full credential with the live file (the refresh token restored **and
every unrelated live key kept**: Claude's `mcpOAuth` logins accumulated while
migrated, Codex's other fields) and writes that merged document into the store
*first*, then into the live file, so a crash or a failed live write leaves the
live file token-only with the marker still set and the retry starts clean (and a
login in the live file that carries a stored profile's own refresh token is that
profile to the reconciler, never a new one); persists the live document into
the store once more in case a worker added a key in between; removes the tool from
`token-copies.json` (the file itself when no tool is left); and re-links the
active profile's stored file to the live one. A tool that is not migrated only
gets the active link repaired.

## Token refresher

On a migrated tool the server spends refresh tokens: one `TargetRefresher`
(`internal/usages/target_refresher.go`), started once by `Server.StartTokenCopies`
and idle until `token-copies.json` marks a tool as migrated. Every 30 seconds it
refreshes each stored profile of a migrated tool that is expired or within its
lead of expiring (**60 minutes for Claude, 24 hours for Codex**, overridable with
`AIMEBU_TOKEN_LEAD_CLAUDE` / `AIMEBU_TOKEN_LEAD_CODEX`, 10 minutes to 14 days; a
bad value is ignored with a log line). The active profile is a stored file like
any other, so it is refreshed too. At startup, before the first pass, it settles
the journal a previous process left and runs one reconciler pass, so a login that
landed while the server was down is imported before anything is fanned out.
At startup, it checks the other default switcher root for a token-copy marker.
If both roots claim a tool and resolve the same live file, this server does not
refresh or reconcile that tool; it records a `credential_alert`, and doctor
fails until only one root owns it. The other migrated tool can still refresh.
This check compares the configured root with `~/.aimebu/switcher` and
`~/.aimebu2/switcher` once at startup; it does not discover another custom root
or a marker created after startup.

A refresh is spend-once. Under the account's flock it (1) journals `spending`
with the hash of the refresh token about to be used, (2) runs the real CLI in an
ephemeral `harness-docker` container against a throwaway copy of the credential
under `switcher/refresh-tmp/` (`harness-docker-ctrl` and a reachable docker are
required; without them the refresh is skipped and an alert is raised),
(3) journals `started` once the process exists, (4) classifies the result from the
files the CLI left and its output, (5) on success writes the rotated credential to
`backups/<tool>/<profile>-rotated-<UTC>.json` first, commits it into every profile
that still holds the spent token (compare-and-swap under the switcher lock; a
removed, renamed or re-logged-in profile leaves the rescue file instead), deletes
the rescue file and fans the full credential out to the targets as token-only
copies. The CLI rewrites its throwaway copy as soon as it rotates the login, so
the commit and the fan-out run then, without waiting for the CLI to exit; the
commits are the same persist-first commits the post-exit path makes, and every
commit of a run — each rotation as it appears, and the final one after the run —
is made from the run's start against every rotation the run has observed, so a
holder an earlier commit moved (or left) on an intermediate rotation is advanced
too. The journal keeps naming the token the run spent (with every rotation the
run has observed recorded beside it) until every holder of the account has
moved, so recovery reaches every profile, whichever rotation of the run it still
carries.

Outcomes: a request that never left the machine backs the account off 5 minutes,
doubling to 30, and is retried. A CLI that ran and failed with no proof the request
was not sent is **never retried**: the account is parked as `needs_relogin_soon`,
the tokens run to expiry and a human logs in. A provider rejection
(`invalid_grant`) parks it as `reauth_required`. Nothing is ever wiped; a forced
switch skips the incoming refresh and never spends a parked refresh token again.
A crash
between the spend and the commit is finished on the next start from the journal
and the rescue file, never by spending again. `refresh-state.json` holds the
journal and the parked accounts, `refresh-last.json` the last rotation per
profile: a profile is not refreshed again within 30 minutes of its last rotation,
and the lead is capped below the token's life, so an oversized lead cannot loop.
`warmup-last.json` records recent idle-account warmup attempts (no credentials)
so a restart keeps their one-hour rate limit; the same journal protects a
warmup if its short CLI request rotates a grant.
A profile switched away from within two minutes, a Codex profile within 10 minutes
of its migration, and a profile whose store file is still a link are left alone.

**Reactive refresh.** The due check reads only the token's own expiry, and a
provider can end a login long before it (a token with ten days left that answers
401). So when the usage poll reads the **active** profile of a migrated tool as
rejected (`auth_missing`, the state that makes spawn skip a launcher) — a
rejection the poll's one retry inside the revocation window could not clear — the server
treats that profile as due once and refreshes it through the same spend path,
then fans it out as a scheduled refresh does (`TargetRefresher.RefreshRejected`,
started from the usage-alert pass; Codex and Claude alike). Limits: **one attempt
per access-token hash** per server run, so a token that stays rejected never
spends again, and a token is marked tried only once the run got past every guard
(a busy account lock, a pending login, a backoff or the migration quiet period
leave it eligible for the next poll); **a stop**: when a reactive rotation
succeeds and the token it produced is rejected as well, there is no further
reactive spend for that profile and **one** alert says `<tool>/<profile>: the
account rejects freshly refreshed tokens; log in again`. The stop ends when a
different credential is in the profile (a login the reconciler imported), when a
login is imported through the switcher API, or when a profile of that tool is
switched (`accountSwitched`); it is held in memory, so a restart forgets it, and
**one reactive spend per profile in 30 minutes** is the backstop that bounds a
restarted or otherwise unstopped loop; only the active profile of a tool the refresher owns; the account
lock, the pending-login and migration-quiet guards still apply. A rotated login
re-reads the usage poll, which clears the rejected state, so spawns and resumes
work again without a person. A refused refresh token keeps the state and raises
**one** `credential_alert` saying `the session was revoked`; any other failure
raises one saying `the refresh failed: <class>`. A failed refresh never wipes or
rewrites the stored credential.

Every skip is logged with its reason once per profile and state change
(`token refresh <tool>/<profile> skipped: ...`: pending login, link, switched away,
migration quiet, not due until a time, refreshed too recently). An **active**
profile whose expiry cannot be read (it reads as "never due") raises an
`expiry_unreadable` alert, which a quiet skip used to hide.

`GET /api/credentials/targets` (owner only) returns `{enabled, targets, alerts}`:
one row per stored profile and live file of a migrated tool with `expires_at`,
`seconds_left`, `level` (`ok`, `expiring` under 15 minutes, `expired`,
`unknown`) and, for a parked account, `state` (`reauth_required`,
`needs_relogin_soon`, `refresh_failed`) and `next_attempt`; `alerts` holds one
sentence per credential that needs attention. It never carries a token or the
CLI's error text (that stays in the state file, the log and the owner's doctor
run). Edge alerts for these states, and for a credential about to expire, are
`credential_alert` system events like the reconciler's.

## Login import (the credential reconciler)

In the token-only model the live credential files hold no refresh token, so a
`/login` in any session writes a *full* credential into a file that must never
hold one. Every 60 seconds, and once at server start, the reconciler
(`internal/credtarget`) looks for exactly that and files the login into the
profile store. A login in a target that was written less than 15 seconds ago
waits for a later pass: Claude writes the credentials first and its account
file once it has fetched the profile, and the account file is only trusted when
it is no older than the credentials, so a login is never filed under the
account that was logged in before it.

1. The full credential is first saved as `backups/<tool>/_login-<UTC>.json`
   (at most five are kept; an identical one is reused), so nothing is lost if a
   later step fails.
2. The account is identified: Claude by `oauthAccount.emailAddress` in the
   account-state file, Codex by the `id_token` email **and** the account id
   together (two workspaces under one email are different accounts), else
   whichever of the two exists. The
   Claude file is the most recently written of `<credentials dir>/.claude.json`
   and claude-code's default for the server's environment (`~/.claude.json`, or
   `$CLAUDE_CONFIG_DIR/.claude.json`): which one is real depends on how the
   sessions were started, not the server, and `aimebu doctor` should flag two
   files that name different accounts. An account that cannot be identified
   never matches anything.
3. The login goes to the first rule that applies:
   - a profile already holds this very refresh token (the same grant; with two such
     profiles the active one wins, else the first by name: a failed
     turn-off leaves the live file with the stored credential's token plus keys the
     store lacks, such as MCP logins): that profile again, with no alert;
   - the login landed in a target **pinned** to a profile that exists: into that
     profile, and the host's active profile does not change, whichever rule files
     it (this one, a same-token match, an already-imported login or a rotation); the
     heal pass would otherwise rewrite the pinned target back from the profile the
     login just moved away from. A pinned target whose profile is gone follows the
     rules below. A login of a different account replaces the pinned profile's
     credential: the target *is* that profile; the replaced credential is kept
     as a backup;
   - the active profile is empty (`switcher add main`, `switcher use main`,
     then log in): into the active profile;
   - the same account as the active profile: replaces it;
   - another known account (exactly one profile): replaces that profile and
     raises a `login_imported` alert;
   - otherwise a new profile `login-<UTC>` and the same alert. Another
     account's profile is never overwritten without a match, and a profile that
     cannot be read is never taken for an empty one.
4. The profile that received the login becomes the active profile, because the
   live file now holds its account. A replaced credential is backed up first,
   the write happens under that profile's account lock and the switcher lock,
   and the file is always a regular file, never written through a link.
   A detected login that selects a profile this way starts the same dwell timer as a manual switch (`manual-choice-<tool>.json`).
5. The live file is rewritten token-only and fanned out to the other targets.
   The strip uses the writer's per-call login-replacing method; the ordinary
   write refuses a target that still holds a refresh token, so no fan-out can
   destroy a login nobody has rescued. The strip re-checks the target under the
   writer's lock (Claude's storage-write lock), so a pair its owner wrote after
   the reconciler's own re-read is never overwritten.

Every step can be repeated, so a failure part-way is finished by the next pass:
a login that was stored but not yet stripped is recognised by its bytes, is
stored again (which re-asserts the active pointer if only that step failed) and
is not imported twice. The target is read again before the strip: a login whose
token pair changed meanwhile is imported again into the same profile, a target
that was removed meanwhile (a logout) stays removed, and a worker adding an MCP
login to the same file is not mistaken for a rotation.

A token-only target whose access token is not its profile's (a missed fan-out,
or another account's after a switch) is rewritten from the profile. Identity
decides, not expiry order, and the rewrite re-reads the active profile, the
stored credential and the target under the switcher lock, the lock a switch
holds, so it can never put the previous account's token back over a switch. A
credential file with open permissions is set back to `0600`. A missing file is
left missing: that is a logout.

The reconciler does nothing until the credential migration has run, and it
refuses to import while any profile is still a link to a live file, because
stripping that file would remove the profile's only refresh token. It says so
once per tool, not every pass, and saves no rescue copy in that state.
