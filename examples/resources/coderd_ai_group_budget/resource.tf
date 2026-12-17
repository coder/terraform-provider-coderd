data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_group" "engineering" {
  organization_id = data.coderd_organization.default.id
  name            = "engineering"
}

resource "coderd_ai_group_budget" "engineering" {
  group_id    = coderd_group.engineering.id
  spend_limit = 50000000 // $50.00 for each member of the group
}
