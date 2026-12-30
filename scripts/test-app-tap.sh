#!/usr/bin/env bash
# Checks scripts/app-tap.sh with git, gpg and gh replaced by stubs, in a throwaway directory: the rendered cask, the
# signed and verified commit, the single push, the no-op for an up-to-date cask, the local-zip sha check, and the
# preflight failures. It cannot prove that GitHub accepted a real push: the literal make app-tap on the owner's Mac does that.
set -euo pipefail
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root="$(cd "$(dirname "$0")/.." && pwd)"
tmp="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/aimebu-test-app-tap.XXXXXXXX")" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/home" CODEX_HOME="$tmp/codex" CLAUDE_CONFIG_DIR="$tmp/claude" AIMEBU_CONFIG_DIR="$tmp/config"
mkdir -p "$HOME" "$CODEX_HOME" "$CLAUDE_CONFIG_DIR" "$AIMEBU_CONFIG_DIR"
bin="$tmp/bin"; mkdir "$bin"
export STUB_DIR="$tmp/stub"; mkdir "$STUB_DIR"

fail() { echo "test-app-tap: FAIL: $*" >&2; exit 1; }
expect_fail() { # expect_fail <message fragment> <command...>
    local fragment="$1"; shift
    if out="$("$@" 2>&1)"; then fail "expected failure containing '$fragment', but it succeeded: $out"; fi
    printf '%s' "$out" | grep -Fq -- "$fragment" || fail "expected '$fragment' in: $out"
}

cat > "$bin/git" <<'SH'
#!/bin/sh
# Stub: config --get answers from the environment (with -C repo for the aimebu checkout, without for
# the tap clone); clone makes a fake tap checkout; -C config writes the tap clone's local config;
# the rest records its arguments.
printf '%s\n' "$*" >> "$STUB_DIR/git.calls"
if [ "$1" = -C ]; then
    shift
    dir="$1"; shift
    case "$1" in
    config) shift  # config --get KEY | config KEY VALUE
        if [ "$1" = "--get" ]; then
            case "$2" in
            user.name) [ -n "${GIT_IDENTITY_MISSING:-}" ] && exit 1; printf '%s\n' "${GIT_LOCAL_NAME:-${GIT_GLOBAL_NAME:-Global Owner}}" ;;
            user.email) [ -n "${GIT_IDENTITY_MISSING:-}" ] && exit 1; printf '%s\n' "${GIT_LOCAL_EMAIL:-${GIT_GLOBAL_EMAIL:-global@example.invalid}}" ;;
            gpg.format) [ -n "${GIT_GPG_FORMAT:-}" ] && printf '%s\n' "$GIT_GPG_FORMAT"; exit 0 ;;
            gpg.program) [ -n "${GIT_GPG_PROGRAM:-}" ] && printf '%s\n' "$GIT_GPG_PROGRAM"; exit 1 ;;
            user.signingkey) [ -n "${GIT_SIGNING_KEY:-}" ] && printf '%s\n' "$GIT_SIGNING_KEY"; exit 0 ;;
            *) exit 1 ;;
            esac
        fi
        # Record the argv as NUL-separated per-call lines, so a value with a space is provably one argument.
        { printf '%s\0' "$1" "$2"; printf '\n'; } >> "$STUB_DIR/tap.cfg"; exit 0 ;;
    commit) printf '%s\n' "$*" > "$STUB_DIR/commit.args"; exit 0 ;;
    verify-commit) [ -n "${GIT_BADSIG:-}" ] && { echo 'gpg: BAD signature' >&2; exit 1; }; exit 0 ;;
    push) [ -n "${GIT_PUSH_FAIL:-}" ] && { echo '! [remote rejected]' >&2; exit 1; }; printf '%s\n' "$*" >> "$STUB_DIR/push.calls"; exit 0 ;;
    add) cp "$dir/Casks/aimebu-app.rb" "$STUB_DIR/cask.rendered"; exit 0 ;;
    *) echo "stub git: unexpected: $*" >&2; exit 2 ;;
    esac
