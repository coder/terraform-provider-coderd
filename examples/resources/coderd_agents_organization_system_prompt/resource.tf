data "coderd_organization" "engineering" {
  name = "engineering"
}

resource "coderd_agents_organization_system_prompt" "engineering" {
  organization_id = data.coderd_organization.engineering.id
  system_prompt   = file("${path.module}/engineering-instructions.md")
}
