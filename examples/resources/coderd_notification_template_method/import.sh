# The ID must be the name of the notification.
$ terraform import 'coderd_notification_template_method.webhook["Workspace Out Of Disk"]' "Workspace Out Of Disk"
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_notification_template_method.webhook["Workspace Out Of Disk"]
  id = "Workspace Out Of Disk"
}
