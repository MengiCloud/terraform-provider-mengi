data "mengi_cluster" "prod" {
  name = "prod-eu"
}

output "region" {
  value = data.mengi_cluster.prod.region
}
