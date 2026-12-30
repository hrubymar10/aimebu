#!/bin/sh
# Check the full-suite wiring and disposable upgrade worktrees without servers.
set -eu
unset GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_OBJECT_DIRECTORY GIT_DIR GIT_WORK_TREE GIT_IMPLICIT_WORK_TREE GIT_GRAFT_FILE GIT_INDEX_FILE GIT_NO_REPLACE_OBJECTS GIT_REPLACE_REF_BASE GIT_PREFIX GIT_SHALLOW_FILE GIT_COMMON_DIR
root=$(CDPATH='' cd -- "$(dirname "$0")/.." && pwd)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/aimebu-full-wiring.XXXXXXXX")
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM HUP

sh "$root/scripts/test-release-upload-sourcemaps.sh"

make -C "$root" -n test-full-locked > "$tmp/plan"
for check in 'go vet ./...' 'test-upgrade.sh' 'go run ./scripts/e2e/driver' 'go run ./scripts/eval-lane' 'go run ./scripts/livedbcopy' 'test-release-scratch.sh' 'test-tap-commit.sh' 'test-app-tap.sh'; do
    grep -F "$check" "$tmp/plan" >/dev/null || { echo "test-full omits $check" >&2; exit 1; }
done
make -C "$root" -n test-release > "$tmp/release-plan"
for check in 'scripts/releasecheck' 'scripts/standalonecheck'; do
    grep -F "$check" "$tmp/release-plan" >/dev/null || { echo "test-release omits $check" >&2; exit 1; }
done
make -C "$root" -n test-release RELEASE_VERIFY_ONLY=1 > "$tmp/verify-plan"
grep -F 'standalonecheck "$dist/aimebu"' "$tmp/verify-plan" >/dev/null || { echo "verify-only does not check the custom dist's aimebu" >&2; exit 1; }
if grep -F 'standalonecheck dist/aimebu' "$tmp/verify-plan" >/dev/null; then
    echo "verify-only still hardcodes dist/aimebu" >&2; exit 1
fi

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
# A go that builds an empty file, and runs the upgrade driver as a stub: `go run ./scripts/upgradesmoke OLD NEW SCRATCH`.
cat > "$tmp/bin/go" <<'SH'
#!/bin/sh
if [ "$1" = run ]; then
    [ "$2" = ./scripts/upgradesmoke ] && [ -f "$3" ] && [ -f "$4" ] && [ -d "$5" ] || exit 2
    exit "${SMOKE_EXIT:-0}"
fi
[ "$1" = build ] || exit 2
while [ "$#" -gt 0 ]; do
    if [ "$1" = -o ]; then : > "$2"; exit 0; fi
    shift
done
exit 2
SH
# Nothing in the upgrade path may start node: this stub fails any call (the owner's macOS has none).
cat > "$tmp/bin/node" <<'SH'
#!/bin/sh
echo 'the upgrade smoke started a host node' >&2
exit 99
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
# The eval lane fails the same way: it is a Docker lane like e2e, and a
# host without Docker must fail test-full at its prerequisite, not inside
# a lane that half-ran.
if PATH="$tmp/bin" "$make_bin" -C "$root" test-eval-task > "$tmp/eval-lane.log" 2>&1; then
    echo 'test-eval-task passed without Docker' >&2; exit 1
fi
grep -F 'Docker is required' "$tmp/eval-lane.log" >/dev/null || { cat "$tmp/eval-lane.log" >&2; exit 1; }
sh "$root/scripts/test-test-full-lock.sh"

# The lock-nesting check without setsid must not trust a python3 that only claims to work: one that exits 0 doing nothing, and one that hangs,
# must both end in the fail-fast message, the hanging one within the probe's bound (five seconds, plus the time the shell needs).
mkdir "$tmp/probe-bin"
for tool in sh make mktemp cp chmod cat grep sleep kill rm mkdir dirname env date head cut tr timeout gtimeout; do
    found=$(command -v "$tool" 2>/dev/null || true)
    case "$found" in /*) ln -s "$found" "$tmp/probe-bin/$tool" ;; esac
done
for fake in idle hang; do
    rm -f "$tmp/probe-bin/python3"
    case "$fake" in
    idle) printf '#!/bin/sh\nexit 0\n' > "$tmp/probe-bin/python3" ;;
    hang) printf '#!/bin/sh\nexec sleep 60\n' > "$tmp/probe-bin/python3" ;;
    esac
    chmod +x "$tmp/probe-bin/python3"
    started=$(date +%s)
    if PATH="$tmp/probe-bin" "$tmp/probe-bin/sh" "$root/scripts/test-test-full-lock.sh" > "$tmp/probe-$fake.log" 2>&1; then
        echo "lock nesting accepted a $fake python3 without setsid" >&2; exit 1
    fi
    grep -F 'needs setsid or a working python3' "$tmp/probe-$fake.log" >/dev/null || { cat "$tmp/probe-$fake.log" >&2; echo "no fail-fast message with a $fake python3" >&2; exit 1; }
    [ $(( $(date +%s) - started )) -le 15 ] || { echo "the $fake python3 probe was not bounded" >&2; exit 1; }
done
echo 'full-suite wiring, upgrade cleanup, and Docker prerequisite: passed'
