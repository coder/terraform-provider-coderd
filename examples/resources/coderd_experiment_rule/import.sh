# The ID must be the experiment name.
$ terraform import coderd_experiment_rule.chat_automations chat-automations
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_experiment_rule.chat_automations
  id = "chat-automations"
}
