variable "anthropic_api_key" {
  type      = string
  sensitive = true
}

resource "coderd_ai_provider" "anthropic" {
  type     = "anthropic"
  name     = "anthropic"
  base_url = "https://api.anthropic.com"

  api_key_wo         = var.anthropic_api_key
  api_key_wo_version = 1
}

data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_agents_model" "sonnet" {
  organization_id = data.coderd_organization.default.id
  ai_provider_id  = coderd_ai_provider.anthropic.id
  model           = "claude-3-5-sonnet-20241022"
  display_name    = "Claude 3.5 Sonnet"
  context_limit   = 200000
}

# Mark the Sonnet model as the default for Coder Agents in its organization.
# Setting a new default automatically demotes the previous one in that
# organization, so use one resource per organization.
resource "coderd_agents_default_model" "default" {
  organization_id = coderd_agents_model.sonnet.organization_id
  model_id        = coderd_agents_model.sonnet.id
}
