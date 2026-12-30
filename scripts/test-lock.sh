#!/bin/sh
# Runs a command under the shared test lock. Up to N commands hold the lock at once (N defaults to 3; AIMEBU_TEST_LOCK_SLOTS overrides it),
# first come first served across the slots, and `--exclusive` waits until it can hold all N slots at once — the whole machine. Plain
# `flock /tmp/aimebu-test.lock <cmd>` and the script of an older checkout keep working beside it: they hold the lock file exclusively, and an
# exclusive hold excludes every slot and every exclusive run, in both directions, so old and new callers exclude each other with no protocol
# between them. This script queues instead of racing:
#
#   - each caller takes a ticket (a file in the queue directory, numbered by a counter that only grows), and only the caller whose ticket is
#     the oldest tries to acquire, so the runs go in the order the tickets were taken, across the slots and around an exclusive run;
#   - a waiter holds an exclusive flock on its own ticket for as long as it waits. A ticket is stale when that lock can be taken: the kernel
#     frees it when the owner dies, in whatever PID namespace or container it ran (a pid check cannot see across them, and a pid can collide
#     with a live local one). Whoever finds a stale ticket drops it;
#   - a slot holder holds a SHARED flock on the lock file and one slot token — a flocked file in the slots directory — for as long as it runs.
#     The tokens cap the concurrent holders at N and are also the per-holder metadata: the token's flock is the ownership, its content says
#     who holds the slot. A shared flock coexists with the other slot holders' shared flocks but conflicts with an exclusive one, which is
#     the whole compatibility story: the old exclusive callers need no new protocol, and this script's --exclusive needs none either;
#   - `--exclusive` takes an exclusive flock on the lock file, which the kernel only grants when no shared holder and no other exclusive
#     holder is left, that is, when every slot is free and no old-style caller holds the lock;
#   - a holder exports AIMEBU_TEST_LOCK_HELD to its children — `exclusive` for an exclusive hold, `slot` for a slot — and nested calls with
#     either marker reuse that hold without queuing for a second slot behind their own parent (a nested call that queued for a slot while an
#     exclusive run waited for every slot, one of them the nested call's own parent, deadlocked the queue until one side was killed). A slot
#     holder cannot request an exclusive hold from inside itself: that nested call fails fast with a usage error, it never waits;
#   - with AIMEBU_TEST_LOCK_PRIORITY=1 the ticket is named so that it sorts before every normal ticket: the caller queues ahead of the normal
#     waiters (never ahead of the current holders, which it cannot preempt), and priority callers stay first come first served among
#     themselves. It is for release gates only, and the wait line says "priority lane";
#   - AIMEBU_TEST_LOCK_QUIET='22:00-09:00;Mon-Fri 09:00-18:00/4' lists semicolon-separated schedules. Each is [days ]HH:MM-HH:MM[/cores]:
#     days are Mon-Sun names, comma sets or inclusive ranges; omitted days mean every day and omitted cores mean 2. A crossing window
#     belongs to the weekday when it starts. In AIMEBU_TEST_LOCK_QUIET_TZ (default the local zone), inside any active window the
#     lock holds one slot and each child is capped at the lowest active core limit (GOMAXPROCS and -p through GOFLAGS, which non-go
#     commands ignore), while an --exclusive run needs every core and so waits for the window to end, saying so on every report. The
#     window is re-read on every poll, so waiting goes back to the normal slot count the moment it is over;
#   - while it waits it prints on arrival, when its position or the holders change, and every AIMEBU_TEST_LOCK_REPORT seconds otherwise;
#   - a waiter that has waited AIMEBU_TEST_LOCK_WARN seconds (default 600) is told once, on stderr, to take long waits through the aimebu
#     run_command tool, which wakes the agent when the command ends, instead of waiting inside a turn;
#   - the exclusive holder writes a small metadata file (its command line and start time) next to the tickets and keeps a flock on it while it
#     runs, so a metadata file nobody holds (a crashed holder, or a plain-flock holder after it) is not believed;
#   - macOS has no flock(1). Where the command is missing, the same locks go through python3's fcntl.flock (the same flock(2) syscalls, and
#     macOS, Linux and CI runners all ship a working python3): the same file, the same kernel locks, so the fairness, the slot count, the
#     stale-ticket rule and the plain-flock compatibility behave exactly as with the real command. With no usable interpreter on PATH the
#     script fails fast with a message instead of looping forever on "flock: command not found". AIMEBU_TEST_LOCK_NO_FLOCK=1 forces the
#     fallback even where flock exists (test-only, like AIMEBU_TEST_LOCK_NOW).
#
# The queue directory is world-writable and sticky like /tmp, so callers running as different users can share it.
# usage: scripts/test-lock.sh [--exclusive] [--] <command> [args...]
# make test-web, test-full, test-ui, e2e and gate take the lock themselves; run them without this wrapper.
# env:   AIMEBU_TEST_LOCK (default /tmp/aimebu-test.lock), AIMEBU_TEST_QUEUE (default /tmp/aimebu-test.queue),
#        AIMEBU_TEST_LOCK_SLOTS (how many commands hold the lock at once, default 3), AIMEBU_TEST_LOCK_POLL (seconds between tries, default 1),
#        AIMEBU_TEST_LOCK_REPORT (seconds between reports, default 60),
#        AIMEBU_TEST_LOCK_WARN (seconds of waiting before the one-line run_command warning, default 600),
#        AIMEBU_TEST_LOCK_PRIORITY (1 = queue ahead of normal waiters; release gates only, default unset),
#        AIMEBU_TEST_LOCK_QUIET (semicolon-separated [days ]HH:MM-HH:MM[/cores], default off), AIMEBU_TEST_LOCK_QUIET_TZ (IANA zone, default local),
#        AIMEBU_TEST_LOCK_NOW (test-only: HH:MM for today's weekday, or 'Tue 23:30', or a file holding either value)
set -u
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
mode=slot
if [ "${1:-}" = --exclusive ]; then mode=excl; shift; fi
# One leading -- is the end of options, after --exclusive too: the command itself may begin with -, and -- is never run as the command (it is
# on no PATH, so running it died with 127). A second -- belongs to the command, like a double -- anywhere else.
if [ "${1:-}" = -- ]; then shift; fi
if [ "$mode" = excl ] && [ "${AIMEBU_TEST_LOCK_HELD:-}" = slot ]; then
	echo "nested test lock: this command takes the exclusive lock itself (for example make gate); run it without scripts/test-lock.sh" >&2
	exit 2
