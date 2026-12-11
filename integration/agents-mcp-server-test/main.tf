terraform {
  required_providers {
    coderd = {
      source  = "coder/coderd"
      version = ">=0.0.0"
    }
  }
}

resource "coderd_group" "search_users" {
  name = "search-users"
}

resource "coderd_agents_mcp_server" "internal_search" {
  display_name = "Internal Search"
  slug         = "internal-search"
  url          = "https://mcp.example.com/v1"
  enabled      = true

  acl = {
    users  = []
    groups = [coderd_group.search_users.id]
  }
}
