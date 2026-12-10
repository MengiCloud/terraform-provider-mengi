#!/usr/bin/env bash
# Installs the Terraform or OpenTofu CLI that CI tests with, after checking
# the download against its pinned SHA-256, into $RUNNER_TEMP/bin, which it
# adds to the job's PATH.
#
#   scripts/install-cli.sh terraform|tofu
set -euo pipefail

terraform_version=1.14.1
tofu_version=1.13.11

tool=${1:?usage: scripts/install-cli.sh terraform|tofu}
arch=$(dpkg --print-architecture)
case "$tool-$arch" in
  terraform-amd64) sha256=9f53070ee626df9e157887c1d3f9af3d8107a1b654371cd99040629eed698b27 ;;
  terraform-arm64) sha256=b2bb6aada17e2954d6b6a6f1e615884cacfd94b3879d8b4644f80b1c5020ac75 ;;
  tofu-amd64) sha256=a1a6709a90d0e83a8ad8108df9a1aeec7e9d33127670e5a4ccbe244125a79e44 ;;
  tofu-arm64) sha256=f161e2190a1b1c743748bc73acb2a0d9f139e01334d10fbf5213ced0cf7484aa ;;
  *) echo "no pinned $tool for linux/$arch" >&2; exit 1 ;;
esac
case "$tool" in
  terraform) url=https://releases.hashicorp.com/terraform/$terraform_version/terraform_${terraform_version}_linux_$arch.zip ;;
  tofu) url=https://github.com/opentofu/opentofu/releases/download/v$tofu_version/tofu_${tofu_version}_linux_$arch.tar.gz ;;
esac

bin=${RUNNER_TEMP:-/tmp}/bin
archive=$(mktemp)
mkdir -p "$bin"
curl --retry 5 --retry-delay 10 --retry-all-errors -fsSL -o "$archive" "$url"
echo "$sha256  $archive" | sha256sum -c -
case "$url" in
  *.zip) python3 -c 'import sys, zipfile; zipfile.ZipFile(sys.argv[1]).extract(sys.argv[2], sys.argv[3])' \
    "$archive" "$tool" "$bin" ;;
  *) tar -xzf "$archive" -C "$bin" "$tool" ;;
esac
chmod +x "$bin/$tool"
rm -f "$archive"
if [ -n "${GITHUB_PATH:-}" ]; then
  echo "$bin" >> "$GITHUB_PATH"
fi
"$bin/$tool" version
