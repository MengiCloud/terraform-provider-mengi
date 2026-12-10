#!/usr/bin/env bash
# Copy the public API spec from a mengicloud checkout and regenerate the client.
#
#   scripts/sync-spec.sh <mengicloud checkout>
#
# Writes api/openapi.json (byte for byte backend/openapi.json in the
# checkout's HEAD commit; uncommitted changes are not copied), records that
# commit in api/openapi.source, and regenerates internal/client/client.gen.go.
# It does not build: a field the provider uses that the API renamed or
# removed fails `go build` in CI, which is the point.
set -euo pipefail

src=${1:?usage: scripts/sync-spec.sh <mengicloud checkout>}
repo=$(cd "$(dirname "$0")/.." && pwd)

commit=$(git -C "$src" rev-parse --verify HEAD)
git -C "$src" show "$commit:backend/openapi.json" > "$repo/api/openapi.json.tmp"
mv "$repo/api/openapi.json.tmp" "$repo/api/openapi.json"
echo "mengicloud $commit" > "$repo/api/openapi.source"

cd "$repo"
go generate ./internal/client
echo "api/openapi.json from mengicloud $commit; client regenerated"
