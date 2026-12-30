#!/bin/sh
set -eu
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR

root=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cat > "$scratch/make" <<'SH'
#!/bin/sh
printf '%s\n' "$*" >> "$STUB_CALLS"
exit "${STUB_MAKE_EXIT:-0}"
SH
chmod +x "$scratch/make"

export PATH="$scratch:$PATH" STUB_CALLS="$scratch/calls"
output=$(SENTRY_AUTH_TOKEN= sh "$root/scripts/release-upload-sourcemaps.sh")
if [ "$output" != '::notice::Sentry source map upload skipped: SENTRY_AUTH_TOKEN is empty' ]; then
    echo "unexpected skip notice: $output" >&2
    exit 1
fi
[ ! -e "$STUB_CALLS" ]

output=$(SENTRY_AUTH_TOKEN=test-token sh "$root/scripts/release-upload-sourcemaps.sh")
[ -z "$output" ]
[ "$(cat "$STUB_CALLS")" = 'upload-sourcemaps' ]

if STUB_MAKE_EXIT=7 SENTRY_AUTH_TOKEN=test-token sh "$root/scripts/release-upload-sourcemaps.sh" > "$scratch/failure-output" 2>&1; then
    echo 'failed upload succeeded' >&2
    exit 1
fi
[ ! -s "$scratch/failure-output" ]
[ "$(wc -l < "$STUB_CALLS" | tr -d ' ')" = 2 ]
echo 'release source map upload: ok'
