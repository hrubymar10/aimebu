#!/usr/bin/env bash
# Publish the aimebu-app cask to the Homebrew tap: render Casks/aimebu-app.rb for a release whose
# aimebu-app-mac-<tag>.zip is already uploaded, commit it signed, verify the signature and push. See
# docs/apple.md, "Building and releasing aimebu-app-mac".
#
#   make app-tap VERSION=v2.0.0-beta.2       the cask for that release (the zip must already be uploaded)
#   make app-release VERSION=v2.0.0-beta.2   uploads the zip, then offers the same push (scripts/app-build.sh)
#
# Without a second argument the sha256 comes from the release's uploaded .sha256 asset; with one (a local
# aimebu-app-mac-<tag>.zip path, how scripts/app-build.sh calls this) it comes from that zip and must match the
# uploaded .sha256. scripts/app-tap.sh --print <version> <sha256> only prints the cask.
# AIMEBU_RELEASE_REPO (default hrubymar10/aimebu), AIMEBU_TAP_REPO (default hrubymar10/homebrew-tap) and
# AIMEBU_TAP_REMOTE (default https://github.com/$AIMEBU_TAP_REPO; an ssh URL works too) name the
# repositories. Test hooks: GIT, GPG and GH replace the tools (scripts/test-app-tap.sh stubs them).
set -euo pipefail

usage() {
    echo "usage: scripts/app-tap.sh [--print <version> <sha256> | <tag> [aimebu-app-mac-<tag>.zip]]" >&2
    exit 2
}

die() { echo "app-tap: $*" >&2; exit 1; }

git_bin="${GIT:-git}"
gh_bin="${GH:-gh}"
gh_repo="${AIMEBU_RELEASE_REPO:-hrubymar10/aimebu}"
tap_repo="${AIMEBU_TAP_REPO:-hrubymar10/homebrew-tap}"
tap_remote="${AIMEBU_TAP_REMOTE:-https://github.com/$tap_repo.git}"
# This script's absolute path, for the manual steps (the person may run them from anywhere).
script_path="$(cd "$(dirname "$0")" && pwd)/$(basename "$0")"
# The aimebu checkout that holds this script: its repo-local git config is what the release was made
# with, so the preflight and the tap commit must use it, not the caller's cwd or the clone's config.
script_dir="$(cd "$(dirname "$script_path")" && pwd -P)"
source_repo="$(cd "$script_dir/.." && pwd -P)"
# The directory git creates for `git clone $tap_remote` (basename of the URL without .git), for the
# manual steps' `cd`.
tap_dir="$(basename "$tap_remote" .git)"
case "$tap_dir" in
    http://*|https://*|ssh://*|git@*) tap_dir="${tap_dir##*/}" ;;
esac

manual_steps() {
    cat <<MANUAL
app-tap: manual steps:
  git clone $tap_remote && cd $tap_dir
  bash $script_path --print <version> <sha256> > Casks/aimebu-app.rb
  git add Casks/aimebu-app.rb
  git commit -S -m 'chore(aimebu-app): update to v<version>'
  git verify-commit HEAD && git push
MANUAL
}

