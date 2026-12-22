# Uses only the built-in terraform_data resource, so Coder's provisioner
# downloads no provider when it imports this template.
variable "greeting" {
  type = string
}

resource "terraform_data" "greeting" {
  input = var.greeting
}
