# The ID must be `appearance`.
$ terraform import coderd_appearance.this appearance
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_appearance.this
  id = "appearance"
}
