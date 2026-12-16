// Get a user on the Coder deployment by `id`
data "coderd_user" "manager" {
  id = "abcd-efg-hijk"
}

// Get a user on the Coder deployment by `username`
data "coderd_user" "admin" {
  username = "admin"
}

// Get a user on the Coder deployment by `email`.
// Email lookup requires permission to list users.
data "coderd_user" "developer" {
  email = "developer@example.com"
}


data "coderd_organization" "default" {
  is_default = true
}

// Use them to create a group
resource "coderd_group" "bosses" {
  organization_id = data.coderd_organization.default.id
  name            = "group"
  members = [
    data.coderd_user.admin.id,
    data.coderd_user.manager.id
  ]
}
