#!/bin/sh
# Exercise the real test-full and e2e lock recipes against a private lock.
# Only the expensive test-full leaves are replaced.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
make_bin=$(command -v make)
session_bin=$(command -v setsid || true)
if [ -z "$session_bin" ]; then
	echo 'test-full lock nesting: skipped (no setsid command)'
	exit 0
fi
tmp=$(mktemp -d "${TMPDIR:-/tmp}/aimebu-full-lock.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
mkdir -p "$tmp/bin" "$tmp/repo/scripts"
cp "$root/Makefile" "$tmp/repo/Makefile"
cp "${AIMEBU_TEST_FULL_LOCK_SCRIPT:-$root/scripts/test-lock.sh}" "$tmp/repo/scripts/test-lock.sh"
chmod +x "$tmp/repo/scripts/test-lock.sh"
cat > "$tmp/bin/make" <<'SH'
#!/bin/sh
[ "$1" = test-full-locked ] || exit 3
exec "$AIMEBU_TEST_REAL_MAKE" -C "$AIMEBU_TEST_ROOT" e2e
SH
chmod +x "$tmp/bin/make"
cat > "$tmp/bin/docker" <<'SH'
#!/bin/sh
[ "$1" = info ]
SH
cat > "$tmp/bin/go" <<'SH'
#!/bin/sh
[ "$1" = run ] && [ "$2" = ./scripts/e2e/driver ] || exit 3
echo e2e-leaf-ran
SH
chmod +x "$tmp/bin/docker" "$tmp/bin/go"

run_recipe() (
	unset AIMEBU_TEST_LOCK_HELD
	PATH="$tmp/bin:$PATH" AIMEBU_TEST_REAL_MAKE="$make_bin" AIMEBU_TEST_ROOT="$tmp/repo" \
		AIMEBU_TEST_LOCK="$tmp/lock" AIMEBU_TEST_QUEUE="$tmp/queue" \
		AIMEBU_TEST_LOCK_QUIET= AIMEBU_TEST_LOCK_POLL=0.1 AIMEBU_TEST_LOCK_REPORT=60 \
		"$session_bin" "$make_bin" -C "$tmp/repo" test-full > "$tmp/out" 2>&1 &
	run_pid=$!
	( sleep 8; echo 'test-full lock nesting: watchdog expired' >> "$tmp/out"; kill -TERM -- "-$run_pid" 2>/dev/null || true; sleep 1; kill -KILL -- "-$run_pid" 2>/dev/null || true ) &
	watch_pid=$!
	code=0
	wait "$run_pid" || code=$?
	kill "$watch_pid" 2>/dev/null || true
	wait "$watch_pid" 2>/dev/null || true
	exit "$code"
)
run_recipe || { cat "$tmp/out" >&2; echo 'test-full requested its exclusive lock twice' >&2; exit 1; }
grep -F 'e2e-leaf-ran' "$tmp/out" >/dev/null || { cat "$tmp/out" >&2; exit 1; }
echo 'test-full lock nesting: passed'
