# The ID must contain the organization name or ID, and the role name.
$ terraform import coderd_organization_role.template_author <organization>/<role-name>
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_organization_role.template_author
  id = "<organization>/<role-name>"
}
