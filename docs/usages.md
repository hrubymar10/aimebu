# Usage snapshots

Settings → Server → Accounts shows five provider tiles: Codex, Claude Code, GitHub
Copilot, Mistral, and Ollama Cloud. The owner can enable providers, change
their order, set the refresh interval (default 120 seconds, minimum 15),
choose percent left or used, and refresh snapshots on demand. The cards are visible to the
owner and, redacted, to global admins; account details are visible only to the owner. Disabled providers keep their credentials until the
owner explicitly clears them. `AIMEBU_USAGES=0` disables local credential
reads and usage requests, and `/api/usages` returns 503.

The usage and quota percentages the web UI writes (the cards, the popover, the
pace text, the limit-guard sentences and the switcher's decisions) go through
one formatter, `web/js/percent-text.js`: a whole value shows with no decimal
(`42%`), any other value with one (`42.7%`). The value is rounded to the tenth
first, so 42.04 shows `42%`. A value under 100 never shows `100%`: 99.96 shows
`99.9%`, because `100%` reads as the limit being reached. 100 and above show
their value (`100.4%`). The `aria-valuenow` of a
bar keeps its whole number. The daily target (`≈ 9.96% / day`) is a rate and
keeps its two decimals.

The server writes the same rule into the Inbox usage alert (`remaining`), the
limit-guard hold text and the limit-guard event's `percent` field, from
`internal/quota/percent_text.go` (`PercentText`, `PercentNumber`). The event
field keeps the number without the sign (`42.7`), and the web adds the `%`.
Thresholds set by the owner (the limit a hold is measured against) stay whole.

## Instance-wide usage

Settings → Server → Usage shows what every project's turns spent on the whole
instance, over the same ranges as a project's usage view (`today` is the
server's local day, from local midnight up to now (exclusive); `7d` is the
last 168 hours up to now; `all` everything). It is the
owner's and the global admins' view; anyone else gets no tab and a 403 from
`GET /api/usage`. The totals and the `cost_coverage` and `partial` wording are
the ones the room and project usage views use (each turn is counted once,
`usage_record` holds it once; a figure nobody reported is absent, never 0).

Beside the totals the page breaks the spend down by project, role, model and
harness, lists the twenty agents that cost the most, and shows the uncached
input (`tokens_in`) per model over the last 15 minutes and the last 60
minutes — the figures the provider's per-key limit counts, so a spike there is
what a rate limit would feel like before the cost shows up.

When the [price list](pricing.md) gains a model after its turns were already
stored, the server fills those historical costs once at startup, in the
background, and marks them estimated: they count in the totals and in the
`estimated` coverage like any other price-list cost.
 A Codex or Vibe model in a role pool with no price raises a
`pricing_missing` system event, so a gap that would leave turns uncosted is
visible before it distorts the totals.

## Insights

`GET /api/usages/insights?range=7d|30d|90d&tz=<IANA zone>` is the Insights
view's document: the same figures the view shows, in one document, scoped to the
projects the caller belongs to, with what the data cannot answer listed in
`gaps`. The cost per account and the switches' manual count are among those
gaps, because a usage record names no login and a manual switch leaves no
durable record; the account and quota sections are the owner's and the global
admins' only.

## Remaining-quota alerts

Settings → Server → Accounts sets global warning and critical thresholds (20% and 10%
remaining by default; each must be between 1 and 99, with warning above
critical). Each fresh, successful provider window that reaches a threshold
opens a global Inbox alert for the owner and global admins. The alert shows
the provider, profile name, window, remaining percentage, and reset time
inline. The owner alone gets an **Open Usages** action, which opens the Usages side panel (the top-bar Usages view); the Usages cards and
`GET /api/usages` is the owner's whole snapshot; a global admin reads a redacted one (the limits and the profile names, nothing that names an account or how it signs in) and sees the cards read-only, and every change stays owner-only. Inbox alerts omit email and credentials.
The five-second background scan also notices switcher profiles added, renamed
or removed by a separate CLI process. It drops removed profile snapshots and
pushes a transient update so an open Settings → Server → Accounts view refetches its
switcher list and usage cards. A profile whose deletion failed is still a
profile, so it keeps its usage card; the card's row shows why the delete failed
(see [switcher.md](switcher.md)), and a profile that was deleted is never
fetched or listed again.
They trigger the normal Inbox sound and hidden-tab browser notification.