fi
case "$1 $2" in
"config --get")
    case "$3" in
    user.name) [ -n "${GIT_IDENTITY_MISSING:-}" ] && exit 1; printf '%s\n' "${GIT_GLOBAL_NAME:-Global Owner}" ;;
    user.email) [ -n "${GIT_IDENTITY_MISSING:-}" ] && exit 1; printf '%s\n' "${GIT_GLOBAL_EMAIL:-global@example.invalid}" ;;
    gpg.format) [ -n "${GIT_GPG_FORMAT:-}" ] && printf '%s\n' "$GIT_GPG_FORMAT"; exit 0 ;;
    gpg.program) [ -n "${GIT_GPG_PROGRAM:-}" ] && printf '%s\n' "$GIT_GPG_PROGRAM"; exit 1 ;;
    user.signingkey) [ -n "${GIT_SIGNING_KEY:-}" ] && printf '%s\n' "$GIT_SIGNING_KEY"; exit 0 ;;
    *) exit 1 ;;
    esac ;;
"clone --quiet") printf '%s\n' "$3" >> "$STUB_DIR/clone.url"; mkdir -p "$4/Casks"; [ -z "${TAP_CURRENT:-}" ] || printf '%s\n' "$TAP_CURRENT" > "$4/Casks/aimebu-app.rb"; printf '%s\n' "$4" > "$STUB_DIR/clone.dir"; exit 0 ;;
esac
echo "stub git: unexpected: $*" >&2
exit 2
SH
cat > "$bin/gpg" <<'SH'
#!/bin/sh
# Stub: lists one secret key unless GPG_NOKEY is set.
printf '%s\n' "$*" >> "$STUB_DIR/gpg.calls"
[ -n "${GPG_NOKEY:-}" ] && exit 1
printf '%s\n' 'sec   rsa3072 2026-01-01 [SC]' 'uid   Test Owner <test@example.invalid>'
SH
cat > "$bin/gh" <<'SH'
#!/bin/sh
# Stub: `gh release download TAG --repo R --pattern NAME --dir D` writes the checksum file from $GH_SHA.
printf '%s\n' "$*" >> "$STUB_DIR/gh.calls"
case "$1 $2" in
"release download")
    [ -z "${GH_NO_RELEASE:-}" ] || { echo 'release not found' >&2; exit 1; }
    tag=""; name=""; dir=""
    while [ "$#" -gt 0 ]; do
        case "$1" in
        --repo) repo="$2"; shift 2 ;;
        --pattern) name="$2"; shift 2 ;;
        --dir) dir="$2"; shift 2 ;;
        *) tag="$1"; shift ;;
        esac
    done
    printf '%s  aimebu-app-mac-%s.zip\n' "${GH_SHA:-0000000000000000000000000000000000000000000000000000000000000000}" "$tag" > "$dir/$name"
    exit 0 ;;
*) echo "stub gh: unexpected: $*" >&2; exit 2 ;;
esac
SH
chmod +x "$bin/git" "$bin/gpg" "$bin/gh"
# A second signing program, how gpg.program redirects git (a wrapper, gpg2, Homebrew's gpg): the
# preflight must call this one and never the GPG hook when gpg.program is set.
cat > "$bin/gpg2-wrapper" <<'SH'
#!/bin/sh
printf '%s\n' "$*" >> "$STUB_DIR/gpg2.calls"
[ -n "${GPG2_NOKEY:-}" ] && exit 1
printf '%s\n' 'sec   rsa3072 2026-01-01 [SC]' 'uid   Wrapper Owner <test@example.invalid>'
SH
chmod +x "$bin/gpg2-wrapper"
export GIT="$bin/git" GPG="$bin/gpg" GH="$bin/gh"
unset VERSION GIT_IDENTITY_MISSING GIT_GLOBAL_NAME GIT_GLOBAL_EMAIL GIT_LOCAL_NAME GIT_LOCAL_EMAIL GIT_GPG_FORMAT GIT_GPG_PROGRAM GIT_SIGNING_KEY GIT_BADSIG GIT_PUSH_FAIL GPG_NOKEY GPG2_NOKEY GH_NO_RELEASE GH_SHA TAP_CURRENT AIMEBU_TAP_REMOTE || true
sha="6b651bd809388a6cc9faf556bf4c8425ead566b4c87915610c9d35fe515ff5cf"
tap() { (cd "$tmp" && bash "$root/scripts/app-tap.sh" "$@"); }
reset_stubs() { rm -rf "$STUB_DIR"; mkdir "$STUB_DIR"; }

