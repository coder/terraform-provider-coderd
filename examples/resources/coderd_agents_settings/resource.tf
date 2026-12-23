resource "coderd_agents_settings" "this" {
  auto_archive_days              = 90
  retention_days                 = 365
  workspace_ttl_ms               = 8 * 60 * 60 * 1000 # 8 hours
  allow_personal_model_overrides = true

  plan_mode_instructions = <<-EOT
    List the files that you plan to change.
    Ask before you add a dependency.
  EOT

  advisor = {
    max_uses_per_run  = 5
    max_output_tokens = 8192
  }
}
