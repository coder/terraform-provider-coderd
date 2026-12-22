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

resource "coderd_user" "jenkins" {
  username   = "jenkins"
  name       = var.name
  email      = var.email
  roles      = var.roles
  suspended  = var.suspended
  login_type = "password"
  password   = "SomeSecurePassw0rd!"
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
