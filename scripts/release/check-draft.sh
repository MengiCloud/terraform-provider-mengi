#!/usr/bin/env bash
# Fails when a draft GitHub release of a tag exists but the tag does not: a
# release given up by deleting its tag. goreleaser would reuse that draft,
# and a file of the earlier attempt that this one does not build again would
# be published with it. On a run again of a release, the tag exists and the
# draft is its own.
#
#   GH_TOKEN=<token> scripts/release/check-draft.sh vX.Y.Z
set -euo pipefail

tag=${1:?usage: check-draft.sh <tag>}
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "$tag is not a vX.Y.Z tag" >&2; exit 2; }
repo=${GITHUB_REPOSITORY:-MengiCloud/terraform-provider-mengi}
cd "$(dirname "$0")/../.."
if git rev-parse -q --verify "refs/tags/$tag" > /dev/null; then
  exit 0
fi
drafts=$(gh api --paginate "repos/$repo/releases" --jq ".[] | select(.draft and .tag_name == \"$tag\") | .html_url")
if [ -n "$drafts" ]; then
  echo "A draft release of $tag is left from a release given up: delete it, then release again. $drafts" >&2
  exit 1
fi
