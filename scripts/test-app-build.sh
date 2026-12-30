#!/usr/bin/env bash
# Checks scripts/app-build.sh with xcodebuild, ditto and gh replaced by stubs, in a throwaway git repository: version derivation, the DSN
# override, the temporary worktree for VERSION= (removed on success and on failure), the zip layout check, the app-release refusals, and
# the post-upload tap-offer flow (scripts/app-tap.sh itself is scripts/test-app-tap.sh's subject).
# It cannot prove that Xcode builds the app: the literal `make app-build` on a Mac does that.
set -euo pipefail
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root="$(cd "$(dirname "$0")/.." && pwd)"
# Canonical (pwd -P): macOS TMPDIR ends in a slash and sits under the /var symlink, and the path is compared as a string below.
tmp="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/aimebu-test-app-build.XXXXXXXX")" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/home" GIT_CONFIG_GLOBAL="$tmp/gitconfig" GIT_CONFIG_NOSYSTEM=1
mkdir -p "$HOME"
git config --global user.name test
git config --global user.email test@example.invalid
git config --global init.defaultBranch main
git config --global commit.gpgsign false

fail() { echo "test-app-build: FAIL: $*" >&2; exit 1; }
expect_fail() { # expect_fail <message fragment> <command...>
    local fragment="$1"; shift
    if out="$("$@" 2>&1)"; then fail "expected failure containing '$fragment', but it succeeded: $out"; fi
    printf '%s' "$out" | grep -Fq -- "$fragment" || fail "expected '$fragment' in: $out"
}

bin="$tmp/bin"; mkdir "$bin"
cat > "$bin/xcodebuild" <<'SH'
#!/bin/sh
# Stub: records its directory and arguments, and makes an app bundle where -derivedDataPath says.
pwd -P > "$STUB_DIR/xcodebuild.cwd"
printf '%s\n' "$@" > "$STUB_DIR/xcodebuild.args"
[ -z "${XCODEBUILD_FAIL:-}" ] || { echo "stub xcodebuild failed" >&2; exit 65; }
while [ "$#" -gt 0 ]; do [ "$1" = -derivedDataPath ] && dd="$2"; shift; done
mkdir -p "$dd/Build/Products/Release/aimebu.app/Contents/MacOS"
echo bin > "$dd/Build/Products/Release/aimebu.app/Contents/MacOS/aimebu"
SH
cat > "$bin/ditto" <<'SH'
#!/bin/sh
# Stub for `ditto -c -k --keepParent aimebu.app dest.zip`: a zip whose entries start with aimebu.app/ (DITTO_BAD adds a stray entry).
exec python3 -I - "$@" <<'PY'
import os, sys, zipfile
args = sys.argv[1:]
assert args[:3] == ["-c", "-k", "--keepParent"], args
src, dest = args[3], args[4]
with zipfile.ZipFile(dest, "w") as z:
    z.writestr(os.path.basename(src) + "/", "")
    for base, dirs, files in os.walk(src):
        for d in dirs:
            z.writestr(os.path.join(os.path.basename(src), os.path.relpath(os.path.join(base, d), src)) + "/", "")
        for f in files:
            p = os.path.join(base, f)
            z.write(p, os.path.join(os.path.basename(src), os.path.relpath(p, src)))
    if os.environ.get("DITTO_BAD"):
        z.writestr("__MACOSX/._aimebu.app", "x")
PY
SH
cat > "$bin/gh" <<'SH'
#!/bin/sh
# Stub: `gh release view TAG ... --json assets --jq ...` lists the assets in $GH_ASSETS (missing file: no such release);
# `gh release upload` records its arguments.
printf '%s\n' "$*" >> "$STUB_DIR/gh.calls"
case "$1 $2" in
"release view") [ -f "${GH_ASSETS:-/nonexistent}" ] || { echo "release not found" >&2; exit 1; }; cat "$GH_ASSETS" ;;
"release upload") printf '%s\n' "$@" > "$STUB_DIR/gh.upload" ;;
*) exit 2 ;;
esac
SH
chmod +x "$bin/xcodebuild" "$bin/ditto" "$bin/gh"
export XCODEBUILD="$bin/xcodebuild" DITTO="$bin/ditto" GH="$bin/gh" STUB_DIR="$tmp/stub"
mkdir "$STUB_DIR"
unset AIMEBU_APP_SENTRY_DSN VERSION DITTO_BAD XCODEBUILD_FAIL GH_ASSETS || true

