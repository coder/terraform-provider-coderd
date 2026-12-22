// Provider populated from environemnt variables
provider "coderd" {}

// Create a user who logs in with OIDC
resource "coderd_user" "developer" {
  username   = "developer"
  name       = "Developer"
  email      = "developer@example.com"
  roles      = ["template-admin"]
  login_type = "oidc"
}

// Keep the password of a user account up to date from an external source
resource "coderd_user" "audit" {
  username   = "auditor"
  name       = "Auditor"
  email      = "security@example.com"
  roles      = ["auditor"]
  login_type = "password"
  password   = data.vault_password.auditor.value
}

// Ensure the admin account is suspended. Import the account first: creating a
// user with `login_type = "password"` also needs a `password`.
resource "coderd_user" "admin" {
  username   = "admin"
  suspended  = true
  email      = "admin@example.com"
  login_type = "password"
}

// Create a service account for automation (Premium). A service account has no
// email and does not consume a user seat.
resource "coderd_user" "automation" {
  username           = "automation"
  name               = "Automation"
  roles              = ["template-admin"]
  is_service_account = true
}
