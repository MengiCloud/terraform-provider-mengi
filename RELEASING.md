# Releasing

Releases go to the Terraform Registry (and the OpenTofu Registry, which
mirrors GitHub releases) as `mengicloud/mengi`. The workflow
`.github/workflows/release.yml` makes them; nobody builds or tags by hand.

## How the version is chosen

`provider-schema.json` describes what the provider offers: every resource,
data source and provider argument, its type, whether it must or can be set,
whether it is sensitive, and whether changing it replaces the resource
(`make generate` rewrites it; CI fails when it is stale).
`scripts/next-version.sh` compares it with the one of the last release tag:

| Change since the last release | 1.0 and later | Before 1.0 |
| --- | --- | --- |
| Breaking: a resource, data source or attribute removed or renamed, a new required argument, a type change, an argument that now replaces the resource, can no longer be set or becomes sensitive | major | minor |
| Any other schema change, such as a new resource or optional argument | minor | patch |
| No schema change | patch | patch |

The first release is v0.1.0. Before 1.0, users who pin `~> 0.N.0` get no
release with a change the comparison calls breaking. The comparison sees the
schema only: a change of behaviour, such as a stricter validation or another
default, looks like a patch. The job summary of every run lists each change
and whether it is breaking; read it, and the changes since the last release,
before approving one. When those changes hold a breaking change of behaviour
the comparison cannot see, run the release with the workflow's `bump` input
set to the level it calls for (`patch`, `minor` or `major`): it raises the
computed version and never lowers it, and before 1.0 `major` raises the minor.
A pushed tag cannot be raised, only matched exactly; delete it and release
with the workflow instead.

## How a release flows

1. Every pull request runs the Release workflow's dry run: it computes the
   version the next release gets, builds the release files of that version,
   signs `SHA256SUMS` with a key generated in the job, checks the files as the
   registry needs them, and has Terraform and OpenTofu install the provider
   from them through the registry protocol and plan the docs' example against
   an offline Mengi Cloud stack. Nothing is published. The install proof
   needs the repository secret `MENGICLOUD_READ_TOKEN`: a dry run without it,
   such as one of a pull request from a fork, skips the proof with a warning,
   and a release fails.
2. To release main: Actions, Release, Run workflow, branch main, with
   "dry_run" ticked. Read the version and the changes in the run's summary.
3. Run it again with "dry_run" unticked. After the dry run passes again, the
   run waits for approval in the environment `release`. Approve it.
4. The run tags `vX.Y.Z`, builds and signs the files with the release key,
   uploads them to a draft GitHub release, checks them again and publishes
   the release. The registries pick it up within minutes.

Pushing a tag `vX.Y.Z` on main also starts a release, but only if it is the
version the changes call for; otherwise the run fails and the tag must be
deleted. The version is computed without the tags on the commit being
released, so the release job also refuses to publish a different version of
a commit that already carries a release tag. A failed release is finished
by running it again: it reuses its tag
and draft release; a release already published is never made again. Until
it is finished, or its tag and its draft release deleted, no later commit
can be released: the last release a version is computed from must be one
users got. A release refuses to publish a draft that holds a file it did
not build.

## What Rick does once

1. Signing key. Create an RSA key (the Terraform Registry takes RSA and DSA
   keys only) with a passphrase, and keep both in 1Password:

   ```sh
   gpg --quick-gen-key 'Mengi Cloud <security@mengi.cloud>' rsa4096 sign never
   gpg --armor --export-secret-keys <fingerprint>   # GPG_PRIVATE_KEY
   gpg --armor --export <fingerprint>               # the public key, for the registries
   ```

   In GitHub, Settings, Environments, `release`, add the environment secrets
   `GPG_PRIVATE_KEY` (the exported private key) and `PASSPHRASE`. Environment
   secrets, not repository secrets: only a release job you approved can read
   them. The environment exists already, with rvdh as its required reviewer.
   In its settings, under "Deployment branches and tags", choose "Selected
   branches and tags" and add the branch `main` and the tag `v*`. The
   workflow checks that a release runs from main, but a changed copy of it on
   another branch would not; this rule holds outside the workflow. Before
   approving a run started by a tag, check that the tag's commit is on main.
2. First release: run the workflow as above. It needs the repository secret
   `MENGICLOUD_READ_TOKEN`, which the acceptance tests use already.
3. Terraform Registry: sign in at https://registry.terraform.io with a GitHub
   account that is an owner of the MengiCloud organization. Under User
   Settings, Signing Keys, add the public key for the namespace `mengicloud`.
   Then Publish, Provider, choose MengiCloud and `terraform-provider-mengi`,
   and publish. The registry adds a webhook to the repository and from then on
   picks up every release.
4. OpenTofu Registry: open the "Submit new provider" issue at
   https://github.com/opentofu/registry/issues/new/choose for
   `MengiCloud/terraform-provider-mengi`, and the "Submit new provider signing
   key" issue for the namespace `mengicloud` with the public key.
