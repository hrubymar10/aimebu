#!/usr/bin/env bash
# Source rules for aimebu-app that a Linux machine can check (no Xcode): nothing in the app may block the main thread on a Keychain
# call or a modal alert. The Swift tests of the replacements run on a Mac (xcode/aimebuTests).
#   1. No NSAlert.runModal(): it runs a nested loop on the main actor until the person answers. Alerts are sheets (AlertPresenter).
#   2. No Keychain call outside xcode/Shared/CertificatePin.swift: SecItemCopyMatching waits for the person when macOS asks for
#      Keychain access (after a rebuild changes the code signature), so it must never run on the main thread.
#   3. The app's views and the web view's challenge handler use the off-main PinPolicy calls (answerOffMain, pinnedOffMain, pinOffMain,
#      resetOffMain), never the synchronous ones. The preflight check's URLSession delegate runs on a background queue and may call answer.
#   4. No bare .play() outside xcode/Shared/SoundPlayer.swift: AVAudioPlayer.play() waits for the audio device to start (an AudioQueue
#      start), so SoundPlayer prepares and starts the playback on its own serial queue; its own player.play() is the one allowed site.
#   5. The About menu item passes the full release name (UpdateChecker.currentVersion) as .applicationVersion, because the bundle's
#      CFBundleShortVersionString carries only the numeric core (scripts/app-build.sh).
#   6. The read-only absolute-path entitlement lists exactly <root>/Caskroom/aimebu-app/ for each HomebrewCask.roots entry, each with a
#      trailing slash: Apple treats an entry without one as a single file, so the sandbox would deny the cask directory.
#   7. The View menu carries Reload on Cmd+R (AppCommands.reload) and its action calls AppModel.reload(); the menu key equivalent is
#      matched before the responder chain, which is why the focused web view does not swallow it. A menu command's action needs the
#      SwiftUI scene, so this is checked here; xcode/aimebuTests/AppCommandTests.swift checks the descriptor's title, key and modifier.
set -euo pipefail
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root="$(cd "$(dirname "$0")/.." && pwd)"
cd "$root"
fail=0
# The file list comes from find, not grep --include: the BusyBox grep of a container has no --include, and an option error must never
# read as "no hits" (grep exits 1 for no match and 2 for an error; only 1 is accepted here).
swift_grep() { # swift_grep <grep -E pattern> <directory>
    local files=() file status=0
    while IFS= read -r file; do files+=("$file"); done < <(find "$2" -name '*.swift')
    [ "${#files[@]}" -gt 0 ] || { echo "test-app-source: no Swift sources under $2" >&2; exit 1; }
    grep -nE -e "$1" "${files[@]}" || status=$?
    [ "$status" = 0 ] || [ "$status" = 1 ] || { echo "test-app-source: grep failed ($status)" >&2; exit 1; }
}
[ "$(find xcode -name '*.swift' | wc -l)" -ge 10 ] || { echo "test-app-source: no Swift sources found under xcode/" >&2; exit 1; }
report() { echo "test-app-source: $1" >&2; echo "$2" >&2; fail=1; }

hits="$(swift_grep 'runModal' xcode)"
[ -z "$hits" ] || report "NSAlert.runModal() blocks the main actor; present a sheet with AlertPresenter instead:" "$hits"

# Captured first, filtered afterwards: a grep error (status 2 or more) stops the script here, and only the filter's "nothing left" (1) passes.
keychain="$(swift_grep 'SecItem' xcode)"
hits="$(printf '%s\n' "$keychain" | grep -v '^xcode/Shared/CertificatePin.swift:' || [ "$?" = 1 ])"
[ -z "$hits" ] || report "a Keychain call outside xcode/Shared/CertificatePin.swift:" "$hits"

hits="$(swift_grep '\.pins\.(answer|pin|reset|pinned)\(' xcode/aimebu)"
[ -z "$hits" ] || report "a synchronous pin call from the app's main-thread code (use the OffMain variants):" "$hits"

