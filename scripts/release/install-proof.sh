#!/usr/bin/env bash
# Installs the provider from the release files in <dist> with Terraform and
# with OpenTofu the way a user gets it from their registries, and plans the
# example configuration of the generated docs against the stack that
# scripts/acc-stack.sh started:
#
#   scripts/release/install-proof.sh <dist> <public key file>
#
# scripts/release/registry.py serves <dist> over HTTPS on 127.0.0.1, and a
# CLI configuration points registry.terraform.io and registry.opentofu.org
# at it, so `init` resolves source "mengicloud/mengi" there and checks the
# signature of SHA256SUMS against the key and each zip against SHA256SUMS.
# The configuration is the example of docs/index.md followed by the one of
# docs/resources/deployment.md, which reads the stack's cluster "prod-eu"
# through the API and plans a secret and a deployment. Needs Linux, where Go
# programs trust the certificate in SSL_CERT_FILE, terraform and tofu on the
# PATH, and .acc/env.
set -euo pipefail

dist=$(cd "${1:?usage: install-proof.sh <dist> <public key file>}" && pwd)
pubkey=${2:?usage: install-proof.sh <dist> <public key file>}
repo=$(cd "$(dirname "$0")/../.." && pwd)
port=${REGISTRY_PORT:-39443}
version=$(basename "$dist"/terraform-provider-mengi_*_SHA256SUMS)
version=${version#terraform-provider-mengi_}
version=${version%_SHA256SUMS}
key_id=$(gpg --show-keys --with-colons "$pubkey" | awk -F: '$1 == "pub" {print $5; exit}')

work=$(mktemp -d)
registry_pid=
cleanup() {
  [ -z "$registry_pid" ] || kill "$registry_pid" 2> /dev/null || true
  rm -rf "$work"
}
trap cleanup EXIT

openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost \
  -addext subjectAltName=DNS:localhost -keyout "$work/tls.key" -out "$work/tls.crt" 2> /dev/null
python3 "$repo/scripts/release/registry.py" "$dist" "$pubkey" "$port" "$work/tls.crt" "$work/tls.key" &
registry_pid=$!
for _ in $(seq 50); do
  curl -sf --cacert "$work/tls.crt" -o /dev/null "https://localhost:$port/v1/providers/mengicloud/mengi/versions" && break
  sleep 0.2
done

# example <doc> prints the first terraform block after "## Example Usage".
example() {
  awk '/^## Example Usage/ {found = 1} found && /^```terraform/ {inside = 1; next}
       inside && /^```/ {exit} inside {print}' "$1"
}
{
  example "$repo/docs/index.md"
  echo
  example "$repo/docs/resources/deployment.md"
} > "$work/main.tf"

set -a
# shellcheck source=/dev/null
. "$repo/.acc/env"
set +a
export SSL_CERT_FILE=$work/tls.crt CHECKPOINT_DISABLE=1 TF_IN_AUTOMATION=1

rc=0
for cli in terraform tofu; do
  case $cli in
    terraform) host=registry.terraform.io ;;
    tofu) host=registry.opentofu.org ;;
  esac
  dir=$work/$cli
  mkdir -p "$dir"
  cp "$work/main.tf" "$dir/"
  cat > "$dir/cli.tfrc" <<TFRC
host "$host" {
  services = {
    "providers.v1" = "https://localhost:$port/v1/providers/"
  }
}
TFRC
  export TF_CLI_CONFIG_FILE=$dir/cli.tfrc
  echo "== $cli init"
  if ! (cd "$dir" && "$cli" init -input=false -no-color) | tee "$dir/init.log"; then
    echo "::error::$cli init failed"
    rc=1
    continue
  fi
  # The registry protocol path ran its checks: the provider came from it,
  # signed by the release key.
  if ! grep -Eq "Installed mengicloud/mengi v$version \((self-)?signed, key ID $key_id\)" "$dir/init.log"; then
    echo "::error::$cli did not install mengicloud/mengi v$version signed by key $key_id"
    rc=1
    continue
  fi
  echo "== $cli plan"
  plan_rc=0
  (cd "$dir" && "$cli" plan -input=false -no-color -detailed-exitcode -var db_password=dry-run-password) |
    tee "$dir/plan.log" || plan_rc=$?
  # -detailed-exitcode: 2 is a plan with changes, which a new stack wants.
  if [ "$plan_rc" != 2 ] || ! grep -q 'mengi_deployment.web will be created' "$dir/plan.log" ||
    ! grep -q 'data.mengi_cluster.prod: Read complete' "$dir/plan.log"; then
    echo "::error::$cli plan of the docs' example failed (exit $plan_rc)"
    rc=1
  fi
done
[ "$rc" = 0 ] && echo "Terraform and OpenTofu installed mengicloud/mengi v$version from $dist and planned the docs' example"
exit $rc
