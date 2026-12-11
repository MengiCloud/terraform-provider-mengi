#!/usr/bin/env bash
# Prints the version the next release of the commit checked out gets, vX.Y.Z,
# on stdout, and what changed since the last release on stderr.
#
#   scripts/next-version.sh
#   scripts/next-version.sh --last    # only the last release's tag, if any
#
# The last release is the highest vX.Y.Z tag on an ancestor of HEAD; a tag on
# HEAD itself is the release being made or checked, not the last one.
# Without one, the first release is v0.1.0. Otherwise cmd/nextversion
# compares provider-schema.json at the last release with the provider's
# surface now: a breaking change raises the major (before 1.0 the minor),
# any other change of the schema the minor (before 1.0 the patch), none the
# patch.
set -euo pipefail

cd "$(dirname "$0")/.."
# A shallow clone lacks the tags of earlier commits, and would release
# v0.1.0 again.
if [ "$(git rev-parse --is-shallow-repository)" != false ]; then
  echo "This clone is shallow: run git fetch --unshallow --tags and try again" >&2
  exit 1
fi
tags=$(git tag --list 'v*' --merged HEAD --no-contains HEAD)
last=$(grep -E '^v[0-9]+\.[0-9]+\.[0-9]+$' <<< "$tags" | sort -V | tail -n 1 || true)
if [ "${1:-}" = --last ]; then
  echo "$last"
  exit
fi

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Built first, so that what go prints while building stays out of the list
# of changes.
go build -o "$tmp/nextversion" ./cmd/nextversion
go run ./cmd/providerschema "$tmp/now.json"
# The committed file is what the next release compares with.
if ! cmp -s "$tmp/now.json" provider-schema.json; then
  echo "provider-schema.json is not the provider's: run make generate and commit it" >&2
  exit 1
fi

if [ -z "$last" ]; then
  "$tmp/nextversion"
  exit
fi
if ! git show "$last:provider-schema.json" > "$tmp/last.json" 2> /dev/null; then
  echo "$last has no provider-schema.json to compare with" >&2
  exit 1
fi
"$tmp/nextversion" -last "$last" "$tmp/last.json" "$tmp/now.json"
