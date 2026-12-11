#!/usr/bin/env bash
# Imports the release signing key from GPG_PRIVATE_KEY (ASCII-armoured) into a
# keyring of its own, GNUPGHOME, and has gpg-agent hold PASSPHRASE for it, so
# that goreleaser signs without a prompt. Prints the key's fingerprint and
# writes its public key to <public key file>.
#
#   GNUPGHOME=<new dir> GPG_PRIVATE_KEY=... PASSPHRASE=... \
#     scripts/release/import-signing-key.sh <public key file>
set -euo pipefail

out=${1:?usage: import-signing-key.sh <public key file>}
: "${GNUPGHOME:?set GNUPGHOME to a new directory}" "${GPG_PRIVATE_KEY:?}" "${PASSPHRASE?}"
mkdir -p -m 700 "$GNUPGHOME"
echo allow-preset-passphrase > "$GNUPGHOME/gpg-agent.conf"
gpgconf --kill gpg-agent
printf '%s\n' "$GPG_PRIVATE_KEY" | gpg --batch --quiet --import
for grip in $(gpg --batch --list-secret-keys --with-colons --with-keygrip | awk -F: '$1 == "grp" {print $10}'); do
  printf '%s' "$PASSPHRASE" | "$(gpgconf --list-dirs libexecdir)/gpg-preset-passphrase" --preset "$grip"
done
fingerprint=$(gpg --batch --list-secret-keys --with-colons | awk -F: '$1 == "fpr" {print $10; exit}')
gpg --batch --armor --export "$fingerprint" > "$out"
echo "$fingerprint"
