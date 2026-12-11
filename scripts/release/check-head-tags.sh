#!/usr/bin/env bash
# Fails when a release tag on HEAD is not the one being released, $1:
# scripts/next-version.sh computes the version without the tags on HEAD, so
# without this check a rerun that selects a lower version could publish a
# second, different version of the same commit.
#
#   scripts/release/check-head-tags.sh vX.Y.Z
set -euo pipefail

cd "$(dirname "$0")/../.."
tag=${1:?usage: check-head-tags.sh vX.Y.Z}
for t in $(git tag --points-at HEAD | grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' || true); do
  if [ "$t" != "$tag" ]; then
    echo "$t is already the release tag on this commit; a different version of it must not be released (wanted $tag)" >&2
    exit 1
  fi
done
