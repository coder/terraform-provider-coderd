data "coderd_organization" "default" {
  is_default = true
}

// Get a group by `id`
data "coderd_group" "employees" {
  id = "abcd-efg-hijk"
}

// Get a group by `name` + `organization_id`
data "coderd_group" "bosses" {
  organization_id = data.coderd_organization.default.id
  name            = "bosses"
}

// Use them to apply ACL to a template
resource "coderd_template" "example" {
  organization_id = data.coderd_organization.default.id
  name            = "example-template"
  versions        = [/* ... */]
  acl = {
    groups = [
      {
        id   = data.coderd_group.employees.id
        role = "use"
      },
      {
        id   = data.coderd_group.bosses.id
        role = "admin"
      }
    ]
    users = []
  }
}