fi
if [ $# -eq 0 ]; then
	echo "usage: scripts/test-lock.sh [--exclusive] [--] <command> [args...]" >&2
	exit 2
fi
if [ "${AIMEBU_TEST_LOCK_HELD:-}" = exclusive ]; then
	"$@"
	exit $?
fi
# A slot holder's child reuses the slot its parent already holds: the parent keeps its own token and flock, and the child runs under them
# instead of taking a ticket for a second slot (which an exclusive waiter may hold the queue for while it waits for the parent's slot).
if [ "${AIMEBU_TEST_LOCK_HELD:-}" = slot ]; then
	"$@"
	exit $?
fi
SLOTS=${AIMEBU_TEST_LOCK_SLOTS:-3}
case $SLOTS in ''|*[!0-9]*)
	echo "test-lock: AIMEBU_TEST_LOCK_SLOTS must be a whole number, not '$SLOTS'" >&2
	exit 2
esac
[ "$SLOTS" -ge 1 ] 2>/dev/null || {
	echo "test-lock: AIMEBU_TEST_LOCK_SLOTS must be 1 or more, not '$SLOTS'" >&2
	exit 2
}
# The lock mechanism: flock(1) where it exists (Linux, busybox). macOS ships no flock(1), so there the same flock(2) locks go through
# python3's fcntl, which keeps every rule above unchanged (same kernel locks on the same files). With no usable interpreter on PATH the script
# fails fast, before it creates anything, instead of running unlocked or looping on "flock: command not found". AIMEBU_TEST_LOCK_NO_FLOCK=1
# forces the fallback where flock exists (test-only, like AIMEBU_TEST_LOCK_NOW).
if [ "${AIMEBU_TEST_LOCK_NO_FLOCK:-}" = 1 ] || ! command -v flock >/dev/null 2>&1; then
	# The probe must answer within a bounded time, without stdin, and prove fcntl really works: /usr/bin/python3 on macOS is a shim that may sit
	# on a Command Line Tools install dialog instead of running, and a fake or alternate interpreter may exit 0 for any arguments. A hung,
	# failing, or fcntl-less python3 counts as no python3 and takes the fail-fast path below. timeout/gtimeout bounds the probe where they
	# exist; the background-and-kill fallback bounds it everywhere else (macOS has neither). A proof file only the working interpreter writes
	# separates "a python3 answered" from "something on PATH exited 0". The bound is AIMEBU_TEST_LOCK_PROBE_SECONDS, default 30: the shim's
	# first start can take longer than the 5 s this probe once hard-coded, and a value that is not a positive whole number (empty, non-numeric,
	# zero or negative) falls back to the same 30, so a bad value can only ever make the probe more patient, never unbounded or instantly fatal.
	_probe_secs=${AIMEBU_TEST_LOCK_PROBE_SECONDS:-30}
	case $_probe_secs in ''|*[!0-9]*) _probe_secs=30 ;; esac
	[ "$_probe_secs" -ge 1 ] 2>/dev/null || _probe_secs=30
	_probe() {
		_pf=${TMPDIR:-/tmp}/.test-lock-probe.$$.ok
		rm -f "$_pf"
		if command -v timeout >/dev/null 2>&1; then
			timeout "$_probe_secs" python3 -c "import fcntl; open('${_pf}', 'w').write('ok')" </dev/null >/dev/null 2>&1
		elif command -v gtimeout >/dev/null 2>&1; then
			gtimeout "$_probe_secs" python3 -c "import fcntl; open('${_pf}', 'w').write('ok')" </dev/null >/dev/null 2>&1
		else
			python3 -c "import fcntl; open('${_pf}', 'w').write('ok')" </dev/null >/dev/null 2>&1 &
			_p=$!
			# The watchdog's stdio goes to /dev/null: killing the subshell below leaves its `sleep $_probe_secs` running, and a sleep that still held
			# the caller's stdout and stderr would keep a pipe reader waiting for up to the whole probe bound.
			( sleep "$_probe_secs"; kill -9 "$_p" 2>/dev/null ) </dev/null >/dev/null 2>&1 &
			_k=$!
			wait "$_p" 2>/dev/null
			kill "$_k" 2>/dev/null
			wait "$_k" 2>/dev/null
		fi
		[ "$(cat "$_pf" 2>/dev/null)" = ok ]
		_r=$?
		rm -f "$_pf"
		return $_r
	}
	if ! command -v python3 >/dev/null 2>&1 || ! _probe; then
		echo "test-lock: no lock mechanism: neither flock(1) nor a working python3 is on PATH; install one of them and retry (on macOS: 'brew install flock', or install the Xcode command line tools with 'xcode-select --install' for python3)" >&2
		exit 2
	fi
	flock() {
		# The forms this script uses, through the same fcntl.flock syscalls the real command would make: flock [-s] [-n|-u] FD holds (or tests,
		# or drops) the lock on an inherited descriptor, and flock -n FILE COMMAND runs COMMAND under a non-blocking exclusive lock on FILE.
		_fl=
		while :; do
			case $1 in
			-[nsu]) _fl="$_fl${1#-}"; shift ;;
			-*) echo "test-lock: the python3 fallback supports only flock [-s] [-n|-u] FD and flock -n FILE COMMAND, not '$1'" >&2; return 2 ;;
			*) break ;;
			esac
		done
		case $# in
		1)
			python3 -c '
