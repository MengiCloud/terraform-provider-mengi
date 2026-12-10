#!/usr/bin/env bash
# Copy the public API spec from a mengicloud checkout and regenerate the client.
#
#   scripts/sync-spec.sh <mengicloud checkout>
#
# Writes api/openapi.json (byte for byte backend/openapi.json), records the
# commit it came from in api/openapi.source, and regenerates
# internal/client/client.gen.go. It does not build: a field the provider uses
# that the API renamed or removed fails `go build` in CI, which is the point.
set -euo pipefail

src=${1:?usage: scripts/sync-spec.sh <mengicloud checkout>}
repo=$(cd "$(dirname "$0")/.." && pwd)
spec="$src/backend/openapi.json"
[ -f "$spec" ] || { echo "no backend/openapi.json in $src" >&2; exit 1; }

cp "$spec" "$repo/api/openapi.json"
commit=$(git -C "$src" rev-parse HEAD 2>/dev/null || echo unknown)
echo "mengicloud $commit" > "$repo/api/openapi.source"

cd "$repo"
go generate ./internal/client
echo "api/openapi.json from mengicloud $commit; client regenerated"
