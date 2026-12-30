#!/bin/sh
# Exercise the local release recipe in a clean checkout with no dist/ to mask reads.
set -eu
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/aimebu-release-scratch.XXXXXXXX")
checkout="$scratch/checkout"
cleanup() {
    status=$?
    trap - EXIT
    git -C "$root" worktree remove --force "$checkout" >/dev/null 2>&1 || [ "$status" -ne 0 ] || status=1
    rm -rf "$scratch"
    exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP
git -C "$root" worktree add --detach "$checkout" HEAD >/dev/null
[ ! -e "$checkout/dist" ] || { echo 'test-release-scratch: checkout has dist/' >&2; exit 1; }
(cd "$checkout" && make test-release)
[ ! -e "$checkout/dist" ] || { echo 'test-release-scratch: release test wrote dist/' >&2; exit 1; }
echo 'test-release-scratch: passed'
