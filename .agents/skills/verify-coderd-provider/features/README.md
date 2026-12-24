# coderd provider verification map

The maintained source for verifying what a user of the provider sees. Read this index, then use the matching feature file as the recipe.

## Baseline preconditions

- `verify.sh up` finished and `verify.sh doctor` exits 0.
- The deployment has one user, `admin`, and one organization, `coder`. No fixture has been applied.
- `verify.sh` means `.agents/skills/verify-coderd-provider/scripts/verify.sh`.
- Doctor's `license` line says which recipes can run. Steps marked **Licensed** need an Enterprise or Premium license in `CODER_ENTERPRISE_LICENSE` at `up`; steps marked **Premium** need a Premium one.

## Driving conventions

- Commands are literal. Run a feature's steps in the order given; later steps use the state of earlier ones.
- `-var` values last for one command. The next `apply` without them goes back to the defaults.
- End each feature with its destroy step, so the next one starts from the baseline.

## Proof and skip reporting

- Name the feature ID and the evidence file for each claim.
- Report a step you could not run with the command you tried and the precondition that was missing.
- Do not report a **Licensed** or **Premium** step as verified because its unlicensed refusal was.

## Feature entry contract

Each file has an H1, one paragraph on the behavior, then exactly four H2s: `Sub-features`, `How to get to it (user POV)`, `Driving it with verify.sh` (starting with `Preconditions:`) and `Gotchas`. Describe user paths and observable proof, not implementation.

## Features

- [Users](./users.md): create, update, drift, import, replacement, validation, deletion. No license needed.
- [Templates](./templates.md): versions, promotion, import, deletion; ACL and data source with a license.
- [Agents](./agents.md): AI provider, models, default model, model override, deployment-wide settings, deployment and organization system prompts, MCP server, project, project skill, skill, skill settings. Only the step with two organizations needs a license, a Premium one. The step that shares a project needs `CODER_EXPERIMENTS=chat-project-sharing` on `up`.
- [Groups and organizations](./groups-and-organizations.md): groups need a license, organizations a Premium one; without it, only the refusal.
- [Provider configuration](./provider-configuration.md): URL, token, headers and their errors. No license needed.

## Not mapped yet

`coderd_license`, `coderd_appearance`, `coderd_organization_role`, `coderd_workspace_proxy`, `coderd_provisioner_key`, `coderd_organization_sync_settings`, `coderd_organization_group_sync`, `coderd_ai_model_price`, `coderd_ai_group_budget`, `coderd_ai_user_budget_override`, `coderd_ai_gateway_key`, `coderd_oauth2_provider_settings` (needs `CODER_EXPERIMENTS=oauth2`), `coderd_experiment_rule`. Drive them with a config of your own and the proof steps in [SKILL.md](../SKILL.md#drive), then add a file here.

Also not mapped: `coderd_oauth2_provider_app` and `coderd_oauth2_provider_app_secret` (need `CODER_OAUTH2_PROVIDER_ENABLE=true`).
