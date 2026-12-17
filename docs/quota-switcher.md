# Automatic account switching (quota switcher)

For each of Claude and Codex the owner defines an **ordered list of profiles**.
On every usage snapshot the server picks the first profile in the list that is
*usable* and, if it is not the active one and no safety rule says wait, switches
to it with the same `Switcher.Switch` the web UI and the CLI use. If nothing is
usable it stays where it is. It replaces an out-of-tree watchdog script; the
design and its reasoning are in
[design/quota-switcher.md](design/quota-switcher.md).

It needs the account switcher enabled and the usage reader running
(`AIMEBU_USAGES` not `0`). It is **off by default**; enabling it starts in
when the owner turns it on, it switches for real. There is **no dry run**: it was
removed (an enabled tool held at its limit with a usable backup, stalled only
because dry run was on, was too easy to miss).

**Upgrade from a version with dry run.** A stored configuration that still has
`dry_run` is rewritten without it when the server starts. If it was `enabled`
with `dry_run: true`, that tool now **switches for real**: the server logs one
line per such tool ("automatic switch: dry run removed, now switching for
real") and raises one `quota_dry_run_removed` owner event (payload `tool`), once:
the rewritten configuration carries no `dry_run`, so a restart is silent. The
`quota_switch_dry_run` event type is no longer raised; old events still render.
Decisions already in the journal may carry `dry_run: true`; it is ignored apart
from their wording.

## What "usable" means

A profile is usable when all of these hold:

- its usage snapshot is `ok` and not stale, and has been continuously ok for the
  warm-up (60 s by default). Time is the usage reader's own: re-reading one old
  snapshot does not warm a profile up, and a reading older than three refresh
  intervals (at least ten minutes) is stale, so a stalled usage poller makes the tool
  hold instead of acting on old percentages. One failed poll (the usage endpoint
  answering an error or timing out, so the poller keeps the previous numbers marked
  stale) is bridged with the profile's last ok reading while that is no older than the
  maximum age (at most five minutes): the hiccup neither holds the tool nor restarts the
  warm-up. A login that is really unusable (credentials missing, token expired) is
  never bridged;
- its session usage is below its session limit (a profile that reports no session
  window is not limited by it), and its weekly usage is below its weekly limit (a
  profile with no weekly figure is usable when its weekly limit is 0). A limit of 0
  leaves that window unbounded, including when its reading is missing. Limits are
  percent used and the comparison is strict: a profile at exactly its limit is exhausted;
- it has stored credentials and the token refresher has not parked it
  (`reauth_required`, `needs_relogin_soon`);
- it is not **limited**: no agent of the tool on the host machine has a
  provider limit in force (its harness ended a turn with the provider's
  usage-limit error, a 429 `usage_limit_reached`) that was met on this login.
  Each turn on the host records the profile that was live when it started, and
  its limit counts only against that profile: a turn still running on the old
  login after a switch can end on the old login's limit, and that never marks
  the new one limited. Limits recorded before logins were (and those of a host
  with no switcher profile) count against whatever profile is active. Only the
  active profile can be limited, and a limited one is exhausted whatever its
  snapshot reads (the snapshot lags behind the limit). Recording such a limit also asks the
  switcher to decide at once instead of at its next 15-second tick. Decisions
  show it as `limited: true` on the profile.

## The decision, in order

1. Off, or fewer than two listed profiles exist: idle. (Enabling a tool with fewer than two
   profiles, or with an after-reset order of fewer than two, is refused when saving: once the reset
   latches the after-reset order replaces the main one, and a single entry could never switch.)
2. The tool tripped the circuit breaker: hold until the owner re-enables it.
3. No active profile, or a **protected** profile is active: hold. Protected
   profiles are never switched away from or to.
4. The active snapshot is not ok: hold (never switch on unclear data).
5. Any ok profile of the tool has been ok for less than the warm-up: hold.
6. Take the first usable entry of the order. None usable: stay put.
7. It is the active profile: stay.
8. On a tool that is **not** on the token-copy model, the active or target stored
   token expires within 15 minutes (or its expiry is unknown): hold. A migrated
   tool instead refreshes the incoming profile under its account lock. Both the
   outgoing and incoming account locks are held through the switch, so an
   in-progress token refresh or warm-up on either side cannot race the swap.
9. The last switch of the tool, automatic or manually chosen, was less than the
   minimum dwell ago (5 minutes by default): hold. An import that selects a
   profile starts the same timer. This applies even when the active profile is
   exhausted; zero minutes disables the wait. Manual choices are recorded in
   the switcher tree so CLI choices and server restarts are covered. A marker
   left behind after its profile is removed is ignored when that profile is
   no longer active. An unreadable marker is logged once and treated as no hold.
10. Switch. The reason says why: "a higher-priority profile is usable again", "the
    active profile is over its limit or unusable", or "the active profile is not in
    the order". The last one is the rule for an active profile the owner never listed
    (and, once the reset has latched, one that is not in the after-reset order): the
    switcher reverts to the order, it does not leave an unlisted profile active. Protect
    a profile you want left alone.

Every outcome is recorded as a decision with a fixed reason sentence; only changes
are recorded, not every evaluation. The newest 50 per tool are kept. Each change
to a hold reason also appears as one `quota_hold` System event, including across
server restarts; repeated evaluations of the same hold stay quiet. The exception is a
hold that is only the data catching up: `active snapshot not ok`, `warming up` and
`no usage snapshot yet`. Those are still recorded as decisions, but they become a System
event (so reach the bell) only once such holds, in any mix of the three, have lasted ten
minutes without a decision in between that is not one of them, and then once per run.
A usage poller that flaps therefore makes no events; one that stays down does. The decision
and its System event commit together, so one cannot be stored without the other.

## What happens around the switch

- **A switch never waits for agents.** Running turns keep the token they hold and
  finish on it; a turn that then fails on the limit goes through the ordinary
  failed/limit path, and the queue continues on the new login: the limit
  belongs to the old login, so it neither pauses the agent nor marks the new
  login limited (its request is queued again). The web switch is the same
  ([switcher.md](switcher.md)).
- **Warm agents are ended afterwards, in the background.** The host's supervisor
  ends the idle warm processes and cache pings of the tool, best effort and
  without blocking; the next turn starts on the new login. A Codex login that a
  running session writes back is installed again (`switch_overwritten`); see
  [switcher.md](switcher.md) for when it is checked.
- **Provider limits are lifted.** A switch that changed the login lifts the
  provider limits of the host's agents of the tool (each with its
  `provider_limit_cleared` event). The one Inbox notice for that account and
  limit window resolves when its last waiting agent is released. The failed
  notes dispatch again in oldest-note order. A repeated limit during that
  automatic retry goes to manual recovery; a successful retry ends that guard.
  A web switch does the same. Without a switch, a known reset time must pass
  before release, followed by a fresh usage reading confirming headroom where
  the tool has a snapshot. A tool without a snapshot releases when that time
  passes. With no known reset time, a fresh reading confirming headroom releases
  the hold. A stale reading does not release it.
