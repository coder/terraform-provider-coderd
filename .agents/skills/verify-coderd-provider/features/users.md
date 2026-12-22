# Users

`coderd_user` creates and manages a Coder account; `data.coderd_user` looks one up. A user can change the profile, roles and suspension in place, adopt an existing account, and recover from changes made outside Terraform.

## Sub-features

- `user-create` creates the account with its name, roles and login type.
- `user-update` changes name, roles and suspension in place.
- `user-drift` detects and reverts a change made outside Terraform.
- `user-import` adopts an existing account by username or UUID.
- `user-replace` replaces the account when the email changes.
- `user-validate` rejects invalid config at plan time.
- `user-external-delete` offers to create a deleted account again.
- `user-destroy` deletes the account.
- `user-lookup` reads an account through the data source.

## How to get to it (user POV)

- Declare `resource "coderd_user"` and run `terraform apply`.
- Declare `data "coderd_user"` with `username` or `id`.
- Run `terraform import coderd_user.<name> <username-or-uuid>`, or use an `import` block.

## Driving it with verify.sh

Preconditions:

- The baseline holds; no user is called `jenkins`.

- **Create and look up.** Run `verify.sh tf users apply -auto-approve`. `1 added`; the `lookup` output, read through the data source, shows `Jenkins CI` and `template-admin`.
- **Read back.** Run `verify.sh api GET /api/v2/users/jenkins`. The body has the same `id`, `"name": "Jenkins CI"`, `"login_type": "password"` and the role `template-admin`.
- **No-op.** Run `verify.sh tf users plan -detailed-exitcode`. Exit code 0 and `No changes`.
- **Update.** Run `verify.sh tf users apply -auto-approve -var 'name=Jenkins Two' -var 'roles=["auditor"]' -var suspended=true`. `1 changed`; `verify.sh api GET /api/v2/users/jenkins` shows `Jenkins Two`, `auditor` and `"status": "suspended"`.
- **Revert.** Run `verify.sh tf users apply -auto-approve`. `1 changed`; the user has its first values again.
- **Drift.** Run `verify.sh api PUT /api/v2/users/jenkins/profile '{"username":"jenkins","name":"Changed by hand"}'`, then `verify.sh tf users plan -detailed-exitcode`. Exit code 2 and `"Changed by hand" -> "Jenkins CI"`. `verify.sh tf users apply -auto-approve` reverts it.
- **Import.** Run `verify.sh tf users state rm coderd_user.jenkins`, then `verify.sh tf users import coderd_user.jenkins jenkins`, then `verify.sh tf users apply -auto-approve`. The only planned resource change is `+ password`; after the apply, `plan -detailed-exitcode` exits 0.
- **Replace.** Run `verify.sh tf users plan -var email=other@example.com`. `coderd_user.jenkins must be replaced`, with `# forces replacement` on `email`.
- **Validate.** Run `verify.sh tf users plan -var 'roles=["superuser"]'` and `verify.sh tf users plan -var email=`. Both exit 1, with `Invalid Attribute Value Match` and `Missing Required Attribute`.
- **External delete.** Run `verify.sh api DELETE /api/v2/users/jenkins`, then `verify.sh tf users plan -detailed-exitcode`. Exit code 2 and `coderd_user.jenkins will be created`. `verify.sh tf users apply -auto-approve` creates it with a new ID.
- **Destroy.** Run `verify.sh tf users destroy -auto-approve`, then `verify.sh api GET /api/v2/users/jenkins`. `1 destroyed`, then HTTP 404 and exit code 22.

## Gotchas

- `login_type` defaults to `none`, which current Coder (seen on v2.40.2) refuses at apply for a normal user: `Login type 'none' requires a service account`. The fixture sets `password` for that reason. Service accounts need a license.
- `data.coderd_user.<name>.id` is planned as `null`, not as unknown, while the lookup waits for another resource. The `lookup` output therefore shows `id -> null` in every plan that changes the user. Passing that `id` to another resource in the same apply fails with `Provider produced inconsistent final plan`; use the resource's `id`.
- A new password user is `dormant` until its first activity, not `active`. Do not assert `active` after a create.
- The API never returns a password, so an import always plans `+ password`.