# 1. --print renders the cask, and it matches the golden file.
reset_stubs
tap --print 2.0.0-beta.2 "$sha" > "$tmp/rendered.rb" || fail "--print failed"
diff -u "$root/scripts/testdata/app-tap-cask.rb" "$tmp/rendered.rb" > "$tmp/rendered.diff" || {
    cat "$tmp/rendered.diff" >&2; fail "the rendered cask differs from scripts/testdata/app-tap-cask.rb"; }
expect_fail "needs a 64-hex sha256" tap --print 2.0.0-beta.2 nothex
expect_fail "usage:" tap --print 2.0.0-beta.2

# 2. Happy path: the sha comes from the release, the commit is signed and verified, and the push happens once.
reset_stubs
GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null || fail "the tap run failed"
[ -f "$STUB_DIR/clone.dir" ] || fail "the tap was not cloned"
cask="$(cat "$STUB_DIR/cask.rendered")"
printf '%s\n' "$cask" | grep -Fq "version \"2.0.0-beta.2\"" || fail "the cask has the wrong version"
printf '%s\n' "$cask" | grep -Fq "sha256 \"$sha\"" || fail "the cask has the wrong sha256"
grep -Fq 'chore(aimebu-app): update to v2.0.0-beta.2' "$STUB_DIR/commit.args" || fail "the commit message is wrong: $(cat "$STUB_DIR/commit.args")"
grep -Fq -- '-S' "$STUB_DIR/commit.args" || fail "the commit was not signed"
verify_line="$(grep -n 'verify-commit' "$STUB_DIR/git.calls" | cut -d: -f1)"
push_line="$(grep -n 'push' "$STUB_DIR/git.calls" | cut -d: -f1)"
[ -n "$verify_line" ] && [ -n "$push_line" ] && [ "$verify_line" -lt "$push_line" ] || fail "verify-commit must run before push"
[ "$(grep -c ' push' "$STUB_DIR/git.calls")" = 1 ] || fail "expected one push: $(cat "$STUB_DIR/git.calls")"
[ "$(grep -c 'release download' "$STUB_DIR/gh.calls")" = 1 ] || fail "expected one gh release download"
grep -Fq -- '--pattern aimebu-app-mac-v2.0.0-beta.2.zip.sha256' "$STUB_DIR/gh.calls" || fail "the uploaded .sha256 was not downloaded"
! grep -Fq -- '--pattern aimebu-app-mac-v2.0.0-beta.2.zip --dir' "$STUB_DIR/gh.calls" || fail "the whole zip was downloaded"

# 3. A local zip: its sha256 must match the uploaded .sha256, and it decides the cask.
reset_stubs
zip="$tmp/aimebu-app-mac-v2.0.0-beta.2.zip"
printf 'zip-bytes' > "$zip"
if command -v sha256sum >/dev/null 2>&1; then zip_sha="$(sha256sum "$zip" | awk '{print $1}')"; else zip_sha="$(shasum -a 256 "$zip" | awk '{print $1}')"; fi
GH_SHA="$zip_sha" tap v2.0.0-beta.2 "$zip" >/dev/null || fail "the local-zip run failed"
grep -Fq "sha256 \"$zip_sha\"" "$STUB_DIR/cask.rendered" || fail "the cask does not carry the local zip's sha256"
reset_stubs
GH_SHA="$sha" expect_fail "differs from the uploaded" tap v2.0.0-beta.2 "$zip"
[ ! -f "$STUB_DIR/clone.dir" ] || fail "a sha mismatch cloned the tap"
reset_stubs
expect_fail "no such zip" tap v2.0.0-beta.2 /nonexistent.zip

# 4. Bad inputs fail before anything runs.
reset_stubs
expect_fail "must look like" env VERSION=latest bash -c "cd '$tmp' && bash '$root/scripts/app-tap.sh'"
expect_fail "usage:" tap
[ ! -f "$STUB_DIR/clone.dir" ] && [ ! -f "$STUB_DIR/gh.calls" ] || fail "a bad tag ran the preflight's aftermath"
reset_stubs
GH_NO_RELEASE=1 VERSION=v2.0.0-beta.2 expect_fail "could not download" tap
[ ! -f "$STUB_DIR/clone.dir" ] || fail "a missing release still cloned the tap"

