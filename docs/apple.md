# The Apple app (aimebu-app: aimebu-app-ios and aimebu-app-mac)

`xcode/aimebu.xcodeproj` is a small native shell around the web UI: one SwiftUI multi-platform target (iPhone, iPad, native macOS; not
Catalyst), bundle ID `cz.hrubymar10.aimebu`, iOS 17+ and macOS 14+. It shows the server's own page in a `WKWebView`, adds local
notifications and the notification sound, pins the server's TLS certificate, and badges its Dock icon with the number of open Inbox items
(macOS only). It has no sign-in of its own and stores no password. It
uses system frameworks only, and needs no paid developer account: notifications are local, there is no APNs.

## Building in Xcode

1. Open `xcode/aimebu.xcodeproj` in Xcode 16 or later.
2. Pick the scheme `aimebu`, and a destination: iPhone 17 Pro Max, iPad mini (A20 Pro), or My Mac.
3. Run (Cmd+R). Tests: Cmd+U (the unhosted `aimebuTests` target covers address normalisation, certificate pins, the trust decision, notification routing and download policy; it compiles the pure-logic sources in `xcode/Shared/` itself, so a test run starts no app, shows no UI and touches no Keychain unless `AIMEBU_KEYCHAIN_TESTS=1`).

On the command line (no signing team is set; the project signs ad hoc, "to run locally"):

```bash
xcodebuild -project xcode/aimebu.xcodeproj -scheme aimebu -destination 'platform=macOS' build
xcodebuild -project xcode/aimebu.xcodeproj -scheme aimebu -destination 'platform=iOS Simulator,name=iPhone 17 Pro Max' build
xcodebuild -project xcode/aimebu.xcodeproj -scheme aimebu -destination 'platform=iOS Simulator,name=iPad mini (A20 Pro)' build
xcodebuild -project xcode/aimebu.xcodeproj -scheme aimebu -destination 'platform=macOS' test
xcodebuild -project xcode/aimebu.xcodeproj -scheme aimebu -destination 'platform=iOS Simulator,name=iPhone 17 Pro Max' test
xcodebuild -project xcode/aimebu.xcodeproj -scheme aimebu -destination 'platform=iOS Simulator,name=iPad mini (A20 Pro)' test
```

To run on a real iPhone or iPad, choose your own team in the target's Signing settings; nothing else changes.

The web view is inspectable in every build, Release included (`xcode/aimebu/WebView/WebShell.swift`): in Safari, open Develop, pick the Mac or the device, then the app's web view. On a device, turn on Settings > Safari > Advanced > Web Inspector first.

On aimebu-app-mac, **Download logs** opens a save panel for the web page's blob download. The sandbox grants read-write access to the file the person chooses (`com.apple.security.files.user-selected.read-write` in `xcode/aimebu/Aimebu.entitlements`). Cancelling or losing the panel gives WebKit a nil destination. On aimebu-app-ios, the download continues through the temporary file and share sheet.

## First connection and the fingerprint

The first run asks for the server address (`https://host:9996`; a bare `host:9996` means https). The app then asks the server
`GET /api/setup/status`, which needs no login (`internal/server/server.go:218`, [API](api.md)), to see that an aimebu answers.

aimebu serves HTTPS with a certificate and key its operator supplies (`AIMEBU_TLS_CERT` / `AIMEBU_TLS_KEY`; it creates none:
[HTTPS](tls.md), `cmd/aimebu/tls.go:63`), so it is often self-signed and the system does not trust it. The system decides first, and the
app trusts on first use only what the system does not:

- A certificate the system trusts (one a certificate authority issued, or a self-signed one you trusted in the keychain) connects with no
  prompt and no pin.
- On the first connection to a host whose certificate the system does not trust, the app shows the SHA-256 fingerprint of the server's
  leaf certificate. Compare it with the server's (`openssl x509 -noout -fingerprint -sha256 -in cert.pem`), then choose **Trust and pin**.
