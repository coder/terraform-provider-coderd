# The ID supplied is `<group-id>/<user-id>`, both UUIDs retrieved via the API.
$ terraform import coderd_group_member.example 5f1f9a0e-0d0b-4b5a-9a5e-3d3a3f2f7c11/8a0d6d2c-6f0b-4d53-a3c4-0d6e7c3b9f42
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_group_member.example
  id = "5f1f9a0e-0d0b-4b5a-9a5e-3d3a3f2f7c11/8a0d6d2c-6f0b-4d53-a3c4-0d6e7c3b9f42"
}