# A repository holding a copy of the script and a fake project, tagged, with one commit after the tag.
repo="$tmp/repo"; mkdir -p "$repo/scripts" "$repo/xcode/aimebu.xcodeproj"
cp "$root/scripts/app-build.sh" "$repo/scripts/app-build.sh"
echo p > "$repo/xcode/aimebu.xcodeproj/project.pbxproj"
git -C "$repo" init -q
git -C "$repo" add xcode
git -C "$repo" commit -q -m one
git -C "$repo" tag -a v2.0.0-alpha.1 -m tag
echo more > "$repo/xcode/more.txt"
git -C "$repo" add xcode
git -C "$repo" commit -q -m two
short="$(git -C "$repo" rev-parse --short HEAD)"
build() { (cd "$repo" && bash scripts/app-build.sh "$@"); }
worktrees() { git -C "$repo" worktree list --porcelain | grep -c '^worktree '; }
reset_stubs() { rm -f "$STUB_DIR"/*; rm -rf "$repo/dist"; }

# 1. An untagged checkout: the version is git describe in SemVer form, the zip and its checksum exist and the layout is a plain aimebu.app.
reset_stubs
build >/dev/null || fail "untagged build failed"
version="v2.0.0-alpha.1+1.g$short"
zip="$repo/dist/apple/aimebu-app-mac-v2.0.0-alpha.1-1.g$short.zip"
[ -f "$zip" ] || fail "missing $zip"
[ -f "$zip.sha256" ] || fail "missing the checksum"
(cd "$repo/dist/apple" && sha256sum -c "$(basename "$zip").sha256" >/dev/null) || fail "the checksum does not verify"
unzip -Z1 "$zip" | grep -qx 'aimebu.app/Contents/MacOS/aimebu' || fail "the zip does not hold aimebu.app/Contents/MacOS/aimebu"
[ "$(unzip -Z1 "$zip" | grep -vc '^aimebu\.app')" = 0 ] || fail "the zip has entries outside aimebu.app"
grep -Fxq "AIMEBU_APP_VERSION=$version" "$STUB_DIR/xcodebuild.args" || fail "version not passed: $(cat "$STUB_DIR/xcodebuild.args")"
grep -Fxq "MARKETING_VERSION=2.0.0" "$STUB_DIR/xcodebuild.args" || fail "marketing version not passed: $(cat "$STUB_DIR/xcodebuild.args")"
grep -Fxq "CURRENT_PROJECT_VERSION=$(git -C "$repo" rev-list --count HEAD)" "$STUB_DIR/xcodebuild.args" || fail "build number not passed: $(cat "$STUB_DIR/xcodebuild.args")"
grep -Fxq 'CODE_SIGN_IDENTITY=-' "$STUB_DIR/xcodebuild.args" || fail "not ad-hoc signed"
! grep -q AIMEBU_APP_SENTRY_DSN "$STUB_DIR/xcodebuild.args" || fail "the DSN was overridden without being asked"
grep -qE 'notar|Developer ID|ExportOptions|stapler' "$STUB_DIR/xcodebuild.args" && fail "a notarization argument slipped in"
[ "$(cat "$STUB_DIR/xcodebuild.cwd")" = "$repo" ] || fail "an untagged build must run in the checkout"

# A dirty tracked file shows in the version.
echo x >> "$repo/xcode/more.txt"
reset_stubs; build >/dev/null || fail "dirty build failed"
grep -Fxq "AIMEBU_APP_VERSION=$version.dirty" "$STUB_DIR/xcodebuild.args" || fail "dirty not in the version: $(cat "$STUB_DIR/xcodebuild.args")"
grep -Fxq "MARKETING_VERSION=2.0.0" "$STUB_DIR/xcodebuild.args" || fail "dirty not in the marketing version: $(cat "$STUB_DIR/xcodebuild.args")"
git -C "$repo" checkout -q -- xcode/more.txt

# A checkout without a version tag has no MAJOR.MINOR.PATCH to give the bundle: refused before any build.
untagged="$tmp/untagged"; mkdir -p "$untagged/scripts" "$untagged/xcode/aimebu.xcodeproj"
cp "$root/scripts/app-build.sh" "$untagged/scripts/app-build.sh"
echo p > "$untagged/xcode/aimebu.xcodeproj/project.pbxproj"
git -C "$untagged" init -q; git -C "$untagged" add xcode; git -C "$untagged" commit -q -m one
reset_stubs
expect_fail "cannot take MAJOR.MINOR.PATCH" bash -c "cd '$untagged' && bash scripts/app-build.sh"
[ ! -e "$STUB_DIR/xcodebuild.args" ] || fail "xcodebuild ran for a version without MAJOR.MINOR.PATCH"

# 2. DSN override: a value, off, and empty.
reset_stubs; AIMEBU_APP_SENTRY_DSN='https://k@localhost.invalid/1' build >/dev/null
grep -Fxq 'AIMEBU_APP_SENTRY_DSN=https://k@localhost.invalid/1' "$STUB_DIR/xcodebuild.args" || fail "the DSN override was not passed"
reset_stubs; AIMEBU_APP_SENTRY_DSN=off build >/dev/null
grep -Fxq 'AIMEBU_APP_SENTRY_DSN=off' "$STUB_DIR/xcodebuild.args" || fail "off was not passed"
reset_stubs; AIMEBU_APP_SENTRY_DSN='' build >/dev/null
grep -Fxq 'AIMEBU_APP_SENTRY_DSN=off' "$STUB_DIR/xcodebuild.args" || fail "an empty DSN did not become off"

# 3. VERSION=<tag> builds from a temporary worktree, which is gone afterwards, on success and on failure.
before="$(worktrees)"
reset_stubs; VERSION=v2.0.0-alpha.1 build >/dev/null || fail "tag build failed"
[ -f "$repo/dist/apple/aimebu-app-mac-v2.0.0-alpha.1.zip" ] || fail "no zip for the tag"
[ "$(cat "$STUB_DIR/xcodebuild.cwd")" != "$repo" ] || fail "a tag build must not run in the checkout"
grep -Fxq 'AIMEBU_APP_VERSION=v2.0.0-alpha.1' "$STUB_DIR/xcodebuild.args" || fail "tag version not passed: $(cat "$STUB_DIR/xcodebuild.args")"
grep -Fxq 'MARKETING_VERSION=2.0.0' "$STUB_DIR/xcodebuild.args" || fail "tag marketing version not passed: $(cat "$STUB_DIR/xcodebuild.args")"
grep -Fxq 'CURRENT_PROJECT_VERSION=1' "$STUB_DIR/xcodebuild.args" || fail "tag build number not passed: $(cat "$STUB_DIR/xcodebuild.args")"
[ ! -e "$(cat "$STUB_DIR/xcodebuild.cwd")" ] || fail "the temporary worktree is still there after success"
[ "$(worktrees)" = "$before" ] || fail "a worktree was left after success"
reset_stubs
expect_fail "xcodebuild failed" env VERSION=v2.0.0-alpha.1 XCODEBUILD_FAIL=1 bash -c "cd '$repo' && bash scripts/app-build.sh"
[ ! -e "$(cat "$STUB_DIR/xcodebuild.cwd")" ] || fail "the temporary worktree is still there after failure"
[ "$(worktrees)" = "$before" ] || fail "a worktree was left after failure"
[ ! -f "$repo/dist/apple/aimebu-app-mac-v2.0.0-alpha.1.zip" ] || fail "a failed build left a zip"

# 4. Bad inputs fail before any build.
reset_stubs
expect_fail "does not exist" env VERSION=v9.9.9 bash -c "cd '$repo' && bash scripts/app-build.sh"
expect_fail "VERSION must look like" env VERSION=latest bash -c "cd '$repo' && bash scripts/app-build.sh"
[ ! -e "$STUB_DIR/xcodebuild.args" ] || fail "xcodebuild ran for a bad VERSION"

# 5. A zip with an entry outside aimebu.app/ is refused.
reset_stubs
expect_fail "outside aimebu.app/" env DITTO_BAD=1 bash -c "cd '$repo' && bash scripts/app-build.sh"

# 6. app-release: needs VERSION, the release, and no existing asset; never --clobber.
reset_stubs
expect_fail "needs VERSION" bash -c "cd '$repo' && bash scripts/app-build.sh --release"
expect_fail "does not exist" env VERSION=v2.0.0-alpha.1 bash -c "cd '$repo' && bash scripts/app-build.sh --release"
[ ! -e "$STUB_DIR/xcodebuild.args" ] || fail "xcodebuild ran although the release is missing"
[ ! -e "$STUB_DIR/gh.upload" ] || fail "an upload ran for a missing release"
printf 'aimebu_2.0.0-alpha.1_darwin_arm64.tar.gz\naimebu-app-mac-v2.0.0-alpha.1.zip\n' > "$tmp/assets"
expect_fail "already has the asset aimebu-app-mac-v2.0.0-alpha.1.zip" env VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" bash -c "cd '$repo' && bash scripts/app-build.sh --release"
[ ! -e "$STUB_DIR/gh.upload" ] || fail "an upload ran over an existing asset"
printf 'aimebu-app-mac-v2.0.0-alpha.1.zip.sha256\n' > "$tmp/assets"
expect_fail "already has the asset aimebu-app-mac-v2.0.0-alpha.1.zip.sha256" env VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" bash -c "cd '$repo' && bash scripts/app-build.sh --release"
printf 'aimebu_2.0.0-alpha.1_darwin_arm64.tar.gz\n' > "$tmp/assets"
reset_stubs
VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" build --release >/dev/null || fail "release build failed"
grep -Fxq 'upload' "$STUB_DIR/gh.upload" || fail "gh release upload was not called"
grep -Fxq 'v2.0.0-alpha.1' "$STUB_DIR/gh.upload" || fail "the upload names no release"
grep -Fxq "$repo/dist/apple/aimebu-app-mac-v2.0.0-alpha.1.zip" "$STUB_DIR/gh.upload" || fail "the zip was not uploaded"
grep -Fxq "$repo/dist/apple/aimebu-app-mac-v2.0.0-alpha.1.zip.sha256" "$STUB_DIR/gh.upload" || fail "the checksum was not uploaded"
! grep -q -- '--clobber' "$STUB_DIR/gh.upload" || fail "--clobber was passed"
# The preflight ran before the build, and a build that fails never uploads.
reset_stubs
expect_fail "xcodebuild failed" env VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" XCODEBUILD_FAIL=1 bash -c "cd '$repo' && bash scripts/app-build.sh --release"
[ ! -e "$STUB_DIR/gh.upload" ] || fail "a failed build uploaded"

# 6b. After a successful upload the script offers the tap update: on a terminal it asks (Y and the empty
# answer push, n skips), a run without a terminal pushes nothing and prints the later command, and a
# failing tap update fails the script. scripts/app-tap.sh itself is scripts/test-app-tap.sh's subject.
cat > "$bin/tap-stub" <<'SH'
#!/bin/sh
# Stub for scripts/app-tap.sh: records its arguments; TAP_STUB_FAIL makes it fail.
printf '%s\n' "$*" >> "$STUB_DIR/tap.calls"
[ -z "${TAP_STUB_FAIL:-}" ] || { echo "stub app-tap failed" >&2; exit 1; }
SH
chmod +x "$bin/tap-stub"
export AIMEBU_APP_TAP_SCRIPT="$bin/tap-stub"
unset AIMEBU_APP_TAP_TTY TAP_STUB_FAIL || true
reset_stubs
out="$(VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" build --release </dev/null)" || fail "a non-interactive release failed"
printf '%s\n' "$out" | grep -Fq 'make app-tap VERSION=v2.0.0-alpha.1' || fail "the non-interactive run did not print the later command: $out"
[ ! -f "$STUB_DIR/tap.calls" ] || fail "a non-interactive run pushed the cask"
for answer in Y '' yes; do
    reset_stubs
    out="$(printf '%s\n' "$answer" | VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" AIMEBU_APP_TAP_TTY=1 build --release)" \
        || fail "the '$answer' answer failed the release"
    [ "$(cat "$STUB_DIR/tap.calls")" = "v2.0.0-alpha.1 $repo/dist/apple/aimebu-app-mac-v2.0.0-alpha.1.zip" ] \
        || fail "the '$answer' answer did not push the cask: $(cat "$STUB_DIR/tap.calls")"
    grep -Fq 'uploaded to release v2.0.0-alpha.1' <<< "$out" || fail "the upload was not reported"
done
reset_stubs
out="$(printf 'n\n' | VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" AIMEBU_APP_TAP_TTY=1 build --release)" || fail "the n answer failed"
[ ! -f "$STUB_DIR/tap.calls" ] || fail "the n answer pushed the cask"
printf '%s\n' "$out" | grep -Fq 'make app-tap VERSION=v2.0.0-alpha.1' || fail "the n answer did not print the later command"
reset_stubs
out="$(printf 'Y\n' | VERSION=v2.0.0-alpha.1 GH_ASSETS="$tmp/assets" AIMEBU_APP_TAP_TTY=1 TAP_STUB_FAIL=1 build --release 2>&1)" \
    && fail "a failing tap update did not fail the release"
printf '%s\n' "$out" | grep -Fq 'make app-tap VERSION=v2.0.0-alpha.1' || fail "a failing tap update did not print the later command"
unset AIMEBU_APP_TAP_SCRIPT

# 7. The make targets are wired to the script (no Xcode, no run).
make -C "$root" -n app-build | grep -F 'scripts/app-build.sh' | grep -vF -- '--release' >/dev/null || fail "make app-build does not run the script"
make -C "$root" -n app-release | grep -F 'scripts/app-build.sh --release' >/dev/null || fail "make app-release does not pass --release"
make -C "$root" -n app-tap | grep -F 'scripts/app-tap.sh' >/dev/null || fail "make app-tap does not run the script"

echo "test-app-build: ok"