# Captured first, filtered afterwards, as with the Keychain rule: SoundPlayer.swift's own player.play() runs on its queue and is the
# one allowed site. A no-argument .play() cannot be SoundPlayer's play(soundID:volume:), so the message handler's call passes.
# Not covered: a .play( with the closing parenthesis on the next line, and only files under xcode/ are scanned. Deliberately left
# uncovered too (they block differently or belong elsewhere): AudioServicesPlaySystemSound, AVAudioEngine.start, prepareToPlay().
plays="$(swift_grep '\.play[[:space:]]*\([[:space:]]*\)' xcode)"
hits="$(printf '%s\n' "$plays" | grep -v '^xcode/Shared/SoundPlayer.swift:' || [ "$?" = 1 ])"
[ -z "$hits" ] || report "a bare .play() outside xcode/Shared/SoundPlayer.swift (it waits for the audio device; play through SoundPlayer):" "$hits"

about="$(swift_grep 'orderFrontStandardAboutPanel\(options:[^)]*\.applicationVersion' xcode/aimebu)"
[ -n "$about" ] || report "the About menu item must call orderFrontStandardAboutPanel(options: [.applicationVersion: ...]) with the full release name:" "(no such call under xcode/aimebu)"
grep -q 'UpdateChecker.currentVersion' xcode/aimebu/aimebuApp.swift || report "the About panel must take its version from UpdateChecker.currentVersion:" "xcode/aimebu/aimebuApp.swift"

# The Reload item is wired through the shared descriptor so its title and shortcut have one definition; the Cmd+R key equivalent is a
# menu item's, so AppKit matches it before the web view's responder chain.
grep -qE 'Button\(AppCommands\.reload\.title\) \{ model\.reload\(\) \}' xcode/aimebu/aimebuApp.swift \
    || report "the View menu's Reload item must be Button(AppCommands.reload.title) { model.reload() }:" "xcode/aimebu/aimebuApp.swift"
grep -qE 'keyboardShortcut\(AppCommands\.reload\.key, modifiers: AppCommands\.reload\.modifiers\)' xcode/aimebu/aimebuApp.swift \
    || report "the Reload menu item must use AppCommands.reload's Cmd+R shortcut:" "xcode/aimebu/aimebuApp.swift"
grep -qE 'CommandGroup\(after: \.sidebar\)' xcode/aimebu/aimebuApp.swift \
    || report "the Reload item belongs in the View menu (CommandGroup(after: .sidebar)):" "xcode/aimebu/aimebuApp.swift"
grep -qE 'static let reload = AppCommand\(title: "Reload", key: "r", modifiers: \.command\)' xcode/Shared/AppCommand.swift \
    || report "AppCommands.reload must be Reload on Cmd+R:" "xcode/Shared/AppCommand.swift"

ent=xcode/aimebu/Aimebu.entitlements
key=com.apple.security.temporary-exception.files.absolute-path.read-only
roots="$(sed -n 's/.*static let roots = \[\(.*\)\].*/\1/p' xcode/Shared/HomebrewCask.swift | tr -d '" ' | tr ',' '\n')"
want="$(printf '%s\n' "$roots" | sed '/^$/d;s|$|/Caskroom/aimebu-app/|')"
have="$(awk -v k="$key" 'index($0,k){f=1;next} f&&/<array>/{a=1;next} a&&/<\/array>/{exit} a{gsub(/^[ \t]*<string>|<\/string>[ \t]*$/,"");print}' "$ent")"
[ -n "$want" ] || report "no HomebrewCask.roots found in xcode/Shared/HomebrewCask.swift:" "(parse failed)"
[ "$(printf '%s\n' "$have" | sort)" = "$(printf '%s\n' "$want" | sort)" ] || report "$ent must list exactly these cask directories (each ends with /):" "want: $(echo $want) / have: $(echo $have)"

[ "$fail" = 0 ] || exit 1
echo "test-app-source: ok"
