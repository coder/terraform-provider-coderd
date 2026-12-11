# The ID must contain the organization name and the skill name.
$ terraform import coderd_agents_skill.example <organization-name>/<skill-name>
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_agents_skill.example
  id = "<organization-name>/<skill-name>"
}
