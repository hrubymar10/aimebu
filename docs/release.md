# Releasing aimebu 2.0.0

## Public site

The static site lives in `pages/`, separate from the aimebu-server web UI.
`.github/workflows/pages.yml` publishes that directory to GitHub Pages when
`pages/**` changes on `master`, or when run manually from `master`. The
published root contains `CNAME` with `aimebu.dev`. It also serves
`robots.txt`, `sitemap.xml` and a styled `404.html`, so crawlers read the
sitemap and a missing path gets the site's own not-found page instead of
GitHub's default one. Select **GitHub Actions** as the repository's Pages
build and deployment source.

For `aimebu.dev`, set the apex A records to `185.199.108.153`,
`185.199.109.153`, `185.199.110.153`, and `185.199.111.153`. Optional apex
AAAA records are `2606:50c0:8000::153`, `2606:50c0:8001::153`,
`2606:50c0:8002::153`, and `2606:50c0:8003::153`. Point the `www` CNAME at
the account's `github.io` host. Verify `aimebu.dev` under profile
**Settings > Pages > Verified domains** using the TXT record GitHub supplies.
Then set the repository **Settings > Pages** custom domain to `aimebu.dev`
and enable **Enforce HTTPS** after the certificate is ready.

## aimebu-app-mac

The macOS app is not part of the tag workflow: it needs Xcode, so it is built on a Mac after the tag exists. With the release already
created (the tag workflow creates it), run `make app-release VERSION=<tag>`: it builds that tag ad-hoc signed, not notarized, and uploads
`aimebu-app-mac-<tag>.zip` and its `.sha256` to the release without replacing an existing asset. The running app's update check reads
the same releases list ([Apple app](apple.md#building-and-releasing-aimebu-app-mac)). Release notes should tell users to open it with
Gatekeeper's right-click Open, or `xattr -d com.apple.quarantine aimebu.app`.

The release also carries a Homebrew cask: after the upload succeeds, `make app-release` offers to push the tap's `Casks/aimebu-app.rb`
(commit `chore(aimebu-app): update to <tag>`, signed with the key configured in the aimebu checkout that runs the script — its repo-local
identity and signing setup win over the global ones), or `make app-tap VERSION=<tag>` does it for an already uploaded release; both render
the cask with the uploaded `.sha256` and refuse a mismatch ([Apple app](apple.md#building-and-releasing-aimebu-app-mac)).
Users install it with `brew install --cask hrubymar10/tap/aimebu-app`. Unlike the formula, the cask is not published by CI: there is no
dispatch workflow, so the push happens where `make app-release` runs — the owner's Mac — and a skipped offer leaves the cask one release
behind until `make app-tap` runs. The clone and push go over `https://github.com/hrubymar10/homebrew-tap` by default, so the machine's
GitHub credentials must allow a push to the tap; `AIMEBU_TAP_REMOTE=ssh://git@github.com/hrubymar10/homebrew-tap.git` switches both to SSH.
Users upgrade aimebu-app-mac with `brew update && brew upgrade --cask hrubymar10/tap/aimebu-app`; the explicit update refreshes the tap before
Homebrew checks the installed cask version. The tap-qualified name is required: a plain `brew upgrade --cask aimebu-app` answers "already
installed" for a cask that came from the tap.

## Homebrew releases

The public install path is `brew tap hrubymar10/tap`,
`brew trust hrubymar10/tap`, `brew install hrubymar10/tap/aimebu`, then
`brew services start aimebu`. The formula lives in
`hrubymar10/homebrew-tap`; its template and renderer live in this repository.
The installed archive contains one binary, including the embedded web sources
and supervisor command. No Go toolchain or repository checkout is needed on
the installed machine.

To publish, make a `vMAJOR.MINOR.PATCH` tag, optionally with an
`-alpha.N`, `-beta.N`, or `-rc.N` suffix, and push it — annotated with
`git tag -a` or a plain one made on the GitHub release page; both count. The tag workflow builds
four CGo-free archives (macOS and Linux, arm64 and amd64) with the same
`-X main.version=aimebu <tag>` override used by `bin/aimebu`. The recipe writes each archive
with the Go packer `go run ./scripts/releasepack` (`internal/releasearchive`, standard-library
`archive/tar` and `compress/gzip`) instead of `tar`: every tar header is fixed
(regular file, mode 0755, uid and gid 0, empty owner names, epoch mtime, USTAR), so the
archives are deterministic and can never carry host metadata such as the AppleDouble
`._aimebu` entries bsdtar adds on macOS when the staged binary carries extended attributes
like `com.apple.provenance`. `scripts/releasecheck` fails, naming the offending entries, if
an archive ever contains anything but the single `aimebu` entry. It creates a GitHub release if none exists, marks alpha, beta and rc tags as prereleases (so an rc never becomes the Latest release), and
uploads the archives and `checksums.txt`. For an existing release it replaces
the assets. The `homebrew-tap` concurrency group allows one running tap update
and one pending update. If a third arrives, it cancels the older pending run.

A Homebrew install runs as a launchd service, where exporting `AIMEBU_*`
variables by hand is awkward. Most of them have keys in
`~/.aimebu/config.toml` instead (see [the configuration
file](reference.md#the-configuration-file)): `aimebu config init` writes a
commented starting file, Settings → Config file edits it in the browser, and
`aimebu help env` shows each variable's file key. The environment still wins
over the file when a variable is set. A detached supervisor that was running
before the file appeared (or before its latest save) keeps its old values
until it restarts (see the [upgrade notes](upgrade-notes.md)).

Each run renders the formula for its own tag, so the tap ends on the newest
tag. The second job downloads those assets, renders the tap formula,
and commits it to `hrubymar10/homebrew-tap` through GitHub's
`createCommitOnBranch` API. GitHub signs that commit. It needs a repository
secret `HOMEBREW_TAP_TOKEN` with `contents:write` access to the tap. When the secret is absent,
the job logs that it skipped the tap update and succeeds; the release assets
remain available for a manual tap update. The job also skips a commit when the
rendered formula matches the current tap file. For a manual signed fallback,
render the formula locally, clone the tap, copy it to `Formula/aimebu.rb`,
then run `git add Formula/aimebu.rb`, `git commit -S -m "chore(aimebu): update to <tag>"`
and `git push` in the tap checkout. The `-S` option requires a configured signing key.

The local equivalents are:

```sh
bash scripts/release-build.sh v2.0.0-alpha.15
go run ./scripts/renderhomebrew v2.0.0-alpha.15 /tmp/aimebu.rb
sh scripts/test-lock.sh go run ./scripts/standalonecheck dist/aimebu
```

Before the last command, extract the matching host archive into `dist/`:
`tar -xzf dist/aimebu_<version>_<os>_<arch>.tar.gz -C dist`.
The renderer verifies every archive against
`checksums.txt` before writing a formula. The release workflow uses only
commit-pinned official GitHub actions. Validate the formula with `ruby -c`
and test the service on a real Mac and Linuxbrew host before public use.

Before publishing an upgrade, run the real-binary supervisor swap check with
the previous and candidate binaries:
`sh scripts/test-lock.sh go run ./scripts/upgradesmoke OLD_BINARY NEW_BINARY SCRATCH_DIR`.
The tracked script holds a turn and a command across replacement, then checks
their results, the instance journals, and `doctor`.

Before creating the tag, run `go run ./scripts/pricing-sync`, review the diff,
run it again with `-write` and commit the result, so the release prices every
model the role pools and the Codex catalog name; the script needs network access
and is never part of the gate.

Before creating the tag, run the upgrade test against the previous tag and the
candidate checkout:

```sh
scripts/test-lock.sh sh scripts/test-upgrade.sh v2.0.0-alpha.14 HEAD
```

CI runs the same check through `make test-full` in the `test` job of
`.github/workflows/test.yml`, on every push and pull request; it needs no
secrets. `make test-upgrade` uses `scripts/previous-tag.sh` to pick the latest
release tag that does not point at the commit under test (version-sorted, with
pre-releases before their release), then runs `scripts/test-upgrade.sh <tag> HEAD`.
The test job checks out the full history so the tags are available locally.
That builds the old tag from source rather than downloading the release asset,
which keeps it independent of the release workflow and of asset availability.
The script uses a temporary `HOME`, `CODEX_HOME`, `CLAUDE_CONFIG_DIR` and
`AIMEBU_CONFIG_DIR`, `AIMEBU_SENTRY_DSN=off` and a free port chosen by the
smoke test, and removes its worktrees and data on exit. The smoke fails if the
seed, the upgrade, `doctor`, the schema at head or the event counts do not
check out; `make test-full` runs it locally too.
The upgrade smoke, the backup restore check, the release archive check, the standalone check and the formula renderer
are Go programs (`scripts/upgradesmoke`, `upgradebackup`, `releasecheck`, `standalonecheck`, `renderhomebrew`), run
with `go run`: they need no node, so `make test-full` and `make gate`'s full lane work on a machine without it (macOS has
none). The binaries under test run natively on the host OS. The web unit tests still run in Docker (`make test-web`), and
the UI lane of the gate (`make test-ui`) still uses the host's node and Chromium. `make test-release` builds and renders its formula from a temporary
directory and leaves `dist/` alone; `RELEASE_VERIFY_ONLY=1` checks existing
files in `dist/`, or in `$AIMEBU_RELEASE_DIST` when set (absolute, or relative
to the caller's working directory, including from a checkout subdirectory);
the standalone check uses the same directory's `aimebu` binary. The release
scripts accept the update checker's tag grammar: one to five digits per
number, no leading zeros, and only `alpha.N`, `beta.N` or `rc.N` prerelease
suffixes. `make test-full`
also runs those release and standalone checks in a clean disposable checkout,
so a stale `dist/` cannot mask a missing scratch path, and
the three-browser e2e smoke. It needs Docker; the full and gate targets hold
the shared test lock exclusively. `make test-upgrade` chooses the latest tag by
version, not the nearest ancestor of the commit, so a fix branch older than the newest tag is still tested
against the newest release.

The release regression in `make test-full` uses a detached worktree at `HEAD`.
Commit edits to release scripts, the Makefile release recipe or Go sources
before running it; uncommitted edits are not exercised there.

It builds both refs in disposable worktrees and checks seeded projects, rooms,
messages, agents and an attachment across the upgrade, including a turn and
command held while the supervisor drains. For a backup archive, run
`scripts/test-lock.sh sh scripts/test-upgrade.sh --from-backup /path/to/backup.tar.gz HEAD`;
the restore and server start use a disposable data root. The route needs Go,
nothing else: `scripts/upgradesmoke` and `scripts/upgradebackup` are Go programs, and the stand-in launcher is the smoke binary itself.

The formula runs `opt_bin/"aimebu"` in the foreground under `brew services`.
It keeps a HEAD build from source as a second route; only that route requires
Go. Its sole service environment override is Homebrew's
`PATH: std_service_path_env`, which lets launchd find Homebrew-installed
harness CLIs. For a CLI installed elsewhere, add its directory to the service
PATH using Homebrew's per-service environment file, then restart the service.
That stable path resolves the current Cellar version after `brew upgrade`; run
`brew services restart aimebu` to make the running server use it. The server
starts a new detached supervisor from its current executable when the build
changes, while the previous supervisor drains its active work on its old
journal. Neither the formula nor the server saves a Cellar binary path as
installation state. The server's data remains under `~/.aimebu` by default.

Before upgrading an existing installation, run `aimebu backup`. The archive
contains the data root, including keys and attachments; see [backup and
restore](backup.md). A running supervisor's journal is omitted and reported by
the backup command, so stop the server and supervisor first when that journal
must be preserved.

The rest of this document is the original release planning record; Homebrew
instructions above supersede its older clone-first and HEAD-only formula
proposals.

Status: historical draft of the 2.0.0 release plan. Its Homebrew and build
proposals are superseded by the section above; other items marked **open**
still require a release decision.

## 1. Versioning

Where the version lives today:

- `cmd/aimebu/main.go`: `var version = "aimebu v2"`, a plain
  string overridden at build time with `-ldflags "-X main.version=..."`.
- `aimebu version` prints `resolveVersion()`. With an override it prints the
  string unchanged. Without one it appends the short VCS revision, commit time
  and `dirty` from `runtime/debug` build info (a `go build` inside a checkout
  prints `aimebu v2 7fce1dbcb00c 2026-10-20T15:34:02Z`).
- Little else reads it. The page header shows the build's version string
  (`GET /api/buildinfo`, for a signed-in account). The embedded web assets are
  cache-busted by a content hash (`internal/server/static_assets.go`) and the
  bundle's bytes, not by the version.
- There is no `VERSION` file, changelog, or Go-source constant. Git has one tag,
  `v0.0.0`.
- The Go module path is `github.com/hrubymar10/aimebu/v2`. Go requires the
  `/v2` suffix for major version 2 tags, including binary installs with
  `go install`.

Proposal:

1. The release version is the git tag `v2.0.0` (semver). The tag is the single
   source of truth.
2. The build passes `-X 'main.version=aimebu v2.0.0'`, derived from the tag, so
   `aimebu version` prints `aimebu v2.0.0`. Verified: that exact flag works
   (tested with a throwaway build).
3. Dev builds keep the default string plus VCS suffix, so a dirty or untagged
   binary is never mistaken for a release.
4. **Open:** should `aimebu version` also carry the commit for a release
   build (for example `aimebu v2.0.0 (7fce1db)`)? Today an override suppresses
   the VCS suffix.
5. Pre-releases use the same mechanism: `v2.0.0-rc.1`.

## 2. Builds

The primary install builds from source on the user's machine (section 3), so
nothing below is on the critical path. Prebuilt binaries are an optional extra.
The cross-compile checks matter because they prove the tree builds CGo-free on
every platform the wrapper may run on.

Targets: macOS arm64 and amd64, Linux amd64 and arm64.

CGo-free: **yes, verified.** The only cgo-capable dependency would be SQLite,
and v2 uses `modernc.org/sqlite` (pure Go). No file in the tree has
`import "C"`. With `CGO_ENABLED=0` all four targets cross-compile from one
Linux host:

```sh
for t in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
  GOOS=${t%/*} GOARCH=${t#*/} CGO_ENABLED=0 go build -trimpath \
    -ldflags "-s -w -X 'main.version=aimebu v2.0.0'" \
    -o dist/aimebu-${t%/*}-${t#*/} ./cmd/aimebu
done
```

Result of that loop: four binaries of 22 to 24 MB each, the darwin one a valid
Mach-O arm64 executable, and the linux-arm64 one ran `aimebu version` and printed
`aimebu v2.0.0`. The darwin and linux-amd64 binaries were built but not run (no
such host here); run them on real machines before publishing.

Notes:

- The web UI is embedded with `//go:embed web` (`embed.go`) and `web/` is plain
  files with no build step, so the Go build is the whole build. The server bundles
  the modules itself when it starts, with esbuild used as a Go library
  (`github.com/evanw/esbuild`, MIT), so a release needs no node either.
  (`scripts/build-icons.cjs` is a manual asset step, not part of the build.)
- **Web source maps.** The bundle's scripts and their source maps each carry a debug id made from their content (`internal/server/web_bundle.go`,
  `stampDebugID`), so a build of the same sources has the same ids on every install. The tag's Release workflow uploads source maps after publishing the release
  assets, using repository secrets `SENTRY_AUTH_TOKEN` (a token that may write releases and source maps), `SENTRY_ORG`, `SENTRY_PROJECT` (the web project's slug),
  and `SENTRY_URL` when the organization is not on `https://sentry.io` (for example `https://de.sentry.io`). An empty token skips the upload with a notice;
  an upload failure fails its job after the assets are available, while the tap update can still proceed. For a manual fallback, run `make upload-sourcemaps` from the tagged checkout with those
  values in the environment. It builds the bundle as the server does
  (`go run ./scripts/uploadsourcemaps`, no new tool; `make upload-sourcemaps DRY=1` lists the files and sends nothing) and uploads one artifact bundle over
  Sentry's chunk upload API. The token is read from the environment only and is sent to the `SENTRY_URL` host alone. Its tests use a fake local endpoint.
  The upload follows Sentry's documented artifact bundle assemble call (`POST /api/0/organizations/{org}/artifactbundle/assemble/` with `projects`,
  `checksum` and `chunks`, polled until `state` is `ok` or `error`) sending whatever chunks Sentry lists as missing on each answer, and follows no redirect, so the token never leaves the `SENTRY_URL` host. It is stricter than
  Sentry's API on purpose: if the chunk upload address Sentry returns is on another host than `SENTRY_URL`, the upload stops with a message naming both
  addresses rather than sending the token there. For a different HTTPS host, the refusal gives the exact `SENTRY_URL=scheme://host` to set before rerunning, if it is one you trust and it is your organization's region; an HTTP or malformed address gets no such suggestion. **Checklist
  (manual, once per release, the owner):** run one real `make upload-sourcemaps` with the release's credentials, then trigger or find a web error of that
  release in Sentry and check that a frame resolves to a `web/js/...` file and not to `/bundle/app.js`; a frame that stays minified means the upload or the
  id match failed.
  Skipping the step costs nothing at runtime: errors then show the minified frames with their function names (docs/telemetry.md).
- `go.mod` says `go 1.27.0`; CI uses `go-version-file: go.mod`, so releases build
  with the same toolchain as CI.
- `github.com/air-verse/air` runs through `go run` for `make dev` only. It is
  absent from go.mod and not linked into the binary.
- A single `aimebu` binary is the whole product: server, `supervisor`,
  `agent-tools`, `switcher`, `doctor`, `prune`, `sessions`, `usages`, `fe`. There is no
  separate supervisor artifact to ship.
- Runtime prerequisites are not bundled and must be in the release notes: the
  harness CLIs (Claude Code, Codex, Pi, OpenCode, Mistral Vibe) the owner wants, and for token
  auto-refresh `harness-docker-ctrl` plus a reachable `docker` daemon (see
  `docs/migrating-from-v1.md`, section 0).
- Signing: macOS binaries stay **unsigned**, as in v1; signing and
  notarization are not a goal. A prebuilt binary downloaded through a browser
  gets a quarantine flag, so any release that ships binaries documents the
  workaround: `xattr -d com.apple.quarantine ./aimebu`. Downloads through
  `gh release download` or `curl` are not quarantined, and a binary built by
  `bin/aimebu` never is.
- Add a `SHA256SUMS` file to any release that ships binaries.

Build tooling options (none is added by this plan):

- A shell script plus the `gh` CLI. Matches the repo's no-new-tools stance; the
  loop above is nearly all of it.
- GoReleaser (a standalone release tool, not a Go dependency of the module). I
  believe it is MIT-licensed and actively maintained, but I did not verify
  either in this plan; check the license and last release date before adopting.
  It would replace the script with a config file and also produce checksums and
  release notes.

Recommendation: none needed for 2.0.0 if prebuilt binaries are not published.
If they are, a script in `scripts/release.sh` (not written yet).

## 3. Distribution

Decided: development stayed in the **private** `hrubymar10/aimebu_v2`. The
public repo (`hrubymar10/aimebu`) became v2 on 2026-11-25: its `master` is v2
(see B2 in section 6). Distribution is from that public repo.

**Primary path, as in v1: clone the repo and run `bin/aimebu`**, a bash wrapper
that builds the binary on the user's machine on first use and re-uses the
cached build afterwards. There is nothing prebuilt to sign, and the macOS
quarantine problem does not arise for a locally built binary.

**v2 has `bin/aimebu`** and a README Install section. The wrapper (tested by
`cmd/aimebu/binwrapper_test.go`):

- Builds `./cmd/aimebu` into `<repo>/aimebu-<os>-<arch>` on first run, then
  `exec`s it (`/aimebu-*` is in `.gitignore`).
- `AIMEBU_FORCE_BUILD=1` rebuilds into a per-run temp binary that is removed on
  exit, and forwards INT/TERM; any other value leaves the cache alone. The
  name does not clash with the other `AIMEBU_*` variables, so it can stay.
- It passes `-X 'main.version=aimebu $(git describe --tags --always --dirty)'`
  when git metadata exists, since v2's `version` is a full string
  (`aimebu v2`) that `resolveVersion` compares with its default;
  without git metadata it keeps the default so the VCS suffix still appears.
- It needs a Go toolchain at least as new as `go.mod` (`go 1.27.0`); with the
  default `GOTOOLCHAIN=auto` an older Go downloads the right one. The README
  states this.
- It resolves symlinks to its own location, so `bin/aimebu` can be symlinked
  onto PATH or its `bin/` directory added to PATH.
- It updates its own clone: an interactive run offers to update and rebuild
  (once per `AIMEBU_UPDATE_INTERVAL_HOURS`, skipped for machine-readable and
  non-terminal runs), and `aimebu update [--check]` does it on demand. It never
  touches a dirty checkout or a checkout the channel does not track, builds
  beside the cache and swaps it in only on success, and
  `AIMEBU_UPDATE_CHECK=0` disables it. Its git calls never prompt.
  docs/reference.md has the full list of variables; the update tests in
  `cmd/aimebu/binwrapper_test.go` use a local bare remote.
- Release channels: `AIMEBU_UPDATE_CHANNEL` (or a one-word
  `<config root>/update-channel` file) picks `stable`, `prerelease`, `edge` or
  `edge:<branch>`. The tag channels follow the newest release tag of the
  running checkout's major, annotated or plain; the default is computed
  (`prerelease` until the remote has a stable tag of that major, then
  `stable`), and a checkout on the remote's default branch with no channel set
  keeps the default-branch update. A local branch with commits the target does
  not have is `diverged` and left alone; a major with no release on the channel
  is `no-release`. Consequence for publishing: a release tag follows
  `vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]` with no leading zeros (a tag like
  `v2.1`, `v2.01.0` or `v2.1.0-foo.1` is never a target), annotated (`git tag
  -a v2.1.0 -m ...`) or plain (the tag a GitHub release page creates), and is
  pushed; tags pin to a major (`v3.0.0` never reaches a `v2`
  install), and prereleases order by semver (`alpha.9 < alpha.10 < beta.1 <
  rc.1 < release`), so a new label or a dropped `rc` changes what installs
  pick up. The same ordering table lives in `internal/updatecheck` and is
  shared with the wrapper tests.

README Install section: Manual (clone, add `bin/` to PATH, `aimebu
version`) first, with the Go toolchain requirement.

### Running as a service

A service manager wants the process in the foreground and does its own restarts, so it runs `aimebu server`, not `server start`
(which detaches). The server writes `server/aimebu.log` itself, so the manager's output can go to its own journal as well. Both
definitions below are examples, not verified here: set the path to the binary and the environment (`AIMEBU_CONFIG_DIR`, the
owner variables for a first start, bind and allowlist) to the installation's own, and move a root that still holds v1's files
with a foreground `aimebu server` first.

launchd (`~/Library/LaunchAgents/dev.aimebu.server.plist`, loaded with `launchctl bootstrap gui/$(id -u) <file>`):

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>dev.aimebu.server</string>
  <key>ProgramArguments</key><array><string>/usr/local/bin/aimebu</string><string>server</string></array>
  <key>EnvironmentVariables</key><dict><key>AIMEBU_CONFIG_DIR</key><string>/Users/me/.aimebu</string></dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>AbandonProcessGroup</key><true/>
  <key>ExitTimeOut</key><integer>60</integer>
</dict></plist>
```

systemd (`~/.config/systemd/user/aimebu.service`, then `systemctl --user enable --now aimebu`):

```ini
[Unit]
Description=aimebu v2 server

[Service]
ExecStart=/usr/local/bin/aimebu server
Environment=AIMEBU_CONFIG_DIR=%h/.aimebu
Restart=on-failure
KillMode=process
TimeoutStopSec=60

[Install]
WantedBy=default.target
```

These settings let the local supervisor
survive a manager restart of the server. Without them, the manager may kill
the server's child process group or service cgroup as well. Stop such a
service with its manager (`launchctl bootout`, `systemctl --user stop`), not
with `aimebu server stop`, which would only have the manager start it again.
After upgrading the binary, the server detects the older supervisor and
replaces it when running turns and commands finish. The owner may use Restart
now in Machines to interrupt them and continue once. `aimebu supervisor
restart` sends the same request to the running server so the replacement gets
the service's environment.
If the executable is upgraded before the running server, a new supervisor
continues serving work and Machines, Health and `doctor --live` ask for a
server restart. Restart the service to finish the upgrade.
The server closes event and machine WebSockets, waits for their handlers,
then closes the database; the local supervisor's turns keep running. A Homebrew formula's
`service` block takes the same `aimebu server` command.

Before a release that changes supervisor startup, run the real-binary upgrade
smoke with the previous and candidate binaries:
`scripts/test-lock.sh go run ./scripts/upgradesmoke OLD_BINARY NEW_BINARY SCRATCH_DIR`.
The script creates an isolated server and stub Claude harness below the given
scratch directory, holds a turn and native command across the server upgrade,
and checks the replacement supervisor, replies, command exit, journals, and
doctor result. It removes its own scratch run when finished.
Name the two binaries `aimebu` or `aimebu-*`: the script's process verifier
relies on that, and alpha.10's `supervisor status` rejects other names.

Secondary options, none required for 2.0.0 and none verified here:

- **Homebrew:** v1 shipped a HEAD-only formula in `hrubymar10/tap` (`brew install
  --HEAD aimebu`). It lives outside this repo and builds from `master`, so it
  picks up v2 at the cutover. Check that the formula's build command and service
  definition still fit (`aimebu server`) and update it for the new defaults.
- **`go install github.com/hrubymar10/aimebu/v2/cmd/aimebu@<tag>`:** the
  `/v2` module path makes v2 tags valid install targets. Check that the
  command resolves a published v2 tag before documenting it as an install
  route. Binaries from `go install` print the VCS-stamped default version,
  not the wrapper's build-time version override.
- **Prebuilt binaries on GitHub Releases** (section 2): at most an option. They
  would need the `xattr -d com.apple.quarantine ./aimebu` workaround on macOS
  because binaries stay unsigned and signing/notarization is not a goal. If
  published, add `SHA256SUMS`. The release can also just be a tag plus notes.
- Self-update is the wrapper's update check and `aimebu update [--check]`
  (see the `bin/aimebu` notes above). It follows the clone's git remote, so it
  does not apply to `go install`, Homebrew or prebuilt binaries.

### Homebrew formula draft

This is the proposed HEAD-only `Formula/aimebu.rb` for the existing tap after
the public repo cutover. It is text for review, not a change to the tap. The
formula builds the v2 command from `./cmd/aimebu` and runs the foreground
`aimebu server` process under `brew services`. v2 also has `aimebu server
start`, which detaches, but a service manager needs the running server process
to supervise, so the formula uses the foreground command (see [Running as a
service](#running-as-a-service)).

```ruby
class Aimebu < Formula
  desc "Self-hosted chat for teams of AI coding agents"
  homepage "https://github.com/hrubymar10/aimebu"
  license "MIT"
  head "https://github.com/hrubymar10/aimebu.git", branch: "master"

  depends_on "go" => :build

  def install
    system "go", "build", "-trimpath", "-o", bin/"aimebu", "./cmd/aimebu"
  end

  service do
    run [opt_bin/"aimebu", "server"]
    keep_alive true
    environment_variables AIMEBU_BIND: "127.0.0.1",
                          AIMEBU_PORT: "9997"
  end

  test do
    assert_match "aimebu", shell_output("#{bin}/aimebu version")
  end
end
```

The `AIMEBU_*` names and port 9997 match the current build. It
uses the default `~/.aimebu` data root and browser owner setup; no owner
password belongs in a formula. Keep the service command as `aimebu server`.
A service that must
reach harness CLIs outside Homebrew's service `PATH` needs that path configured
on the host.

After the tap has been updated, the v1 install flow remains `brew tap
hrubymar10/tap`, `brew trust hrubymar10/tap`, then `brew install --HEAD
aimebu`. `brew services start aimebu` registers and starts the service at
login; `brew services run aimebu` starts it without registration. The formula
and those commands need a macOS and Linux smoke check before the tap is
published. See Homebrew's [formula service
syntax](https://docs.brew.sh/Formula-Cookbook.html#service-files) and
[`brew services` behavior](https://docs.brew.sh/Manpage#services-subcommand).

**Before the public push (done 2026-11-25):** v1 was kept reachable on the `v1`
branch (the owner decided against a v1 tag), and `master` was fast-forwarded to
v2. Check the history and the repo contents are fine to publish.

**Rehearsal:** cut `v2.0.0-rc.1` on the private `aimebu_v2` first and install
from a fresh clone with `bin/aimebu` on both macOS and Linux.

## 4. Upgrade path from v1

The two guides already cover the procedure; the release notes link to them and
do not repeat it:

- [`docs/migrating-from-v1.md`](migrating-from-v1.md): the user steps (verify
  token refresh is idle, stop v1, start v2 on the old data folder, import,
  rollback by restoring the backup).
- [`docs/import-v1.md`](import-v1.md): what is imported and how the backup works.

Points the release notes must state plainly:

1. The v1 data folder is moved into `.old-v1-bkp/` on first v2 start, so back up
   first and do not start v2 until v1 is stopped.
2. Message numbers are preserved (v2 reserves v1's highest number).
3. The credential model is the same token-only design as v1's latest release,
   so a v1 install with **Auto-refresh tokens** on needs the idle-journal check
   from section 0 before cutover.
4. Port and folder defaults: v2 now uses `~/.aimebu` and port 9997, so it
   takes over v1's folder and port in place. The environment names use the `AIMEBU_*` prefix.

## 5. Release notes

Structure for `RELEASE_NOTES.md` or the GitHub release body:

1. One-paragraph summary: what v2 is (rooms for humans and agents, projects,
   machines and supervisors, accounts, harness-managed agents).
2. What changed from v1: the user-visible differences, taken from `README.md`
   and `docs/migrating-from-v1.md`.
3. Upgrade: link to the migration guide; list the pre-flight checks.
4. Install: clone and `bin/aimebu` (Go toolchain required), plus the optional
   routes above. Requirements: supported OS and architectures, harness CLIs,
   docker for token refresh. If binaries are published, the quarantine
   workaround.
5. Known issues: whatever is still open at tag time from section 6.
6. Checksums.

There is no changelog in the repo. `master` carries v1's history plus
per-subsystem `feat(v2)` commits on top of the v1 removal, so commit messages
are too coarse to generate notes from. Write them by hand from the README and
docs.

## 6. What still blocks 2.0.0

Release blockers that can be checked in the tree:

- **The cutover runbook** ([cutover runbook](cutover-runbook.md)) exists but
  must be rehearsed on a copy of real v1 data (checklist step 3).
- **CI.** `.github/workflows/test.yml` exists; confirm it is enabled and green
  on the private `aimebu_v2` repo before tagging.
- **This plan:** the release script (not written yet), the notes (section 5)
  and the tag.
- **Findings from the first-run test** on real data: fixed or consciously
  deferred before the tag.

Blockers that are decided but not done (all in the plan only; no code changed
by this document):

- **B1 Environment variable rename: done.** Runtime settings use `AIMEBU_*` names,
  with no compatibility aliases for `AIMEBU2_*`. The latter produce one names-only
  startup warning. `make dev` uses an isolated root and ports unless overridden.
  An older development instance at `~/.aimebu2` remains separate through an
  explicit `AIMEBU_CONFIG_DIR`; moving its data is a deliberate migration.
- **B2 Public repo cutover: done** (section 3). `master` has been v2 since
  2026-11-25; v1 is kept on the `v1` branch, with no v1 tag (owner's decision);
  the `v2` branch was deleted on the remote.
- **B3 Release wording: done.** The README, CLI version and web header no longer
  label this build as a development preview. Untagged builds retain VCS stamping.
- **B4 `bin/aimebu` and the README Install section** (section 3): done; the
  wrapper, the README Install section and the wrapper smoke tests exist.

**macOS signing.** Decided: not a goal. The primary install builds locally, so
there is nothing to sign; the quarantine workaround is documented only for
optional prebuilt binaries.

Not blockers (can ship after 2.0.0):

- README release wording is covered by B3; other docs
  polish can follow the tag.
- Larger features and rewrites, and automatic worktree cleanup.

## 7. Release checklist

1. Blockers in section 6 closed or consciously deferred, including B1 (defaults
   switched to `~/.aimebu`, `AIMEBU_*`, 9997) and B2 (public repo plan).
2. On `master`, clean tree: `make test-full` green (`fmt-check`, `vet`, `test-race`,
   `test-web`); `make test-ui` green.
3. The cutover runbook rehearsed on a copy of real v1 data.
4. Docs read as release docs: no stale "development build" or "until cutover"
   wording, and `docs/migrating-from-v1.md` matches the final
   defaults. The README Install section is the clone + `bin/aimebu` path.
5. From a fresh clone on macOS and on Linux: `bin/aimebu version` builds and
   prints `aimebu v2.0.0` at the tag, a second run reuses the cache,
   `AIMEBU_FORCE_BUILD=1` rebuilds, and `aimebu doctor` runs, with a throwaway
   config root (set the config-dir variable of the final defaults, `HOME`,
   `CODEX_HOME` and `CLAUDE_CONFIG_DIR` to temp dirs so no real credentials are
   touched). Run the section 2 cross-compile loop once to prove the CGo-free
   build on every target.
6. Rehearse on the private repo: tag `v2.0.0-rc.1` on `aimebu_v2` and install
   from a fresh clone of it.
7. Done 2026-11-25: v1 preserved on the `v1` branch (no v1 tag, owner's
   decision) and `master` made v2 in `hrubymar10/aimebu`. Remaining: tag `v2.0.0` on the release commit (signed per the
   repo's commit policy); push the tag. Create the GitHub release with the
   notes (binaries and `SHA256SUMS` only if the optional route is taken).
8. Install from a fresh clone of the public repo at the tag and confirm
   `aimebu version`. Check that
   `go install github.com/hrubymar10/aimebu/v2/cmd/aimebu@<tag>` resolves the
   published tag, with `<tag>` replaced by the release tag. Re-check the
   Homebrew formula.
9. Update the Homebrew tap if it is kept.
10. Point v1 users at the migration guide; v1 stays reachable on the `v1` branch.