- **Account maintenance waits.** Refresh or warm-up of either the active or the
  target account holds the switch. The switch acquires distinct account locks in
  a fixed order before the switcher lock; if the active profile changed while
  waiting, the automatic switcher refuses the stale decision and evaluates
  again. A manual switch retries against the newly active profile; if its
  target is active already, it returns a no-op.
- Other refusals from the switcher are retryable holds with a fixed reason
  (`account busy`, `incoming refresh failed`, `login pending`); a real failure is
  an `error` decision (its text goes to the server log only). A held or failed
  switch is retried after 30 s, 1 min, 2 min, then every 5 min. A failure is
  announced (`quota_switch_failed`) the first time and again only when it changes,
  not on every retry; the failed attempts count toward the circuit breaker below.
- **Circuit breaker.** A fifth automatic switch attempt of a tool within an hour
  (a switch or a failed attempt) is refused and trips the breaker (`quota_switcher_tripped`,
  reason "too many automatic switch attempts this hour"); the tool holds until the owner
  re-enables it.
- While a switch is in flight (it can wait on the account lock or an incoming refresh,
  up to a few minutes) reading the settings keeps working, but saving them waits for
  the switch to end, so the settings page can take that long to say "Saved".
- A successful automatic switch writes one server log line with its reason,
  announces `quota_switch` in the owner's system events and refreshes the usage
  snapshot like a web switch.

## The after-reset order

A tool can carry a second order that applies once a watched profile's weekly window
has reset: the profile's weekly usage dropping by `drop_points` (default 20) below
the highest ok value seen. Only an ok snapshot moves that maximum. The latch is
persisted, announces `quota_reset_seen` once, and is **re-armed by hand only**
(`POST /api/quota-switcher/{tool}/rearm`).

## Configuration

Per tool (stored in the server database, so plain `aimebu prune` keeps it and
`aimebu prune -a` removes it with the rest):