The server records one alert per threshold for each provider, account,
window, and reset cycle. A critical alert replaces that window's warning.
Stale or failed snapshots do not create alerts. Alerts survive a server
restart or account switch and close when a new reset cycle is observed, their
reset time passes, their account disappears, or their provider is disabled. An
admin can dismiss an alert without rearming it in the same cycle; then
the thresholds can fire again. An active limit guard holds new turns as
described in [automatic account switching](quota-switcher.md#limit-guard-acting-before-100)
and hides both warning and critical quota Inbox alerts for that tool. The
browser deduplicates usage-alert notifications by the server's stable alert
ID, not by the row's text or its presence in the previous Inbox list. It
remembers every announced ID in memory for this tab session and persists only
the newest 100 per signed-in account and server in `sessionStorage`: guard
hide/release cycles, even with more than 100 open alerts, stay quiet and
eviction cannot make an unchanged open alert fresh. A reload retains only
those newest 100 persisted IDs, so an older alert reappearing after a reload
can announce again, while another tab, user or server starts fresh; a new ID
(a critical escalation, another account or reset cycle) announces once.
Silent reads record IDs without announcing them. Alert state is stored in private `usages/alerts.json` with mode 0600 (the `usages/` folder itself is 0700,
including one an earlier version made open); account
identity is hashed there. Stored profiles receive an opaque ID in their directory,
so renaming a profile keeps its alert identity and reusing its name does not.
The account switcher's profile overlay is applied before alert tracking, so
an active account and its stored profile share one identity and the alert
shows the profile name. A configured token, cookie, or key replacement resets
that local provider's alert threshold state.
Codex local alerts use a stable account or subject claim from the login file's
ID token, falling back to its plain `account_id` field. Claude Code does not
expose a stable account ID in the usage data
read here, so its local alerts cannot detect an account swap within one reset
cycle. Rotating OAuth tokens never rearm an alert. The first fresh observation
with a newly available stable identity after upgrading re-keys any open alert
once; it also re-arms a dismissed alert once in that cycle.
Reset timestamps within two minutes of the previous reset are one cycle despite
provider clock jitter. A later reset time while the previous one is still
ahead (an idle rolling window reports now plus its length) is drift, not a new
cycle, unless used percent fell by 5 points or more; it only moves the stored
reset time, with no reset notice and no re-arm. A reset time that moves earlier by more
than two minutes is always a new cycle. If the alert state is corrupt, the server logs the error,
moves the file aside with a `.corrupt-*` suffix, and starts with empty alert
state while continuing to serve.
Invalid saved alert thresholds fall back to 20/10 on load without discarding
other usage settings or credentials; settings writes still reject invalid values.

Codex and Claude Code read their local OAuth access tokens. Usage polling
never rotates or writes those files; a login that expired or was rejected is
renewed by running `claude` or `codex` yourself, unless **Auto-refresh tokens**
is on (below). The optional account switcher
still manages their named profiles; when it is enabled, every stored profile
gets its own read-only snapshot as well (see [switcher.md](switcher.md)).

On macOS, Claude Code can keep its OAuth login in the login Keychain (a
generic password with the service name `Claude Code-credentials`) instead of
`~/.claude/.credentials.json`. When a native Claude profile has no
credentials file, the usage fetch reads that item read-only
(`/usr/bin/security find-generic-password -s 'Claude Code-credentials' -w`,
with `-a <account>` when the account-state file names one, falling back to
the plain service lookup) and parses the same JSON shape as the file. The
Keychain is never written: a Keychain-sourced login is left to Claude Code,
which refreshes it itself. The read is cached until the token it carried
expires or the usage endpoint rejects it, so a profile is asked about once
when it is first shown, not on every poll. The first read may raise macOS's
"allow access" prompt; a read the person or the item's ACL refuses is
recorded as a clear profile state, `keychain: access denied`, in Settings and
the usage card — not an endless backoff — and stays until access is allowed
and the server is restarted. The profile row says where a Claude login lives:
`Login: macOS Keychain` or `Login: file`. A missing item or an unusable
`security` binary behaves as without the fallback: the ordinary no-login
state. Non-darwin servers never touch a Keychain. Every process the test
helpers run is marked `AIMEBU_TESTENV=1`, which keeps this lookup off the real
machine: a test that exercises the path re-enables it and points `security`
at a fake.

Both fetchers live in `internal/usages/providers` beside the other providers
and send one bounded GET per refresh (Claude returns a 429 on the first
response so back-off owns the retry; other transient failures, including
Codex's 429s, get the shared second attempt, and Claude retries once when it
answers with an empty body). A numeric or HTTP-date `Retry-After` on a failed
response is read against the reader's clock as internal metadata, never
exposed as a raw header. The live account and every stored profile back off on
a transient failure (HTTP 429, 5xx, timeout): the snapshot keeps its previous
windows, plan, credits and last refresh, marked stale with status `backing_off`,
`error_kind` and `retry_at`. The delay doubles per consecutive failure from 2
minutes up to 30 minutes, and a longer valid `Retry-After` extends it beyond
that: the 30-minute cap applies only to the exponential delay, so a longer
Retry-After wins; a zero, past, malformed or shorter `Retry-After` leaves the
exponential delay. Each failed poll logs at most one line per profile every 5
minutes, naming the login and the failure class; a successful poll does not
reset that log throttle, and only removing the profile clears it. The deadline is checked before any fingerprint or network
work, automatic polls and credential rotation respect it, concurrent fetches
are guarded, and success or a definitive login answer clears the wait. An
access token that has already expired is never sent: the previous snapshot
stays, marked stale, as `token_expired`. Failures are classified rather than
collapsed into one message:

- `auth_missing` — no login file, an API-key-only Codex file, a `401`, or a
  Claude `403` whose body says the login is gone. After a `401` or a lost-login
  `403` no stale snapshot is kept, since the old numbers belong to a login that
  no longer works; a missing or unreadable file keeps the previous snapshot,
  marked stale. The message says which CLI to run.
- `scope_missing` — a `403` that is not a lost login.
- `fetch_error` / `timeout` — transport failures, HTTP 429, `5xx`, undecodable bodies,
  and Claude's Cloudflare browser challenge (recorded in the error detail as
  `usage.challenge=cloudflare`). The previous snapshot (windows, plan and credits) stays, marked stale, and a live or stored fetch publishes it as `backing_off` with `retry_at` until the wait expires.

If Codex rejects the token, the fetcher re-reads `auth.json` once in case the
CLI rotated it meanwhile. Error text is redacted of the access token, and the
HTTP client drops credential headers on cross-origin redirects.

The role-default spawn pool also reads this snapshot: when it picks the next
default for a role, it skips an entry whose provider's active login is known
rejected — the active profile reads `auth_missing` or `token_expired` — and
picks the next healthy entry in rotation order, naming the skip in the spawn
response and room notice (`skipped codex/native/gpt-6-sol: login rejected`).
It also skips an entry whose provider is at a usage cap now: the active
profile reads a window at 100% whose reset has not come (`skipped
codex/native/gpt-6-sol: usage limited`), or the store still holds the provider
limit the tool's last turn on the launcher's machine met. The two signals are
independent: the snapshot signal skips only on an `ok` reading — an errored
snapshot alone does not establish a cap, because a profile that failed its
last fetch keeps its previous windows under an errored status and that
retained cap is not the account's confirmed state — while the store's
provider limit, recorded from the turn's own process evidence, can still skip
whatever the snapshot says. A transient HTTP 429 without an exhausted window
is not a cap either. The pool also skips an entry whose provider's latest
fresh reading (at most 15 minutes old) puts any session or weekly window at or
above the project's prelimit threshold — the `usage_skip_threshold` project
setting, default 90 (1–100) — naming the windows and when they reset in the
skip (`skipped codex/native/gpt-6-sol: usage prelimit (session 92% resets
2026-12-06T00:26:00Z)`); the same `ok`-reading rule applies, a window whose
reset has already passed does not count, and a reading older than 15 minutes
is not a skip. An explicit harness/model choice is never affected. When every
entry is rejected, limited or prelimited the pool falls back to
the first one and says so; an explicit harness/model choice is never affected
(see [reference.md](reference.md)).

