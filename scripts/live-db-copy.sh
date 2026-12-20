#!/bin/sh
# live-db-copy.sh [config-root]
#
# Copies the server's live SQLite database and its -wal sidecar into a fresh
# private temp directory and runs PRAGMA integrity_check on the COPY only.
# Use this instead of opening ~/.aimebu*/server/*.sqlite* yourself: a second
# process touching the live database — even read-only, even for one query —
# can corrupt it through the WAL while the server writes it, and has crashed
# the server once. The script never opens the live file through sqlite and
# never copies the -shm file.
#
# The config root defaults to ~/.aimebu; pass another one (for example
# ~/.aimebu-dev) as the argument. The copy is a point-in-time snapshot, not a
# backup: delete its directory when you are done with it.

set -u

die() {
	printf 'live-db-copy.sh: %s\n' "$1" >&2
	exit 1
}

root=${1:-}
case $root in
'') root=$HOME/.aimebu ;;
~/*) root=$HOME/${root#~/} ;;
~) root=$HOME ;;
esac

[ -d "$root/server" ] || die "no server directory under $root"
db=$root/server/aimebu.sqlite
[ -f "$db" ] || die "no database at $db"
wal=$db-wal
has_wal=0
[ -f "$wal" ] && has_wal=1

tmp=$(mktemp -d) || die "mktemp -d failed"
chmod 700 "$tmp" || die "chmod on the temp directory failed"

check_copy() {
	# The integrity check runs on the copy only; its own -shm/-journal
	# sidecars are created beside it, in the temp directory.
	[ "$(sqlite3 "$tmp/aimebu.sqlite" 'PRAGMA integrity_check;')" = ok ]
}

checked=no
attempt=0
while :; do
	attempt=$((attempt + 1))
	rm -f "$tmp/aimebu.sqlite" "$tmp/aimebu.sqlite-wal"
	cp "$db" "$tmp/aimebu.sqlite" || die "copying $db failed"
	if [ "$has_wal" = 1 ]; then
		cp "$wal" "$tmp/aimebu.sqlite-wal" || die "copying $wal failed"
	fi
	if ! command -v sqlite3 >/dev/null 2>&1; then
		printf 'live-db-copy.sh: sqlite3 not found; the copy was made but PRAGMA integrity_check was skipped\n' >&2
		checked=skipped
		break
	fi
	if check_copy; then
		checked=yes
		break
	fi
	if [ "$attempt" -ge 3 ]; then
		rm -rf "$tmp"
		die "the copy failed PRAGMA integrity_check 3 times (the server may be writing heavily); try again"
	fi
	sleep 2
done

printf 'copy: %s\n' "$tmp/aimebu.sqlite"
printf 'note: point-in-time snapshot of %s (integrity_check: %s); delete the copy directory %s when you are done\n' "$db" "$checked" "$tmp"
