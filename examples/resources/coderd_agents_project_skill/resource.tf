data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_agents_project" "billing" {
  organization_id = data.coderd_organization.default.id
  name            = "Billing service"
}

resource "coderd_agents_project_skill" "example" {
  organization_id = data.coderd_organization.default.id
  project_id      = coderd_agents_project.billing.id
  name            = "security-review"
  content         = file("${path.module}/skills/security-review/SKILL.md")
  action          = true
  display_name    = "Security review"
}
