terraform {
  required_providers {
    coderd = {
      source = "coder/coderd"
    }
  }
}

variable "context_limit" {
  type    = number
  default = 200000
}

variable "default" {
  type    = string
  default = "sonnet"
}

variable "system_prompt" {
  type    = string
  default = "Prefer small, reviewable changes."
}

variable "organization_prompt" {
  type    = string
  default = "Use the platform templates."
}

variable "members_can_disable_skills" {
  type    = bool
  default = true
}

variable "explore_effort" {
  type    = string
  default = "low"
}

variable "project_name" {
  type    = string
  default = "Billing service"
}

variable "project_skill_label" {
  type    = string
  default = "Security review"
}

variable "retention_days" {
  type    = number
  default = 365
}

# Needs the experiment chat-project-sharing.
variable "share_project" {
  type    = bool
  default = false
}

variable "project_template" {
  type    = bool
  default = false
}

# Needs a Premium license.
variable "second_organization" {
  type    = bool
  default = false
}

data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_ai_provider" "anthropic" {
  type     = "anthropic"
  name     = "verify-anthropic"
  base_url = "https://api.anthropic.com/"

  # Not a real key. Coder stores it without calling Anthropic.
  api_key_wo         = "sk-ant-api03-not-a-real-key"
  api_key_wo_version = 1
}

resource "coderd_agents_model" "opus" {
  ai_provider_id = coderd_ai_provider.anthropic.id
  model          = "claude-opus-4-8"
  display_name   = "Claude Opus 4.8"
  context_limit  = 1000000
}

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = coderd_ai_provider.anthropic.id
  model          = "claude-sonnet-4-6"
  display_name   = "Claude Sonnet 4.6"
  context_limit  = var.context_limit

  model_config = jsonencode({
    max_output_tokens = 8192
    reasoning_effort = {
      default = "medium"
      max     = "high"
    }
  })
}

resource "coderd_agents_default_model" "default" {
  organization_id = data.coderd_organization.default.id
  model_id        = var.default == "sonnet" ? coderd_agents_model.sonnet.id : coderd_agents_model.opus.id
}

resource "coderd_agents_model_override" "explore" {
  organization_id  = data.coderd_organization.default.id
  context          = "explore"
  model_id         = coderd_agents_model.sonnet.id
  reasoning_effort = var.explore_effort
}

resource "coderd_agents_settings" "this" {
  auto_archive_days              = 90
  retention_days                 = var.retention_days
  allow_personal_model_overrides = true
  plan_mode_instructions         = "End every plan with a rollback step."

  advisor = {
    max_uses_per_run  = 3
    max_output_tokens = 0
  }
}

resource "coderd_agents_system_prompt" "this" {
  system_prompt                 = var.system_prompt
  include_default_system_prompt = true
}

resource "coderd_agents_organization_system_prompt" "default" {
  organization_id = data.coderd_organization.default.id
  system_prompt   = var.organization_prompt
}

resource "coderd_organization" "second" {
  count = var.second_organization ? 1 : 0
  name  = "second"
}

resource "coderd_agents_organization_system_prompt" "second" {
  count           = var.second_organization ? 1 : 0
  organization_id = coderd_organization.second[0].id
  system_prompt   = "Use the second organization's templates."
}

resource "coderd_agents_mcp_server" "search" {
  organization_id = data.coderd_organization.default.id
  display_name    = "Internal Search"
  slug            = "internal-search"
  url             = "https://mcp.example.com/v1"
  enabled         = true
}

resource "coderd_agents_project" "billing" {
  organization_id = data.coderd_organization.default.id
  name            = var.project_name
  description     = "Work on the billing service and its API."
  icon            = "/emojis/1f680.png"
  instructions    = <<-EOT
    Run `make test` before you open a pull request.
  EOT

  acl = var.share_project ? {
    users  = []
    groups = [{ id = data.coderd_organization.default.id, role = "use" }]
  } : null

  limit_templates = var.project_template
  template_ids    = coderd_template.billing[*].id
  default_template = var.project_template ? {
    template_id = coderd_template.billing[0].id
    parameters  = { region = "eu" }
  } : null
}

resource "coderd_template" "billing" {
  count    = var.project_template ? 1 : 0
  name     = "verify-billing"
  versions = [{ directory = "./template", active = true }]
}

resource "coderd_agents_project_skill" "security_review" {
  organization_id = data.coderd_organization.default.id
  project_id      = coderd_agents_project.billing.id
  name            = "security-review"
  action          = true
  display_name    = var.project_skill_label
  content         = <<-EOT
    ---
    name: security-review
    description: Reviews a change for security problems.
    ---

    Check how the change handles input that a user controls.
  EOT
}

resource "coderd_agents_skill_settings" "default" {
  organization_id            = data.coderd_organization.default.id
  members_can_disable_skills = var.members_can_disable_skills
}

resource "coderd_agents_skill" "deploy_checklist" {
  organization_id = data.coderd_organization.default.id
  name            = "deploy-checklist"
  content         = <<-EOT
    ---
    name: deploy-checklist
    description: Checks to run before a production deploy.
    ---

    Check that CI is green on main before you deploy.
  EOT
}
