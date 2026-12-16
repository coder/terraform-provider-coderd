terraform {
  required_providers {
    coderd = {
      source  = "coder/coderd"
      version = ">=0.0.0"
    }
  }
}

data "coderd_organization" "default" {
  is_default = true
}

resource "coderd_template" "port_share" {
  organization_id      = data.coderd_organization.default.id
  name                 = "port-share-test"
  max_port_share_level = "organization"
  versions = [
    {
      directory = "./example-template"
      active    = true
    }
  ]
}
