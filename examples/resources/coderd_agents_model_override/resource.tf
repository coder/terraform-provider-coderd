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

resource "coderd_agents_model" "sonnet" {
  ai_provider_id = coderd_ai_provider.anthropic.id
  model          = "claude-sonnet-4-6"
  display_name   = "Claude Sonnet 4.6"
  context_limit  = 200000

  model_config = jsonencode({
    reasoning_effort = {
      default = "medium"
      max     = "high"
    }
  })
}

resource "coderd_agents_model_override" "explore" {
  organization_id  = coderd_agents_model.sonnet.organization_id
  context          = "explore"
  model_id         = coderd_agents_model.sonnet.id
  reasoning_effort = "low"
}

resource "coderd_agents_model_override" "title_generation" {
  organization_id = coderd_agents_model.sonnet.organization_id
  context         = "title_generation"
  model_id        = coderd_agents_model.sonnet.id
}
