# Groups and organizations

`coderd_group` and `coderd_organization` manage who belongs together and which tenants exist; their data sources look them up. Groups need an Enterprise or Premium license, organizations a Premium one. Without it the user must get a clear refusal.

## Sub-features

- `group-refused` refuses a group without a license.
- `org-refused` refuses an organization without a Premium license.
- `group-create` creates a group with a member and a quota. **Licensed.**
- `group-update` changes the quota in place. **Licensed.**
- `group-import` adopts a group. **Licensed.**
- `org-create` creates an organization and looks it up. **Premium.**
- `org-import` adopts an organization. **Premium.**

## How to get to it (user POV)

- Declare `resource "coderd_group"` or `resource "coderd_organization"` and run `terraform apply`.
- Declare `data "coderd_group"` with `id`, or with `name` and `organization_id`; declare `data "coderd_organization"` with `name`, `id` or `is_default`.
- Run `terraform import coderd_group.<name> <organization>/<group>` or `terraform import coderd_organization.<name> <organization>` (or a UUID for either).

## Driving it with verify.sh

Preconditions:

- The baseline holds. Read doctor's `license` line first: it decides which steps apply.

Without a license:

- **Refusal.** Run `verify.sh tf groups-and-organizations apply -auto-approve`. Exit code 1, with `Your license is not entitled to use groups.` for the group and `Multiple Organizations is a Premium feature` for the organization.
- **Clean up.** Run `verify.sh tf groups-and-organizations destroy -auto-approve`. `1 destroyed`: the user that was created before the refusal.

With a Premium license, use the fixture as it is. With an Enterprise license, first run `verify.sh dir groups-and-organizations` and delete the `coderd_organization` resource, its data source and the `organization` output from the `main.tf` there; the counts of `added` and `destroyed` are then one lower.

- **Create and look up.** Run `verify.sh tf groups-and-organizations apply -auto-approve`. `3 added`; the `lookup` output has `group-member` and the organization's ID.
- **Read back.** Run `verify.sh api GET /api/v2/organizations/default/groups/engineering` and `verify.sh api GET /api/v2/organizations/research`. The group has one member and `"quota_allowance": 10`.
- **No-op.** Run `verify.sh tf groups-and-organizations plan -detailed-exitcode`. Exit code 0.
- **Update.** Run `verify.sh tf groups-and-organizations apply -auto-approve -var quota_allowance=20`. `1 changed`; the readback shows 20.
- **Import.** Run `verify.sh tf groups-and-organizations state rm coderd_group.engineering`, then `verify.sh tf groups-and-organizations import coderd_group.engineering coder/engineering`, then `verify.sh tf groups-and-organizations plan -detailed-exitcode -var quota_allowance=20`. Exit code 2: the plan adds `members`, because an import leaves them unmanaged. Run `verify.sh tf groups-and-organizations apply -auto-approve -var quota_allowance=20`, `1 changed`, and the same plan again. Exit code 0.
- **Import the organization. Premium.** Run `verify.sh tf groups-and-organizations state rm coderd_organization.research`, then `verify.sh tf groups-and-organizations import coderd_organization.research research`, then `verify.sh tf groups-and-organizations plan -detailed-exitcode -var quota_allowance=20`. Exit code 0.
- **Destroy.** Run `verify.sh tf groups-and-organizations destroy -auto-approve`, then read both back. `3 destroyed`, then HTTP 404 for each.

## Gotchas

- `plan` succeeds without a license. The refusal comes only at apply, after resources that need no license were created.
- A group named `Everyone` exists in every organization. Do not count groups to prove a create.
