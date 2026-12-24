# Agents

The `coderd_ai_provider` and `coderd_agents_*` resources configure Coder Agents: which AI provider and models exist, which model is the default, which model an agent context uses, the deployment-wide settings such as chat retention, the deployment and organization system prompts, MCP servers, projects and their skills, and the skills and skill settings of an organization. All are marked experimental.

## Sub-features

- `agents-create` creates the provider, two models, default model, model override, deployment-wide settings, both prompts, MCP server, project, project skill, skill and skill settings in one apply.
- `agents-secret` sends the API key without storing it in state.
- `agents-update` changes a model, the default, the model override, a deployment-wide setting, both prompts, the project name, the label of the project skill and the skill settings in place.
- `agents-external-delete` offers to create a deleted skill or project again.
- `agents-import` adopts each existing object.
- `agents-settings-overwrite` lists the live settings that a first apply replaces.
- `agents-prompt-overwrite` warns before it replaces organization instructions that Terraform does not know.
- `agents-override-conflict` fails the plan when Coder already has a different model override.
- `agents-project-sharing` shares the project with the organization, and fails the plan when the server cannot share projects (**experiment**).
- `agents-project-templates` limits the project to one template and makes it the default.
- `agents-prompt-organizations` keeps the instructions of two organizations apart (**Premium**).
- `agents-destroy` removes everything, clears the model override and both prompts, resets the skill settings, and keeps the deployment-wide settings.

## How to get to it (user POV)

- Declare the resources and run `terraform apply`. They need Terraform 1.11 or later, for write-only arguments.
- Import by ID: `coderd_agents_default_model`, `coderd_agents_organization_system_prompt` and `coderd_agents_skill_settings` take the organization name; `coderd_agents_model`, `coderd_agents_mcp_server` and `coderd_agents_skill` take `<organization>/<id, slug or name>`; `coderd_agents_project` takes `<organization>/<id>`; `coderd_agents_project_skill` takes `<organization>/<project id>/<name>`; `coderd_agents_model_override` takes `<organization>/<context>`; `coderd_ai_provider` takes a name or UUID; `coderd_agents_system_prompt` takes any placeholder; `coderd_agents_settings` takes `agents_settings`.

## Driving it with verify.sh

Preconditions:

- The baseline holds. Coder is v2.40.0 or later, because of `coderd_agents_skill_settings`, the `advisor` settings, the template attributes of `coderd_agents_project` and `display_name` of `coderd_agents_project_skill`. `coderd_agents_project`, `coderd_agents_skill` and `coderd_agents_organization_system_prompt` need v2.39.0, the other resources v2.37.0.

- **Create.** Run `verify.sh tf agents apply -auto-approve`. `13 added`. The warning `Overwriting existing settings` lists the defaults that `coderd_agents_settings` replaces.
- **Read back.** Run `verify.sh api GET /api/v2/organizations/default/chats/models`: two models, with `"is_default": true` on `claude-sonnet-4-6` only. Also read `/api/v2/ai/providers`, `/api/v2/chats/config/system-prompt`, `/api/v2/chats/config/auto-archive-days`, `/api/v2/chats/config/retention-days`, `/api/v2/chats/config/personal-model-overrides`, `/api/v2/chats/config/plan-mode-instructions`, `/api/v2/chats/config/advisor`, `/api/v2/organizations/default/chats/config/system-prompt`, `/api/v2/organizations/default/chats/model-overrides`, `/api/v2/organizations/default/mcp-servers`, `/api/experimental/chats/projects`, `/api/experimental/organizations/default/chats/projects/<id>/skills`, `/api/experimental/organizations/default/skills` and `/api/experimental/organizations/default/skill-settings`; each has the configured value.
- **Secret.** Run `grep -c not-a-real-key "$(verify.sh dir agents)/terraform.tfstate"`. The count is 0 (so `grep` exits 1), while `/api/v2/ai/providers` lists one masked key.
- **No-op.** Run `verify.sh tf agents plan -detailed-exitcode`. Exit code 0.
- **Update.** Run `verify.sh tf agents apply -auto-approve -var context_limit=100000 -var default=opus -var 'system_prompt=Second prompt.' -var 'organization_prompt=Second instructions.' -var members_can_disable_skills=false -var explore_effort=high -var retention_days=180 -var project_name=Payments -var project_skill_label=Review`. `9 changed`; the readbacks show the new limit, `180` retention days, `claude-opus-4-8` as the only default, `high` in the `explore` override, both new prompts, `false` in the skill settings, the project name `Payments`, and the label `Review` on the project skill. `verify.sh tf agents apply -auto-approve` reverts it.
- **External delete.** Run `verify.sh api DELETE /api/experimental/organizations/default/skills/deploy-checklist`, then `verify.sh tf agents plan -detailed-exitcode`. Exit code 2, `Skill "deploy-checklist" not found. Marking as deleted.` and `1 to add`. `verify.sh tf agents apply -auto-approve` creates it again. The same works for a project, with `/api/experimental/organizations/default/chats/projects/<id>`: the plan then has `2 to add`, the project and its skill.
- **Import.** Run `verify.sh tf agents state rm <address>`, then `verify.sh tf agents import <address> <id>`, for:
  - `coderd_agents_default_model.default` with `coder`
  - `coderd_agents_system_prompt.this` with `agents_system_prompt`
  - `coderd_agents_settings.this` with `agents_settings`
  - `coderd_agents_organization_system_prompt.default` with `coder`
  - `coderd_agents_skill_settings.default` with `coder`
  - `coderd_agents_model_override.explore` with `coder/explore`
  - `coderd_ai_provider.anthropic` with `verify-anthropic`
  - `coderd_agents_skill.deploy_checklist` with `coder/deploy-checklist`
  - `coderd_agents_mcp_server.search` with `coder/internal-search`
  - `coderd_agents_project.billing` with `coder/<id>`; read the ID with `verify.sh tf agents state show coderd_agents_project.billing`
  - `coderd_agents_project_skill.security_review` with `coder/<project id>/security-review`

  Then `verify.sh tf agents plan -detailed-exitcode` shows one change, `+ api_key_wo_version = 1`. Apply it; the next plan exits 0.