Claude Code windows: `session` (5 h), `weekly`, `weekly_opus`, `weekly_sonnet`,
one `weekly_scoped:<model>` window for each per-model weekly limit the
account reports (parsed entry by entry, so a malformed sibling or an
unexpected field type never hides a valid model row), and, for accounts whose
only limit is a monthly spend cap (no quota windows and an extra-usage
monthly cap above zero), a `monthly_spend` display window with a calendar-month
pace and a reset at midnight UTC on the 1st. The limit guard and the account
switcher read only the session and weekly windows and keep ignoring
`monthly_spend`; remaining-quota alerts treat it like any other window. The
cap keeps its credit row (used / limit) beside the window. Pace is computed for the
session and weekly windows. When extra usage is enabled the monthly cap shows
as credits (`Extra usage monthly cap`, used / limit). When extra usage is
enabled with no monthly cap, the spend shows as a `This month` credit row
(amount, zero included, no limit) and no `monthly_spend` window, since there
is no denominator for a percentage. The plan is the subscription type, or the
rate-limit tier.
The account e-mail is shown only in the plan label's tooltip, alongside the
full plan name, never as visible text. An account with no plan has no e-mail
tooltip. The server's masked e-mail is used as received.
Codex windows: `session`, `weekly` and `monthly` by their reported duration,
plus `codex_spark` and `codex_spark_weekly` from the additional Spark limits,
the credit balance when the account has one, and a plan name derived from
`plan_type` or the id token, humanized as reported (`pro` shows as "Pro", `prolite` as "Pro Lite"; no usage multiplier is inferred from
the plan name). A GitHub Copilot account billed per token reports a
premium snapshot that always shows a full remaining share and zero used
credits while its `overage_count` is positive; aimebu then drops the
zero-percent premium window and the premium credits row, which would
contradict the reported overage, and keeps the chat window and the plan.
GitHub Copilot, Mistral, and Ollama Cloud use a
single `local` profile. Their credentials are stored under the v2 config root
in `usages/config.json` with mode 0600. This uses the v1 JSON shape, including
`providers.<name>.token`, `cookie`, `api_key`, `auth_mode`, and
`enterprise_host`, so a v1 credential directory can be carried over without
rewriting the config. Cached snapshots and HTTP responses include configured
flags, not secret values.

Owner-only `GET /api/usages` only reads the cache. Background polling refreshes enabled
providers every configured interval. A credential, host, auth-mode, or enabled
change refreshes only the affected provider on the next five-second poller
tick; display-only settings edits keep all snapshots. Disabled providers show
`disabled`, including after their credentials are cleared, rather than waiting
for a refresh. A transient local Claude/Codex failure keeps the previous
successful snapshot marked `backing_off` with its next try time, while a
configured extra provider keeps `stale_cache`; rejected credentials report
`auth_missing` instead. Provider fetches use bounded HTTP requests and strip
credential headers from cross-origin redirects. Settings mutations require an
owner session and CSRF token. If `usages/config.json` is malformed, polling
continues with the last known provider enablement. A truncated or otherwise
invalid JSON file can be repaired from Settings. If the JSON is valid but a
field has the wrong type, settings saves are refused so saved credentials are
not lost; a literal `null` is also refused. Fix the field in the file first.

## Opt-in usage alerts

Settings → Server → Accounts offers three opt-in alert toggles.
Each is off by default, posts its own change to
`POST /api/usages/settings`, and is stored in `usages/config.json`
(`alert_pace_enabled`, `alert_reset_notice_enabled`, `alert_expiry_enabled`).
The alerts are server-wide settings: once enabled they apply to the whole
server, and turning a toggle off closes what it had opened.

- **Predictive pace alerts**: when a fresh Codex or Claude Code session or
  weekly window is projected to run out before it resets (the same projection
  that draws "Runs out in …", from `pace.eta_seconds`), the Inbox gets one
  notice per risk episode, with the window, the remaining share and the reset
  time. The episode closes when the window is again projected to last until
  its reset (or the toggle goes off). An episode raises only once the
  window has been continuously at risk for ten minutes (a safe reading
  restarts that clock), the first episode of a reset cycle included, so a
  data-poor first reading or a jittery projection cannot raise or flip the
  alert. A new reset cycle closes it and restarts that clock.
  The alert card shows that window's usage bar in the provider's colour on a
  visible track. An old reading uses the same muted bar as the Usages panel.
- **Reset notices**: one notice per provider, profile and window when a
  new reset cycle is observed (never for the very first observation). A
  fresh allowance is good news, not a task, so it never enters the Inbox:
  the browser shows it once as a toast, plus a desktop notification (no
  sound) while the tab is hidden and notifications are allowed. The notice
  stays readable for an hour, so a page that reconnects meanwhile still
  shows it; a page loaded later does not repeat it. A reset notice an
  earlier version left open in the Inbox leaves it at once and is dropped on
  the next usage refresh.
- **Credential expiry alerts**: from the same expiry data that drives the
  Usages token-expiry badge, a notice when a Claude or Codex credential is
  within its expiry alert window (15 minutes) or has expired — one per
  account and expiry time, wording itself "expired" once the expiry passes.
  Like the badge, it applies only to the token-copy model, whose logins the
  server refreshes; a linked login the CLI renews itself raises nothing.
  A renewed credential closes the notice, and a later decay raises a fresh
  one; the notice carries no reset time, so it stays open until then.

All three share the remaining-quota alerts' storage and lifecycle otherwise:
private `usages/alerts.json` (0600, hashed accounts), the owner-and-admin
visibility, and the corrupt-state recovery; the pace and expiry alerts are
Inbox items with the same dismissal. An active limit
guard hides the threshold and pace notices of its tool, but never the reset
notice or the expiry alert.

