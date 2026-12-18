data "coderd_organization" "default" {
  is_default = true
}

// Keep each skill in its own SKILL.md file next to the Terraform
// configuration so it can be reviewed like any other prose.
resource "coderd_agents_skill" "example" {
  organization_id = data.coderd_organization.default.id
  name            = "deploy-checklist"
  content         = file("${path.module}/skills/deploy-checklist/SKILL.md")
}

resource "coderd_group" "release_managers" {
  organization_id = data.coderd_organization.default.id
  name            = "release-managers"
}

// Share this skill with one group instead of the whole organization.
resource "coderd_agents_skill" "restricted" {
  organization_id = data.coderd_organization.default.id
  name            = "release-notes"
  content         = file("${path.module}/skills/release-notes/SKILL.md")

  acl = {
    users  = []
    groups = [coderd_group.release_managers.id]
  }
}
