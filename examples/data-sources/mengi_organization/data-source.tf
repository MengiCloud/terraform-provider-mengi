data "mengi_organization" "acme" {
  slug = "acme"
}

resource "mengi_secret" "db_password" {
  name            = "DB_PASSWORD"
  organization_id = data.mengi_organization.acme.id
  value           = var.db_password
}
