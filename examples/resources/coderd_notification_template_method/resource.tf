resource "coderd_notification_template_method" "webhook" {
  for_each = toset([
    "Workspace Autobuild Failed",
    "Workspace Out Of Disk",
    "Workspace Out Of Memory",
  ])

  template_name = each.key
  method        = "webhook"
}
