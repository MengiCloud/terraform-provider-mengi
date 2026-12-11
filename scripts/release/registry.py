#!/usr/bin/env python3
"""Serves release files to Terraform and OpenTofu as a provider registry.

    registry.py <dist> <public key file> <port> <TLS certificate> <TLS key>

Speaks the provider registry protocol over HTTPS on 127.0.0.1:<port> for
the provider mengicloud/mengi, at the one version whose SHA256SUMS is in
<dist>, as registry.terraform.io serves a GitHub release: the platforms and
hashes come from SHA256SUMS, the protocol versions from the release's
manifest, and the signing key is <public key file>. Terraform then installs
the provider as it would from the registry, checking the signature and the
hashes. Point a CLI at it with a host block in its CLI configuration
(install-proof.sh does).
"""

import http.server
import json
import os
import re
import ssl
import subprocess
import sys

NAME = "terraform-provider-mengi"
PROVIDER = "/v1/providers/mengicloud/mengi"


def release(dist, pubkey):
    sums = [f for f in os.listdir(dist) if f.startswith(NAME + "_") and f.endswith("_SHA256SUMS")]
    if len(sums) != 1:
        sys.exit(f"want one {NAME}_<version>_SHA256SUMS in {dist}, found {sums}")
    sums = sums[0]
    version = sums[len(NAME) + 1:-len("_SHA256SUMS")]
    hashes = {}
    with open(os.path.join(dist, sums)) as f:
        for line in f:
            digest, name = line.split()
            hashes[name] = digest
    with open(os.path.join(dist, f"{NAME}_{version}_manifest.json")) as f:
        protocols = json.load(f)["metadata"]["protocol_versions"]
    zips = {}
    for name in hashes:
        m = re.fullmatch(rf"{NAME}_{re.escape(version)}_([a-z0-9]+)_([a-z0-9]+)\.zip", name)
        if m:
            zips[(m[1], m[2])] = name
    with open(pubkey) as f:
        armor = f.read()
    key_id = subprocess.run(["gpg", "--show-keys", "--with-colons", pubkey], check=True,
                            capture_output=True, text=True).stdout
    key_id = next(line.split(":")[4] for line in key_id.splitlines() if line.startswith("pub:"))
    return {"version": version, "sums": sums, "hashes": hashes, "protocols": protocols, "zips": zips,
            "keys": {"gpg_public_keys": [{"key_id": key_id, "ascii_armor": armor}]}}


def handler(dist, rel, base):
    class Registry(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            path = self.path.split("?")[0]
            if path == PROVIDER + "/versions":
                platforms = [{"os": o, "arch": a} for o, a in sorted(rel["zips"])]
                return self.json({"versions": [
                    {"version": rel["version"], "protocols": rel["protocols"], "platforms": platforms}]})
            m = re.fullmatch(PROVIDER + r"/([^/]+)/download/([a-z0-9]+)/([a-z0-9]+)", path)
            if m and m[1] == rel["version"] and (m[2], m[3]) in rel["zips"]:
                zip_name = rel["zips"][(m[2], m[3])]
                return self.json({
                    "protocols": rel["protocols"], "os": m[2], "arch": m[3], "filename": zip_name,
                    "download_url": f"{base}/files/{zip_name}",
                    "shasums_url": f"{base}/files/{rel['sums']}",
                    "shasums_signature_url": f"{base}/files/{rel['sums']}.sig",
                    "shasum": rel["hashes"][zip_name],
                    "signing_keys": rel["keys"],
                })
            name = path.removeprefix("/files/")
            if path.startswith("/files/") and (name in rel["hashes"] or name == rel["sums"] + ".sig"
                                               or name == rel["sums"]):
                with open(os.path.join(dist, name), "rb") as f:
                    return self.send(200, "application/octet-stream", f.read())
            self.send(404, "text/plain", b"not found\n")

        def json(self, body):
            self.send(200, "application/json", json.dumps(body).encode())

        def send(self, status, content_type, body):
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

    return Registry


def main():
    if len(sys.argv) != 6:
        sys.exit(__doc__)
    dist, pubkey, port, cert, key = sys.argv[1:]
    rel = release(dist, pubkey)
    server = http.server.ThreadingHTTPServer(("127.0.0.1", int(port)),
                                             handler(dist, rel, f"https://localhost:{port}"))
    tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    tls.load_cert_chain(cert, key)
    server.socket = tls.wrap_socket(server.socket, server_side=True)
    print(f"serving mengicloud/mengi {rel['version']} for {len(rel['zips'])} platforms on port {port}",
          flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
