// Provider populated from environment variables
provider "coderd" {}

data "coderd_user" "alice" {
  username = "alice"
}

data "coderd_organization" "default" {
  is_default = true
}

// The group has no `members`, so Terraform leaves its other members alone.
resource "coderd_group" "on_call" {
  organization_id = data.coderd_organization.default.id
  name            = "on-call"
}

resource "coderd_group_member" "alice" {
  group_id = coderd_group.on_call.id
  user_id  = data.coderd_user.alice.id
}

// A group in another organization. The user must be a member of that
// organization first, so take the user ID from the organization membership.
resource "coderd_organization" "data_science" {
  name = "data-science"
}

resource "coderd_organization_member" "alice" {
  organization_id = coderd_organization.data_science.id
  user_id         = data.coderd_user.alice.id
}

resource "coderd_group" "reviewers" {
  organization_id = coderd_organization.data_science.id
  name            = "reviewers"
}

resource "coderd_group_member" "alice_reviewer" {
  group_id = coderd_group.reviewers.id
  user_id  = coderd_organization_member.alice.user_id
}
