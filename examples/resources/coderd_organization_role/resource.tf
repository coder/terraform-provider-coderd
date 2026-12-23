data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_organization_role" "template_author" {
  organization_id = data.coderd_organization.default.id
  name            = "template-author"
  display_name    = "Template Author"

  organization_permissions = {
    template  = ["create", "read", "update", "view_insights"]
    file      = ["create", "read"]
    workspace = ["read"]
  }
}