# 5. The preflight fails before the clone when the identity or the signing key is missing.
reset_stubs
GIT_IDENTITY_MISSING=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "no git identity" tap
[ ! -f "$STUB_DIR/clone.dir" ] && [ ! -f "$STUB_DIR/gh.calls" ] || fail "a missing identity ran past the preflight"
reset_stubs
GPG_NOKEY=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "no signing key" tap
[ ! -f "$STUB_DIR/clone.dir" ] && [ ! -f "$STUB_DIR/gh.calls" ] || fail "a missing key ran past the preflight"
reset_stubs
GIT_SIGNING_KEY=ABCDEF01 GPG_NOKEY=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "has no secret key" tap
[ ! -f "$STUB_DIR/clone.dir" ] || fail "a keyless signing key ran past the preflight"
reset_stubs
GIT_SIGNING_KEY=ABCDEF01 GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null || fail "a configured signing key failed"
grep -Fq 'ABCDEF01' "$STUB_DIR/gpg.calls" || fail "the configured signing key was not checked"

# 5b. gpg.program redirects git to another signing program: with the GPG hook unset the preflight
# checks that one (the same keyring `git commit -S` uses). With the GPG hook set it wins, as the
# test seam replacing the tool.
reset_stubs
GIT_GPG_PROGRAM="$bin/gpg2-wrapper" GIT_SIGNING_KEY=ABCDEF01 GH_SHA="$sha" VERSION=v2.0.0-beta.2 GPG= tap >/dev/null \
    || fail "a run with gpg.program set failed"
[ -f "$STUB_DIR/gpg2.calls" ] || fail "the gpg.program binary was not called"
grep -Fq 'ABCDEF01' "$STUB_DIR/gpg2.calls" || fail "the signing key was not checked against gpg.program"
[ ! -f "$STUB_DIR/gpg.calls" ] || fail "the GPG hook ran although gpg.program points elsewhere"
reset_stubs
GIT_GPG_PROGRAM="$bin/gpg2-wrapper" GPG= GPG2_NOKEY=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "no signing key" tap
[ ! -f "$STUB_DIR/clone.dir" ] || fail "a keyless gpg.program ran past the preflight"

# 5c. The manual steps name this script by its absolute path, so they work after `cd` into the tap clone.
reset_stubs
export GIT_IDENTITY_MISSING=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2
out="$(tap v2.0.0-beta.2 2>&1)" && fail "expected the identity failure"
printf '%s\n' "$out" | grep -Fq "bash $root/scripts/app-tap.sh --print" \
    || fail "the manual steps do not name the script by its absolute path: $out"
printf '%s\n' "$out" | grep -Fq "git clone https://github.com/hrubymar10/homebrew-tap.git" \
    || fail "the manual steps name no clone URL: $out"
unset GIT_IDENTITY_MISSING
# With AIMEBU_TAP_REMOTE the manual steps and the clone use that URL, and the `cd` follows its basename.
reset_stubs
AIMEBU_TAP_REMOTE='ssh://git@github.com/hrubymar10/homebrew-tap.git' GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null \
    || fail "a run with AIMEBU_TAP_REMOTE failed"
grep -Fq 'ssh://git@github.com/hrubymar10/homebrew-tap.git' "$STUB_DIR/clone.url" || fail "the clone ignored AIMEBU_TAP_REMOTE"

# 5d. gpg.format=x509 is refused with a clear message, before the clone; ssh still works.
reset_stubs
GIT_GPG_FORMAT=x509 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "x509 signing is not supported by app-tap" tap
[ ! -f "$STUB_DIR/clone.dir" ] && [ ! -f "$STUB_DIR/gh.calls" ] || fail "an x509 format ran past the preflight"
reset_stubs
GIT_GPG_FORMAT=ssh GIT_SIGNING_KEY=ABCDEF01 GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null \
    || fail "a run with gpg.format=ssh failed"