| Field | Meaning |
| --- | --- |
| `enabled` | off by default |
| `profiles` | the order; each `{name, session_max, weekly_max}` (whole percentages 0 to 100; 0 means unlimited, 100 is valid and exhausted at 100% used) |
| `new_profile_limit` | collapsed default for both windows of accounts added later (0 to 100) |
| `protected` | profiles never switched from or to |
| `after_reset` | `{profile, drop_points, profiles}` or `null`; enabling with fewer than two `after_reset.profiles` is refused |
| `warmup_seconds` | continuous ok time before a profile counts (default 60) |
| `min_dwell_minutes` | minimum after any switch or import before an automatic switch (default 5; zero disables the wait) |

With nothing saved, a tool shows a default pre-filled from the profiles that exist
(in listing order) with the thresholds of the original rules: Claude 95/95 for every
entry; Codex 93/98 for the first entry and 98/98 for the rest. The names always come
from your own profiles. Saving validates every name against the store.

## API

Owner session; writes need the CSRF token; `503` until the quota switcher is running.

- `GET /api/quota-switcher`: `{profiles: {claude, codex}, tools: {claude, codex}}`
  where each tool is `{config, saved, state, last_decision, decisions}`.
- `PUT /api/quota-switcher/{tool}`: replace a tool's config (400 on validation).
  Saving limits and order is allowed while the account switcher or the tool's
  `enabled` flag is off; the saved limits still hold new turns, and disabling
  `enabled` does not turn automatic switching on.
- `POST /api/quota-switcher/{tool}/rearm`: clear the reset latch.
- `POST /api/quota-switcher/{tool}/reenable`: clear the circuit breaker.

`state` is `{reset_latched_at, weekly_max_seen, last_switch_at, tripped,
tripped_at, hold, evaluated_at}`; a decision is `{at, tool, action, from, to,
reason, profiles}` with `action` one of `idle`, `stay`, `hold`, `switch`,
`error`. The warm-up clock is kept in memory: after a restart the server waits one
warm-up before it acts.

## Account limits and holds

The owner edits one Session % and Weekly % pair for each account in Settings →
Server → Accounts → Automatic account switching. These limits and the profile
order stay visible and editable while automatic switching is off (globally or
for that tool): saving keeps switching off, the block shows that automatic
switching is off, and the saved limits still hold new turns on the active
account. Turning automatic switching on is a separate choice. The two windows
are independent and use whole percentages from 0 to 100 (usage used). At or
above a positive limit (including exactly 100% used against limit 100), that
account is exhausted. Zero means no limit for that window, even if the
provider does not report it. Boundaries 0, 99 and 100 are valid, as are equal
limits such as 99/99. The collapsed new-profile
default seeds both windows when an account is added to the order. An implicit
solo account uses that same default.

The active account's limits also hold new turns of the tool on the host machine.
Running turns finish. If automatic switching is enabled and another usable
account exists, the server can move to it and lift the hold. A fresh reading
below the limit, including a reset or a raised limit, clears the hold. Stale or
failed readings do not hold new turns. On the first edge into a reached limit,
`limit_guard_reached` tells the owner once; a persisted marker prevents repeat
notices after a restart. The marker is re-armed when the active account reads
below its limit. Health shows one limit mark per held tool and counts that tool
in its badge. `GET /api/limit-guard` is owner-only status, returning `tools`
with each tool's `{result, held, since}`; `result` has `state` (`limit`, `ok`,
`unknown`), `profile`, `percent`, `window`, and `limit`. There is no guard save
route or separate guard section in Settings or backups.

Migration 168 folds old guard soft thresholds into each saved account limit and
the after-reset order. For each window it keeps the lower positive value,
ignoring zero or blank limits; an account with no applicable guard value remains
unbounded. The old global soft threshold becomes the new-profile default.
Old `limit_guard.claude` and `limit_guard.codex` settings rows are removed.
Migration cannot move a hold to a later usage percentage.

The account limit is separate from the per-day cost and turn caps
(`usage_limit`), which are about spend per room or project.

## Rollback

The quota switcher adds a database migration (three tables for its configuration,
state and decision history; nothing existing is altered). A binary that predates it
refuses the newer schema (`database version N is newer than supported version M`),
so going back to an older build means restoring the pre-migration backup of
`aimebu.sqlite` with the server stopped (startup writes it to
`server/backups/aimebu-pre-migrate-<from>-to-<to>-<UTC>.sqlite` before it
migrates; see the [migration guide](migrating-from-v1.md)). The quota switcher's own settings and history are lost
with that restore, since they were written after the backup. Nothing outside the
database changes: the switcher's profiles and credentials are untouched either way.
