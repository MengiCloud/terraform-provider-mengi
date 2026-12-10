variable "db_password" {
  type      = string
  sensitive = true
}

# The value is kept in the state, so changes made outside Terraform show up
# in the next plan.
resource "mengi_secret" "db_password" {
  name  = "DB_PASSWORD"
  value = var.db_password
}

# Write-only (Terraform 1.11 or OpenTofu 1.11 and later): the value never
# reaches the state. Raise value_wo_version to send a new value.
resource "mengi_secret" "api_token" {
  name             = "API_TOKEN"
  value_wo         = var.db_password
  value_wo_version = 1
}