- The pin is kept per host in the Keychain and stays authoritative while it exists: a later connection must show exactly the pinned
  certificate, even when the system would trust a different one. The web view and the check use the same rule (one decision,
  `decideTrust` in `xcode/Shared/TrustDecision.swift`).
- For a pinned host the fingerprint match is the whole check: the host name is not checked, because the pin names the exact leaf certificate you confirmed (which is stronger than a name check, and a name check would refuse the self-signed LAN-IP certificates the pin exists for). A certificate the system trusts for a host without a pin is checked by the system as usual, host name included.
- A different certificate is refused, with a message naming both fingerprints. If you replaced the server's certificate on purpose, open
  **Settings → Pinned certificate → Reset pin**, then connect again; a certificate the system trusts then connects at once, any other
  asks for its fingerprint again.
- Plain `http://` is for a LAN only: the app's App Transport Security setting allows local networking
  (`NSAllowsLocalNetworking`, `xcode/aimebu/Info.plist`) and nothing else; there is no global exception. An `http://` address on the
  internet is refused by the system.
- A LAN host name the server does not know answers `421`; reach it by IP address or list the name in `AIMEBU_ALLOWED_HOSTS`
  ([host names](tls.md#host-names)).

Signing in is the web page's normal login. Its cookie stays in the app's persistent web data; **Settings → Forget this server and sign
out** removes it. If the page cannot load, an overlay offers **Settings** and **Retry**.

## Update check (aimebu-app-mac only)

At launch aimebu-app-mac asks `GET https://api.github.com/repos/hrubymar10/aimebu/releases?per_page=30`, takes the highest `v2.*` tag by
SemVer on its release channel (pre-releases until v2 has a stable release, then stable releases;
`-alpha.N < -beta.N < -rc.N < release`; drafts and other tags are ignored) and compares it with its own
version, the Info.plist key `AimebuVersion` (`dev` for a plain Xcode build, which never offers). A newer release opens an alert with
**Open release page** (the release's `html_url`, in the default browser), **Later**, and **Skip this version** (remembered per version:
it hides that tag only, the next higher one offers again). **Settings → Updates** switches the launch check off; the menu item **Check for
Updates…** always checks, ignores the skip list and reports "up to date" or a failure. There is no auto-download and no update framework.
When a `Caskroom/aimebu-app/<version>` directory for the version installed on disk exists under `/opt/homebrew` or
`/usr/local` (`xcode/Shared/HomebrewCask.swift`), aimebu-app-mac instead says **Installed with Homebrew** and offers
**Copy command** for `brew update && brew upgrade --cask hrubymar10/tap/aimebu-app` (the tap-qualified
name: a plain `brew upgrade --cask aimebu-app` answers "already installed" on a tap install). The
version comes from a fresh read of `AimebuVersion` in the app bundle's `Contents/Info.plist` on disk, not from
`Bundle.main`'s cached dictionary: `brew upgrade` replaces the bundle and its Caskroom directory while the old
process keeps running. When the plist is missing or unreadable the running version is used. The
cask's directory is the tag without `v`
(`scripts/app-tap.sh` strips it) while the app reports the tag as is, so the version is normalised: one leading
`v` is dropped. A stale cask directory from an older install does not count: the check is the installed version's
own directory, so a separate (DMG) install is not redirected to brew, and a version with `+` build metadata
(an untagged checkout) or a plain-Xcode build (`dev`) never matches. If the on-disk version is newer than
the running one and is already the newest release, the alert says that version is installed and the app must be
restarted, with no release-page or brew button; if it is newer than the running version but older than the newest
release, a cask install still offers the brew command and other installs the release page. Its sandbox entitlement
(`xcode/aimebu/Aimebu.entitlements`) allows read-only access to exactly those two cask directories, each written with a
trailing `/` (`/opt/homebrew/Caskroom/aimebu-app/`, `/usr/local/Caskroom/aimebu-app/`): Apple reads an absolute-path
entry without one as a single file, so the version directory would be denied. `scripts/test-app-source.sh` checks that the
entitlement lists exactly the `HomebrewCask.roots` cask directories with the slash. The app does not run the command.
The pure decisions are in `xcode/Shared/UpdateCheck.swift` and `xcode/Shared/HomebrewCask.swift` (tests:
`xcode/aimebuTests/UpdateCheckTests.swift`); the alert and the request are `xcode/aimebu/Native/UpdateChecker.swift`. aimebu-app-ios has
no update check.

## Crash reports (aimebu-app-mac only)

aimebu-app-mac can report crashes and errors to the maintainers' Sentry (sentry-cocoa, pinned to 9.36.1, linked into the macOS build
only). It is separate from the server's [telemetry](telemetry.md) and has its own consent:

- The build carries a DSN in the Info.plist key `AimebuSentryDSN`, from the build setting `AIMEBU_APP_SENTRY_DSN` (default: the
  maintainers' project, set once in `xcode/aimebu.xcodeproj/project.pbxproj` with a comment). Removing that line, or reverting the
  commit that added it, leaves a build that reports nothing. `make app-build` overrides it with the environment variable
  `AIMEBU_APP_SENTRY_DSN=<dsn>`; `off` or an empty value builds with no DSN.
- The SDK never starts without a usable DSN, never in a Debug build, and only after the person chose **Allow** in the app's own prompt
  (shown once at launch when reporting is possible). Deny, or no answer, means it never starts. **Settings → Crash reports** changes the
  choice: allowing starts the SDK, denying closes it.
- Errors and crashes only: `sendDefaultPii = false`, `debug = false`, no tracing, no profiling, network breadcrumbs off. `beforeSend`
  and `beforeBreadcrumb` replace the address of the aimebu-server (the URL, `host:port` and `host`, any letter case) with `[server]` in
  messages, exception text, breadcrumbs, request URLs, extras and tags, and drop the server name.
- The decisions are pure and tested without the SDK: `xcode/Shared/SentryPolicy.swift` (`SentryGate`, `SentryConsent`,
  `ServerAddressScrub`; tests in `xcode/aimebuTests/SentryPolicyTests.swift`, which use the unresolvable DSN
  `https://key@localhost.invalid/1`). `xcode/aimebu/Native/SentryReporter.swift` is the only file that touches the SDK.

## Building and releasing aimebu-app-mac

`make app-build` (a Mac with Xcode 16 or later) builds aimebu-app-mac from the current checkout, Release configuration, into
`dist/apple/aimebu-app-mac-<version>.zip` plus `aimebu-app-mac-<version>.zip.sha256` (`scripts/app-build.sh`).

- **Ad-hoc signed, not notarized.** There is no Developer ID, no `notarytool`, no stapling and no export options plist. macOS Gatekeeper
  therefore quarantines a downloaded copy: unzip it, then **right-click `aimebu.app` and choose Open** (once), or run
  `xattr -d com.apple.quarantine aimebu.app`.
- The zip is made with `ditto -c -k --keepParent`, so it extracts to a plain `aimebu.app`; the script refuses a zip that holds
  anything else.
- **Version:** from `git describe --tags`, written to the Info.plist key `AimebuVersion` through the build setting `AIMEBU_APP_VERSION`
  (the update check, the About panel and the Sentry release name read it). The bundle's own fields stay valid: `MARKETING_VERSION`
  (CFBundleShortVersionString) is the numeric core, `2.0.0` for `v2.0.0-beta.2`, because Apple documents it as three period-separated
  integers, and `CURRENT_PROJECT_VERSION` (CFBundleVersion) is the commit count. `scripts/app-build.sh` refuses a version that does not
  start with MAJOR.MINOR.PATCH (a checkout without a version tag). The About menu item calls
  `NSApp.orderFrontStandardAboutPanel(options: [.applicationVersion: ...])` with `AimebuVersion` minus the leading `v`
  (`2.0.0-beta.2`), which Apple documents as the version text the panel shows; the build number stays the default. The Sentry SDK's
  app context takes the bundle version (`2.0.0`), while the Sentry release name is the full `aimebu-app-mac@v2.0.0-beta.2`.
  Not yet confirmed on a Mac: the About text, and what the Sentry app context shows. A plain Xcode build keeps `1.0 (1)` and `dev`.
  An untagged checkout says `v2.0.0-alpha.21+2.gabc1234` (SemVer build metadata, plus `.dirty` for uncommitted tracked changes), which
  the update check still compares as `alpha.21`. `make app-build VERSION=v2.0.0-alpha.22` builds that tag from a temporary git
  worktree, which is removed on success and on failure.
- **Sentry DSN:** the project default, or `AIMEBU_APP_SENTRY_DSN=<dsn> make app-build`; `off` or an empty value builds with no DSN
  (see Crash reports above).
- `make app-release VERSION=v2.0.0-alpha.22` is `app-build` of that tag, then `gh release upload` of the zip and the `.sha256` to the
  release of that tag in `hrubymar10/aimebu`. It never passes `--clobber`: it fails before building when the release does not exist or
  already has either asset. After a successful upload it offers to publish the Homebrew cask (below): on a terminal it asks
  `also push commit to hrubymar10/homebrew-tap? (Y/n)` (an empty answer pushes; only `n` or `no` skips), and a run without a terminal
  pushes nothing and prints the `make app-tap VERSION=<tag>` command to run later.
- `make app-tap VERSION=v2.0.0-beta.2` (`scripts/app-tap.sh`) renders, signs, commits and pushes the tap's cask for an already uploaded
  release. Before it clones anything it checks the git identity (`user.name` and `user.email`) and a signing key (`user.signingkey` in the
  keyring, or any secret key when it is unset; `gpg.format=ssh` needs `user.signingkey`; `gpg.format=x509` is refused — the cask commit
  signs with openpgp or ssh). The config is read from the aimebu checkout that holds the script, so its repo-local values win over the
  caller's global ones, and every value that is set is written into the tap clone's local config before the commit: the commit uses
  exactly what was checked. The check calls the same binary `git commit -S` will call: `gpg.program` when it is configured (a wrapper or
  gpg2 has its own keyring), otherwise `gpg`. When any check fails it prints the manual steps — the clone, the render through the
  script's own absolute path, the signed commit, the verify and the push — and pushes nothing. It takes the sha256 from the release's
  uploaded `.sha256` (with a local zip argument, as `app-build` calls it, from that zip and refuses a mismatch with the uploaded
  `.sha256`), clones `hrubymar10/homebrew-tap` into a temporary directory, writes `Casks/aimebu-app.rb`, commits it with `git commit -S`
  (`chore(aimebu-app): update to <tag>`), runs `git verify-commit HEAD`, pushes, and removes the temporary directory on every path. A cask
  already at that version and sha is a no-op. `scripts/app-tap.sh --print <version> <sha256>` prints the cask without touching anything.
- The clone and push go over `https://github.com/hrubymar10/homebrew-tap` by default, so the machine's GitHub credentials must allow a
  push to the tap (a credential helper or `GH_TOKEN`-based `gh auth setup-git`); `AIMEBU_TAP_REMOTE=ssh://git@github.com/hrubymar10/homebrew-tap.git`
  switches both to SSH instead.
- The cask installs the release asset `aimebu-app-mac-<tag>.zip` and is updated on every release with no manual tap edit. It declares
  `depends_on macos: :sonoma` for the app's `MACOSX_DEPLOYMENT_TARGET = 14.0` (`xcode/aimebu.xcodeproj/project.pbxproj:429`, the
  aimebu target's Release configuration), and its `zap` deletes the app's sandbox container `~/Library/Containers/cz.hrubymar10.aimebu`
  plus its saved state: the app is sandboxed (`com.apple.security.app-sandbox`, `xcode/aimebu/Aimebu.entitlements:5`) and its
  `UserDefaults.standard` preferences plist lives inside that container (`xcode/aimebu/Model/AppModel.swift:30`). Its caveats tell the
  reader the app is ad-hoc signed and how to open it the first time (right-click → Open, or `xattr -d com.apple.quarantine`), and that it
  needs an aimebu server (`brew install hrubymar10/tap/aimebu`). The cask never uses `--no-quarantine` and has no postflight `xattr`
  removal: the quarantine stays until the person opens the app.
- `make test-app-tap` (part of `make test-full`, no network and no real key) runs the script against stubbed `git`, `gpg` and `gh`: the
  rendered cask against a golden file, the signed and verified commit, the single push, the no-op for an up-to-date cask, the preflight
  failures, the `gpg.program` redirection, the repo-local identity winning over the global one, the x509 refusal and the remote override.
- `make test-app-build` (part of `make test-full`, no Xcode needed) runs the script against stubbed `xcodebuild`, `ditto` and `gh`:
  version derivation, the DSN override, the temporary worktree, the zip layout, the `app-release` refusals and the tap-offer flow. Only a
  Mac proves the build itself.

## Never on the main thread: the Keychain, alerts and sound

aimebu-app waits for nothing on the main thread. Two things wait for the person — the Keychain, when macOS asks for access (it does
after a rebuild changes the code signature), and an alert — and a third waits for the hardware: `AVAudioPlayer.play()` waits for the
audio device to start (an AudioQueue start). So:

- **Keychain:** every pin read or write the UI makes goes through `OffMain` (`xcode/Shared/CertificatePin.swift`): the web view's
  certificate challenge (`PinPolicy.answerOffMain`, the completion handler is called afterwards, which WebKit allows), the pinned
  fingerprint shown in Settings, Reset pin and Trust and pin. The preflight check runs on its URLSession's background queue. Nothing
  outside `CertificatePin.swift` calls `SecItem*`.
- **Alerts:** the update alert and the first-launch crash-report prompt are sheets on the app window (`AlertPresenter`,
  `xcode/aimebu/Native/AlertPresenter.swift`), awaited through a continuation; before the app has a window the prompt waits for the
  first one. The buttons and what they save are unchanged (`UpdateChoice`, `SentryConsent(modalResponse:)` in `xcode/Shared/AlertChoice.swift`).
- **Sound:** the web view's `sound` message arrives on the main thread and only hops to the player's own serial queue; `SoundPlayer`
  (`xcode/Shared/SoundPlayer.swift`) prepares and starts the playback there. The player is kept for the whole playback, and a second
  sound while one plays replaces it: the newer notification is the one the person should hear.
- `scripts/test-app-source.sh` (part of `make test-app-build`, so of `make test-full`) fails on any modal-run alert call, any Keychain
  call outside `CertificatePin.swift`, any synchronous pin call from the app's UI code, and any bare `.play()` outside
  `SoundPlayer.swift`. The thread behaviour has Swift tests in
  `xcode/aimebuTests/MainThreadTests.swift` (run on a Mac: Cmd+U, or the `xcodebuild ... test` lines above).

## Shortcuts

- Cmd+, opens the page's Settings (the shell's server settings while the page is not loaded). Cmd+Shift+, opens the shell's server
  settings (the macOS menu item **Server…**).
- Cmd+R reloads the page through **View → Reload** on aimebu-app-mac (`AppCommands.reload`,
  `xcode/aimebu/aimebuApp.swift`). AppKit matches a menu key equivalent before the responder chain, so the web view does not swallow it
  while it has the keyboard; the page's own key handling takes Cmd+W (`web/js/native-bridge.js:57`) and Cmd+F/Cmd+G
  (`web/js/scroll-anchor.js:59`), never Cmd+R. aimebu-app-ios does not receive this item from the same scene: the scene's `.commands`
  block is macOS-only (`xcode/aimebu/aimebuApp.swift`), and its hardware-keyboard shortcuts are the hidden buttons in
  `xcode/aimebu/UI/ContentView.swift`.
- Cmd+W closes the open dialog or sheet; on macOS it closes the window only when nothing was open. Esc closes the topmost dialog.

## What the page tells the app (the bridge)

The app loads `https://host/?native=ios|ipados|macos`. In that mode (`web/js/native-bridge.js`) the page marks `<body>` with
`native` and `native-<platform>`, never uses the browser Notification API or its audio element, and posts to
`window.webkit.messageHandlers`:

| Handler | Body | The app |
| --- | --- | --- |
| `notify` | `{title, body, room, msg_id?, inbox?, tag?}` | shows a local notification, in the foreground too; tapping it opens the Inbox on the item when `inbox` is present (`inb_…` stored items and synthetic `usage_alert_…` alerts both route; a pool_change, recovery, usage or delivery item has no card in its room), else its room and jumps to the message when present |
| `sound` | `{sound_id, volume}` | plays the bundled sound (`builtin:chime/ding/beep/knock`; an upload plays the chime) |
| `badge` | `{count}` | shows the number of open Inbox items on the Dock icon (macOS only); 0 clears it, and the shell clears it too whenever it loads a server anew |

A missing handler does nothing and raises no JavaScript error. The badge count is the app-wide Inbox adapter's job (`web/js/pages/inbox/page.js`), so it updates wherever the person is, not only while the Inbox is open; a sign-out resets the adapter, which posts 0 and clears. WKWebView has no Badging API, so the page uses the `badge` handler in the app and the browser Badging API everywhere else (`web/js/app-badge.js`). The page's browser-notification bar and permission button never appear in the app. The app calls `window.aimebuNativeOpenSettings()` (it opens Settings only with a signed-in session) and
`window.aimebuNativeCloseModal()` (it closes the dialog on top) for its menu items, `Cmd+,` being the page's own shortcut, `window.aimebuNativeOpenRoom(roomID, messageID)` after a message-notification tap and `window.aimebuNativeOpenInboxItem(itemID)` after an Inbox-item notification tap (the page opens the Inbox on that item).
The room request waits for the workspace to load on a cold start, and so does the Inbox item's. A tap the page cannot take yet (the page has not loaded, or its bridge script has not run) is kept and delivered at the page's next load, and the page's hook answers with a Boolean saying it took the tap. When the page's web content process ends while the app is in the background, the shell keeps the tap, reloads the page on its own up to a bounded number of times and shows its failure overlay with a Retry button once it will not reload again. On macOS the tap goes through one resolved pair: the shell brings the window of the view it delivers through to the front and navigates that same view, so a tap never navigates a background window, and closing the newest window leaves a surviving one reachable. Only a tap routes: dismissing or clearing a notification completes the response without activating the app or opening its target. The shell's notification route accepts both stored `inb_…` Inbox-item IDs and synthetic `usage_alert_…` usage-alert IDs, keeping the same separator and whitespace validation and falling back to the room for malformed targets. Without `?native=` the page behaves exactly as in a browser.
On iOS and iPadOS the web view extends to the screen edges; native mode adds `viewport-fit=cover` and applies the system insets to the
top bar, bottom tabs and side panels. Browser and macOS layout is unchanged. On every platform the page as a whole does not scroll or bounce (the web view's elasticity is switched off as well, as far as the API allows), so a scroll moves only the panes inside it.

The web page's image attachments keep their in-page viewer. File attachments and room exports download through WebKit: macOS asks where
to save with a save panel; iOS and iPadOS open the system share sheet after the download completes, where the file can be saved or shared.

## Limits, and where APNs would plug in

Notifications are local: the page raises them while its connection to the server is open. On iOS the system suspends the app soon after
it leaves the screen and the WebSocket closes, so **in the background the iOS app does not notify**; macOS keeps running and does. A

For background delivery on iOS the server would push through APNs (a paid developer account and an APNs key): register a device token
from `AppDelegate` (`UIApplication.registerForRemoteNotifications`), send it to a new server endpoint that stores it per person, and have
the server send a push where it now raises an inbox item or a message that addresses someone. Nothing of that exists here; the `notify`
handler would stay for the foreground.
