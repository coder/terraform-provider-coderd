terraform {
  required_providers {
    coderd = {
      source = "coder/coderd"
    }
  }
}

# Null falls back to $CODER_URL and $CODER_SESSION_TOKEN, which verify.sh sets.
variable "url" {
  type    = string
  default = null
}

variable "token" {
  type      = string
  default   = null
  sensitive = true
}

variable "headers" {
  type    = map(string)
  default = null
}

provider "coderd" {
  url     = var.url
  token   = var.token
  headers = var.headers
}

data "coderd_organization" "default" {
  is_default = true
}

output "organization" {
  value = data.coderd_organization.default.name
}
