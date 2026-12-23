terraform {
  required_providers {
    coderd = {
      source = "coder/coderd"
    }
  }
}

variable "name" {
  type    = string
  default = "Jenkins CI"
}

variable "roles" {
  type    = set(string)
  default = ["template-admin"]
}

variable "suspended" {
  type    = bool
  default = false
}

variable "email" {
  type    = string
  default = "jenkins@example.com"
}

variable "login_type" {
  type    = string
  default = "password"
}

variable "update_email_in_place" {
  type    = bool
  default = false
}

# verify.sh sets $CODER_URL and $CODER_SESSION_TOKEN.
provider "coderd" {
  features {
    user {
      update_email_in_place = var.update_email_in_place
    }
  }
}

resource "coderd_user" "jenkins" {
  username   = "jenkins"
  name       = var.name
  email      = var.email
  roles      = var.roles
  suspended  = var.suspended
  login_type = var.login_type
  password   = var.login_type == "password" ? "SomeSecurePassw0rd!" : null
}

data "coderd_user" "jenkins" {
  username = coderd_user.jenkins.username
}

output "lookup" {
  value = {
    id        = data.coderd_user.jenkins.id
    name      = data.coderd_user.jenkins.name
    roles     = data.coderd_user.jenkins.roles
    suspended = data.coderd_user.jenkins.suspended
  }
}
