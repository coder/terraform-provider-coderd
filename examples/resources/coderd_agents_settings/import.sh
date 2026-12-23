# The ID must be `agents_settings`.
$ terraform import coderd_agents_settings.this agents_settings
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_agents_settings.this
  id = "agents_settings"
}
