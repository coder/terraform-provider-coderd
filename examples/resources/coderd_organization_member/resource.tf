// Provider populated from environment variables
provider "coderd" {}

resource "coderd_organization" "data_science" {
  name = "data-science"
}

resource "coderd_user" "integrations" {
  username           = "integrations"
  is_service_account = true
}

// Add the user to a second organization, as an auditor of it.
resource "coderd_organization_member" "integrations" {
  organization_id = coderd_organization.data_science.id
  user_id         = coderd_user.integrations.id
  roles           = ["organization-auditor"]
}

data "coderd_organization" "default" {
  is_default = true
}

// Manage the roles of the user in the default organization.
resource "coderd_organization_member" "integrations_default" {
  organization_id = data.coderd_organization.default.id
  user_id         = coderd_user.integrations.id
  roles           = ["organization-template-admin"]
}