- **Settings overwrite.** Run `verify.sh tf agents state rm coderd_agents_settings.this`, then `verify.sh tf agents plan -detailed-exitcode -var retention_days=30`. Exit code 2 with `1 to add` and the warning `Overwriting existing settings`, which lists only `retention_days: 365 -> 30`. `verify.sh tf agents apply -auto-approve` adds it again without that warning.
- **Overwrite.** Run `verify.sh tf agents state rm coderd_agents_organization_system_prompt.default`, then `verify.sh api PUT /api/v2/organizations/default/chats/config/system-prompt '{"system_prompt":"Set in the dashboard."}'`. `verify.sh tf agents plan -detailed-exitcode` exits 2 with `1 to add` and the warning `Overwriting an out-of-band value`. `verify.sh tf agents apply -auto-approve` replaces the text.
- **Override conflict.** Run `verify.sh tf agents state rm coderd_agents_model_override.explore`, then `verify.sh tf agents plan -var explore_effort=high`. Exit code 1 and `Agents Model Override Already Exists`, with the import ID. `verify.sh tf agents apply -auto-approve` adopts the equal override.
- **Project sharing (experiment).** Run `verify.sh tf agents apply -auto-approve -var share_project=true`. On a deployment that was started without `CODER_EXPERIMENTS=chat-project-sharing`, it exits 1 with `Project Sharing Is Off`. With the experiment, `1 changed`, and `/api/experimental/organizations/default/chats/projects/<id>/acl` lists the group `Everyone` with the role `use`. `verify.sh tf agents apply -auto-approve` prints `1 changed` and the warning `Project Stays Shared`, and leaves that list as it is.
- **Project templates.** Run `verify.sh tf agents apply -auto-approve -var project_template=true`. `1 added, 1 changed`; `/api/experimental/chats/projects` shows `"limit_templates": true`, the template `verify-billing`, and a `default_template` with the parameter `region`. `verify.sh tf agents apply -auto-approve` prints `1 changed, 1 destroyed`, and the project has no limit, no templates and no default.
- **Two organizations (Premium).** Run `verify.sh tf agents apply -auto-approve -var second_organization=true`. `2 added`; `/api/v2/organizations/default/chats/config/system-prompt` and `/api/v2/organizations/second/chats/config/system-prompt` each have their own text. `verify.sh tf agents apply -auto-approve` prints `2 destroyed` and leaves the text of the default organization as it was.
- **Destroy.** Run `verify.sh tf agents destroy -auto-approve`. `13 destroyed`; the model list and the override list are empty, `system_prompt` is `""` on both prompt routes, and `members_can_disable_skills` is `false`. The deployment-wide settings keep their values: `/api/v2/chats/config/retention-days` still returns `365`.

## Gotchas

- Coder makes the first model it receives the default. With two models created in parallel, only `coderd_agents_default_model` decides which one ends up as the default.
- The API key is made up. Coder stores it without calling Anthropic, so this proves configuration, not that a chat works.
- Every plan prints `Experimental Resource` warnings; look below them for the result.
- An imported `coderd_ai_provider` always plans `+ api_key_wo_version`, because the API does not return the version.
- Skill and project routes are under `/api/experimental`, not `/api/v2`.
- A project belongs to the user of the token. Coder answers 404 for it to everyone except its owner, organization admins and deployment owners.
- The system prompt is one setting for the whole deployment, so two configs that manage it overwrite each other.
- After the destroy step, Coder still has the values of `coderd_agents_settings`. A second run on the same deployment does not start from the defaults.