## Rejected-login alerts

A usage poll answered with HTTP 401 or 403 (`auth_missing`, or the rejected
`scope_missing`) means the account stopped working, so the server raises the
owner's bell event (`usage_login_rejected`) and, for the **active** profile,
opens one Inbox alert: "`<tool>` `<profile>` login rejected: log in again",
with the per-tool way back in (`codex login` for Codex, `claude /login` for
Claude Code; a Claude login whose Keychain read was refused is told to allow
access to the `Claude Code-credentials` item and restart the server instead,
because its login is not lost; the other providers repeat their own rejection
message, which
names the fix in Settings → Server → Accounts). A rejected poll is first
retried once with the login the credentials file holds at retry time — but
only inside the revocation window, when the retry is worth a second request:
the credential file changed under the poll (a token refresh committed its
rotation while the rejected request was still running), or a refresh of the
same tool is in flight or finished within the last minute (the window before
the file shows it). Inside that window the retry usually reads the new login
and the rejection — and the alert that would name the old token — never
surfaces; when the retry is rejected too, the alert fires and names the token
the retry sent, the current one. Each poll retries at most once, and only
once. An inactive stored
profile gets the bell event only, no Inbox item; if it becomes active while
still rejected, the item opens then. The episode raises once: further
rejected polls add nothing, also after a server restart while the episode is
still going (the episode state lives in `usages/alerts.json` beside the other
alert state), and it resolves itself when the profile reads `ok` again; a
later rejection is a new episode with a new event and item. The alert and the
event say when the poller **first** saw the rejection — not the time of the
last poll, which can be much later — and name the rejected credential by the
last six hex characters of its hash, never the credential itself and never a
prefix of it, so two logins of one provider can be told apart. The episode
state keeps that first-seen time and hash tail for the episode; an older
`alerts.json` without them still loads. The alert can be
dismissed like the other usage alerts and stays dismissed for the rest of the
episode. A profile that disappears (removed, or its provider disabled or
unavailable) closes the alert and ends the episode, so a reappearing account
raises again. An active limit guard does not hide this alert: a rejected
login is not quota pressure. This alert is not behind a toggle.

The Usages view also draws usage and cost figures with fixed-width digits
(`font-variant-numeric: tabular-nums`), has a privacy toggle in its header
actions that masks account emails and profile names (kept in this browser, like
the group-by choice), and draws at a compact density.

## Auto-refresh tokens (Account maintenance)

Settings → Server → Accounts → Account maintenance has an **Auto-refresh tokens** toggle
(`token_auto_refresh` in `usages/config.json`, `POST /api/usages/settings`). It is
the normal way to move an install to the token-copy model of
[switcher.md](switcher.md): on, aimebu becomes the only thing that refreshes the
Claude and Codex logins, and the server must stay running whenever you use
Claude or Codex, also outside aimebu (stopped for more than about an hour around a
token's expiry, sessions get auth errors until it runs again). Turn it off before
stopping aimebu for long or uninstalling it. The toggle is unavailable (off stays
possible) while `harness-docker-ctrl` is not on `PATH`, because the refresh runs
the real CLI in a throwaway container.

The harness container image is built by `harness-docker-ctrl build-image` the
first time a refresh or a warmup run needs it (for example after the image was
pruned). The build has its own 20-minute budget, separate from the 4-minute
limit of one CLI run. A server shutdown stops a build in progress: no token
has been spent at that point, so the refresh or warmup ends as one that never
started, with no alert and no backoff for the account. A CLI run that has
already started is not interrupted by a shutdown. The run limit starts
counting only once the image exists. A failure is reported once:
an account failure that already went out as its own alert (refresh-failed) does
not raise a second, pass-level report. A Claude turn of an agent that ended on
a rejected login (the provider revoked the access token at a rotation, or it
expired with nothing newer on disk) raises a `credential_alert`
(`login_revoked`) for the owner as well, once per agent and hour, beside the
recovery card the agent's room gets; the supervisor re-delivers such a turn
once when a newer token reached the live file within 30 s (see
[supervisor.md](supervisor.md) and [switcher.md](switcher.md)).

- **On** converts each tool on the server, in the background: the same as
  `aimebu switcher migrate-copies --tool <tool>`, whose safety refusals (a live token
  with under 15 minutes left, a running codex) become a per-tool
  `waiting: <reason>` that is retried about once a minute. **Off** returns each tool
  to the link model: the full credential goes back into the live file with every
  unrelated key kept (MCP logins included) and the profile is re-linked.
  For running Codex sessions, the per-tool reason gives only their count and says
  retries are automatic; process details stay in the server log. The manual
  `migrate-copies` refusal still includes those details. Before the automatic
Codex migration scans for running processes, the server asks the host
supervisor to retire idle Codex app-server processes. If their end cannot be
confirmed, migration waits and retries.
  Codex warm mode works with a ChatGPT subscription once token auto-refresh is
  on (Settings → Server → Accounts), or with an API key; otherwise the agent runs cold.
  Token-copy migration makes the subscription login eligible by writing a
  token-only target with no refresh token. A full Codex login runs cold even
  when the owner enables warm mode.
- The POST answers at once with every tool `pending`; the worker then answers per
  tool, and the UI re-reads until nothing is pending. `token_auto_refresh_state`
  in the settings maps `claude` and `codex` to `{status, reason?}`:
  `off`, `migrated`, `pending`, `waiting` (with `reason`), or `n/a` (no active
  profile, nothing to convert). Before the first pass the state is seeded from the
  migration marker, so a migrated tool never shows `off` next to a checked toggle.
  `token_auto_refresh_available` says whether the executor can run.
- One worker applies the setting (at start, on every change, every 5 seconds), so a
  tick and a toggle never run at once, and a slow account lock or codex scan cannot
  delay usage polling. `token_auto_refresh_managed` records that the setting owns
  what it migrated: a manual `migrate-copies` done while the setting was never on is
  left alone, and the flag clears once an off has returned every tool.
- `claude_auto_refresh` is the key the setting had in v1. It is read when the new
  key is absent (a legacy ON carries over and owns cleanup), accepted on the POST
  (the new key wins), reported read-only in the settings, and written beside the
  new key on every save for one release so a downgrade keeps the toggle.
- While a full login waits in a tool's live file (a `/login`, or an interrupted
  turn-off), the refresher does not spend the active profile's stored token.
