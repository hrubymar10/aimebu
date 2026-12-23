#!/usr/bin/env bash
set -euo pipefail

# Same release tag grammar as updatecheck.ParseTag: one to five digits per
# number, no leading zeros, and only alpha, beta or rc prereleases.
number='(0|[1-9][0-9]{0,4})'
tag_pattern="^v${number}\.${number}\.${number}(-(alpha|beta|rc)\.${number})?$"
if [ "$#" -ne 1 ] || [[ ! "$1" =~ $tag_pattern ]]; then
    echo "usage: scripts/release-build.sh vMAJOR.MINOR.PATCH[-alpha.N|-beta.N|-rc.N]" >&2
    exit 2
fi

tag="$1"
version="${tag#v}"
repo="$(cd "$(dirname "$0")/.." && pwd)"
dist="${AIMEBU_RELEASE_DIST:-$repo/dist}"
mkdir -p "$dist"
# Resolve the dist directory to an absolute path before the Go packer runs inside
# "$repo": a relative AIMEBU_RELEASE_DIST would otherwise resolve differently for
# the packer (repo cwd) than for mkdir, rm and the checksum step (caller cwd).
dist="$(cd "$dist" && pwd)"
rm -f "$dist"/aimebu_"$version"_*.tar.gz "$dist/checksums.txt"

if command -v sha256sum >/dev/null 2>&1; then
    checksum=(sha256sum)
elif command -v shasum >/dev/null 2>&1; then
    checksum=(shasum -a 256)
else
    echo "release-build: sha256sum or shasum is required" >&2
    exit 1
fi

stage="$(mktemp -d)"
trap 'rm -rf "$stage"' EXIT
for os in darwin linux; do
    for arch in arm64 amd64; do
        archive="aimebu_${version}_${os}_${arch}.tar.gz"
        echo "building $archive"
        (cd "$repo" && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
            go build -trimpath -ldflags "-s -w -X 'main.version=aimebu $tag'" \
            -o "$stage/aimebu" ./cmd/aimebu)
        # Pack with the Go writer (internal/releasearchive), not tar: bsdtar on
        # macOS adds AppleDouble ._aimebu entries when the staged binary carries
        # extended attributes, and the writer also fixes mode, owner and mtime so
        # the archives are deterministic.
        (cd "$repo" && go run ./scripts/releasepack "$dist/$archive" "$stage/aimebu")
        (cd "$dist" && "${checksum[@]}" "$archive") >>"$dist/checksums.txt"
    done
done
