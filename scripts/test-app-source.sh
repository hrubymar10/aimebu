#!/usr/bin/env bash
# Source rules for aimebu-app that a Linux machine can check (no Xcode): nothing in the app may block the main thread on a Keychain
# call or a modal alert. The Swift tests of the replacements run on a Mac (xcode/aimebuTests).
#   1. No NSAlert.runModal(): it runs a nested loop on the main actor until the person answers. Alerts are sheets (AlertPresenter).
#   2. No Keychain call outside xcode/Shared/CertificatePin.swift: SecItemCopyMatching waits for the person when macOS asks for
#      Keychain access (after a rebuild changes the code signature), so it must never run on the main thread.
#   3. The app's views and the web view's challenge handler use the off-main PinPolicy calls (answerOffMain, pinnedOffMain, pinOffMain,
#      resetOffMain), never the synchronous ones. The preflight check's URLSession delegate runs on a background queue and may call answer.
set -euo pipefail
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

[ "$fail" = 0 ] || exit 1
echo "test-app-source: ok"
