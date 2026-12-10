# Terraform provider for Mengi Cloud

Manage Mengi Cloud resources (deployments, secrets and more) as code with
Terraform or OpenTofu.

Source address: `mengicloud/mengi`. Licensed under the Mozilla Public License 2.0.

## Development

Needs Go 1.26. `make build`, `make test` (unit tests) and `make docs`, which
regenerates `docs/` from the schema, `templates/` and `examples/`.

`provider-schema.json` lists what the provider offers its users, for the
release workflow to choose the next version from; `make generate` rewrites
it.

The API client in `internal/client` is generated from `api/openapi.json`, a
copy of the Mengi Cloud backend's spec. `scripts/sync-spec.sh <mengicloud
checkout>` copies a newer one and regenerates; `go build ./...` then fails
wherever the provider uses something the API renamed or removed.

Acceptance tests run against a local, offline Mengi Cloud stack with a fake
worker that moves deployments and databases named `tfacc-*` along:

```sh
scripts/acc-stack.sh up <mengicloud checkout>   # writes .acc/env
make testacc                                     # Terraform 1.11 or later
make testacc-tofu TOFU=/path/to/tofu             # OpenTofu 1.11 or later
scripts/acc-stack.sh down
```

Releases: see [RELEASING.md](RELEASING.md).
