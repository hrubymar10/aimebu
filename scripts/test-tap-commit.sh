#!/usr/bin/env bash
# Exercise the tap publisher with a local gh stub; no tap or network is touched.
set -euo pipefail
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root="$(cd "$(dirname "$0")/.." && pwd -P)"
tmp="$(cd "$(mktemp -d "${TMPDIR:-/tmp}/aimebu-tap-commit.XXXXXXXX")" && pwd -P)"
trap 'rm -rf "$tmp"' EXIT
export HOME="$tmp/home" CODEX_HOME="$tmp/codex" CLAUDE_CONFIG_DIR="$tmp/claude" AIMEBU_CONFIG_DIR="$tmp/config"
mkdir -p "$HOME" "$CODEX_HOME" "$CLAUDE_CONFIG_DIR" "$AIMEBU_CONFIG_DIR" "$tmp/bin"
export STUB_DIR="$tmp"

fail() { echo "test-tap-commit: $*" >&2; exit 1; }
cat > "$tmp/bin/gh" <<'SH'
#!/bin/sh
printf '%s %s\n' "$1" "$2" >> "$STUB_DIR/calls"
case "$1 $2" in
  'api repos/example/homebrew-tap/contents/Formula/aimebu.rb?ref=master')
    cat "$STUB_DIR/current"
    ;;
  'api repos/example/homebrew-tap/git/ref/heads/master')
    printf '%s\n' 'abc123'
    ;;
  'api graphql')
    printf '%s\n' "$@" > "$STUB_DIR/graphql-args"
    printf '%s\n' '{"data":{"createCommitOnBranch":{"commit":{"oid":"new456"}}}}'
    ;;
  *) exit 2 ;;
esac
SH
chmod +x "$tmp/bin/gh"
export PATH="$tmp/bin:$PATH"
formula="$tmp/aimebu.rb"
printf '%s\n' 'class Aimebu < Formula' 'end' > "$formula"
encoded="$(base64 < "$formula" | tr -d '\r\n')"
printf '%s\n' 'old-content' > "$tmp/current"

GH_TOKEN=fixture bash "$root/scripts/tap-commit.sh" "$formula" example/homebrew-tap v2.0.0-beta.1
[ -f "$tmp/graphql-args" ] || fail 'missing GraphQL call'
for arg in \
  '-f repository=example/homebrew-tap' \
  '-f branch=master' \
  '-f expectedHeadOid=abc123' \
  '-f path=Formula/aimebu.rb' \
  "-f contents=$encoded" \
  '-f headline=chore(aimebu): update to v2.0.0-beta.1'; do
  # gh receives the option and value as separate arguments.
  value="${arg#-f }"
  grep -Fx -- "$value" "$tmp/graphql-args" >/dev/null || fail "missing GraphQL variable: $value"
done
grep -F 'createCommitOnBranch' "$tmp/graphql-args" >/dev/null || fail 'missing mutation'
[ "$(grep -c '^api graphql$' "$tmp/calls")" -eq 1 ] || fail 'expected one mutation'

rm -f "$tmp/calls" "$tmp/graphql-args"
printf '%s\n' "$encoded" > "$tmp/current"
GH_TOKEN=fixture bash "$root/scripts/tap-commit.sh" "$formula" example/homebrew-tap v2.0.0-beta.1
[ ! -f "$tmp/graphql-args" ] || fail 'unchanged formula was committed'
[ "$(grep -c '^api ' "$tmp/calls")" -eq 1 ] || fail 'unchanged formula made an extra request'

rm -f "$tmp/calls"
GH_TOKEN='' bash "$root/scripts/tap-commit.sh" "$formula" example/homebrew-tap v2.0.0-beta.1
[ ! -f "$tmp/calls" ] || fail 'missing token made an API request'
echo 'test-tap-commit: ok'
