# The ID must contain the organization name or ID, and the context.
$ terraform import coderd_agents_model_override.explore <organization-name>/explore
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_agents_model_override.explore
  id = "<organization-name>/explore"
}
