data "mengi_database" "main" {
  id = "7a8b9c0d-1e2f-4a3b-8c4d-5e6f7a8b9c0d"
}

resource "mengi_deployment" "api" {
  name         = "api"
  cluster_id   = data.mengi_database.main.cluster_id
  docker_image = "ghcr.io/example/api:2.0.0"

  environment_variables = [
    { name = "DB_HOST", value = data.mengi_database.main.connection_host },
    { name = "DB_PORT", value = tostring(data.mengi_database.main.connection_port) },
    { name = "DB_NAME", value = data.mengi_database.main.database_name },
    { name = "DATABASE_URL", secret_ref = data.mengi_database.main.credential_secrets.url },
  ]
}
