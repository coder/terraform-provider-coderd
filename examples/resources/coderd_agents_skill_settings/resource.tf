data "coderd_organization" "engineering" {
  name = "engineering"
}

resource "coderd_agents_skill_settings" "engineering" {
  organization_id            = data.coderd_organization.engineering.id
  members_can_disable_skills = true
}