import fcntl, sys
flags, fd = sys.argv[1], int(sys.argv[2])
if "u" in flags:
	fcntl.flock(fd, fcntl.LOCK_UN)
	sys.exit(0)
op = (fcntl.LOCK_SH if "s" in flags else fcntl.LOCK_EX) | (fcntl.LOCK_NB if "n" in flags else 0)
try:
	fcntl.flock(fd, op)
except OSError:
	sys.exit(1)
' "$_fl" "$1" ;;
		*)
			case $_fl in n) ;; *) echo "test-lock: the python3 fallback supports only 'flock -n FILE COMMAND' for the file form" >&2; return 2 ;; esac
			_fl_file=$1
			shift
			python3 -c '
import fcntl, subprocess, sys
f = open(sys.argv[1], "ab")
try:
	fcntl.flock(f, fcntl.LOCK_EX | fcntl.LOCK_NB)
except OSError:
	sys.exit(1)
r = subprocess.run(sys.argv[2:])
sys.exit(128 - r.returncode if r.returncode < 0 else r.returncode)
' "$_fl_file" "$@" ;;
		esac
	}
fi
LOCK=${AIMEBU_TEST_LOCK:-/tmp/aimebu-test.lock}
QUEUE=${AIMEBU_TEST_QUEUE:-/tmp/aimebu-test.queue}
SLOTDIR=$QUEUE/slots
POLL=${AIMEBU_TEST_LOCK_POLL:-1}
REPORT=${AIMEBU_TEST_LOCK_REPORT:-60}
WARN=${AIMEBU_TEST_LOCK_WARN:-600}
# An inline agent turn command (the harness's AIMEBU_AGENT_KEY is set, no run_command marker) that has to queue is told at once: the wait
# blocks the whole turn, and nothing wakes the agent when it ends, while a run_command job is woken when the command ends.
inline_turn=
if [ -n "${AIMEBU_AGENT_KEY:-}" ] && [ "${AIMEBU_RUN_COMMAND:-}" != 1 ]; then inline_turn=1; fi
inline_told=
inline_guidance() {
	[ -n "$inline_turn" ] && [ -z "$inline_told" ] || return 0
	inline_told=1
	echo "test-lock: this command is running inline inside an agent turn (AIMEBU_AGENT_KEY is set and AIMEBU_RUN_COMMAND is not 1): the wait blocks the whole turn, and nothing wakes you when it ends. Run long tests through the aimebu run_command tool, which wakes you when the command ends." >&2
}
# Parse schedules once. A malformed entry is a usage error. Equal endpoints disable only that entry.
Q_SPEC=${AIMEBU_TEST_LOCK_QUIET:-}
Q_TZ=${AIMEBU_TEST_LOCK_QUIET_TZ:-}
q_rows=
quiet_error() { echo "test-lock: AIMEBU_TEST_LOCK_QUIET has a malformed entry: '$1'" >&2; exit 2; }
# hhmm_min HH:MM prints the minutes since midnight; a malformed value is a usage error. The case patterns bound the hour at 23 and the
# minute at 59, and a leading zero is stripped, so the arithmetic never sees one (a leading 0 is octal to some shells).
hhmm_min() {
	case $1 in [0-9]:[0-5][0-9]|[0-1][0-9]:[0-5][0-9]|2[0-3]:[0-5][0-9]) ;; *)
		echo "test-lock: AIMEBU_TEST_LOCK_QUIET must be HH:MM-HH:MM, not '$Q_SPEC'" >&2
		exit 2 ;;
	esac
	_h=${1%%:*}
	_m=${1#*:}
	case $_h in 0[0-9]) _h=${_h#0} ;; esac
	case $_m in 0[0-9]) _m=${_m#0} ;; esac
	echo $((_h * 60 + _m))
}
day_index() {
	case $1 in Mon) echo 1;; Tue) echo 2;; Wed) echo 3;; Thu) echo 4;; Fri) echo 5;; Sat) echo 6;; Sun) echo 7;; *) return 1;; esac
}
day_bits() {
	[ -n "$1" ] || { echo 127; return; }
	bits=0
	remaining=$1
	while :; do
		item=${remaining%%,*}
		[ -n "$item" ] || return 1
		case $item in *-*)
			first=${item%%-*}; last=${item#*-}
			[ "$last" = "${last#*-}" ] || return 1
			a=$(day_index "$first") || return 1
			b=$(day_index "$last") || return 1
			[ "$a" -le "$b" ] || return 1
			while [ "$a" -le "$b" ]; do bits=$((bits | (1 << (a - 1)))); a=$((a + 1)); done ;;
		*) a=$(day_index "$item") || return 1; bits=$((bits | (1 << (a - 1)))) ;;
		esac
		[ "$remaining" != "$item" ] || break
		remaining=${remaining#*,}
	done
	echo "$bits"
}
if [ -n "$Q_SPEC" ]; then
	remaining=$Q_SPEC
	while :; do
		entry=${remaining%%;*}
		[ -n "$entry" ] || quiet_error "$entry"
		case $entry in *' '*) days=${entry%% *}; window=${entry#* }; [ -n "$window" ] && [ "$window" = "${window#* }" ] || quiet_error "$entry" ;; *) days=; window=$entry ;; esac
		case $window in */*) limit=${window#*/}; window=${window%%/*}; [ "$limit" = "${limit#*/}" ] || quiet_error "$entry" ;; *) limit=2 ;; esac
		case $limit in ''|*[!0-9]*) quiet_error "$entry" ;; esac
		[ "$limit" -ge 1 ] 2>/dev/null || quiet_error "$entry"
		case $window in *-*) ;; *) quiet_error "$entry" ;; esac
		start=${window%%-*}; end=${window#*-}
		[ "$end" = "${end#*-}" ] || quiet_error "$entry"
		qs=$(hhmm_min "$start") || exit $?
		qe=$(hhmm_min "$end") || exit $?
		mask=$(day_bits "$days") || quiet_error "$entry"
		q_rows="${q_rows}${mask}|${qs}|${qe}|${limit}
"
		[ "$remaining" != "$entry" ] || break
		remaining=${remaining#*;}
	done
fi
mkdir -p "$QUEUE" "$SLOTDIR" || exit 1
chmod 1777 "$QUEUE" "$SLOTDIR" 2>/dev/null || true
HOLDER=$QUEUE/holder
ticket=
holding=
slotfile=
id=
cmdtxt=$(printf '%s' "$*" | tr '\n' ' ')

cleanup() {
	[ -n "$ticket" ] && rm -f "$ticket"
	[ -n "$slotfile" ] && rm -f "$slotfile"
	if [ -n "$holding" ] && [ "$(sed -n 's/^id=//p' "$HOLDER" 2>/dev/null)" = "$id" ]; then rm -f "$HOLDER"; fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

field() { sed -n "s/^$1=//p" "$2" 2>/dev/null | head -n 1; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
# unowned FILE: true when nobody holds a flock on FILE, that is, whoever made it is gone.
unowned() { flock -n "$1" true 2>/dev/null; }

# quiet_check finds the lowest core limit among active schedules. The test clock
# can supply a weekday and time, or just a time with today's weekday.
quiet_check() {
	quiet_on=
	quiet_core=
	[ -n "$Q_SPEC" ] || return 0
	if [ -n "${AIMEBU_TEST_LOCK_NOW:-}" ]; then
		case $AIMEBU_TEST_LOCK_NOW in
		*/*) t=$(sed -n '1p' "$AIMEBU_TEST_LOCK_NOW" 2>/dev/null) ;;
		*) t=$AIMEBU_TEST_LOCK_NOW ;;
		esac
	elif [ -n "$Q_TZ" ]; then
		t=$(TZ=$Q_TZ date '+%u %H:%M')
	else
		t=$(date '+%u %H:%M')
	fi
	case $t in *' '*) weekday=${t%% *}; t=${t#* } ;; *)
		if [ -n "$Q_TZ" ]; then weekday=$(TZ=$Q_TZ date +%u); else weekday=$(date +%u); fi ;;
	esac
	case $weekday in 1|2|3|4|5|6|7) ;; *) weekday=$(day_index "$weekday") || { echo "test-lock: invalid test clock weekday" >&2; exit 2; } ;; esac
	_n=$(hhmm_min "$t") || exit $?
	previous=$((weekday - 1)); [ "$previous" -gt 0 ] || previous=7
	while IFS='|' read -r mask qs qe limit; do
		[ -n "$mask" ] || continue
		[ "$qs" -eq "$qe" ] && continue
		active=
		if [ "$qs" -lt "$qe" ]; then
			[ $((mask & (1 << (weekday - 1)))) -ne 0 ] && [ "$_n" -ge "$qs" ] && [ "$_n" -lt "$qe" ] && active=1
		else
			[ $((mask & (1 << (weekday - 1)))) -ne 0 ] && [ "$_n" -ge "$qs" ] && active=1
			[ $((mask & (1 << (previous - 1)))) -ne 0 ] && [ "$_n" -lt "$qe" ] && active=1
		fi
		if [ -n "$active" ] && { [ -z "$quiet_core" ] || [ "$limit" -lt "$quiet_core" ]; }; then quiet_core=$limit; quiet_on=1; fi
	done <<EOF
$q_rows
EOF
	return 0
}

# A quiet-hours exclusive waiter has no ticket until it can compete for the lock.
# Other callers can therefore use the capped slot while the exclusive run is parked.
ticket_take() {
	# A ticket number comes from a counter under a short flock. The ticket is locked
	# before publication, so the visible ticket always has a live owner.
	[ -e "$QUEUE/.seq" ] || { : >>"$QUEUE/.seq" && chmod 666 "$QUEUE/.seq" 2>/dev/null; }
	exec 8>>"$QUEUE/.seq"
	flock 8
	n=$(cat "$QUEUE/.seq" 2>/dev/null)
	n=$(( ${n:-0} + 1 ))
	printf '%s' "$n" >"$QUEUE/.seq"
	id=$n.$$.$(date +%s)
	tmp=$QUEUE/.new.$id
	printf 'id=%s\nsince=%s\nmode=%s\ncmd=%s\n' "$id" "$(now)" "$mode" "$cmdtxt" >"$tmp"
	chmod 644 "$tmp" 2>/dev/null
	exec 7>>"$tmp"
	flock 7
	# A priority ticket sorts before every normal ticket, in counter order among its own.
	lane=
	prefix=
	if [ "${AIMEBU_TEST_LOCK_PRIORITY:-}" = 1 ]; then lane="priority lane, "; prefix=0-; fi
	ticket=$QUEUE/$prefix$(printf '%012d' "$n").ticket
	mv "$tmp" "$ticket"
	exec 8>&-
	ticket_lane "$ticket"
	ml=$tl
	mn=$tn
}

# ticket_lane FILE sets tl (0 priority, 1 normal) and tn (its counter) from the name; compared as numbers, not strings, so no locale's
# collation of '-' can reorder the queue.
ticket_lane() {
	_b=${1##*/}
	case $_b in 0-*) tl=0; _b=${_b#0-} ;; *) tl=1 ;; esac
	tn=${_b%.ticket}
}

# slot_take grabs one of the N slot tokens. Under the counter's flock — the same short lock that hands out ticket numbers, so two callers
# never count at once — it drops the stale tokens, counts the live ones, and, below slots_now (the normal N, or 1 inside quiet hours), locks
# a new token before it renames it into place, so a token is never visible without its owner's lock.
slot_take() {
	exec 8>>"$QUEUE/.seq"
	flock 8
	live=0
	for f in "$SLOTDIR"/*; do
		[ -e "$f" ] || continue
		if unowned "$f"; then rm -f "$f"; else live=$((live + 1)); fi
	done
	if [ "$live" -lt "$slots_now" ]; then
		tmp=$SLOTDIR/.new.$id
		printf 'id=%s\nsince=%s\ncmd=%s\n' "$id" "$(now)" "$cmdtxt" >"$tmp"
		chmod 644 "$tmp" 2>/dev/null
		exec 5>>"$tmp"
		if flock 5; then
			mv "$tmp" "$SLOTDIR/$id.slot"
			slotfile=$SLOTDIR/$id.slot
			exec 8>&-
			return 0
		fi
		exec 5>&-
	fi
	exec 8>&-
	return 1
}

exec 9>>"$LOCK"
locked=
last_report=-1
last_position=
last_holders=
warned=
waited=0
start=$(date +%s)
slots_now=$SLOTS
quiet_on=
while :; do
	# Quiet hours are re-read on every poll: inside the window the lock holds one slot at a time, and an exclusive run needs every core, so
	# it waits for the window to end before it competes for the lock at all — its own wait line says why, and it takes a ticket only once
	# the window is over.
	quiet_check
	if [ -n "$quiet_on" ]; then slots_now=1; else slots_now=$SLOTS; fi
	if [ "$mode" = excl ] && [ -n "$quiet_on" ]; then
		if [ -n "$ticket" ]; then
			rm -f "$ticket"
			exec 7>&-
			ticket=
		fi
		if [ "$last_report" -lt 0 ] || [ $((waited - last_report)) -ge "$REPORT" ]; then
			echo "waiting for quiet hours ($Q_SPEC${Q_TZ:+, $Q_TZ}) to end: an exclusive run needs every core, and quiet hours hold the machine to one core-capped slot at a time" >&2
			last_report=$waited
		fi
		if [ -z "$warned" ] && [ "$waited" -ge "$WARN" ]; then
			warned=1
			echo "still waiting for the test lock after $WARN s: run a long wait through the aimebu run_command tool, which wakes you when the command ends, instead of waiting inside a turn" >&2
		fi
		inline_guidance
		sleep "$POLL"
		waited=$(($(date +%s) - start))
		continue
	fi
	[ -n "$ticket" ] || ticket_take
	# The queue position: the live tickets ahead of mine, with the stale ones dropped on sight.
	position=1
	for t in "$QUEUE"/*.ticket; do
		[ -e "$t" ] || continue
		if [ "$t" != "$ticket" ]; then
			if unowned "$t"; then rm -f "$t"; continue; fi
			ticket_lane "$t"
			if [ "$tl" -lt "$ml" ] || { [ "$tl" -eq "$ml" ] && [ "$tn" -lt "$mn" ]; }; then position=$((position + 1)); fi
		fi
	done
	if [ -e "$HOLDER" ] && unowned "$HOLDER"; then rm -f "$HOLDER"; fi
	if [ "$position" -eq 1 ]; then
		if [ "$mode" = excl ]; then
			# Exclusive means every slot: the kernel grants the exclusive flock only when the last shared holder is gone.
			if flock -n 9; then break; fi
		else
			# A slot is taken only while the shared flock is already held, so a caller never sits on a token it cannot use, and the token count
			# never lies about who is running.
			if [ -z "$locked" ]; then
				if flock -s -n 9; then locked=1; fi
			fi
			if [ -n "$locked" ]; then
				if [ -z "$slotfile" ]; then slot_take; fi
				if [ -n "$slotfile" ]; then break; fi
			fi
		fi
	elif [ -n "$locked" ]; then
		# A priority ticket has cut ahead while this waiter held the shared lock without a slot yet: give the shared lock back, or this waiter
		# would take the next free slot itself and barge ahead of the ticket the queue owes that slot to. The descriptor stays open, unlocked.
		flock -u 9
		locked=
	fi
	# Who holds what: the live slot tokens first (each is a flocked metadata file), then, when the lock file is held exclusively by a plain
	# flock or an older script, that holder's metadata file — believed only while somebody holds a flock on it.
	held=
	sig=
	count=0
	for f in "$SLOTDIR"/*; do
		[ -e "$f" ] || continue
		if unowned "$f"; then rm -f "$f"; else
			count=$((count + 1))
			held="$held${held:+; }$(field cmd "$f") since $(field since "$f")"
			sig="$sig ${f##*/}"
		fi
	done
	if [ "$count" -gt 0 ]; then
		by="$count of $slots_now slots: $held"
		holders=$sig
	elif [ -e "$HOLDER" ] && ! unowned "$HOLDER"; then
		by="$(field cmd "$HOLDER") since $(field since "$HOLDER")"
		holders=$(field id "$HOLDER")
	else
		by="an unknown holder (a plain flock, or no command line recorded)"
		holders=unknown
	fi
	if [ "$last_report" -lt 0 ] || [ "$position" != "$last_position" ] || [ "$holders" != "$last_holders" ] || [ $((waited - last_report)) -ge "$REPORT" ]; then
		exclusive=
		[ "$mode" = excl ] && exclusive="exclusive, "
		echo "waiting for the test lock (position $position, ${exclusive}${lane}held by $by)" >&2
		last_report=$waited
		last_position=$position
		last_holders=$holders
	fi
	if [ -z "$warned" ] && [ "$waited" -ge "$WARN" ]; then
		warned=1
		echo "still waiting for the test lock after $WARN s: run a long wait through the aimebu run_command tool, which wakes you when the command ends, instead of waiting inside a turn" >&2
	fi
	inline_guidance
	sleep "$POLL"
	waited=$(($(date +%s) - start))
done

# The lock is ours: leave the queue, and run. The slot token (fd 5) and the shared, or exclusive, flock on the lock file (fd 9) stay held on
# descriptors the command inherits, so the hold lasts exactly as long as the command; an exclusive holder also publishes its metadata file
# (locked before it is renamed into place).
rm -f "$ticket"
ticket=
exec 7>&-
holding=1
if [ "$mode" = excl ]; then
	printf 'id=%s\nsince=%s\ncmd=%s\n' "$id" "$(now)" "$cmdtxt" >"$HOLDER.$id"
	chmod 644 "$HOLDER.$id" 2>/dev/null
	exec 6>>"$HOLDER.$id"
	flock 6
	mv -f "$HOLDER.$id" "$HOLDER"
fi
if [ "$mode" = slot ]; then
	export AIMEBU_TEST_LOCK_HELD=slot
else
	export AIMEBU_TEST_LOCK_HELD=exclusive
fi
# A run that starts inside quiet hours gets one line saying why, then the
# lowest active core cap. The final -p flag wins over an earlier GOFLAGS -p.
if [ -n "$quiet_on" ]; then
	echo "test-lock: quiet hours ($Q_SPEC${Q_TZ:+, $Q_TZ}) are on: one slot at a time, and this run is capped at $quiet_core cores (GOMAXPROCS=$quiet_core, -p=$quiet_core for go test through GOFLAGS)" >&2
	export GOMAXPROCS=$quiet_core
	export GOFLAGS="${GOFLAGS:+$GOFLAGS }-p=$quiet_core"
fi
"$@"
exit $?