- On macOS, while the live Claude credentials file is missing (where a
  Keychain-native login leaves it), the refresher skips only the Claude
  profiles that may share the Keychain login's account family: rotating a
  refresh token revokes the whole family, so spending a stored token of the
  same account could revoke the native login Claude Code refreshes itself.
  The Keychain login's account comes from the account-state file (a plain
  file, no extra Keychain read and no prompt), and a stored profile whose
  recorded e-mail names that account is skipped. When the account cannot be
  told, only the profile marked as the native one — the active profile, whose
  live login is the Keychain's, shown as `Login: macOS Keychain` — is
  skipped, and the others keep being refreshed. Off macOS nothing changes.

## Scheduled idle-account warmup (Account maintenance)

Settings → Server → Accounts → Account maintenance also offers **Warm idle Claude and Codex
accounts** (`warmup_mode` and `warmup_schedule` in `usages/config.json`). Warmup
runs only while Auto-refresh tokens is on and at least one tool has completed its
token-copy migration. `off` is the default. `force` warms every eligible
profile on a poller scan; `scheduled` warms on a matching local-server-time
minute; `smart` starts at most one account per scan and spaces starts by five
hours divided by the count of eligible accounts. The selected mode is preserved
if the executor or migration becomes unavailable, but does no work then.

An eligible account is an inactive stored Claude or Codex profile with complete
credentials and a persisted `ok` usage snapshot whose session window is absent
or has no future reset. A current weekly window at 100% excludes it. Active
profiles, profiles pinned to an external credential target, linked credential
files (including a link to another tool's live file), and profiles sharing a
refresh token with any of those are excluded. Idle profiles sharing a token
count as one account and make at most one request. A profile just switched away
keeps the two-minute grace, and Codex stays quiet for ten minutes after token
copy migration. The executor makes one short CLI
request without expiring or blanking the copied access token. Each account is
attempted at most once per hour, including failures; the last attempt lives in
`switcher/warmup-last.json` (0600, no credentials). A scheduled matching minute
fires once even when multiple cron lines match. If a busy poll misses the
minute, the next scan catches it up within five minutes. Invalid warmup fields
in an existing config are reset to `off` and an empty schedule on load; the
repaired values are persisted on the next save so other modes remain usable.

The schedule is one five-field cron entry per line: minute (0–59), hour (0–23),
day (1–31), month (1–12), weekday (0–7, Sunday is 0 or 7). A field accepts
`*` or one integer; lists, ranges, and steps are rejected. When both day
fields are restricted, either matching day fires. The schedule editor shows
only for Scheduled mode and saving validates every line.

A CLI can still rotate its OAuth grant on use. Warmup runs under the same
per-account maintenance lock and spend-once journal as token refresh; a rotated
credential is rescued and copied back to every matching stored profile under
the switcher lock, then fanned out to token-only targets. A token refresh
commits and fans out each rotation as soon as the CLI writes it to its
throwaway copy, without waiting for the CLI to exit; every commit is the same
persist-first commit the post-exit path makes, so the store is always committed
before any target is written and a crash recovers to the rotated pair — for
every holder of the account, whichever rotation of the run it still carries
(the journal keeps naming the token the run spent until every holder has
moved). A started request
with an unknown failed outcome is held from being tried again with that grant.
An unsent request raises a refresh-failed alert without changing the account's
terminal state. A started CLI keeps the one-hour attempt interval; a CLI that
never started records no attempt.

## Automatic account switching (Settings)

Settings → Server → Accounts → **Automatic account switching** is the owner's control panel for
the quota switcher (the rules and the runner are described in
[quota-switcher.md](quota-switcher.md)). It appears for an owner whenever the server
serves the switcher, even when the account switcher is disabled, and is hidden if
the server does not serve it. While the account switcher is off, a note says so:
the limits and order remain editable and saved limits still hold new turns, but no
account is switched until automatic switching is turned on. Per tool (Claude,
Codex) it shows and edits:

- **Switch automatically**, saved with the rest of the configuration. There is
  no dry run: an enabled tool switches for real.
- **Profile order**: one row per profile with its session and weekly limits (whole
  percentages, 0 to 100: 0 means unrestricted, 100 means new turns are held at 100%
  used), Up, Down and Remove buttons, and an Add select of profiles
  that are not yet listed or protected. The first usable profile in the order wins.
- **Protect <name>** toggles: a protected profile is never switched to or away from
  while active and is taken out of the orders when protected.
- **Use a different order after a reset**: the watched profile, the drop in points
  that counts as a reset, and the order that applies afterwards. Once a reset is
  seen the section says when, and **Re-arm** clears it by hand (it never re-arms
  itself).
- **Advanced**: warm-up seconds (0 to 600) and the minimum minutes between switches
  (0 to 120). The minimum time also delays a switch away from an exhausted account
  that comes right after a switch.
- Status: the last decision, the current hold, when the server last evaluated, and
  the **Recent decisions** list (the last 50, each with the per-profile status and
  usage it was based on). When the circuit breaker has paused a tool, a banner with
  **Re-enable switching** appears; check the order and limits before re-enabling.

Defaults come pre-filled from the store's profile names and are labelled as such
(`saved: false`): the server never acts on them until the owner presses **Save**
once (also while the account switcher or the tool's automatic switching is off;
the saved limits still hold new turns and enabling is separate), and Save is open
for them even unchanged. Edits are a local draft: **Save**
sends the whole configuration (`PUT /api/quota-switcher/{tool}`; it waits for a
running switch, so the note reads "Saving… (waits for a running switch)" and Save is
disabled until the answer) and **Discard changes** drops the draft; a live push never overwrites a draft being edited. All
reasons and names the server sends are shown as plain text. The calls are
`GET /api/quota-switcher`, `PUT /api/quota-switcher/{tool}`, and
`POST /api/quota-switcher/{tool}/rearm` and `/reenable`, all owner-only with the CSRF
token.

Live updates: whenever a snapshot is written (a poll, a forced refresh, a
credential or enablement change, an account switch), the server sends the
owner's and global admins' open event sockets a transient
`{"type":"usages_updated","alert_revision":N}` frame. It carries no usage
snapshot and no `seq`, and is never logged or replayed. The revision advances
when a synthetic Inbox usage alert changes or is dismissed, or a limit guard
hold changes. Every global admin receives this
hint, including a hold release caused by a stale or failed reading that sends
no system event. The browser reads Inbox when the revision advances, on a
reconnect's `ready` frame, and on the first usage hint after each connection;
the owner also refreshes the Health hold badge. Stored Inbox items follow their
own event stream updates;
the owner also re-reads `GET /api/usages`, so an
open Settings → Server → Accounts panel updates without a reload. While a field in the
panel has focus the reload is held so typing is not lost, and it runs once focus
leaves; a push that arrives during a reload triggers one more reload afterwards.
The top-bar Usages icon opens the same data (every configured provider and
profile, active profile first) in the right-hand column of the chat, where the
room-members column normally sits, as in v1. The icon, the ✕ in the panel header
or Escape closes it and the members column comes back; clicking elsewhere leaves
it open. It re-reads when opened or refreshed. The panel header holds v1's
toolbar (✕ close, ↻ refresh, group by) with the title on the right; the group-by button puts
each provider's active profile first, then a divider and the other profiles, and is remembered
in this browser. Each profile shows v1's token-expiry icon (healthy, expiring, expired; from
`GET /api/credentials/targets`, owner only) and, when the account switcher is on, a SWITCH pill on
the inactive ones that confirms and calls `POST /api/switcher/{tool}/use`; on an account the server
marks `needs_login` the pill asks Install anyway instead, with the same confirm Settings shows.

