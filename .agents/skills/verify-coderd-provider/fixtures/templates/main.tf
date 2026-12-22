terraform {
  required_providers {
    coderd = {
      source = "coder/coderd"
    }
  }
}

variable "description" {
  type    = string
  default = "Created by the verification skill."
}

variable "canary" {
  type    = object({ name = string, greeting = string })
  default = { name = "canary", greeting = "hello" }
}

variable "active" {
  type    = string
  default = "stable"
}

# The data source reads the template ACL, which needs a Premium license.
variable "lookup" {
  type    = bool
  default = false
}

variable "acl" {
  type    = object({ users = list(object({ id = string, role = string })), groups = list(object({ id = string, role = string })) })
  default = null
}

resource "coderd_template" "example" {
  name        = "verify-example"
  description = var.description
  acl         = var.acl
  versions = [
    {
      name      = "stable"
      directory = "./example"
      active    = var.active == "stable"
      tf_vars   = [{ name = "greeting", value = "hello" }]
    },
    {
      name      = var.canary.name
      directory = "./example"
      active    = var.active == "canary"
      tf_vars   = [{ name = "greeting", value = var.canary.greeting }]
    },
  ]
}

data "coderd_template" "example" {
  count           = var.lookup ? 1 : 0
  organization_id = coderd_template.example.organization_id
  name            = coderd_template.example.name
}

output "lookup" {
  value = data.coderd_template.example[*].active_version_id
}
