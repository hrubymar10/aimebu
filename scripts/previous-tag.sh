#!/bin/sh
# Prints the latest released version tag that does not point at the checked-out commit.
# Pre-release tags sort before their release (v2.0.0-alpha.2 < v2.0.0-rc.1 < v2.0.0).
# usage: scripts/previous-tag.sh [<ref>]   (default HEAD; needs the tags, so a full fetch in CI)
set -eu
ref=${1:-HEAD}
head=$(git rev-parse --verify "$ref^{commit}")
git -c versionsort.suffix=- tag --list 'v[0-9]*' --sort=-v:refname | while read -r tag; do
	[ "$(git rev-parse --verify "refs/tags/$tag^{commit}")" = "$head" ] && continue
	echo "$tag"
	break
done | { read -r tag || { echo 'no earlier release tag' >&2; exit 1; }; echo "$tag"; }
