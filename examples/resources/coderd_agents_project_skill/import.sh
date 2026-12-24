# The ID must contain the organization name, the project ID and the skill name.
# The project ID is the last part of the project's URL in the dashboard,
# `/agents/projects/<project-id>`.
$ terraform import coderd_agents_project_skill.example <organization-name>/<project-id>/<skill-name>
```
Alternatively, in Terraform v1.5.0 and later, an [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used:

```terraform
import {
  to = coderd_agents_project_skill.example
  id = "<organization-name>/<project-id>/<skill-name>"
}
