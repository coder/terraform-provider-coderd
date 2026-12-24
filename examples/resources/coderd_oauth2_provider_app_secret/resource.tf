resource "coderd_oauth2_provider_app" "example" {
  name          = "Workspace Portal"
  redirect_uris = ["https://portal.example.com/callback"]
}

resource "coderd_oauth2_provider_app_secret" "example" {
  app_id = coderd_oauth2_provider_app.example.id

  lifecycle {
    create_before_destroy = true
  }
}

resource "kubernetes_secret_v1" "oauth2_client" {
  metadata {
    name      = "coder-oauth2-client"
    namespace = "portal"
  }

  data = {
    client_id     = coderd_oauth2_provider_app.example.id
    client_secret = coderd_oauth2_provider_app_secret.example.client_secret
  }
}
