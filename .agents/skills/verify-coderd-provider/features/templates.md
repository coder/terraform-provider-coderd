# Templates

`coderd_template` uploads a directory as one or more template versions, waits for Coder to import each, and manages the template's settings. A user can promote a version, publish new content, and adopt an existing template.

## Sub-features

- `template-create` uploads two versions and marks one active.
- `template-update-settings` changes metadata without a new version.
- `template-promote` switches the active version.
- `template-new-version` publishes changed variables under a new version name.
- `template-version-conflict` refuses changed content under an old version name.
- `template-import` adopts an existing template.
- `template-destroy` deletes the template.
- `template-acl` manages who can use it. **Licensed.**
- `template-lookup` reads it through the data source. **Licensed.**

## How to get to it (user POV)

- Declare `resource "coderd_template"` with a `versions` list and run `terraform apply`.
- Declare `data "coderd_template"` with `name` and `organization_id`, or with `id`.
- Run `terraform import coderd_template.<name> <organization>/<template>` (or a UUID), or use an `import` block.

## Driving it with verify.sh

Preconditions:

- The baseline holds; no template is called `verify-example`.
- Doctor says `a provisioner daemon is online`.

- **Create.** Run `verify.sh tf templates apply -auto-approve`. `1 added`.
- **Read back.** Run `verify.sh api GET /api/v2/organizations/default/templates/verify-example`. Note `active_version_id`. `verify.sh api GET /api/v2/organizations/default/templates/verify-example/versions/stable` has that `id`, and its `job.status` is `succeeded`.
- **No-op.** Run `verify.sh tf templates plan -detailed-exitcode`. Exit code 0.
- **Settings.** Run `verify.sh tf templates apply -auto-approve -var 'description=Second description.'`. `1 changed`; the readback has the new description and the same `active_version_id`.
- **Promote.** Run `verify.sh tf templates apply -auto-approve -var active=canary`. `1 changed`; the readback has a different `active_version_id`, the `id` of version `canary`.
- **New version.** Run `verify.sh tf templates apply -auto-approve -var active=canary -var 'canary={"name":"canary-2","greeting":"bonjour"}'`. `verify.sh api GET /api/v2/organizations/default/templates/verify-example/versions/canary-2` shows `succeeded`.
- **Version conflict.** Run `verify.sh tf templates apply -auto-approve -var active=canary -var 'canary={"name":"canary-2","greeting":"hola"}'`. Exit code 1 and HTTP 409, `A template version with name "canary-2" already exists`.
- **ACL. Licensed.** Run `verify.sh tf templates apply -auto-approve -var 'canary={"name":"canary-3","greeting":"hello"}' -var 'acl={"users":[],"groups":[]}'`, then read `/api/v2/templates/<id>/acl`: `users` and `group` are empty. Before this step, `group` has `Everyone` with the role `use`. Without a license, exit code 1 and `Your license is not entitled to use template access control`.
- **Lookup. Licensed.** Run `verify.sh tf templates apply -auto-approve -var 'canary={"name":"canary-4","greeting":"hello"}' -var lookup=true`. The `lookup` output is the active version's ID. Without a license, exit code 1 and `Template RBAC is a Premium feature`.
- **Import.** Run `verify.sh tf templates state rm coderd_template.example`, then `verify.sh tf templates import coderd_template.example coder/verify-example`, then `verify.sh tf templates plan`. The only change is `+ versions`. Do not apply it; go on to Destroy.
- **Destroy.** Run `verify.sh tf templates destroy -auto-approve`, then read the template back. `1 destroyed`, then HTTP 404.

## Gotchas

- A version `name` must change whenever the directory or `tf_vars` change; the conflict shows only at apply. Omit `name` to let Coder generate one.
- The fixture's template uses only `terraform_data`, so the import inside Coder needs no provider download. A template with other providers needs network access from the container.
- `data.coderd_template` reads the ACL and so fails with HTTP 403 without a license. That is why the lookup is off by default.
- An unlicensed `acl` passes `plan` and fails at `apply`.
- An import does not adopt versions, so the next `apply` uploads all of them again and fails with the 409 above if a name is already taken. Give every version a new `name`, or omit `versions` to leave them unmanaged.
- A failed apply can still have created versions. If names collide afterwards, start over with `destroy`.