# 5e. The checkout's repo-local identity and key win over the global ones, and they are what the tap
# commit uses: the preflight checks the local key and every checked value is written into the tap
# clone's local config before the commit — each as ONE argv element, even a multi-word name.
reset_stubs
GIT_GLOBAL_NAME='Global Owner' GIT_GLOBAL_EMAIL=global@example.invalid \
    GIT_LOCAL_NAME='Test Person Jr' GIT_LOCAL_EMAIL=repo@example.invalid \
    GIT_SIGNING_KEY=LOCALKEY42 GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null \
    || fail "a repo-local identity run failed"
grep -Fq -- '--list-secret-keys LOCALKEY42' "$STUB_DIR/gpg.calls" || fail "the local key was not checked in the preflight"
grep -Fq 'Global Owner' "$STUB_DIR/gpg.calls" && fail "the global identity leaked into the preflight"
for want in $'user.name\0Test Person Jr' $'user.email\0repo@example.invalid' $'user.signingkey\0LOCALKEY42'; do
    # BusyBox grep has no -z: compare through tr, where each recorded call is one line of `key|value|`.
    tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep -Fq -- "$(printf '%s' "$want" | tr '\0' '|')" \
        || fail "the tap clone's local config is missing the two-argument call for $(printf '%s' "$want" | tr '\0' '|'): $(cat -v "$STUB_DIR/tap.cfg")"
done
# Each recorded call is exactly `key<value`: no third argument from word-splitting, and user.name is
# written once (the preflight's --get lines are `--get<user.name`, which does not match).
tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep -Fqx 'user.name|Test Person Jr|' \
    || fail "the name was not one argument: $(tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep user.name)"
tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep -Fq 'user.name|Test|' && fail "the name was word-split"
[ "$(tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep -c '^user.name|')" = 1 ] || fail "user.name was written more than once"
reset_stubs
# A global identity with no local one still works (the common case), using the global values.
GIT_GLOBAL_NAME='Global Owner' GIT_GLOBAL_EMAIL=global@example.invalid GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null \
    || fail "a global-identity run failed"
tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep -Fqx 'user.name|Global Owner|' \
    || fail "the global identity was not used: $(tr '\0' '|' < "$STUB_DIR/tap.cfg" | grep user.name)"
# 6. A signing failure and a failed verification push nothing; a failed push leaves the tap alone.
reset_stubs
GIT_BADSIG=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "verify-commit refused" tap
[ ! -f "$STUB_DIR/push.calls" ] || fail "an unverified commit was pushed"
reset_stubs
GIT_PUSH_FAIL=1 GH_SHA="$sha" VERSION=v2.0.0-beta.2 expect_fail "the push failed" tap
grep -Fq 'verify-commit' "$STUB_DIR/git.calls" || fail "the push failure skipped the verification"

# 7. The tap's cask already at this version and sha: nothing to commit or push.
reset_stubs
TAP_CURRENT="cask \"aimebu-app\" do
  version \"2.0.0-beta.2\"
  sha256 \"$sha\"
end"
export TAP_CURRENT GH_SHA="$sha" VERSION=v2.0.0-beta.2
out="$(tap)" || fail "the no-op run failed"
printf '%s\n' "$out" | grep -Fq "already at v2.0.0-beta.2" || fail "the no-op was not reported: $out"
[ ! -f "$STUB_DIR/commit.args" ] && [ ! -f "$STUB_DIR/push.calls" ] || fail "an up-to-date cask was committed or pushed"
# A different sha still updates.
reset_stubs
other="1111111111111111111111111111111111111111111111111111111111111111"
TAP_CURRENT="cask \"aimebu-app\" do
  version \"2.0.0-beta.2\"
  sha256 \"$other\"
end"
GH_SHA="$sha" VERSION=v2.0.0-beta.2 tap >/dev/null || fail "a stale sha was not updated"
[ -f "$STUB_DIR/commit.args" ] && [ -f "$STUB_DIR/push.calls" ] || fail "a stale sha was not committed and pushed"
unset TAP_CURRENT GH_SHA VERSION

# 8. The make targets are wired to the script (no clone, no push).
make -C "$root" -n app-tap | grep -F 'scripts/app-tap.sh' >/dev/null || fail "make app-tap does not run the script"
make -C "$root" -n test-full-locked | grep -F 'test-app-tap' >/dev/null || fail "test-full does not run test-app-tap"

echo "test-app-tap: ok"
