# The ID must be the application UUID, which is the OAuth2 client ID.
$ terraform import coderd_oauth2_provider_app.example <client-id>
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_oauth2_provider_app.example
  id = "<client-id>"
}
