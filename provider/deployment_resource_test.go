package provider

import (
	"fmt"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-testing/helper/resource"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

const deploymentAddress = "mengi_deployment.test"

func TestAccDeployment(t *testing.T) {
	name, secret := accDeploymentName(""), accSecretName()
	domain := name + ".example.com"
	org, cluster := os.Getenv(envAccOrganizationID), os.Getenv(envAccClusterID)
	config := func(image, customDomain string) string {
		domainLine := ""
		if customDomain != "" {
			domainLine = fmt.Sprintf("custom_domain = %q", customDomain)
		}
		return fmt.Sprintf(`
resource "mengi_secret" "db" {
  name            = %[1]q
  organization_id = %[2]q
  value           = "tfacc"
}

resource "mengi_deployment" "test" {
  name         = %[3]q
  cluster_id   = %[4]q
  docker_image = %[5]q

  environment_variables = [
    { name = "LOG_LEVEL", value = "info" },
    { name = "DB_PASSWORD", secret_ref = mengi_secret.db.key },
  ]
  volumes = [{ path = "/data", size_gb = 10 }]
  health_checks = {
    readiness = { type = "http", path = "/", period_seconds = 10 }
  }
  additional_ports = [{ port = 9090, name = "metrics" }]
  %[6]s
}`, secret, org, name, cluster, image, domainLine)
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: config("nginx:1.27", domain),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(deploymentAddress, "status", "running"),
					resource.TestCheckResourceAttr(deploymentAddress, "organization_id", org),
					resource.TestCheckResourceAttr(deploymentAddress, "deployment_type", "docker"),
					resource.TestCheckResourceAttr(deploymentAddress, "environment_variables.1.secret_ref", secret),
					resource.TestCheckResourceAttr(deploymentAddress, "volumes.0.size_gb", "10"),
					resource.TestCheckResourceAttr(deploymentAddress, "health_checks.readiness.enabled", "true"),
					accDeploymentIs(t, deploymentAddress, func(d *client.DeploymentResponse) error {
						envs := d.EnvironmentVariables.GetOrEmpty()
						ref := ""
						if len(envs) == 2 {
							ref = envs[1].SecretRef.GetOrEmpty()
						}
						ports := d.AdditionalPorts.GetOrEmpty()
						switch {
						case d.CustomDomain.GetOrEmpty() != domain:
							return fmt.Errorf("custom_domain = %q; want %q", d.CustomDomain.GetOrEmpty(), domain)
						case len(envs) != 2 || ref != secret:
							return fmt.Errorf("environment_variables = %+v; want the second from secret %s", envs, secret)
						case len(ports) != 1 || ports[0].Port != 9090:
							return fmt.Errorf("additional_ports = %+v; want 9090", ports)
						}
						return nil
					}),
				),
			},
			{
				ResourceName:      deploymentAddress,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				Config: config("nginx:1.28", domain),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(deploymentAddress, "docker_image", "nginx:1.28"),
					resource.TestCheckResourceAttr(deploymentAddress, "status", "running"),
					accDeploymentIs(t, deploymentAddress, func(d *client.DeploymentResponse) error {
						if got := d.DockerImage.GetOrEmpty(); got != "nginx:1.28" {
							return fmt.Errorf("docker_image = %q; want nginx:1.28", got)
						}
						return nil
					}),
				),
			},
			{
				// Removing a setting clears it; the plan after this apply
				// must be empty.
				Config: config("nginx:1.28", ""),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckNoResourceAttr(deploymentAddress, "custom_domain"),
					accDeploymentIs(t, deploymentAddress, func(d *client.DeploymentResponse) error {
						if d.CustomDomain.GetOrEmpty() != "" {
							return fmt.Errorf("custom_domain = %q; want it cleared", d.CustomDomain.GetOrEmpty())
						}
						return nil
					}),
				),
			},
		},
	})
}

// A deployment that fails to start fails the apply with the API's reason
// and leaves nothing behind.
func TestAccDeploymentFailedCreate(t *testing.T) {
	name := accDeploymentName("-fail")
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: fmt.Sprintf(`
resource "mengi_deployment" "test" {
  name         = %q
  cluster_id   = %q
  docker_image = "nginx:1.27"
}`, name, os.Getenv(envAccClusterID)),
				// Terraform wraps the message, so any space may be a line break.
				ExpectError: regexp.MustCompile(`(?s)Deployment failed and was deleted.*` +
					`did\s+not\s+become\s+running:\s+status\s+"error":\s+\S.*` +
					`The\s+deployment\s+was\s+deleted,\s+so\s+nothing\s+is\s+left\s+behind`),
			},
		},
	})
	// Not a CheckDestroy: the library skips that when the state is empty,
	// which is what a failed create leaves.
	for _, d := range accDeployments(t) {
		if d.Name == name {
			t.Errorf("deployment %s (%s) is left behind with status %s", name, d.Id, d.Status)
		}
	}
}

