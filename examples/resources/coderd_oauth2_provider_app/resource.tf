resource "coderd_oauth2_provider_app" "example" {
  name = "Workspace Portal"
  redirect_uris = [
    "https://portal.example.com/callback",
    "http://localhost:8080/callback",
  ]
  icon   = "/icon/coder.svg"
  scopes = ["coder:workspaces.access"]
}
