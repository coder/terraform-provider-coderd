# The ID must contain the organization name and the project ID. The project ID
# is the last part of the project's URL in the dashboard,
# `/agents/projects/<project-id>`.
$ terraform import coderd_agents_project.example <organization-name>/<project-id>
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_agents_project.example
  id = "<organization-name>/<project-id>"
}
