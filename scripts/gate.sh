#!/bin/sh
# The full gate, as two lanes: `make test-full` (format, vet, the Go tests under -race, the web unit tests) and `make test-ui` (the Chromium
# tests), the second GATE_UI_RUNS times in a row (default 2: AGENTS.md asks for two green runs on the tip that is pushed). Each lane writes its
# own log under tmp/ and prints its tail when it ends; the gate is green only when both lanes are. Both lanes need the whole machine — the UI
# lane's Chromium jobs and scratch server, the full lane's sharded -race runs and Docker build — so each holds the shared test lock
# exclusively (scripts/test-lock.sh --exclusive; the test-ui recipe takes the lock itself, so the lane here must not wrap it a second time,
# or the inner lock would wait for the outer one and hang), and the lanes therefore run one after the other: the gate takes about as long as
# the sum of its lanes.
# usage: scripts/gate.sh        (via `make gate`; WEB_TEST_RUNNER, UI_JOBS and GO_TEST_SHARDS pass through to the lanes)
set -u
runs=${GATE_UI_RUNS:-2}
mkdir -p tmp
stamp=$(date +%Y%m%d-%H%M%S)
full_log=tmp/gate-full-$stamp.log
ui_log=tmp/gate-ui-$stamp.log
started=$(date +%s)

( s=$(date +%s); sh scripts/test-lock.sh --exclusive make test-full > "$full_log" 2>&1; code=$?; echo "lane test-full: exit $code in $(( $(date +%s) - s ))s" >> "$full_log"; exit $code ) &
full_pid=$!
( s=$(date +%s); code=0
  n=1
  while [ "$n" -le "$runs" ]; do
    echo "== make test-ui, run $n of $runs" >> "$ui_log"
    make test-ui >> "$ui_log" 2>&1 || { code=$?; break; }
    n=$((n + 1))
  done
  echo "lane test-ui: exit $code in $(( $(date +%s) - s ))s" >> "$ui_log"; exit $code ) &
ui_pid=$!

wait "$full_pid"; full=$?
wait "$ui_pid"; ui=$?
elapsed=$(( $(date +%s) - started ))

for log in "$full_log" "$ui_log"; do
  echo "---- $log (last lines)"
  tail -n 6 "$log"
done
echo "---- gate: test-full exit $full, test-ui exit $ui, $elapsed s ($full_log, $ui_log)"
[ "$full" -eq 0 ] && [ "$ui" -eq 0 ]
