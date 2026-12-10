package provider

import (
	"fmt"
	"os"
	"regexp"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
)

// TestAccDataSources reads the stack's fixtures both ways each data source
// allows, and a deployment made in the same configuration.
func TestAccDataSources(t *testing.T) {
	org, slug := os.Getenv(envAccOrganizationID), os.Getenv(envAccOrganizationSlug)
	cluster, clusterName := os.Getenv(envAccClusterID), os.Getenv(envAccClusterName)
	database := os.Getenv(envAccDatabaseID)
	name := accDeploymentName("")
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
data "mengi_cluster" "by_id" {
  id = %[1]q
}

data "mengi_cluster" "by_name" {
  name = %[2]q
}

data "mengi_organization" "by_id" {
  id = %[3]q
}

data "mengi_organization" "by_slug" {
  slug = %[4]q
}

data "mengi_database" "test" {
  id = %[5]q
}

resource "mengi_deployment" "test" {
  name         = %[6]q
  cluster_id   = data.mengi_cluster.by_name.id
  docker_image = "nginx:1.27"
  replicas     = 2
  volumes      = [{ path = "/data", size_gb = 10, purpose = "uploads" }]
}

data "mengi_deployment" "test" {
  id = mengi_deployment.test.id
}`, cluster, clusterName, org, slug, database, name),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr("data.mengi_cluster.by_id", "name", clusterName),
					resource.TestCheckResourceAttr("data.mengi_cluster.by_id", "cloud_provider", "hetzner"),
					resource.TestCheckResourceAttr("data.mengi_cluster.by_id", "tier", "dedicated"),
					resource.TestCheckResourceAttr("data.mengi_cluster.by_name", "id", cluster),
					resource.TestCheckResourceAttrPair("data.mengi_cluster.by_name", "region", "data.mengi_cluster.by_id", "region"),
					resource.TestCheckResourceAttr("data.mengi_organization.by_id", "slug", slug),
					resource.TestCheckResourceAttr("data.mengi_organization.by_slug", "id", org),
					resource.TestCheckResourceAttrPair("data.mengi_organization.by_slug", "name", "data.mengi_organization.by_id", "name"),
					resource.TestCheckResourceAttrPair("data.mengi_organization.by_slug", "role", "data.mengi_organization.by_id", "role"),
					resource.TestCheckResourceAttr("data.mengi_database.test", "id", database),
					resource.TestMatchResourceAttr("data.mengi_database.test", "engine", regexp.MustCompile(`^(postgresql|mysql)$`)),
					resource.TestCheckResourceAttrSet("data.mengi_database.test", "name"),
					resource.TestCheckResourceAttrSet("data.mengi_database.test", "cluster_id"),
					resource.TestCheckResourceAttr("data.mengi_deployment.test", "name", name),
					resource.TestCheckResourceAttr("data.mengi_deployment.test", "cluster_id", cluster),
					resource.TestCheckResourceAttr("data.mengi_deployment.test", "replicas", "2"),
					resource.TestCheckResourceAttr("data.mengi_deployment.test", "volumes.0.purpose", "uploads"),
					resource.TestCheckResourceAttrPair("data.mengi_deployment.test", "status", "mengi_deployment.test", "status"),
					resource.TestCheckResourceAttrPair("data.mengi_deployment.test", "endpoint_url", "mengi_deployment.test", "endpoint_url"),
				),
			},
		},
	})
}
