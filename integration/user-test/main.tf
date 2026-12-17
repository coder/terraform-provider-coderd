terraform {
  required_providers {
    coderd = {
      source  = "coder/coderd"
      version = ">=0.0.0"
    }
  }
}

resource "coderd_user" "dean" {
  username   = "dean"
  name       = "Dean Coolguy"
  email      = "test@coder.com"
  roles      = ["owner", "template-admin"]
  login_type = "password"
  password   = "SomeSecurePassword!"
  suspended  = false
}

data "coderd_user" "ethan" {
  username = "ethan"
}

resource "coderd_user" "ethan2" {
  username   = "${data.coderd_user.ethan.username}2"
  name       = "${data.coderd_user.ethan.name}2"
  email      = "${data.coderd_user.ethan.email}.au"
  roles      = data.coderd_user.ethan.roles
  login_type = data.coderd_user.ethan.login_type
  password   = "SomeSecurePassword!"
  suspended  = data.coderd_user.ethan.suspended
}

data "coderd_organization" "default" {
  is_default = true
}

data "coderd_group" "bosses" {
  name            = "bosses"
  organization_id = data.coderd_organization.default.id
}

resource "coderd_group" "employees" {
  name            = "employees"
  organization_id = data.coderd_organization.default.id
  quota_allowance = 100
  members = concat([
    resource.coderd_user.dean.id,
    resource.coderd_user.ethan2.id,
  ], data.coderd_group.bosses.members[*].id)
}

data "coderd_group" "employees" {
  id = resource.coderd_group.employees.id
}

data "coderd_organization" "other" {
  name = "other"
}

resource "coderd_organization_member" "dean_default" {
  organization_id = data.coderd_organization.default.id
  user_id         = resource.coderd_user.dean.id
  roles           = ["organization-auditor"]
}

resource "coderd_organization_member" "dean_other" {
  organization_id = data.coderd_organization.other.id
  user_id         = resource.coderd_user.dean.id
}

resource "coderd_group" "other_team" {
  name            = "other-team"
  organization_id = data.coderd_organization.other.id
}

resource "coderd_group_member" "dean_other_team" {
  group_id = resource.coderd_group.other_team.id
  user_id  = resource.coderd_organization_member.dean_other.user_id
}
