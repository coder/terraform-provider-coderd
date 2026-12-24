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

resource "coderd_template" "billing" {
  name = "billing"
  versions = [{
    directory = "./billing-template"
    active    = true
  }]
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

  limit_templates = true
  template_ids    = [coderd_template.billing.id]
  default_template = {
    template_id = coderd_template.billing.id
    parameters  = { region = "eu" }
  }
}
