#!/usr/bin/env bash
# Says whether the GitHub release of a tag is published: exits 0 when it is,
# 1 when it is not (no release, or a draft), 2 when GitHub cannot tell.
#
#   GH_TOKEN=<token> scripts/release/published.sh vX.Y.Z
set -uo pipefail

tag=${1:?usage: published.sh <tag>}
repo=${GITHUB_REPOSITORY:-MengiCloud/terraform-provider-mengi}
# This endpoint finds published releases only, never drafts.
if out=$(gh api "repos/$repo/releases/tags/$tag" --jq .html_url 2>&1); then
  exit 0
fi
if grep -q "HTTP 404" <<< "$out"; then
  exit 1
fi
echo "Cannot tell whether $tag is released: $out" >&2
exit 2
