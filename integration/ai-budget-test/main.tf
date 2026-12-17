terraform {
  required_providers {
    coderd = {
      source  = "coder/coderd"
      version = ">=0.0.0"
    }
  }
}

resource "coderd_user" "alice" {
  username   = "alice"
  email      = "alice@example.com"
  login_type = "password"
  password   = "SomeSecurePassword!"
}

data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_group" "engineering" {
  organization_id = data.coderd_organization.default.id
  name            = "engineering"
  members         = [coderd_user.alice.id]
}

resource "coderd_ai_group_budget" "engineering" {
  group_id    = coderd_group.engineering.id
  spend_limit = 50000000
}

# The override takes precedence over the group budget.
resource "coderd_ai_user_budget_override" "alice" {
  user_id     = coderd_user.alice.id
  group_id    = coderd_group.engineering.id
  spend_limit = 200000000
}
