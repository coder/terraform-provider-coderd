data "coderd_organization" "default" {
  is_default = true
}

data "coderd_user" "lead" {
  username = "billing-lead"
}

resource "coderd_group" "billing" {
  organization_id = data.coderd_organization.default.id
  name            = "billing"
}

resource "coderd_agents_project" "example" {
  organization_id = data.coderd_organization.default.id
  name            = "Billing service"
  description     = "Work on the billing service and its API."
  icon            = "/emojis/1f680.png"
  instructions    = <<-EOT
    The code is in the `billing` repository.
    Run `make test` before you open a pull request.
  EOT

  acl = {
    users  = [{ id = data.coderd_user.lead.id, role = "admin" }]
    groups = [{ id = coderd_group.billing.id, role = "use" }]
  }
}
