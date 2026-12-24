data "coderd_organization" "default" {
  is_default = true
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
}
