#!/usr/bin/env bash
# Builds aimebu-app-mac (ad-hoc signed, never notarized) into dist/apple/aimebu-app-mac-<version>.zip plus .sha256,
# and with --release uploads both to the GitHub release of VERSION. See docs/apple.md, "Building and releasing aimebu-app-mac".
#
#   make app-build                       the current checkout; the version comes from git describe
#   make app-build VERSION=v2.0.0-alpha.22   that tag, built from a temporary worktree
#   make app-release VERSION=v2.0.0-alpha.22 app-build of that tag, then gh release upload (never --clobber)
#
# AIMEBU_APP_SENTRY_DSN=<dsn> builds with that DSN; `off` or an empty value builds with none; unset keeps the project's default.
# After a successful upload the script offers to publish the cask (scripts/app-tap.sh): on a terminal it asks, otherwise it
# prints the make app-tap command to run later. Test hooks: XCODEBUILD, DITTO, GH and AIMEBU_RELEASE_REPO replace the
# tools; AIMEBU_APP_TAP_SCRIPT replaces the tap script; AIMEBU_APP_TAP_TTY=1 pretends stdin is a terminal
# (scripts/test-app-build.sh stubs them).
set -euo pipefail

release=0
case "${1:-}" in
    "") ;;
    --release) release=1 ;;
    *) echo "usage: scripts/app-build.sh [--release]" >&2; exit 2 ;;
esac

repo="$(cd "$(dirname "$0")/.." && pwd)"
xcodebuild_bin="${XCODEBUILD:-xcodebuild}"
ditto_bin="${DITTO:-ditto}"
gh_bin="${GH:-gh}"
gh_repo="${AIMEBU_RELEASE_REPO:-hrubymar10/aimebu}"
requested="${VERSION:-}"

die() { echo "app-build: $*" >&2; exit 1; }

if [ "$release" = 1 ] && [ -z "$requested" ]; then
    die "app-release needs VERSION=vX.Y.Z[-alpha.N]: the release to upload to"
