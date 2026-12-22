# Agents

The `coderd_ai_provider` and `coderd_agents_*` resources configure Coder Agents: which AI provider and models exist, which model is the default, the system prompt, MCP servers and skills. All are marked experimental.

## Sub-features

- `agents-create` creates the provider, two models, default model, prompt, MCP server and skill in one apply.
- `agents-secret` sends the API key without storing it in state.
- `agents-update` changes a model, the default and the prompt in place.
- `agents-external-delete` offers to create a deleted skill again.
- `agents-import` adopts each existing object.
- `agents-destroy` removes everything and clears the prompt.

## How to get to it (user POV)

- Declare the resources and run `terraform apply`. They need Terraform 1.11 or later, for write-only arguments.
- Import by ID: `coderd_agents_default_model` takes the organization name; `coderd_agents_model`, `coderd_agents_mcp_server` and `coderd_agents_skill` take `<organization>/<id, slug or name>`; `coderd_ai_provider` takes a name or UUID; `coderd_agents_system_prompt` takes any placeholder.

## Driving it with verify.sh

Preconditions:

- The baseline holds. Coder is v2.39.0 or later, because of `coderd_agents_skill`; the other resources need v2.37.0.

- **Create.** Run `verify.sh tf agents apply -auto-approve`. `7 added`.
- **Read back.** Run `verify.sh api GET /api/v2/organizations/default/chats/models`: two models, with `"is_default": true` on `claude-sonnet-4-6` only. Also read `/api/v2/ai/providers`, `/api/v2/chats/config/system-prompt`, `/api/v2/organizations/default/mcp-servers` and `/api/experimental/organizations/default/skills`; each has the configured value.
- **Secret.** Run `grep -c not-a-real-key "$(verify.sh dir agents)/terraform.tfstate"`. The count is 0 (so `grep` exits 1), while `/api/v2/ai/providers` lists one masked key.
- **No-op.** Run `verify.sh tf agents plan -detailed-exitcode`. Exit code 0.
- **Update.** Run `verify.sh tf agents apply -auto-approve -var context_limit=100000 -var default=opus -var 'system_prompt=Second prompt.'`. `3 changed`; the readbacks show the new limit, `claude-opus-4-8` as the only default, and the new prompt. `verify.sh tf agents apply -auto-approve` reverts it.
- **External delete.** Run `verify.sh api DELETE /api/experimental/organizations/default/skills/deploy-checklist`, then `verify.sh tf agents plan -detailed-exitcode`. Exit code 2, `Skill "deploy-checklist" not found. Marking as deleted.` and `1 to add`. `verify.sh tf agents apply -auto-approve` creates it again.
- **Import.** Run `verify.sh tf agents state rm <address>`, then `verify.sh tf agents import <address> <id>`, for:
  - `coderd_agents_default_model.default` with `coder`
  - `coderd_agents_system_prompt.this` with `agents_system_prompt`
  - `coderd_ai_provider.anthropic` with `verify-anthropic`
  - `coderd_agents_skill.deploy_checklist` with `coder/deploy-checklist`
  - `coderd_agents_mcp_server.search` with `coder/internal-search`

  Then `verify.sh tf agents plan -detailed-exitcode` shows one change, `+ api_key_wo_version = 1`. Apply it; the next plan exits 0.
- **Destroy.** Run `verify.sh tf agents destroy -auto-approve`. `7 destroyed`; the model list is empty and `system_prompt` is `""`.

## Gotchas

- Coder makes the first model it receives the default. With two models created in parallel, only `coderd_agents_default_model` decides which one ends up as the default.
- The API key is made up. Coder stores it without calling Anthropic, so this proves configuration, not that a chat works.
- Every plan prints `Experimental Resource` warnings; look below them for the result.
- An imported `coderd_ai_provider` always plans `+ api_key_wo_version`, because the API does not return the version.
- Skill routes are under `/api/experimental`, not `/api/v2`.
- The system prompt is one setting for the whole deployment, so two configs that manage it overwrite each other.
