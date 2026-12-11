variable "db_password" {
  type      = string
  sensitive = true
}

data "mengi_cluster" "prod" {
  name = "prod-eu"
}

resource "mengi_secret" "db_password" {
  name            = "DB_PASSWORD"
  organization_id = data.mengi_cluster.prod.organization_id
  value           = var.db_password
}

resource "mengi_deployment" "web" {
  name           = "web"
  cluster_id     = data.mengi_cluster.prod.id
  docker_image   = "ghcr.io/example/web:1.4.2"
  container_port = 8080
  replicas       = 2

  environment_variables = [
    { name = "LOG_LEVEL", value = "info" },
    { name = "DB_PASSWORD", secret_ref = mengi_secret.db_password.key },
  ]

  volumes = [{ path = "/data", size_gb = 10 }]

  health_checks = {
    readiness = { type = "http", path = "/healthz" }
  }

  custom_domain = "www.example.com"
}
