resource "coderd_organization" "platform" {
  name = "platform"
}

resource "coderd_user" "bot" {
  username           = "platform-bot"
  is_service_account = true
}

resource "coderd_organization_member" "bot" {
  organization_id = coderd_organization.platform.id
  user_id         = coderd_user.bot.id
}
