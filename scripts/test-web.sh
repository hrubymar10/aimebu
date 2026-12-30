#!/bin/sh
# Runs the browser-free web unit tests, one `node scripts/test-<name>.cjs` after the other, with a start and an end line for each, and stops
# at the first one that fails. It is what `make test-web` runs, with the local node or, in a container, the pinned image's. The tests only
# read the repository: they must run from a read-only checkout, so nothing here may write into it.
# usage: scripts/test-web.sh <name>...
set -eu
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
total=$#
n=0
for name in "$@"; do
	n=$((n + 1))
	started=$(date +%s)
	printf '[web %d/%d] start  %s\n' "$n" "$total" "$name"
	node "scripts/test-$name.cjs"
	printf '[web %d/%d] ok     %s (%ds)\n' "$n" "$total" "$name" $(($(date +%s) - started))
done
