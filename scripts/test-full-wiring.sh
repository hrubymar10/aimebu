#!/bin/sh
# Check the full-suite wiring and disposable upgrade worktrees without servers.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/aimebu-full-wiring.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

make -C "$root" -n test-full-locked > "$tmp/plan"
for check in 'go vet ./...' 'test-upgrade.sh' 'go run ./scripts/e2e/driver' 'test-release-build.cjs' 'test-standalone.cjs'; do
    grep -F "$check" "$tmp/plan" >/dev/null || { echo "test-full omits $check" >&2; exit 1; }
done

mkdir "$tmp/bin" "$tmp/repo"
cat > "$tmp/bin/go" <<'SH'
#!/bin/sh
[ "$1" = build ] || exit 2
while [ "$#" -gt 0 ]; do
    if [ "$1" = -o ]; then : > "$2"; exit 0; fi
    shift
done
exit 2
SH
cat > "$tmp/bin/node" <<'SH'
#!/bin/sh
[ -f "$2" ] && [ -f "$3" ] && [ -d "$4" ] || exit 2
exit "${SMOKE_EXIT:-0}"
SH
chmod +x "$tmp/bin/go" "$tmp/bin/node"
(
    cd "$tmp/repo"
    git init -q
    git -c user.name=fixture -c user.email=fixture@example.invalid commit -q --allow-empty -m fixture
    git tag v1.0.0
    before=$(git worktree list --porcelain | grep -c '^worktree ')
    GOPATH="$tmp/gopath" GOCACHE="$tmp/gocache" GOMODCACHE="$tmp/gomodcache" \
        PATH="$tmp/bin:$PATH" sh "$root/scripts/test-upgrade.sh" v1.0.0 HEAD > "$tmp/pass.log"
    after=$(git worktree list --porcelain | grep -c '^worktree ')
    [ "$before" = "$after" ] || { echo 'upgrade left a worktree after success' >&2; exit 1; }
    if GOPATH="$tmp/gopath" GOCACHE="$tmp/gocache" GOMODCACHE="$tmp/gomodcache" \
        SMOKE_EXIT=7 PATH="$tmp/bin:$PATH" sh "$root/scripts/test-upgrade.sh" v1.0.0 HEAD > "$tmp/fail.log" 2>&1; then
        echo 'upgrade accepted a failing smoke' >&2; exit 1
    fi
    after=$(git worktree list --porcelain | grep -c '^worktree ')
    [ "$before" = "$after" ] || { echo 'upgrade left a worktree after failure' >&2; exit 1; }
)

make_bin=$(command -v make)
if PATH="$tmp/bin" "$make_bin" -C "$root" e2e > "$tmp/docker.log" 2>&1; then
    echo 'e2e passed without Docker' >&2; exit 1
fi
grep -F 'Docker is required' "$tmp/docker.log" >/dev/null || { cat "$tmp/docker.log" >&2; exit 1; }
echo 'full-suite wiring, upgrade cleanup, and Docker prerequisite: passed'
