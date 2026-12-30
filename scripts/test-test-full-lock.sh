#!/bin/sh
# Exercise the real test-full and e2e lock recipes against a private lock.
# Only the expensive test-full leaves are replaced.
set -eu
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
make_bin=$(command -v make)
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

# The recipe gets a session and process group of its own, so the watchdog can signal the whole group. macOS ships no setsid(1), and a plain
# `set -m` needs a terminal in dash and busybox sh, so: setsid where there is one, else python3's os.setsid (the lock script already needs
# python3 on a machine with no flock). A machine with neither fails here: the check is never skipped.
# python3 is probed the way scripts/test-lock.sh probes it: /usr/bin/python3 on a Mac without the Command Line Tools is a shim that may sit on an
# install dialog, so the probe runs without stdin, is bounded to five seconds (timeout, gtimeout, or a background job that is killed), and
# must write a proof file that only a working interpreter can write: a hung or failing python3 counts as none.
python_works() {
	_proof="$tmp/python-probe.ok"
	rm -f "$_proof"
	command -v python3 >/dev/null 2>&1 || return 1
	# The proof file is written only after the attribute the fallback needs is shown to exist: os.setsid.
	_code="import os; assert hasattr(os, 'setsid'); open('$_proof', 'w').write('ok')"
	if command -v timeout >/dev/null 2>&1; then
		timeout 5 python3 -c "$_code" </dev/null >/dev/null 2>&1
	elif command -v gtimeout >/dev/null 2>&1; then
		gtimeout 5 python3 -c "$_code" </dev/null >/dev/null 2>&1
	else
		python3 -c "$_code" </dev/null >/dev/null 2>&1 &
		_p=$!
		( sleep 5; kill -9 "$_p" 2>/dev/null ) </dev/null >/dev/null 2>&1 &
		_k=$!
		wait "$_p" 2>/dev/null
		kill "$_k" 2>/dev/null
		wait "$_k" 2>/dev/null
	fi
	[ "$(cat "$_proof" 2>/dev/null)" = ok ]
}
if command -v setsid >/dev/null 2>&1; then
	new_session() { exec setsid "$@"; }
elif python_works; then
	new_session() { exec python3 -c 'import os, sys; os.setsid(); os.execvp(sys.argv[1], sys.argv[1:])' "$@"; }
else
	echo 'test-full lock nesting: needs setsid or a working python3 to give the recipe a process group of its own' >&2
	exit 1
fi
run_recipe() (
	unset AIMEBU_TEST_LOCK_HELD
	PATH="$tmp/bin:$PATH" AIMEBU_TEST_REAL_MAKE="$make_bin" AIMEBU_TEST_ROOT="$tmp/repo" \
		AIMEBU_TEST_LOCK="$tmp/lock" AIMEBU_TEST_QUEUE="$tmp/queue" \
		AIMEBU_TEST_LOCK_QUIET= AIMEBU_TEST_LOCK_POLL=0.1 AIMEBU_TEST_LOCK_REPORT=60 \
		new_session "$make_bin" -C "$tmp/repo" test-full > "$tmp/out" 2>&1 </dev/null &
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
