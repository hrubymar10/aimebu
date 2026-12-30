#!/bin/sh
# The full gate, as two lanes that run side by side inside one exclusive hold on the shared test lock: `make test-full` (format, vet, the Go
# tests under -race, the web unit tests, upgrade smoke, three-browser e2e, release checks) and `make test-ui` (the Chromium tests), the second GATE_UI_RUNS times in a row (default 2: AGENTS.md
# asks for two green runs on the tip that is pushed). Each lane writes its own log under tmp/ and prints its tail when it ends; the gate is
# green only when both lanes are. Both lanes need the whole machine — the UI lane's Chromium jobs and scratch server, the full lane's sharded
# -race runs and Docker build — so the gate takes the lock once, exclusively (scripts/test-lock.sh --exclusive), and marks its children
# AIMEBU_TEST_LOCK_HELD=exclusive: every exclusive hold sets that marker, and the test-full and test-ui recipes skip their own lock when it is set (a second exclusive
# flock on the same file from inside the hold would wait for the outer one and hang), and a standalone `make test-ui` still takes the lock
# itself. The lanes share nothing (every test owns its ports and temporary directories), so they only compete for CPU: the whole gate takes
# about as long as the UI lane alone.
# usage: scripts/gate.sh        (via `make gate`; WEB_TEST_RUNNER, UI_JOBS and GO_TEST_SHARDS pass through to the lanes)
set -u
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
runs=${GATE_UI_RUNS:-2}
mkdir -p tmp
stamp=$(date +%s)
full_log=tmp/gate-full-$stamp.log
ui_log=tmp/gate-ui-$stamp.log
started=$(date +%s)

LOCK_RUNS=$runs LOCK_FULL_LOG=$full_log LOCK_UI_LOG=$ui_log \
sh scripts/test-lock.sh --exclusive sh -c '
	set -u
	# The exclusive lock exports the marker to its child; keep it explicit for the gate lanes. Only this hold and its lanes see it: the test-ui
	# recipe skips its own lock (AIMEBU_TEST_LOCK_HELD, see the Makefile), and the caller shell and other make runs do not see it.
	export AIMEBU_TEST_LOCK_HELD=exclusive
	( s=$(date +%s); make test-full > "$LOCK_FULL_LOG" 2>&1; code=$?; echo "lane test-full: exit $code in $(( $(date +%s) - s ))s" >> "$LOCK_FULL_LOG"; exit $code ) &
	full_pid=$!
	( s=$(date +%s); code=0
	  n=1
	  while [ "$n" -le "$LOCK_RUNS" ]; do
	    echo "== make test-ui, run $n of $LOCK_RUNS" >> "$LOCK_UI_LOG"
	    make test-ui >> "$LOCK_UI_LOG" 2>&1 || { code=$?; break; }
	    n=$((n + 1))
	  done
	  echo "lane test-ui: exit $code in $(( $(date +%s) - s ))s" >> "$LOCK_UI_LOG"; exit $code ) &
	ui_pid=$!
	wait "$full_pid"; full=$?
	wait "$ui_pid"; ui=$?
	[ "$full" -eq 0 ] && [ "$ui" -eq 0 ]
'
held=$?
elapsed=$(( $(date +%s) - started ))

for log in "$full_log" "$ui_log"; do
	echo "---- $log (last lines)"
	tail -n 6 "$log"
done
echo "---- gate: exit $held (0 = both lanes green), $elapsed s ($full_log, $ui_log)"
exit $held
