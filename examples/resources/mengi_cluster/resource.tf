data "mengi_organization" "acme" {
  slug = "acme"
}

resource "mengi_cluster" "prod" {
  name            = "prod-eu"
  organization_id = data.mengi_organization.acme.id
  cloud_provider  = "hetzner"
  region          = "nbg1"
  tier            = "production"

  kubernetes_minor    = "1.36"
  server_type         = "cx33"
  autoscaling_enabled = true
  min_nodes           = 3
  max_nodes           = 6

  maintenance_weekday  = 6 # Sunday
  maintenance_hour_utc = 2

  timeouts {
    create = "90m"
  }
}

output "kubeconfig" {
  value     = mengi_cluster.prod.kubeconfig
  sensitive = true
}
