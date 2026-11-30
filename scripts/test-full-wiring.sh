#!/bin/sh
# Check the full-suite wiring and disposable upgrade worktrees without servers.
set -eu
root=$(CDPATH= cd -- "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/aimebu-full-wiring.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

make -C "$root" -n test-full-locked > "$tmp/plan"
for check in 'go vet ./...' 'test-upgrade.sh' 'go run ./scripts/e2e/driver' 'test-release-scratch.sh'; do
    grep -F "$check" "$tmp/plan" >/dev/null || { echo "test-full omits $check" >&2; exit 1; }
done
make -C "$root" -n test-release > "$tmp/release-plan"
for check in 'scripts/releasecheck' 'scripts/standalonecheck'; do
    grep -F "$check" "$tmp/release-plan" >/dev/null || { echo "test-release omits $check" >&2; exit 1; }
done

# The full-suite release wrapper must use a clean checkout and remove it even
# when a local dist/ exists. Stub only the expensive make test-release leaf.
mkdir "$tmp/release-bin"
cat > "$tmp/release-bin/make" <<'SH'
#!/bin/sh
[ "$1" = test-release ] && [ ! -e dist ] && [ -n "${RELEASE_CHECKOUT_RECORD:-}" ] || exit 2
printf '%s' "$PWD" > "$RELEASE_CHECKOUT_RECORD"
SH
chmod +x "$tmp/release-bin/make"
before_release=$(git -C "$root" worktree list --porcelain | grep -c '^worktree ')
RELEASE_CHECKOUT_RECORD="$tmp/release-checkout" PATH="$tmp/release-bin:$PATH" \
    "$root/scripts/test-release-scratch.sh" > "$tmp/release.log"
release_checkout=$(cat "$tmp/release-checkout")
[ ! -e "$release_checkout" ] || { echo 'release left a scratch checkout' >&2; exit 1; }
after_release=$(git -C "$root" worktree list --porcelain | grep -c '^worktree ')
[ "$before_release" = "$after_release" ] || { echo 'release left a worktree' >&2; exit 1; }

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
sh "$root/scripts/test-test-full-lock.sh"
echo 'full-suite wiring, upgrade cleanup, and Docker prerequisite: passed'