// replicas = 0 suspends a deployment: a create and an update to it succeed
// with status running, as the API reports a deployment scaled to zero, and
// the plan after each apply is empty.
func TestAccDeploymentScaleToZero(t *testing.T) {
	name := accDeploymentName("")
	config := func(replicas int) string {
		return fmt.Sprintf(`
resource "mengi_deployment" "test" {
  name         = %q
  cluster_id   = %q
  docker_image = "nginx:1.27"
  replicas     = %d
}`, name, os.Getenv(envAccClusterID), replicas)
	}
	replicasAre := func(want int) resource.TestCheckFunc {
		return resource.ComposeAggregateTestCheckFunc(
			resource.TestCheckResourceAttr(deploymentAddress, "replicas", fmt.Sprint(want)),
			resource.TestCheckResourceAttr(deploymentAddress, "status", "running"),
			accDeploymentIs(t, deploymentAddress, func(d *client.DeploymentResponse) error {
				if got, err := d.Replicas.Get(); err != nil || got != want {
					return fmt.Errorf("the API holds replicas %v (%v); want %d", got, err, want)
				}
				return nil
			}),
		)
	}
	steps := []resource.TestStep{}
	for _, replicas := range []int{0, 1, 0, 1} {
		steps = append(steps, resource.TestStep{Config: config(replicas), Check: replicasAre(replicas)})
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps:                    steps,
	})
}

// A create the API accepted (HTTP 201) with an answer that does not identify
// the deployment may have made one, which the provider can neither wait for
// nor delete: it says which deployment to look for, rather than poll or
// delete the zero UUID and report that nothing is left behind.
func TestDeploymentCreateAcceptedWithoutItsID(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"no ID": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"name": "web"}`)
		},
		"answer cut off": cutOff,
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /api/v1/deployments", answer)
			mux.HandleFunc("/", http.NotFound)
			api := newRecordingAPI(t, mux)
			attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_deployment",
				map[string]any{"name": "web", "cluster_id": testClusterID, "docker_image": "nginx:1.27"})
			errs := errorsAt(diags, "")
			if len(errs) == 0 || attrs != nil {
				t.Fatalf("create: state %v, errors %v; want an error and no state", attrs, errs)
			}
			if got := api.all(); !slices.Equal(got, []string{"POST /api/v1/deployments"}) {
				t.Errorf("requests %v; want only the create", got)
			}
			if !strings.Contains(errs[0], `"web"`) || !strings.Contains(errs[0], testClusterID) {
				t.Errorf("error %q; want it to name the deployment and its cluster", errs[0])
			}
		})
	}
}

// A create whose deployment fails and cannot be deleted leaves it in Mengi
// Cloud. Terraform keeps it in the state as tainted; Pulumi keeps nothing of
// a failed create. The error must name it and hold under both.
func TestDeploymentFailedCreateThatCannotBeDeleted(t *testing.T) {
	const id = "0b5f6a39-5d0e-4b8e-8a43-7c1d2e3f4a5b"
	deployment := func(status string) string {
		return `{"id": "` + id + `", "user_id": "1c2d3e4f-5a6b-4c7d-8e9f-0a1b2c3d4e5f",
			"cluster_id": "` + testClusterID + `", "name": "web", "app_type": "container", "status": "` + status + `",
			"error_message": "image pull failed", "docker_image": "nginx:1.27",
			"created_at": "2026-12-10T09:00:00Z", "updated_at": "2026-12-10T09:00:00Z",
			"environment_variables": [], "additional_ports": [], "command": []}`
	}
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/deployments", answer(http.StatusCreated, deployment("pending")))
	mux.HandleFunc("GET /api/v1/deployments/"+id, answer(http.StatusOK, deployment("failed")))
	mux.HandleFunc("DELETE /api/v1/deployments/"+id, answer(http.StatusForbidden, `{"detail": "deletion is locked"}`))
	mux.HandleFunc("/", http.NotFound)
	api := newRecordingAPI(t, mux)

	attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_deployment",
		map[string]any{"name": "web", "cluster_id": testClusterID, "docker_image": "nginx:1.27"})
	errs := errorsAt(diags, "")
	if len(errs) != 1 {
		t.Fatalf("errors %v; want one", errs)
	}
	for _, want := range []string{id, "image pull failed", "deletion is locked"} {
		if !strings.Contains(errs[0], want) {
			t.Errorf("error %q; want it to hold %q", errs[0], want)
		}
	}
	// What Terraform alone does with the state.
	for _, terraformOnly := range []string{"tainted", "replaces it"} {
		if strings.Contains(errs[0], terraformOnly) {
			t.Errorf("error %q says %q, which is not true under Pulumi", errs[0], terraformOnly)
		}
	}
	if attrs == nil || attrs["id"].String() != fmt.Sprintf("tftypes.String<%q>", id) {
		t.Errorf("state %v; want the deployment kept, for Terraform to replace it", attrs)
	}
}