The panel and Settings → Server → Accounts draw the same view (v1's tiles: a tile per provider, its accounts one under the other, each limit a
bar with the expected-pace tick, a hairline of the last 48 hours, the numbers, the pace words and the daily target, the credits under the account),
from a store of the panel's own. In Settings the owner also gets a gear on each tile (Enable, order, Add profile, Import, the credential setup forms),
rename and delete on an account, and Install anyway for an account the server marks `needs_login`: a parked `reauth_required` or `needs_relogin_soon` alert, or an expired access token whose refresh path is blocked (`refresher_conflict`), even with a `refresh_failed` alert. The store requires full credentials, so a token-only stored profile is not a supported state; an expired access token with a usable refresh token keeps the ordinary switch (the switch refreshes it first), and a transient `refresh_failed` without a blocked refresh path or an expiring/expired warning keeps it too. The panel is view-only as v1's was: none of those management controls, only
Switch on an inactive profile — which itself offers Install anyway on a `needs_login` account, with no separate icon — the header's refresh and group-by buttons, and a failed action's message above the view. A switcher that cannot be read
counts as none and the figures still show. With every provider off the panel offers an Open Settings → Usages button. A push is held while a field has focus, so a setup form being typed is not redrawn.

The top-bar usages column (the owner and global admins; Refresh and Switch are the owner's) follows the same push while it is
open, and its Refresh button calls the same forced refresh as Settings → Server → Accounts
(`POST /api/usages/refresh`), then re-reads the overview. Inside the cooldown it
keeps what it shows and says how long to wait; the cooldown is shared with
Settings.

Forced refresh cooldown: `POST /api/usages/refresh` ("Refresh now") may run
once per 15 seconds, counted across all providers. A second call inside the
window answers `429` with a `Retry-After` header and
`{"error":"cooldown","retry_after_sec":N}` and starts no fetch. An unknown
provider is rejected with `400` before the cooldown is consulted. Naming
Codex or Claude Code refreshes only that provider; the whole refresh still
refreshes every enabled provider. An owner-forced refresh bypasses the named
local provider's current back-off once (live and stored profiles); if it
answers 429 again the wait continues and doubles, and automatic background
polling never bypasses it.

`aimebu usages [provider] [--json|--plain]` prints the table the server last
cached (provider, profile, status, plan, windows with pace, credits); with
`--json` it prints the same shape as `GET /api/usages`. It reads
`usages/cache.json`, the saved `usages/config.json` (enablement, order) and the
switcher profiles straight from `AIMEBU_CONFIG_DIR`, the way `aimebu sessions`
reads SQLite, rather than calling the API (which needs a login session and CSRF
token). It makes no network requests and writes nothing: the switcher is
opened read-only, so even the account-email note that the server records beside
a Claude profile is not saved. The only credential files it reads are the
switcher profiles' own (the live login for the active profile), to report
whether a login exists, when it expires and which account it is; tokens are
never printed. It works with the server stopped; it only shows what the server
cached, and
says so on stderr when no snapshot exists or the cache is older than twice the
refresh interval. Cached values are shown as written (`stale` as the server
marked it). `GET /api/usages` stays the source of live data.

In Settings → Server → Accounts and in the header popover, a profile whose data is older
than twice the refresh interval (never less than five minutes) is shown as
stale: its bars and figures are grey, it claims no pace, its reset is the time
it was due or "Reset passed" instead of a ticking countdown, and a line says
how old the data is ("Stale, last update 2d ago") with a Refresh button for the
owner. Fresh profiles beside it are unchanged. A provider's "Updated ... ago" is
the age of its oldest profile, so it never claims to be fresher than a card
below it.

Each window also carries a short history, drawn as a sparkline under its bar
in Settings → Server → Accounts and in the header popover. The server keeps a bounded
ring per provider, profile and window in `usages/history.json` (mode 0600, not
in SQLite): one sample of the used percentage at most every 15 minutes, only
from a fresh successful snapshot (a stale or failed read leaves a gap, not a
flat line), the last 48 hours and at most 193 samples per series. A gap that a
rejected login left is marked as such: the snapshot's windows carry
`rejected_at` (the first rejection of the profile's current or last episode,
while it is inside the 48-hour span) and the chart draws a small dashed tick on
that series' line at that time, named by its tooltip and the line's label — an
ordinary gap, like the server being down, carries nothing. It survives a
restart and a removed profile takes its series with it. A series is keyed by the
switcher profile name: the live account is recorded under the name of the
profile whose credentials are live (never `local`), so an account switch, from
the web, the CLI or automatic, keeps every profile's series and a switch A to B
to A stays one continuous series per name. `local` is only the series of a host
with no switcher profiles for that provider, and only there does a credential
swap start the live account's series over, since the old samples belong to
another login. Older versions recorded the live account under `local` and
deleted it at each switch; on load, a one-time idempotent migration folds any
remaining `local` series of a switcher-managed provider into the profile that is
live now (those samples were taken since the last switch, because each switch
deleted the earlier ones, so no journal is needed), merged in time order. A
profile whose stored login has expired cannot be polled while it is inactive and
so records nothing until it is live again; its series is no longer lost when it
becomes live. The samples are added to `GET /api/usages` as
`windows[].history` (`{t: unix seconds, p: percent used}`) and are not part of
`cache.json`; the line plots used or left to match the percent display.

The sparkline is labelled: "48 h ago" under its left end, "now" under the right end and, between
them, what the line plots ("% used" or "% left", last 48 h). The pace line ("N% in reserve", "N% in
deficit", "Lasts until reset", "Runs out in …") explains itself in a tooltip on hover and for keyboard
focus: pace compares what has been used with an even spend across the window; in reserve means behind
that pace, so the limit should last until it resets, and in deficit means ahead of it, so at this rate
the limit runs out first. The tooltip also gives the share an even spend would have used by now.
A monthly window (a 28–31-day span, including a 30-day sentinel) also shows a daily target:
the remaining share of the allowance divided by the local calendar days left before the reset,
counting today; a reset exactly at local midnight starts the next allowance without adding a day.
The target follows the pace visibility (it shows with the pace line and not on a stale profile),
shows nothing for unknown usage or a missing or expired reset, and is a budget for the remaining
period, not a measurement of today's usage or an alert threshold.

- [GitHub Copilot setup and quota shapes](github-copilot.md)
- [Mistral Vibe quota and spend](mistral.md)
- [Ollama Cloud cookie and API-key modes](ollama-cloud.md)

## Insights

Settings → Server → Usage has two tabs: **Usage** (the instance-wide totals
described above) and **Insights**; the tab list moves the selection with the
arrow keys (Left and Right walk the tabs round, Home and End jump to the ends,
and focus follows the selection), like the app's other tab lists. (The Accounts
section, formerly "Accounts &
usage", keeps its `usages` route and no longer holds this tab; an old
`#settings/server/usages/insights` link lands on Usage.) Insights reads
`GET /api/usages/insights?range=<7d|30d|90d>&tz=<IANA zone>` — one JSON for every
section — and redraws on a range change (the default is 30 days). Until the
saved profile zone is sent as `tz` (the browser's zone only when none is saved);
every day, hour and quota-window time the tab prints goes through the app's own
formatter (`web/js/time.js`). A date-only day label is the calendar day in every
zone.

The tab shows:

- KPI tiles: value at list prices with its coverage (when `partial`, the missing
  responses and models are named from the `responses_without_cost` and
  `models_without_price` gaps), turns/responses with the accounts that have a
  weekly quota reading (`unknown` when accounts are hidden) and the projects
  with usage in the range, agents at once (the median over busy ten-minute
  slots plus the peak, split into leaders and non-leaders; an open turn, one
  whose `ended_at` is still NULL, is counted only up to its last usage record,
  or only to the end of the slot it started in when it never reported one, so a
  turn that never closed cannot inflate the figures), automatic account
  switches with limit stops and a note that manual switches are not recorded,
  the peak weekly quota per tool and account, and worker/reviewer session
  counts.
- Daily cost by model as stacked bars, with a table of turns/responses, input,
  cache writes, cache reads, output, value and cache-read share. A token count
  the server did not report is `unknown`, never `0`. Money figures group their
  thousands (`$4,638.66`).
- Cost per hour (0–23) as bars, with 19:00–07:00 shaded — the hours are a
  24-hour clock in the zone the answer names, and the chart names that zone in
  its title and axis — and the weekend /
  weekday-evening / weekday-working cost, responses and share of the cost.
- Phone layout: the range buttons and the table toggles are 44px touch
  targets, the key figures are two short cards per row, and a chart too
  narrow to spare words for its y-axis title drops the title (the tick
  figures keep the unit); on a wide screen the title is back.
- One heading per section: the section's heading is the only place its name
  prints — a chart inside it keeps the name in its accessible label, a
  table inside a details keeps the toggle's summary, and a harness table's
  caption is the heading itself.
- A "Data since" hint beside the range buttons names the earliest usage
  record the projects hold (`first_record`, whatever range is asked), in the
  profile's zone; it stays hidden while there is none.
- The charts draw with categorical colours only (no series reads as disabled
  text), and a session role whose whole total is a sliver of the biggest
  role's folds into one `Other` series; the tables keep every role. Under
  the high-contrast themes the chart grid sits a step below the series'
  brightness and the main series carries a dashed outline as its pattern.
- Switches and limit stops per day as stacked bars over the whole range the
  API names, earliest to latest, with a day without an event left empty (a
  hole, never `0`), the peak day named in the title, plus cost per account
  when the API reports it.
- Cost by project, top rooms (columns Room, active metric, Turns, Responses;
  long room names wrap and no project column is shown), the cost share by role,
  sessions by role and harness as stacked bars, and the role-and-harness
  sessions/agents/cost table (no Workers column).
- The quota peak by day as bars with a dashed 100% line, one series per account
  over the whole range (a day without a reading is a hole, not 0), the weekly
  peaks and the number of windows at or above 90%. Five-hour windows sit
  on the Unix epoch (every five hours counted from 1970-01-01 UTC), and a weekly
  peak's time is the sample it came from, not the end of the range. The quota
  tables' times carry a date and a 24-hour clock in the profile zone (the
  shared absolute formatter): a window can start on one calendar day and end
  on the next. The whole quota
  section is hidden unless the API says `quota.available`, so a worker never
  sees another account's limits. The chart's day keys are bucketed in the same
  zone the tab's other day keys use, the axis covers every day of the chosen
  range, and the chart never truncates silently: if a range ever exceeds the
  chart's caps, its title says `last N of M days` (the latest days are the ones
  kept).
