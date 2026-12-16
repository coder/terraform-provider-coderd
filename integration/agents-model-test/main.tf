terraform {
  required_providers {
    coderd = {
      source  = "coder/coderd"
      version = ">=0.0.0"
    }
  }
}

resource "coderd_ai_provider" "anthropic" {
  type         = "anthropic"
  name         = "agents-anthropic"
  display_name = "Anthropic"
  base_url     = "https://api.anthropic.com/"

  api_key_wo         = "sk-ant-api03-integration-test"
  api_key_wo_version = 1
}

resource "coderd_ai_provider" "openai" {
  type         = "openai"
  name         = "agents-openai"
  display_name = "OpenAI"
  base_url     = "https://api.openai.com/v1"

  api_key_wo         = "sk-integration-test-openai"
  api_key_wo_version = 1
}

data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_group" "agents_users" {
  organization_id = data.coderd_organization.default.id
  name            = "agents-users"
}

resource "coderd_agents_model" "claude_opus" {
  organization_id       = data.coderd_organization.default.id
  ai_provider_id        = coderd_ai_provider.anthropic.id
  model                 = "claude-opus-4-8"
  display_name          = "Claude Opus 4.8"
  context_limit         = 1000000
  compression_threshold = 42

  acl = {
    users  = []
    groups = [coderd_group.agents_users.id]
  }

  model_config = jsonencode({
    max_output_tokens = 128000
    reasoning_effort = {
      default = "high"
      max     = "high"
    }
    provider_options = {
      anthropic = {
        send_reasoning = true
      }
    }
  })
}

resource "coderd_agents_model" "claude_sonnet" {
  organization_id       = data.coderd_organization.default.id
  ai_provider_id        = coderd_ai_provider.anthropic.id
  model                 = "claude-sonnet-4-6"
  display_name          = "Claude Sonnet 4.6"
  context_limit         = 200000
  compression_threshold = 70

  model_config = jsonencode({
    reasoning_effort = {
      default = "max"
      max     = "max"
    }
    provider_options = {
      anthropic = {
        send_reasoning     = true
        web_search_enabled = true
        thinking = {
          budget_tokens = 16000
        }
      }
    }
  })
}

resource "coderd_agents_model" "gpt_xhigh" {
  organization_id       = data.coderd_organization.default.id
  ai_provider_id        = coderd_ai_provider.openai.id
  model                 = "gpt-5.5"
  display_name          = "GPT-5.5"
  context_limit         = 272000
  compression_threshold = 70

  model_config = jsonencode({
    reasoning_effort = {
      default = "xhigh"
      max     = "xhigh"
    }
    provider_options = {
      openai = {
        parallel_tool_calls = false
        reasoning_summary   = "detailed"
        text_verbosity      = "high"
        web_search_enabled  = true
        search_context_size = "medium"
      }
    }
  })
}

resource "coderd_agents_model" "gpt_mini" {
  organization_id       = data.coderd_organization.default.id
  ai_provider_id        = coderd_ai_provider.openai.id
  model                 = "gpt-5.4-mini"
  display_name          = "GPT-5.4 Mini"
  context_limit         = 400000
  compression_threshold = 70

  model_config = jsonencode({
    reasoning_effort = {
      default = "medium"
      max     = "medium"
    }
  })
}

resource "coderd_ai_model_price" "claude_sonnet" {
  provider_type = coderd_ai_provider.anthropic.type
  model         = coderd_agents_model.claude_sonnet.model
  input_price   = 3000000
  output_price  = 15000000
}

# Select Claude Sonnet as the default in its organization. Coder auto-promotes
# the first model created (claude_opus), so this resource demotes it and proves
# the pointer overrides the server's automatic choice end-to-end.
resource "coderd_agents_default_model" "default" {
  organization_id = coderd_agents_model.claude_sonnet.organization_id
  model_id        = coderd_agents_model.claude_sonnet.id
}
