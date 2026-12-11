#!/usr/bin/env bash
# Checks that the one GitHub release of <tag>, the draft about to be
# published, holds exactly the release files in <dist>, byte for byte.
# goreleaser reuses a draft of the version: one left by an attempt that was
# given up could hold a file this run did not build, which publishing would
# ship.
#
#   GH_TOKEN=<token> scripts/release/check-release-assets.sh vX.Y.Z <dist>
set -euo pipefail

usage="usage: check-release-assets.sh <tag> <dist>"
tag=${1:?$usage}
dist=${2:?$usage}
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "$tag is not a vX.Y.Z tag" >&2; exit 2; }
repo=${GITHUB_REPOSITORY:-MengiCloud/terraform-provider-mengi}
name=terraform-provider-mengi_${tag#v}
fail() { echo "$1" >&2; exit 1; }

want=$(cd "$dist" && for f in "$name"_*.zip "${name}_SHA256SUMS" "${name}_SHA256SUMS.sig" "${name}_manifest.json"; do
  echo "$f sha256:$(sha256sum "$f" | cut -d' ' -f1)"
done | sort)

ids=$(gh api --paginate "repos/$repo/releases" --jq ".[] | select(.tag_name == \"$tag\") | .id")
[ "$(grep -c . <<< "$ids" || true)" = 1 ] || fail "$tag has $(grep -c . <<< "$ids" || true) releases, not one: delete the drafts of attempts given up."
got=$(gh api --paginate "repos/$repo/releases/$ids/assets" --jq '.[] | "\(.name) \(.digest)"' | sort)
[ "$got" = "$want" ] || fail "The release of $tag does not hold exactly the files this run built: delete its draft release and run the release again.
$(diff <(echo "$want") <(echo "$got") || true)"
