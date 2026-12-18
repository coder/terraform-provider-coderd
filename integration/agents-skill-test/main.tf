terraform {
  required_providers {
    coderd = {
      source  = "coder/coderd"
      version = ">=0.0.0"
    }
  }
}

data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_group" "release_managers" {
  organization_id = data.coderd_organization.default.id
  name            = "release-managers"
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

  acl = {
    users  = []
    groups = [coderd_group.release_managers.id]
  }
}