- Per-harness tables for Codex and for pi/opencode. Codex shows sessions,
  responses, input, cached, output and value, with `no price` for an unpriced
  model and no accounts column; pi/opencode drops the provider column and labels
  its token total `Tokens (incl. cached)`. A `null` token or count is `unknown`.
- A "What the data can't answer" box built from the API's `gaps` list (each gap
  is a label with an optional count; the note explains that a number in
  brackets is how many rows in the range the gap counts).

Tables right-align numeric columns; large token/count cells show compact
values (`1.2M`) with the full value in the title tooltip, and a positive share
under 0.1% reads `<0.1%` (zero stays `0.0%`). On a narrow screen a table row
keeps its identity column and primary metric on one line, with the remaining
labelled cells below, and the table does not scroll sideways.

The metric switch above the charts (Cost, Tokens, Turns, Agent time) redraws
every chart, tile and table from the answer already on the page; it never
refetches. Tokens are the default. Tokens are input plus output; cached reads
and writes are shown as their own split. Agent time is the summed turn
duration, and a turn without a recorded end adds nothing. Every chart title and
axis names the active metric, and a segment the server did not report for the
active metric draws as 0 in a stacked bar while its table cell reads `unknown`.
The choice is remembered per person in the browser, not in a profile or on the
server.

