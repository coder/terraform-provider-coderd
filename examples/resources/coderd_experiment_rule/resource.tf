# Turn chat automations on for the "beta-testers" group of the "coder" organization.
resource "coderd_experiment_rule" "chat_automations" {
  experiment = "chat-automations"
  mode       = "condition"
  condition  = "'coder/beta-testers' in user.groups"
}