fi
if [ -n "$requested" ] && [[ ! "$requested" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
    die "VERSION must look like v2.0.0 or v2.0.0-alpha.22, not '$requested'"
fi

if command -v sha256sum >/dev/null 2>&1; then
    checksum=(sha256sum)
elif command -v shasum >/dev/null 2>&1; then
    checksum=(shasum -a 256)
else
    die "sha256sum or shasum is required"
fi

# The version the app reports (Info.plist AimebuVersion). A tag is used as is. An untagged checkout turns git describe's
# v2.0.0-alpha.21-2-gabc1234[-dirty] into v2.0.0-alpha.21+2.gabc1234[.dirty]: build metadata, so the update check still
# compares it as alpha.21 and offers alpha.22.
derive_version() {
    local described
    described="$(git -C "$repo" describe --tags --always --dirty 2>/dev/null)" || die "git describe failed"
    if [[ "$described" =~ ^(.+)-([0-9]+)-g([0-9a-f]+)(-dirty)?$ ]]; then
        printf '%s+%s.g%s%s\n' "${BASH_REMATCH[1]}" "${BASH_REMATCH[2]}" "${BASH_REMATCH[3]}" "${BASH_REMATCH[4]:+.dirty}"
    else
        printf '%s\n' "$described"
    fi
}

# Everything checked before the long build, so a wrong VERSION or release fails in seconds.
if [ -n "$requested" ]; then
    git -C "$repo" rev-parse --verify --quiet "refs/tags/$requested^{commit}" >/dev/null \
        || die "tag $requested does not exist in this checkout"
fi
version="${requested:-$(derive_version)}"
# '+' is legal in a version but awkward in a file name.
file_version="${version//+/-}"
zip_name="aimebu-app-mac-$file_version.zip"
sha_name="$zip_name.sha256"

if [ "$release" = 1 ]; then
    command -v "$gh_bin" >/dev/null 2>&1 || die "the gh CLI is required for app-release"
    assets="$("$gh_bin" release view "$requested" --repo "$gh_repo" --json assets --jq '.assets[].name' 2>&1)" \
        || die "release $requested does not exist in $gh_repo (create it first); gh said: $assets"
    for name in "$zip_name" "$sha_name"; do
        if printf '%s\n' "$assets" | grep -Fxq "$name"; then
            die "release $requested already has the asset $name; app-release never replaces an asset"
        fi
    done
fi

dsn_args=()
if [ "${AIMEBU_APP_SENTRY_DSN+set}" = set ]; then
    dsn="$AIMEBU_APP_SENTRY_DSN"
    [ -n "$dsn" ] || dsn=off
    dsn_args=("AIMEBU_APP_SENTRY_DSN=$dsn")
    if [ "$dsn" = off ]; then echo "app-build: no Sentry DSN: the app reports nothing"; else echo "app-build: Sentry DSN from AIMEBU_APP_SENTRY_DSN"; fi
else
    echo "app-build: Sentry DSN: the project default"
fi

scratch="$(mktemp -d "${TMPDIR:-/tmp}/aimebu-app-build.XXXXXXXX")"
worktree=""
cleanup() {
    if [ -n "$worktree" ]; then
        git -C "$repo" worktree remove --force "$worktree" >/dev/null 2>&1 || true
        git -C "$repo" worktree prune >/dev/null 2>&1 || true
    fi
    rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

source_dir="$repo"
if [ -n "$requested" ]; then
    worktree="$scratch/tree"
    git -C "$repo" worktree add --detach "$worktree" "refs/tags/$requested" >/dev/null 2>&1 \
        || die "could not check out $requested into a temporary worktree"
    source_dir="$worktree"
fi
[ -d "$source_dir/xcode/aimebu.xcodeproj" ] || die "$source_dir has no xcode/aimebu.xcodeproj"

# CFBundleShortVersionString (MARKETING_VERSION) is documented by Apple as three period-separated integers, so it carries only the
# numeric core of the version (v2.0.0-beta.2 gives 2.0.0). The full release name reaches the person through AimebuVersion, which the
# app's About panel shows (xcode/aimebu/aimebuApp.swift). CFBundleVersion (CURRENT_PROJECT_VERSION) is the commit count of the built commit.
[[ "$version" =~ ^v?([0-9]+\.[0-9]+\.[0-9]+)([-+].*)?$ ]] || die "cannot take MAJOR.MINOR.PATCH from the version '$version'"
marketing_version="${BASH_REMATCH[1]}"
build_number="$(git -C "$source_dir" rev-list --count HEAD 2>/dev/null)" || die "git rev-list failed"
derived="$scratch/derived"
echo "app-build: building aimebu-app-mac $version (ad-hoc signed, not notarized)"
(
    cd "$source_dir"
    "$xcodebuild_bin" -project xcode/aimebu.xcodeproj -scheme aimebu -configuration Release \
        -destination 'generic/platform=macOS' -derivedDataPath "$derived" \
        CODE_SIGN_IDENTITY=- CODE_SIGN_STYLE=Manual DEVELOPMENT_TEAM= \
        "AIMEBU_APP_VERSION=$version" "MARKETING_VERSION=$marketing_version" "CURRENT_PROJECT_VERSION=$build_number" ${dsn_args[@]+"${dsn_args[@]}"} build
) || die "xcodebuild failed"

product="$derived/Build/Products/Release/aimebu.app"
[ -d "$product" ] || die "the build produced no aimebu.app at $product"

dist="$repo/dist/apple"
mkdir -p "$dist"
rm -f "$dist/$zip_name" "$dist/$sha_name"
# ditto, not zip: it keeps the bundle's symlinks, modes and extended attributes, and --keepParent makes the zip extract to a plain aimebu.app.
(cd "$derived/Build/Products/Release" && "$ditto_bin" -c -k --keepParent aimebu.app "$dist/$zip_name") || die "ditto failed"

# The zip must hold exactly one top-level entry, aimebu.app (no AppleDouble __MACOSX folder, no parent directory).
entries="$(unzip -Z1 "$dist/$zip_name")" || die "cannot list $zip_name"
[ -n "$entries" ] || die "$zip_name is empty"
if printf '%s\n' "$entries" | grep -vE '^aimebu\.app(/|$)' >/dev/null; then
    die "$zip_name has entries outside aimebu.app/: $(printf '%s\n' "$entries" | grep -vE '^aimebu\.app(/|$)' | head -3 | tr '\n' ' ')"
fi
printf '%s\n' "$entries" | grep -Fxq 'aimebu.app/' || printf '%s\n' "$entries" | grep -q '^aimebu\.app/' || die "$zip_name does not contain aimebu.app"

(cd "$dist" && "${checksum[@]}" "$zip_name" > "$sha_name")
echo "app-build: $dist/$zip_name"
echo "app-build: $dist/$sha_name"

# The zip is uploaded but the tap's cask still names the previous release; offer to publish it now (docs/apple.md).
offer_tap() {
    local tap_script="${AIMEBU_APP_TAP_SCRIPT:-$repo/scripts/app-tap.sh}"
    later() {
        echo "app-build: to publish the cask later, run:"
        echo "  make app-tap VERSION=$requested"
    }
    if [ "${AIMEBU_APP_TAP_TTY:-0}" != 1 ] && ! [ -t 0 ]; then
        echo "app-build: no terminal: skipped the tap update"
        later
        return 0
    fi
    printf 'also push commit to hrubymar10/homebrew-tap? (Y/n) '
    local answer=""
    if ! IFS= read -r answer; then
        echo "app-build: no terminal: skipped the tap update"
        later
        return 0
    fi
    case "$answer" in
        n|N|no|NO|No|nO)
            echo "app-build: skipped the tap update"
            later
            return 0
            ;;
    esac
    bash "$tap_script" "$requested" "$dist/$zip_name" || {
        echo "app-build: the tap update failed; the zip and its checksum are uploaded. To publish the cask later, run:" >&2
        echo "  make app-tap VERSION=$requested" >&2
        return 1
    }
}

if [ "$release" = 1 ]; then
    "$gh_bin" release upload "$requested" "$dist/$zip_name" "$dist/$sha_name" --repo "$gh_repo" \
        || die "gh release upload failed (nothing was replaced; the script never passes --clobber)"
    echo "app-build: uploaded to release $requested"
    offer_tap
fi