# The cask. Bash expands only what it knows ($gh_repo); the Ruby interpolation `#{version}` stays literal.
render_cask() { # render_cask <version without v> <sha256>
    cat <<CASK
cask "aimebu-app" do
  version "$1"
  sha256 "$2"

  url "https://github.com/$gh_repo/releases/download/v#{version}/aimebu-app-mac-v#{version}.zip"
  name "aimebu"
  desc "Self-hosted chat for teams of AI coding agents (macOS app)"
  homepage "https://github.com/$gh_repo"

  livecheck do
    url "https://api.github.com/repos/$gh_repo/releases?per_page=30"
    regex(/aimebu-app-mac-v?(\d+(?:\.\d+)+[-a-z0-9.]*)\.zip/i)
    strategy :page_match
  end

  depends_on macos: ">= :sonoma"

  app "aimebu.app"

  caveats <<~EOS
    Ad-hoc signed, not notarized: Gatekeeper blocks the first launch.
    After installing, right-click aimebu.app in /Applications and choose
    Open (once), or run \`xattr -d com.apple.quarantine /Applications/aimebu.app\`.

    The app shows an aimebu server's web UI; it needs a running server:
      brew install hrubymar10/tap/aimebu
  EOS

  # The app is sandboxed, so its UserDefaults preferences plist lives inside the container.
  zap trash: [
    "~/Library/Containers/cz.hrubymar10.aimebu",
    "~/Library/Saved Application State/cz.hrubymar10.aimebu.savedState",
  ]
end
CASK
}

if [ "${1:-}" = "--print" ]; then
    [ $# -eq 3 ] || usage
    [[ "$2" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] || usage
    [[ "$3" =~ ^[0-9a-f]{64}$ ]] || die "--print needs a 64-hex sha256, not '$3'"
    render_cask "$2" "$3"
    exit 0
fi

tag="${1:-${VERSION:-}}"
[ -n "$tag" ] || usage
zip="${2:-}"
if [ -n "$zip" ]; then
    [ -f "$zip" ] || die "no such zip: $zip"
    zip="$(cd "$(dirname "$zip")" && pwd)/$(basename "$zip")"
fi

[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]] \
    || die "the tag must look like v2.0.0 or v2.0.0-beta.2, not '$tag'"

# Everything checked before the clone, so a wrong VERSION or a missing key fails in seconds and pushes nothing.
# The config is read from the checkout that holds this script: its repo-local identity and signing setup
# differ from the caller's cwd and from the tap clone, and the commit below must use exactly what is
# checked here, so every value that is set is written into the tap clone's local config.
cfg() { "$git_bin" -C "$source_repo" config --get "$1" 2>/dev/null || true; }
name="$(cfg user.name)"
email="$(cfg user.email)"
if [ -z "$name" ] || [ -z "$email" ]; then
    echo "app-tap: no git identity (user.name and user.email) is configured in $source_repo; push nothing." >&2
    manual_steps >&2
    die "set a git identity first"
fi

format="$(cfg gpg.format)"
program="$(cfg gpg.program)"
key="$(cfg user.signingkey)"
case "$format" in
    ""|openpgp) ;;
    ssh) ;;
    *)
        echo "app-tap: gpg.format is '$format'; x509 signing is not supported by app-tap; sign with openpgp or ssh." >&2
        manual_steps >&2
        die "set gpg.format to openpgp (the default) or ssh"
        ;;
esac
# The preflight must check the same binary `git commit -S` calls: gpg.program redirects git to another
# gpg (a wrapper, gpg2, Homebrew's), whose keyring differs. The GPG hook replaces it in the tests.
signer="${GPG:-${program:-gpg}}"
if [ "$format" = ssh ]; then
    if [ -z "$key" ]; then
        echo "app-tap: gpg.format is ssh but user.signingkey is not set; push nothing." >&2
        manual_steps >&2
        die "set user.signingkey to the SSH key git should sign with"
    fi
else
    if [ -n "$key" ]; then
        "$signer" --list-secret-keys "$key" >/dev/null 2>&1 \
            || { echo "app-tap: the signing key '$key' has no secret key; push nothing." >&2; manual_steps >&2; die "import or choose another signing key"; }
    else
        "$signer" --list-secret-keys --with-colons 2>/dev/null | grep -q '^sec' \
            || { echo "app-tap: no signing key (user.signingkey is unset and the keyring is empty); push nothing." >&2; manual_steps >&2; die "configure a signing key first"; }
    fi
fi

if command -v sha256sum >/dev/null 2>&1; then
    checksum=(sha256sum)
elif command -v shasum >/dev/null 2>&1; then
    checksum=(shasum -a 256)
else
    die "sha256sum or shasum is required"
fi

tmp="$(mktemp -d "${TMPDIR:-/tmp}/aimebu-app-tap.XXXXXXXX")"
cleanup() { rm -rf "$tmp"; }
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

version="${tag#v}"
zip_name="aimebu-app-mac-$tag.zip"
sha_name="$zip_name.sha256"

"$gh_bin" release download "$tag" --repo "$gh_repo" --pattern "$sha_name" --dir "$tmp" \
    || die "could not download $sha_name from release $tag in $gh_repo; upload it first with make app-release VERSION=$tag"
uploaded="$(awk 'NR==1 {print $1; exit}' "$tmp/$sha_name")"
[[ "$uploaded" =~ ^[0-9a-f]{64}$ ]] || die "$sha_name does not name a sha256: $uploaded"

if [ -n "$zip" ]; then
    local_sha="$(cd "$(dirname "$zip")" && "${checksum[@]}" "$(basename "$zip")" | awk '{print $1}')"
    [ "$local_sha" = "$uploaded" ] \
        || die "the local zip's sha256 ($local_sha) differs from the uploaded $sha_name ($uploaded)"
    sha="$local_sha"
else
    sha="$uploaded"
fi

"$git_bin" clone --quiet "$tap_remote" "$tmp/tap" \
    || { echo "app-tap: could not clone $tap_remote; push nothing." >&2; manual_steps >&2; die "fix the clone and retry"; }

cask="$tmp/tap/Casks/aimebu-app.rb"
if [ -f "$cask" ]; then
    current_version="$(sed -n 's/^[[:space:]]*version "\(.*\)"$/\1/p' "$cask" | head -1)"
    current_sha="$(sed -n 's/^[[:space:]]*sha256 "\(.*\)"$/\1/p' "$cask" | head -1)"
    if [ "$current_version" = "$version" ] && [ "$current_sha" = "$sha" ]; then
        echo "app-tap: the tap's cask is already at $tag with sha256 $sha; nothing to do"
        exit 0
    fi
fi

mkdir -p "$tmp/tap/Casks"
render_cask "$version" "$sha" > "$cask"
message="chore(aimebu-app): update to $tag

Point the cask at the release asset aimebu-app-mac-$tag.zip.
depends_on macos: '>= :sonoma' follows the app's MACOSX_DEPLOYMENT_TARGET
= 14.0 (xcode/aimebu.xcodeproj/project.pbxproj:429). The zap deletes the
app's sandbox container, where its UserDefaults.standard preferences
plist lives (xcode/aimebu/Aimebu.entitlements:5,
xcode/aimebu/Model/AppModel.swift:30).

Rendered by: scripts/app-tap.sh --print $version $sha"

# The commit uses exactly what the preflight checked: the checkout's identity and signing setup, written
# into the tap clone's local config so a global or system value cannot win (the clone has no repo-local
# config of its own and does not read the aimebu checkout's). Each value is one quoted argument: a name
# with a space must not word-split. Every write is checked: a silent failure here would leave the commit
# on the wrong identity or signing key.
"$git_bin" -C "$tmp/tap" config user.name "$name" || die "git config user.name failed"
"$git_bin" -C "$tmp/tap" config user.email "$email" || die "git config user.email failed"
if [ -n "$key" ]; then "$git_bin" -C "$tmp/tap" config user.signingkey "$key" || die "git config user.signingkey failed"; fi
if [ -n "$format" ]; then "$git_bin" -C "$tmp/tap" config gpg.format "$format" || die "git config gpg.format failed"; fi
if [ -n "$program" ]; then "$git_bin" -C "$tmp/tap" config gpg.program "$program" || die "git config gpg.program failed"; fi

"$git_bin" -C "$tmp/tap" add Casks/aimebu-app.rb
"$git_bin" -C "$tmp/tap" commit --quiet -S -m "$message" \
    || { echo "app-tap: the signed commit failed; push nothing." >&2; manual_steps >&2; die "fix the signing and retry with make app-tap VERSION=$tag"; }
"$git_bin" -C "$tmp/tap" verify-commit HEAD \
    || { echo "app-tap: git verify-commit refused the commit; push nothing." >&2; manual_steps >&2; die "check the signing setup and retry with make app-tap VERSION=$tag"; }
"$git_bin" -C "$tmp/tap" push --quiet origin HEAD \
    || { echo "app-tap: the push failed; the tap is unchanged. Retry with make app-tap VERSION=$tag." >&2; die "the push failed"; }
echo "app-tap: pushed Casks/aimebu-app.rb for $tag to $tap_repo"
