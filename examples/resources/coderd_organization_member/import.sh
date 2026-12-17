# The ID supplied is `<organization>/<user>`. The organization can be an
# organization UUID or name. The user can be a user UUID or username.
$ terraform import coderd_organization_member.example data-science/integrations
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_organization_member.example
  id = "data-science/integrations"
}
