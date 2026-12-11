#!/usr/bin/env bash
# Fails when the last release tag before HEAD, the one scripts/next-version.sh
# compares with, has no published GitHub release: a tag whose release was
# refused or did not finish. Comparing with it would compare with a schema
# no user got, and could release a breaking change as a patch.
#
#   GH_TOKEN=<token> scripts/release/check-last-release.sh
set -euo pipefail

cd "$(dirname "$0")/../.."
last=$(scripts/next-version.sh --last)
[ -n "$last" ] || exit 0
if ! scripts/release/published.sh "$last"; then
  echo "$last, the last release tag before this commit, has no published release: finish it by running its release again, or delete the tag" >&2
  exit 1
fi
echo "$last is published"