Each chart is drawn by the shared `web/js/chart.js` (with its per-segment
tooltip and aria label) and each has a table alternative in a `<details>`. The
table carries the totals and splits behind its chart; the daily chart's
per-day, per-model values and the hourly chart's 24 values are read from the
chart's labelled marks, not from the table. The tab itself is a lazily
fetched chunk (`web/js/pages/usages/insights-page.js`), like the other heavy
pages; the entry keeps only the tab list. The tab is busy from its first paint,
before the first answer, and draws a loading state from that moment; the range
selector stays usable while a read is in flight, and switching the range aborts
the previous request through its `AbortSignal` (so the server stops the query
through the request context) and keeps only the last answer. Empty and error
states replace the view, and the styles use the theme tokens, so the
high-contrast themes keep the text and table rules readable.

The JSON the tab expects (a field the server omits or sends as `null` stays
`unknown` in the tables; a missing chart segment is drawn as 0; lists are `[]`
and never `null`):

```
{
  "range": "30d", "tz": "Europe/Prague", "since": "…", "until": "…",
  "first_record": "…",
  "kpi": {
    "cost": 0, "cost_coverage": "known|estimated|partial|unknown",
    "turns": 0, "responses": 0,
    "agents_at_once": {"typical": 0, "peak": 0, "slot_minutes": 10,
      "slots": 0, "active_slots": 0,
      "leaders": {"typical": 0, "peak": 0}, "workers": {"typical": 0, "peak": 0}},
    "switches": {"automatic": 0, "manual": null, "limit_stops": 0},
    "peak_weekly_quota": [{"tool": "…", "account": "…", "percent": 0,
      "observed": "…"}],
    "sessions": {"worker": 0, "reviewer": 0}, "partial": false,
    "accounts_seen": 0, "projects": 0
  },
  "daily_by_model": [{"day": "2026-12-01", "model": "…", "responses": 0,
    "tokens_in": 0, "tokens_out": 0, "tokens_cache_read": 0,
    "tokens_cache_write": null, "cost": 0}],
  "by_model": [{"model": "…", "turns": 0, "responses": 0, "tokens_in": 0,
    "tokens_out": 0, "tokens_cache_read": 0, "tokens_cache_write": null,
    "cost": 0, "cost_estimated": false, "cache_read_share": 0}],
  "time_of_day": {
    "hours": [{"hour": 0, "cost": 0, "responses": 0}],
    "weekends": {"cost": 0, "responses": 0, "share": 0},
    "weekday_evenings_nights": {"cost": 0, "responses": 0, "share": 0},
    "weekday_working": {"cost": 0, "responses": 0, "share": 0}
  },
  "switches_by_day": [{"day": "2026-12-01", "automatic": 0, "manual": null,
    "limit_stops": 0}],
  "cost_by_account": [],
  "by_work": {
    "by_project": [{"id": "…", "label": "…", "turns": 0, "responses": 0,
      "cost": 0}],
    "top_rooms": [{"id": "…", "label": "…", "project_id": "…", "turns": 0,
      "responses": 0, "cost": 0}],
    "by_role": [{"role": "worker", "responses": 0, "sessions": 0,
      "cost": 0, "share": 0}],
    "sessions_by_role_harness": [{"role": "…", "harness": "…",
      "sessions": 0}],
    "table": [{"role": "…", "harness": "…", "sessions": 0, "agents": 0,
      "workers": null, "cost": 0}]
  },
  "quota": {
    "available": false, "samples": 0,
    "windows": [{"tool": "…", "account": "…", "start": "…", "end": "…",
      "session_peak": null, "weekly_peak": null,
      "over_ninety_percent": false}],
    "weekly_peak": [{"tool": "…", "account": "…", "percent": 0,
      "observed": "…"}],
    "windows_at_or_above_90_percent": 0
  },
  "by_harness": {
    "codex": [{"model": "…", "sessions": 0, "responses": 0, "tokens_in": 0,
      "tokens_cache_read": 0, "tokens_out": 0, "cost": 0,
      "accounts": null}],
    "pi_opencode": [{"harness": "pi", "model": "…", "provider": "…",
      "sessions": 0, "responses": 0, "tokens": null,
      "share_turns_without_tokens": 0}]
  },
  "gaps": [{"key": "turns_without_tokens", "label": "…", "count": 0}]
}
```
