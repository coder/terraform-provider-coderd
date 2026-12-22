terraform {
  required_providers {
    coderd = {
      source = "coder/coderd"
    }
  }
}

variable "quota_allowance" {
  type    = number
  default = 10
}

resource "coderd_user" "member" {
  username   = "group-member"
  email      = "group-member@example.com"
  login_type = "password"
  password   = "SomeSecurePassw0rd!"
}

resource "coderd_organization" "research" {
  name         = "research"
  display_name = "Research"
}

resource "coderd_group" "engineering" {
  name            = "engineering"
  quota_allowance = var.quota_allowance
  members         = [coderd_user.member.id]
}

data "coderd_group" "engineering" {
  id = coderd_group.engineering.id
}

data "coderd_organization" "research" {
  name = coderd_organization.research.name
}

output "lookup" {
  value = {
    group_members = data.coderd_group.engineering.members[*].username
    organization  = data.coderd_organization.research.id
  }
}
