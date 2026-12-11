# Regeneration pull requests

Pull requests from `regen/*` branches are opened by
[mengicloud](../mengi-cloud/mengicloud)'s provider-regen workflow when the
API changed (`regen/api-<shortsha>`), and this repository's own regen
workflow when a `regen/*` pull request was merged (`regen/tf-<shortsha>` in
MengiCloud/pulumi-mengi). They regenerate the client (or pin the new
terraform-provider-mengi) from the API spec; no hand edits belong in them.

## The merge rule

`.github/workflows/regen.yml` classifies the pull request's schema diff
against `main` with `cmd/regenclassify` (built on `internal/surface`, the
same comparison `cmd/nextversion` uses for releases):

- **additive** (only new objects, optional arguments, readable outputs) and
  every required check green: auto-merge is enabled (`--auto --squash`).
- **anything else**: the pull request is labelled `needs-review` and waits
  for a person. Auto-merge is disabled again if it was on.

A push to `main` that merged a `regen/*` pull request opens the matching
MengiCloud/pulumi-mengi pull request through mengicloud's
`scripts/providers/regen_pr.py pulumi <commit>`, which runs
`make bump-tf-provider REF=<commit>` there and regenerates; the same rule
governs that pull request in the Pulumi repository. The regen workflow runs
that script in two jobs like mengicloud's does: the first regenerates and
plans with no secret, the second applies with `PROVIDER_REGEN_GITHUB_TOKEN`
from a fresh checkout of mengicloud main.

`workflow_dispatch` on the regen workflow classifies the current branch
against `main` and changes nothing.

## Set once, by a human

The rule needs three settings on this repository; the workflow cannot set
them itself:

1. **Allow auto-merge**: Settings, General, Pull Requests, "Allow
   auto-merge". Without it the armed auto-merge path fails. (A pull request
   that is already mergeable when the decide job runs is squash-merged at once
   through `mergePullRequest` with `expectedHeadOid` bound to the classified
   commit; the setting does not gate that path, the head binding does.)
2. **Branch protection on `main`** naming the required status checks, at
   least the `check` job of `.github/workflows/ci.yml`, plus **"Require
   branches to be up to date before merging"**. The workflow reads the
   required contexts through the API and merges only when all of them
   completed green; with none configured it always labels `needs-review`. The
   up-to-date requirement makes GitHub reject a merge whose base moved after
   the classification, closing the window between the base check and the
   merge call.
3. **Secrets** (Settings, Secrets and variables, Actions):
   - `MENGICLOUD_READ_TOKEN`: a git.mengi.cloud token that can read
     `mengi-cloud/mengicloud` (already needed by ci.yml's acceptance job);
     the regen workflow clones mengicloud main with it to run
     `scripts/providers/regen_pr.py`.
   - `PROVIDER_REGEN_GITHUB_TOKEN`: a GitHub token used here to enable and
     disable auto-merge on regen pull requests (a `contents: write` PAT), and
     in MengiCloud/pulumi-mengi to push the `regen/tf-*` branch and open,
     comment on and close the pull request: a classic PAT with the `repo`
     scope, or a fine-grained PAT with `contents: write` and
     `pull-requests: write` on **both** repositories. The same secret is
     stored in both repositories. It is read from the environment and only
     sent as an `AUTHORIZATION` header; never logged, never in a clone's
     config.

The same two settings (Allow auto-merge, branch protection with required
checks) are needed on MengiCloud/pulumi-mengi for its regen pull requests.

One hardening recommendation, also set by a human: `PROVIDER_REGEN_GITHUB_TOKEN`
is a repository secret, so any workflow a same-repository branch can run may
request it before a human reviews that branch. Creating a GitHub
**environment** (Settings, Environments) with **required reviewers** and
pointing the `decide` job at it (`environment: <name>`) closes that: the
auto-merge decision then waits for a reviewer's approval instead of running
on an unreviewed branch. Not enabled here because it is a repository setting.
