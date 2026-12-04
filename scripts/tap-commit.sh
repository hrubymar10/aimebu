#!/usr/bin/env bash
# Publish a rendered formula through GitHub's signed commit API.
set -euo pipefail

if [ -z "${GH_TOKEN:-}" ]; then
  echo 'HOMEBREW_TAP_TOKEN is absent; skipping tap update.'
  exit 0
fi
if [ "$#" -ne 3 ]; then
  echo 'usage: tap-commit.sh FORMULA REPOSITORY TAG' >&2
  exit 2
fi
formula="$1"
repository="$2"
tag="$3"
branch=master
path=Formula/aimebu.rb

contents="$(base64 < "$formula" | tr -d '\r\n')"
current="$(gh api "repos/$repository/contents/$path?ref=$branch" --jq .content | tr -d '\r\n')"
if [ "$contents" = "$current" ]; then
  echo 'Tap formula is unchanged; skipping commit.'
  exit 0
fi
head="$(gh api "repos/$repository/git/ref/heads/$branch" --jq .object.sha)"
# GraphQL variables must remain literal in the mutation text.
# shellcheck disable=SC2016
gh api graphql \
  -f query='mutation($repository: String!, $branch: String!, $expectedHeadOid: GitObjectID!, $path: String!, $contents: Base64String!, $headline: String!) {
    createCommitOnBranch(input: {
      branch: {repositoryNameWithOwner: $repository, branchName: $branch}
      expectedHeadOid: $expectedHeadOid
      message: {headline: $headline}
      fileChanges: {additions: [{path: $path, contents: $contents}]}
    }) { commit { oid } }
  }' \
  -f "repository=$repository" \
  -f "branch=$branch" \
  -f "expectedHeadOid=$head" \
  -f "path=$path" \
  -f "contents=$contents" \
  -f "headline=chore(aimebu): update to $tag"
