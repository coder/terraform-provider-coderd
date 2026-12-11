# The ID is `<organization_id>/<user_id>`, both UUIDs.
$ terraform import coderd_organization_member.example 703f72a1-76f6-4f89-9de6-8a3989693fe5/0d5ba8b4-9b1c-4d3e-8f2a-6a1e2c3d4e5f
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_organization_member.example
  id = "703f72a1-76f6-4f89-9de6-8a3989693fe5/0d5ba8b4-9b1c-4d3e-8f2a-6a1e2c3d4e5f"
}
