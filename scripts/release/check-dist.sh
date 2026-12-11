#!/usr/bin/env bash
# Checks that the release files goreleaser wrote to <dist> are what the
# Terraform Registry needs to publish version <version>, signed by the key
# in <public key file>:
#
#   scripts/release/check-dist.sh <dist> <version> <public key file>
#
# - a zip per platform below, terraform-provider-mengi_<version>_<os>_<arch>.zip,
#   holding the executable terraform-provider-mengi_v<version> (.exe on
#   Windows);
# - terraform-provider-mengi_<version>_manifest.json, the repository's
#   terraform-registry-manifest.json, which declares protocol 6.0;
# - terraform-provider-mengi_<version>_SHA256SUMS listing exactly those files,
#   with their hashes;
# - its detached signature, .sig, binary rather than ASCII-armoured, by an
#   RSA key (the registry takes RSA and DSA keys only), that verifies
#   against the public key.
#
# It copies the manifest into <dist> under its release name, as the release
# attaches it.
set -euo pipefail

dist=${1:?usage: check-dist.sh <dist> <version> <public key file>}
version=${2:?usage: check-dist.sh <dist> <version> <public key file>}
pubkey=${3:?usage: check-dist.sh <dist> <version> <public key file>}
repo=$(cd "$(dirname "$0")/../.." && pwd)
name=terraform-provider-mengi
platforms="darwin_amd64 darwin_arm64 freebsd_386 freebsd_amd64 freebsd_arm freebsd_arm64
  linux_386 linux_amd64 linux_arm linux_arm64 windows_386 windows_amd64 windows_arm64"
sums=${name}_${version}_SHA256SUMS
manifest=${name}_${version}_manifest.json

failed=0
fail() { echo "::error::$1" >&2; failed=1; }

cp "$repo/terraform-registry-manifest.json" "$dist/$manifest"
python3 - "$dist/$manifest" <<'PY' || fail "$manifest does not declare protocol 6.0 alone"
import json, sys
m = json.load(open(sys.argv[1]))
sys.exit(0 if m == {"version": 1, "metadata": {"protocol_versions": ["6.0"]}} else 1)
PY

want=$manifest
for p in $platforms; do
  zip=${name}_${version}_$p.zip
  want="$want $zip"
  exe=${name}_v$version
  case $p in windows_*) exe=$exe.exe ;; esac
  if [ ! -f "$dist/$zip" ]; then
    fail "$zip is missing"
    continue
  fi
  python3 - "$dist/$zip" "$exe" <<'PY' || fail "$zip does not hold one executable $exe"
import stat, sys, zipfile
zip_path, exe = sys.argv[1:]
infos = zipfile.ZipFile(zip_path).infolist()
providers = [i.filename for i in infos if i.filename.startswith("terraform-provider-")]
mode = next((i.external_attr >> 16 for i in infos if i.filename == exe), 0)
sys.exit(0 if providers == [exe] and (exe.endswith(".exe") or mode & stat.S_IXUSR) else 1)
PY
done

listed=$(awk '{print $2}' "$dist/$sums" | sort)
expected=$(printf '%s\n' $want | sort)
[ "$listed" = "$expected" ] || fail "$sums lists $(echo $listed), want $(echo $expected)"
(cd "$dist" && sha256sum --quiet -c "$sums") || fail "a file does not match its hash in $sums"

sig=$dist/$sums.sig
# An ASCII-armoured signature starts with "-----BEGIN".
[ "$(head -c 5 "$sig")" != "-----" ] || fail "$sums.sig is ASCII-armoured; the registry wants a binary signature"
keyring=$(mktemp -d)
trap 'rm -rf "$keyring"' EXIT
gpg --homedir "$keyring" --batch --quiet --import "$pubkey"
gpg --homedir "$keyring" --batch --list-packets "$sig" | grep -q 'algo 1,' ||
  fail "$sums.sig is not an RSA signature"
gpg --homedir "$keyring" --batch --status-fd 1 --verify "$sig" "$dist/$sums" 2> /dev/null | grep -q '^\[GNUPG:\] VALIDSIG ' ||
  fail "$sums.sig does not verify against $pubkey"

[ "$failed" = 0 ] || exit 1
echo "$dist holds a complete, signed release of $name $version"
