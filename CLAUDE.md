# terraform-provider-mengi

## Keep the three Mengi Cloud clients in step

Three repositories manage Mengi Cloud through its API:

- **MengiCloud/terraform-provider-mengi** (this one): the Terraform and
  OpenTofu provider.
- **MengiCloud/pulumi-mengi**: the Pulumi provider, built from this one with
  the Pulumi Terraform bridge.
- **MengiCloud/ansible-collection-cloud**: the `mengi.cloud` Ansible
  collection, written by hand.

A change to what one of them offers is made in all three: a new option, a
changed validation or default, a new resource or module, a removed field.
Open a pull request in each and link them to one another.

- Here: `scripts/sync-spec.sh <mengicloud checkout>` when the API changed,
  then the resource or data source, `make generate` and the tests.
- In pulumi-mengi, once this is merged: `make bump-tf-provider REF=<commit>`,
  which pins this provider and regenerates the schema and SDKs.
- In ansible-collection-cloud: the module and its unit tests, and an entry in
  its CHANGELOG.md.

Each repository releases on its own: see RELEASING.md here, and the release
notes of the other two.
