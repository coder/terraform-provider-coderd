// Keep each skill in its own SKILL.md file next to the Terraform
// configuration so it can be reviewed like any other prose.
resource "coderd_agents_skill" "example" {
  name    = "deploy-checklist"
  content = file("${path.module}/skills/deploy-checklist/SKILL.md")
}
