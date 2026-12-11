data "mengi_cluster" "prod" {
  name = "prod-eu"
}

resource "mengi_database" "main" {
  name            = "shop-db"
  cluster_id      = data.mengi_cluster.prod.id
  engine          = "postgresql"
  engine_version  = "17"
  database_name   = "shop"
  storage_size_gb = 20
  extensions      = ["pg_stat_statements"]
  backup_schedule = "0 3 * * *"

  lifecycle {
    prevent_destroy = true
  }
}

resource "mengi_deployment" "api" {
  name         = "api"
  cluster_id   = mengi_database.main.cluster_id
  docker_image = "ghcr.io/example/api:2.0.0"

  environment_variables = [
    { name = "DB_HOST", value = mengi_database.main.connection_host },
    { name = "DB_PORT", value = tostring(mengi_database.main.connection_port) },
    { name = "DB_NAME", value = mengi_database.main.database_name },
    { name = "DATABASE_URL", secret_ref = mengi_database.main.credential_secrets.url },
  ]
}
