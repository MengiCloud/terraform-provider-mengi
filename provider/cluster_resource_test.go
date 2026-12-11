package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// The acceptance tests create Hetzner clusters in nbg1, which the stack
// offers offline with Kubernetes 1.35, 1.36 and 1.37. Its fake worker
// provisions a cluster named tfacc-* in some seconds and applies a change
// as soon; a name containing -fail fails to provision, -stuck never does,
// and -lost never applies a change. A change or an upgrade fails while the
// cluster's server type starts with "fail".

const clusterAddress = "mengi_cluster.test"

// accClusterConfig is a Hetzner cluster in nbg1 of the stack's organization,
// with the other settings given as HCL.
func accClusterConfig(name, settings string) string {
	return fmt.Sprintf(`
resource "mengi_cluster" "test" {
  name            = %q
  organization_id = %q
  cloud_provider  = "hetzner"
  region          = "nbg1"
%s
}`, name, os.Getenv(envAccOrganizationID), settings)
}

func TestAccCluster(t *testing.T) {
	name := accDeploymentName("")
	settings := func(serverType string, minNodes, maxNodes int, bundle string, weekday, hour int, minor string) string {
		return fmt.Sprintf(`
  kubernetes_minor         = %q
  server_type              = %q
  autoscaling_enabled      = true
  min_nodes                = %d
  max_nodes                = %d
  component_bundle_version = %q
  maintenance_weekday      = %d
  maintenance_hour_utc     = %d`, minor, serverType, minNodes, maxNodes, bundle, weekday, hour)
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckClustersDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: accClusterConfig(name, settings("cx23", 1, 3, "stable", 5, 22, "1.36")),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterAddress, "status", "running"),
					resource.TestCheckResourceAttr(clusterAddress, "tier", "dedicated"),
					resource.TestCheckResourceAttr(clusterAddress, "kubernetes_minor", "1.36"),
					resource.TestMatchResourceAttr(clusterAddress, "kubernetes_version", regexp.MustCompile(`^v1\.36\.`)),
					resource.TestCheckResourceAttrSet(clusterAddress, "kubeconfig"),
					func(s *terraform.State) error {
						rs := s.RootModule().Resources[clusterAddress]
						want := "https://" + rs.Primary.ID + ".tfacc.invalid:6443"
						if got := rs.Primary.Attributes["endpoint"]; got != want {
							return fmt.Errorf("endpoint = %q; want %q", got, want)
						}
						return nil
					},
					accClusterIs(t, "cx23", 1, 3, "stable", 5, 22),
				),
			},
			{
				ResourceName:            clusterAddress,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"timeouts"},
			},
			{
				Config: accClusterConfig(name, settings("cx33", 2, 4, "latest", 6, 1, "1.36")),
				Check:  accClusterIs(t, "cx33", 2, 4, "latest", 6, 1),
			},
			{
				Config: accClusterConfig(name, settings("cx33", 2, 4, "latest", 6, 1, "1.37")),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterAddress, "status", "running"),
					resource.TestMatchResourceAttr(clusterAddress, "kubernetes_version", regexp.MustCompile(`^v1\.37\.`)),
					accClusterCheck(t, func(c *client.ClusterResponse) error {
						if minor, version := c.KubernetesMinor.GetOrEmpty(), c.KubernetesVersion.GetOrEmpty(); minor != "1.37" ||
							!strings.HasPrefix(version, "v1.37.") {
							return fmt.Errorf("the API holds kubernetes_minor %q, version %q; want 1.37, v1.37.x", minor, version)
						}
						return nil
					}),
				),
			},
		},
	})
}

// A cluster that fails to provision fails the apply with the reason and
// leaves nothing behind.
func TestAccClusterFailedCreate(t *testing.T) {
	name := accDeploymentName("-fail")
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: accClusterConfig(name, ""),
				// Terraform wraps the message, so any space may be a line break.
				ExpectError: regexp.MustCompile(`(?s)Cluster failed and was deleted.*` +
					`did\s+not\s+become\s+running:\s+status\s+"error".*` +
					`The\s+cluster\s+was\s+deleted,\s+so\s+nothing\s+is\s+left\s+behind`),
			},
		},
	})
	// Not a CheckDestroy: the library skips that when the state is empty,
	// which is what a failed create leaves.
	accNoClusterNamed(t, name)
}

// A create that does not finish in time deletes the cluster too.
func TestAccClusterCreateTimeout(t *testing.T) {
	name := accDeploymentName("-stuck")
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{
			{
				Config: accClusterConfig(name, `
  timeouts {
    create = "10s"
  }`),
				ExpectError: regexp.MustCompile(`(?s)Cluster failed and was deleted.*` +
					`did\s+not\s+become\s+running\s+within\s+10s`),
			},
		},
	})
	accNoClusterNamed(t, name)
}

// A change that fails leaves the settings from before it in the state: the
// next plan shows it again, and the next apply queues it again rather than
// sending what the API already holds.
func TestAccClusterFailedChange(t *testing.T) {
	name := accDeploymentName("")
	config := func(serverType string) string {
		return accClusterConfig(name, fmt.Sprintf("  server_type = %q", serverType))
	}
	notApplied := regexp.MustCompile(`(?s)could\s+not\s+be\s+(completed|applied).*next\s+plan\s+shows\s+it\s+again;\s+apply\s+again\s+to\s+retry`)
	var failedGeneration int
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckClustersDestroyed(t),
		Steps: []resource.TestStep{
			{Config: config("cx23")},
			{Config: config("fail-x"), ExpectError: notApplied},
			{
				PreConfig:          func() { failedGeneration = accGeneration(t, name) },
				Config:             config("fail-x"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{Config: config("fail-x"), ExpectError: notApplied},
			{
				PreConfig: func() {
					if got := accGeneration(t, name); got <= failedGeneration {
						t.Fatalf("generation %d after applying the failed change again; want it queued again, "+
							"above %d", got, failedGeneration)
					}
				},
				Config: config("cx33"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterAddress, "server_type", "cx33"),
					accClusterCheck(t, func(c *client.ClusterResponse) error {
						if got := c.ServerType.GetOrEmpty(); got != "cx33" {
							return fmt.Errorf("the API holds server_type %q; want cx33", got)
						}
						return nil
					}),
				),
			},
		},
	})
}

// A failed change corrected in part is applied as corrected: the values
// the correction replaces are not queued again first, which would fail
// once more and keep the correction from being sent.
func TestAccClusterCorrectedChange(t *testing.T) {
	name := accDeploymentName("")
	config := func(serverType string, minNodes, maxNodes int) string {
		return accClusterConfig(name, fmt.Sprintf(`
  server_type         = %q
  autoscaling_enabled = true
  min_nodes           = %d
  max_nodes           = %d`, serverType, minNodes, maxNodes))
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckClustersDestroyed(t),
		Steps: []resource.TestStep{
			{Config: config("cx23", 1, 3)},
			{Config: config("fail-x", 2, 5), ExpectError: regexp.MustCompile(`could\s+not\s+be\s+(completed|applied)`)},
			{
				Config: config("cx23", 2, 4),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterAddress, "max_nodes", "4"),
					accClusterIs(t, "cx23", 2, 4, defaultComponentBundle, defaultMaintenanceWeekday,
						defaultMaintenanceHourUTC),
				),
			},
		},
	})
}

// An upgrade that fails leaves kubernetes_minor as it was. Applied together
// with a change of the settings, the settings go first.
func TestAccClusterFailedUpgrade(t *testing.T) {
	name := accDeploymentName("")
	config := func(serverType, minor string) string {
		return accClusterConfig(name, fmt.Sprintf(`
  server_type      = %q
  kubernetes_minor = %q`, serverType, minor))
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckClustersDestroyed(t),
		Steps: []resource.TestStep{
			{Config: config("fail-x", "1.36")},
			{
				Config:      config("fail-x", "1.37"),
				ExpectError: regexp.MustCompile(`(?s)The\s+upgrade\s+could\s+not\s+be\s+completed.*apply\s+again\s+to\s+retry`),
			},
			{Config: config("fail-x", "1.37"), PlanOnly: true, ExpectNonEmptyPlan: true},
			{
				Config: config("cx23", "1.37"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(clusterAddress, "kubernetes_minor", "1.37"),
					accClusterCheck(t, func(c *client.ClusterResponse) error {
						if minor, serverType := c.KubernetesMinor.GetOrEmpty(), c.ServerType.GetOrEmpty(); minor != "1.37" ||
							serverType != "cx23" {
							return fmt.Errorf("the API holds kubernetes_minor %q, server_type %q; want 1.37, cx23",
								minor, serverType)
						}
						return nil
					}),
				),
			},
		},
	})
}

// Skipping a minor version is refused when planning, before anything is
// applied.
func TestAccClusterSkippedMinor(t *testing.T) {
	name := accDeploymentName("")
	config := func(minor string) string {
		return accClusterConfig(name, fmt.Sprintf("  kubernetes_minor = %q", minor))
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckClustersDestroyed(t),
		Steps: []resource.TestStep{
			{Config: config("1.35")},
			{
				Config:      config("1.37"),
				PlanOnly:    true,
				ExpectError: regexp.MustCompile(`one\s+minor\s+version\s+at\s+a\s+time:\s+set\s+1\.36,\s+apply,\s+then\s+1\.37`),
			},
		},
	})
}

// A change Mengi Cloud does not finish within the update timeout fails the
// apply and stays in the next plan.
func TestAccClusterLostChange(t *testing.T) {
	name := accDeploymentName("-lost")
	config := func(minNodes, maxNodes int, timeouts string) string {
		return accClusterConfig(name, fmt.Sprintf(`
  autoscaling_enabled = true
  min_nodes           = %d
  max_nodes           = %d
%s`, minNodes, maxNodes, timeouts))
	}
	updateTimeout := `
  timeouts {
    update = "15s"
  }`
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckClustersDestroyed(t),
		Steps: []resource.TestStep{
			{Config: config(1, 3, "")},
			{
				Config: config(2, 4, updateTimeout),
				ExpectError: regexp.MustCompile(`(?s)Mengi\s+Cloud\s+has\s+not\s+finished\s+applying\s+the\s+change.*` +
					`within\s+15s.*apply\s+again\s+to\s+keep\s+waiting`),
			},
			{Config: config(2, 4, updateTimeout), PlanOnly: true, ExpectNonEmptyPlan: true},
		},
	})
}

// testAccCheckClustersDestroyed asks the API for every cluster the test's
// state held: each must be gone.
func testAccCheckClustersDestroyed(t *testing.T) func(*terraform.State) error {
	return func(s *terraform.State) error {
		for address, rs := range s.RootModule().Resources {
			if rs.Type != "mengi_cluster" {
				continue
			}
			_, gone, err := getCluster(context.Background(), accAPI(t), uuid.MustParse(rs.Primary.ID))
			if err == nil && !gone {
				err = fmt.Errorf("%s (%s) still exists", address, rs.Primary.ID)
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
}

// accClusterNamed is the cluster the API key's user sees by that name; nil
// for none.
func accClusterNamed(t *testing.T, name string) *client.ClusterResponse {
	t.Helper()
	out, err := accAPI(t).ListClustersApiV1ClustersGetWithResponse(context.Background(), nil)
	if err == nil && out.JSON200 == nil {
		err = apiError("list clusters", out.StatusCode(), out.Body)
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range out.JSON200.Clusters {
		if c.Name == name {
			return &c
		}
	}
	return nil
}

func accNoClusterNamed(t *testing.T, name string) {
	t.Helper()
	if c := accClusterNamed(t, name); c != nil {
		t.Errorf("cluster %s (%s) is left behind with status %s", name, c.Id, c.Status)
	}
}

func accGeneration(t *testing.T, name string) int {
	t.Helper()
	c := accClusterNamed(t, name)
	if c == nil {
		t.Fatalf("no cluster named %s", name)
	}
	return generation(c)
}

// accClusterCheck checks the cluster in the state as the API reports it.
func accClusterCheck(t *testing.T, check func(*client.ClusterResponse) error) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[clusterAddress]
		if !ok {
			return fmt.Errorf("%s is not in the state", clusterAddress)
		}
		c, gone, err := getCluster(context.Background(), accAPI(t), uuid.MustParse(rs.Primary.ID))
		if err == nil && gone {
			err = fmt.Errorf("%s (%s) is gone", clusterAddress, rs.Primary.ID)
		}
		if err != nil {
			return err
		}
		return check(c)
	}
}

// accClusterIs checks the settings the API holds, all applied.
func accClusterIs(t *testing.T, serverType string, minNodes, maxNodes int, bundle string, weekday, hour int) resource.TestCheckFunc {
	return accClusterCheck(t, func(c *client.ClusterResponse) error {
		got := fmt.Sprintf("server_type %s, nodes %d-%d, autoscaling %t, bundle %s, maintenance %d %d:00, settled %t",
			c.ServerType.GetOrEmpty(), c.MinNodes.GetOrEmpty(), c.MaxNodes.GetOrEmpty(),
			c.AutoscalingEnabled != nil && *c.AutoscalingEnabled, componentBundle(c),
			intOr(c.MaintenanceWeekday, -1), intOr(c.MaintenanceHourUtc, -1), clusterSettled(c))
		want := fmt.Sprintf("server_type %s, nodes %d-%d, autoscaling true, bundle %s, maintenance %d %d:00, settled true",
			serverType, minNodes, maxNodes, bundle, weekday, hour)
		if got != want {
			return fmt.Errorf("the API holds %s; want %s", got, want)
		}
		return nil
	})
}

func TestClusterConfigValidation(t *testing.T) {
	cluster := func(set map[string]any) map[string]any {
		config := map[string]any{"name": "prod-eu", "cloud_provider": "hetzner", "region": "nbg1"}
		maps.Copy(config, set)
		return config
	}
	multiRegion := func(set map[string]any) map[string]any {
		config := cluster(map[string]any{"tier": "production", "multi_region": true,
			"region_locations": []any{"nbg1", "fsn1"}})
		maps.Copy(config, set)
		return config
	}
	runValidationCases(t, func(config map[string]any) []*tfprotov6.Diagnostic {
		return validateResource(t, "mengi_cluster", config)
	}, []validationCase{
		{"fewest settings", cluster(nil), ""},
		{"every setting", multiRegion(map[string]any{
			"organization_id": testClusterID, "cloud_credential_id": testClusterID, "dns_credential_id": testClusterID,
			"server_type": "cx33", "autoscaling_enabled": true, "min_nodes": 2, "max_nodes": 2,
			"kubernetes_minor": "1.36", "component_bundle_version": "latest",
			"maintenance_weekday": 0, "maintenance_hour_utc": 23,
			"timeouts": map[string]any{"create": "90m", "update": "2h", "delete": "45m"},
		}), ""},
		{"upper-case name", cluster(map[string]any{"name": "Prod-EU"}), "name"},
		{"name with --", cluster(map[string]any{"name": "prod--eu"}), "name"},
		{"name ending in -", cluster(map[string]any{"name": "prod-"}), "name"},
		{"name of two letters", cluster(map[string]any{"name": "pe"}), "name"},
		{"upper-case region", cluster(map[string]any{"region": "NBG1"}), "region"},
		{"provider not offered", cluster(map[string]any{"cloud_provider": "proxmox"}), "cloud_provider"},
		{"shared tier", cluster(map[string]any{"tier": "shared"}), "tier"},
		{"patch version", cluster(map[string]any{"kubernetes_minor": "1.36.5"}), "kubernetes_minor"},
		{"component bundle tag", cluster(map[string]any{"component_bundle_version": "v1.1.74"}), "component_bundle_version"},
		{"weekday 7", cluster(map[string]any{"maintenance_weekday": 7}), "maintenance_weekday"},
		{"upper-case DNS credential", cluster(map[string]any{
			"dns_credential_id": strings.ToUpper(testClusterID)}), "dns_credential_id"},
		{"timeout not a duration", cluster(map[string]any{"timeouts": map[string]any{"create": "soon"}}), "timeouts"},
		{"nodes without autoscaling", cluster(map[string]any{"min_nodes": 2}), "min_nodes"},
		{"nodes with autoscaling off", cluster(map[string]any{"autoscaling_enabled": false, "max_nodes": 2}), "max_nodes"},
		{"autoscaling not known yet", cluster(map[string]any{"autoscaling_enabled": unknown{}, "min_nodes": 2}), ""},
		{"min above max", cluster(map[string]any{"autoscaling_enabled": true, "min_nodes": 3, "max_nodes": 2}), "min_nodes"},
		{"multi-region", multiRegion(nil), ""},
		{"multi-region on a dedicated cluster", multiRegion(map[string]any{"tier": nil}), "multi_region"},
		{"multi-region at AWS", multiRegion(map[string]any{"cloud_provider": "aws"}), "multi_region"},
		{"multi-region without locations", multiRegion(map[string]any{"region_locations": nil}), "region_locations"},
		{"region not the first location", multiRegion(map[string]any{"region": "fsn1"}), "region"},
		{"locations not known yet", multiRegion(map[string]any{"region_locations": unknown{}}), ""},
		{"locations without multi-region", multiRegion(map[string]any{"multi_region": nil}), "region_locations"},
		{"location twice", multiRegion(map[string]any{"region_locations": []any{"nbg1", "nbg1"}}), "region_locations"},
		{"location outside eu-central", multiRegion(map[string]any{"region_locations": []any{"nbg1", "ash"}}), "region_locations"},
		{"four locations", multiRegion(map[string]any{
			"region_locations": []any{"nbg1", "fsn1", "hel1", "fsn1"}}), "region_locations"},
	})
}

// A cluster upgrades one minor version at a time and never down: a plan
// that asks for anything else fails before any of it is applied.
func TestClusterKubernetesMinorPlan(t *testing.T) {
	for _, c := range []struct {
		running, target string
		wantErr         string // part of the error; "" for none
	}{
		{"v1.35.9+rke2r1", "1.36", ""},
		{"v1.35.9+rke2r1", "1.37", "set 1.36, apply, then 1.37."},
		{"v1.35.9+rke2r1", "1.38", "set 1.36, apply, then 1.37, apply, then 1.38."},
		{"v1.35.9+rke2r1", "1.34", "cannot be downgraded"},
		{"v1.35.9+rke2r1", "2.0", "set 1.36 first"},
		// Not every minor on the way: the list would be as long as the jump.
		{"v1.35.9+rke2r1", "1.10000000", "set 1.36, apply, then raise it by one minor version per apply up to " +
			"1.10000000."},
		{"1.36", "1.37", ""},
		// An upgrade the platform made leaves kubernetes_minor behind:
		// recording the minor the cluster runs is no upgrade.
		{"v1.37.1+rke2r1", "1.37", ""},
	} {
		t.Run(c.running+" to "+c.target, func(t *testing.T) {
			prior := map[string]any{
				"id": testClusterID, "name": "prod-eu", "organization_id": testClusterID, "cloud_provider": "hetzner",
				"region": "nbg1", "tier": "dedicated", "multi_region": false, "autoscaling_enabled": false,
				"component_bundle_version": "stable", "maintenance_weekday": 1, "maintenance_hour_utc": 3,
				"kubernetes_minor": "1.35", "kubernetes_version": c.running, "server_type": "cx23", "status": "running",
			}
			diags := planUpdate(t, prior, map[string]any{"kubernetes_minor": c.target})
			errs := errorsAt(diags, "kubernetes_minor")
			switch {
			case c.wantErr == "" && len(errorsAt(diags, "")) > 0:
				t.Errorf("want no error, got %q", errorsAt(diags, ""))
			case c.wantErr != "" && (len(errs) == 0 || !strings.Contains(errs[0], c.wantErr)):
				t.Errorf("want an error on kubernetes_minor saying %q, got %q", c.wantErr, errorsAt(diags, ""))
			}
		})
	}
}

// A plan that replaces the cluster creates a new one, which may run any
// minor version the API offers: the step check is for in-place upgrades.
func TestClusterKubernetesMinorOnReplace(t *testing.T) {
	prior := fakeClusterState(nil)
	other := "0d2c5e1a-7b3f-4c8e-9a1d-2e4f6a8b0c1d"
	for attribute, value := range map[string]any{
		"name": "prod-eu-2", "organization_id": other, "cloud_provider": "aws", "region": "fsn1",
		"tier": "production", "cloud_credential_id": other, "multi_region": true,
	} {
		t.Run(attribute, func(t *testing.T) {
			set := map[string]any{attribute: value, "kubernetes_minor": "1.35"}
			if errs := errorsAt(planUpdate(t, prior, set), ""); len(errs) > 0 {
				t.Errorf("want no error, got %q", errs)
			}
		})
	}
	if errs := errorsAt(planUpdate(t, prior, map[string]any{"kubernetes_minor": "1.35"}), "kubernetes_minor"); len(errs) == 0 {
		t.Error("an in-place downgrade passed the plan")
	}
}

// A create the API accepted (HTTP 200) with an answer that does not
// identify the cluster may have made one, which the provider can neither
// wait for nor delete: it says which cluster to look for.
func TestClusterCreateAcceptedWithoutItsID(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"no ID": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"name": "prod-eu"}`)
		},
		"answer cut off": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"id": "`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /api/v1/clusters", answer)
			mux.HandleFunc("/", http.NotFound)
			api := newRecordingAPI(t, mux)
			attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_cluster",
				map[string]any{"name": "prod-eu", "cloud_provider": "hetzner", "region": "nbg1"})
			errs := errorsAt(diags, "")
			if len(errs) == 0 || attrs != nil {
				t.Fatalf("create: state %v, errors %v; want an error and no state", attrs, errs)
			}
			if got := api.all(); !slices.Equal(got, []string{"POST /api/v1/clusters"}) {
				t.Errorf("requests %v; want only the create", got)
			}
			if !strings.Contains(errs[0], "may exist") || !strings.Contains(errs[0], `"prod-eu"`) {
				t.Errorf("error %q; want it to say the cluster may exist, and name it", errs[0])
			}
		})
	}
}

// The API takes the maintenance window and the DNS credential only once a
// cluster runs: a create sets them with a PATCH then, and only when they
// differ from the defaults.
func TestClusterCreateSetsWhatTheCreateCannot(t *testing.T) {
	dns := "0d2c5e1a-7b3f-4c8e-9a1d-2e4f6a8b0c1d"
	for name, c := range map[string]struct {
		config    map[string]any
		wantPatch map[string]any // nil: no PATCH
	}{
		"defaults": {config: map[string]any{}},
		"maintenance window and DNS credential": {
			config:    map[string]any{"maintenance_weekday": 5, "maintenance_hour_utc": 22, "dns_credential_id": dns},
			wantPatch: map[string]any{"maintenance_weekday": 5.0, "maintenance_hour_utc": 22.0, "dns_credential_id": dns},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeClusterAPI(t, fakeCluster(nil))
			config := map[string]any{"name": "prod-eu", "cloud_provider": "hetzner", "region": "nbg1"}
			maps.Copy(config, c.config)
			attrs, diags := createResource(t, f.URL+"/api/v1", "mengi_cluster", config)
			if errs := errorsAt(diags, ""); len(errs) > 0 {
				t.Fatalf("create: %v", errs)
			}
			var want []map[string]any
			if c.wantPatch != nil {
				want = []map[string]any{c.wantPatch}
			}
			if !slices.EqualFunc(f.patches, want, maps.Equal) {
				t.Errorf("PATCH bodies %v; want %v", f.patches, want)
			}
			if f.created["maintenance_weekday"] != nil || f.created["dns_credential_id"] != nil {
				t.Errorf("create body %v; want neither the maintenance window nor the DNS credential", f.created)
			}
			if got := attrs["endpoint"]; !got.Equal(tftypes.NewValue(tftypes.String, "https://api.prod-eu.example:6443")) {
				t.Errorf("endpoint = %v; want the kubeconfig's server", got)
			}
			if c.wantPatch != nil && !attrs["dns_credential_id"].Equal(tftypes.NewValue(tftypes.String, dns)) {
				t.Errorf("dns_credential_id = %v; want %s", attrs["dns_credential_id"], dns)
			}
		})
	}
}

// After a failed change the API holds the new settings, which a PATCH that
// sends them again leaves as they are: the update queues the failed step
// again through its own route, and waits for it.
func TestClusterUpdateRequeuesAFailedStep(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{
		"server_type": "cx33", "generation": 5, "observed_generation": 5,
		"update_error": "The node type change could not be completed.",
	}))
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(map[string]any{"server_type": "cx23"}),
		fakeClusterState(map[string]any{"server_type": "cx33"}))
	if errs := errorsAt(diags, ""); len(errs) > 0 {
		t.Fatalf("update: %v", errs)
	}
	retry := "POST /api/v1/clusters/" + testClusterID + "/server-type/retry"
	if !f.got(retry) || len(f.patches) > 0 {
		t.Errorf("requests %v; want the server type change queued again and no PATCH", f.all())
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx33")) {
		t.Errorf("server_type = %v; want cx33, applied now", attrs["server_type"])
	}
}

// A change that fails leaves the settings from before it in the state, so
// that the next plan shows it again.
func TestClusterUpdateKeepsTheAppliedSettingsWhenTheChangeFails(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(nil))
	f.failChanges = true
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil),
		fakeClusterState(map[string]any{"server_type": "cx53", "maintenance_hour_utc": 4}))
	errs := errorsAt(diags, "")
	if len(errs) != 1 || !strings.Contains(errs[0], "The change could not be applied to the cluster") ||
		!strings.Contains(errs[0], "next plan shows it again") {
		t.Fatalf("errors %q; want one with the API's reason, saying the change shows again", errs)
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx23")) {
		t.Errorf("server_type = %v; want cx23, the type the nodes still have", attrs["server_type"])
	}
	// Not applied by a job: the API applies it at once, failed change or not.
	if !attrs["maintenance_hour_utc"].Equal(tftypes.NewValue(tftypes.Number, 4)) {
		t.Errorf("maintenance_hour_utc = %v; want 4", attrs["maintenance_hour_utc"])
	}
}

// A failed change is queued again before anything else of the apply is
// sent: the API forgets the failure at the next change, so a retry that
// fails after another change was sent would be lost for good.
func TestClusterUpdateKeepsAFailedStepQueuedWhenItsRetryFails(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{
		"server_type": "cx33", "generation": 5, "observed_generation": 5,
		"update_error": "The node type change could not be completed.",
	}))
	f.failRetryRequests = true
	prior := fakeClusterState(nil)
	planned := fakeClusterState(map[string]any{"server_type": "cx33", "maintenance_hour_utc": 4})
	attrs, diags := updateResource(t, f.URL+"/api/v1", prior, planned)
	if errs := errorsAt(diags, ""); len(errs) != 1 {
		t.Fatalf("errors %q; want the failed retry's", errs)
	}
	if f.cluster["update_error"] == nil {
		t.Fatalf("requests %v left the API without the failure; the next apply would not queue it again", f.all())
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx23")) {
		t.Errorf("server_type = %v; want cx23, the type the nodes still have", attrs["server_type"])
	}

	f.failRetryRequests = false
	before := len(f.all())
	if _, diags := updateResource(t, f.URL+"/api/v1", prior, planned); len(errorsAt(diags, "")) > 0 {
		t.Fatalf("update after the failed retry: %v", errorsAt(diags, ""))
	}
	if next := f.all()[before:]; !slices.Contains(next, "POST /api/v1/clusters/"+testClusterID+"/server-type/retry") {
		t.Errorf("requests of the next apply %v; want the server type change queued again", next)
	}
}

// A failed change queued again is waited for before anything else is sent:
// the next change would clear its failure, and with it the only sign that
// the nodes still run the type from before.
func TestClusterUpdateWaitsForTheRetryBeforeTheNextChange(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{
		"server_type": "cx33", "generation": 5, "observed_generation": 5,
		"update_error": "The node type change could not be completed.",
	}))
	f.failRetryJobs = true
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil),
		fakeClusterState(map[string]any{"server_type": "cx33", "maintenance_hour_utc": 4}))
	if errs := errorsAt(diags, ""); len(errs) != 1 || !strings.Contains(errs[0], "could not be completed") {
		t.Fatalf("errors %q; want the failed retry's", errs)
	}
	if len(f.patches) > 0 {
		t.Errorf("requests %v; want no PATCH after the retry failed", f.all())
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx23")) {
		t.Errorf("server_type = %v; want cx23, the type the nodes still have", attrs["server_type"])
	}
}

// Several failed changes are queued again one at a time, each waited for
// before the next is sent: the next would clear the failure of the one
// before.
func TestClusterUpdateRetriesFailedStepsOneAtATime(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{
		"server_type": "cx33", "component_bundle_version": "latest", "generation": 5, "observed_generation": 5,
		"update_error": "The node type change could not be completed.",
	}))
	f.failRetryJobs = true
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil),
		fakeClusterState(map[string]any{"server_type": "cx33", "component_bundle_version": "latest"}))
	if errs := errorsAt(diags, ""); len(errs) != 1 || !strings.Contains(errs[0], "could not be completed") {
		t.Fatalf("errors %q (requests %v); want the failed retry's", errs, f.all())
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx23")) {
		t.Errorf("server_type = %v; want cx23, the type the nodes still have", attrs["server_type"])
	}
	if !attrs["component_bundle_version"].Equal(tftypes.NewValue(tftypes.String, "stable")) {
		t.Errorf("component_bundle_version = %v; want stable, the channel not yet queued again",
			attrs["component_bundle_version"])
	}
	if slices.Contains(f.all(), "PATCH /api/v1/clusters/"+testClusterID+"/component-bundle") {
		t.Errorf("requests %v; want no other step queued after the failed one", f.all())
	}
}

// A retry that succeeds clears the failure of the change it belonged to,
// so a settings change rejected after it must still keep the node type the
// nodes run rather than the one the failed change asked for.
func TestClusterUpdateKeepsTheAppliedSettingsWhenTheChangeAfterARetryIsRejected(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{
		"server_type": "cx33", "component_bundle_version": "latest", "generation": 5, "observed_generation": 5,
		"update_error": "The node type change could not be completed.",
	}))
	f.rejectPatches = true
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil),
		fakeClusterState(map[string]any{"server_type": "cx43", "component_bundle_version": "latest"}))
	if errs := errorsAt(diags, ""); len(errs) != 1 || !strings.Contains(errs[0], "409") {
		t.Fatalf("errors %q (requests %v); want the rejected PATCH's", errs, f.all())
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx23")) {
		t.Errorf("server_type = %v; want cx23, the type the nodes still have", attrs["server_type"])
	}
	if !attrs["component_bundle_version"].Equal(tftypes.NewValue(tftypes.String, "latest")) {
		t.Errorf("component_bundle_version = %v; want latest, queued again and applied",
			attrs["component_bundle_version"])
	}
}

// A change still being applied when an apply starts is waited for first:
// sending another change would clear its failure, should it fail.
func TestClusterUpdateWaitsForAPendingChangeBeforeTheNextOne(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{
		"server_type": "cx33", "generation": 6, "observed_generation": 5}))
	f.pendingFailsAt = 2 // the first poll after the apply's read
	_, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil),
		fakeClusterState(map[string]any{"server_type": "cx33", "maintenance_hour_utc": 4}))
	if errs := errorsAt(diags, ""); len(errs) > 0 {
		t.Fatalf("update: %v", errs)
	}
	retry := slices.Index(f.all(), "POST /api/v1/clusters/"+testClusterID+"/server-type/retry")
	patch := slices.Index(f.all(), "PATCH /api/v1/clusters/"+testClusterID)
	if retry < 0 || patch < retry {
		t.Errorf("requests %v; want the failed server type change queued again, then the PATCH", f.all())
	}
}

// The settings from before a failed change are the ones the cluster ran
// with, also when they changed after the state was last refreshed.
func TestClusterUpdateKeepsSettingsChangedElsewhereWhenTheChangeFails(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{"server_type": "cx33", "generation": 2, "observed_generation": 2}))
	f.failChanges = true
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil),
		fakeClusterState(map[string]any{"server_type": "cx53"}))
	if errs := errorsAt(diags, ""); len(errs) != 1 {
		t.Fatalf("errors %q; want the failed change's", errs)
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx33")) {
		t.Errorf("server_type = %v; want cx33, the type the nodes still have", attrs["server_type"])
	}
}

// A change Mengi Cloud does not finish within the update timeout fails the
// apply, naming that timeout, and leaves the settings from before it in the
// state.
func TestClusterUpdateTimesOut(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(nil))
	f.loseChanges = true
	attrs, diags := updateResource(t, f.URL+"/api/v1", fakeClusterState(nil), fakeClusterState(map[string]any{
		"server_type": "cx53", "timeouts": map[string]any{"update": "1ns"}}))
	errs := errorsAt(diags, "")
	if len(errs) != 1 || !strings.Contains(errs[0], "(generation 1, applied up to 0) within 1ns") ||
		!strings.Contains(errs[0], "apply again to keep waiting") {
		t.Fatalf("errors %q; want one saying the change is not done within 1ns", errs)
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx23")) {
		t.Errorf("server_type = %v; want cx23, the type the nodes still have", attrs["server_type"])
	}
}

// A refresh while a change is pending keeps the settings the cluster runs;
// once it is applied, the refresh reads them from the API.
func TestClusterReadKeepsTheAppliedSettingsWhileAChangeIsPending(t *testing.T) {
	for name, c := range map[string]struct {
		observed int
		want     string
	}{
		"pending": {observed: 5, want: "cx23"},
		"applied": {observed: 6, want: "cx33"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeClusterAPI(t, fakeCluster(map[string]any{
				"server_type": "cx33", "generation": 6, "observed_generation": c.observed}))
			attrs, diags := readResource(t, f.URL+"/api/v1", "mengi_cluster", fakeClusterState(nil))
			if errs := errorsAt(diags, ""); len(errs) > 0 {
				t.Fatalf("read: %v", errs)
			}
			if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, c.want)) {
				t.Errorf("server_type = %v; want %s", attrs["server_type"], c.want)
			}
		})
	}
}

// A refresh that reads the cluster but not its kubeconfig keeps the
// kubeconfig it had, with a warning, rather than failing the plan.
func TestClusterReadKeepsTheKubeconfigWhenItCannotBeRead(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{"server_type": "cx33"}))
	f.kubeconfigStatus = http.StatusServiceUnavailable
	attrs, diags := readResource(t, f.URL+"/api/v1", "mengi_cluster", fakeClusterState(nil))
	if errs := errorsAt(diags, ""); len(errs) > 0 {
		t.Fatalf("read: %v", errs)
	}
	if !slices.ContainsFunc(diags, func(d *tfprotov6.Diagnostic) bool {
		return d.Severity == tfprotov6.DiagnosticSeverityWarning && strings.Contains(d.Detail, "HTTP 503")
	}) {
		t.Errorf("diagnostics %v; want a warning about the kubeconfig", diags)
	}
	if !attrs["kubeconfig"].Equal(tftypes.NewValue(tftypes.String, fakeKubeconfig)) {
		t.Errorf("kubeconfig = %v; want the one from before", attrs["kubeconfig"])
	}
	if !attrs["server_type"].Equal(tftypes.NewValue(tftypes.String, "cx33")) {
		t.Errorf("server_type = %v; want cx33, read from the API", attrs["server_type"])
	}
}

// A shared cluster is not this resource's: importing one fails rather
// than plan a replacement that would delete it.
func TestClusterImportRefusesASharedCluster(t *testing.T) {
	f := newFakeClusterAPI(t, fakeCluster(map[string]any{"tier": "shared"}))
	_, diags := readResource(t, f.URL+"/api/v1", "mengi_cluster", map[string]any{"id": testClusterID})
	if errs := errorsAt(diags, ""); len(errs) != 1 || !strings.Contains(errs[0], "shared") {
		t.Fatalf("errors %q; want one saying the cluster is shared", errs)
	}
}

// fakeClusterAPI answers as the API does for the cluster testClusterID,
// whose every change a job applies at once: successfully, failing with
// failChanges, or never with loseChanges.
type fakeClusterAPI struct {
	*recordingAPI
	mu                sync.Mutex
	cluster           map[string]any   // as GET answers it, and the answer to a create
	created           map[string]any   // the create's body
	patches           []map[string]any // the bodies of the PATCHes of the cluster
	failChanges       bool
	loseChanges       bool
	failRetryRequests bool // the server type's retry answers 503
	failRetryJobs     bool // the server type's retry is accepted, then fails
	// pendingFailsAt, when set, is the GET of the cluster by which the
	// change pending when the fake starts has failed.
	pendingFailsAt int
	reads          int
	// kubeconfigStatus, when set, is the kubeconfig's answer instead of it.
	kubeconfigStatus int
	rejectPatches    bool // the settings PATCH answers 409
}

const fakeKubeconfig = `apiVersion: v1
kind: Config
clusters:
- name: other
  cluster:
    server: https://other.example:6443
- name: prod-eu
  cluster:
    server: https://api.prod-eu.example:6443
contexts:
- name: admin@prod-eu
  context:
    cluster: prod-eu
current-context: admin@prod-eu
`

// fakeCluster is a running cluster as the API answers it, with set's
// attributes on top.
func fakeCluster(set map[string]any) map[string]any {
	c := map[string]any{
		"id": testClusterID, "name": "prod-eu", "organization_id": testClusterID, "provider": "hetzner",
		"region": "nbg1", "tier": "dedicated", "status": "running", "kubernetes_version": "v1.37.1+rke2r1",
		"kubernetes_minor": "1.37", "server_type": "cx23", "autoscaling_enabled": false,
		"component_bundle_version": "stable", "maintenance_weekday": 1, "maintenance_hour_utc": 3,
		"generation": 0, "observed_generation": 0,
		"created_at": "2026-12-10T10:00:00Z", "updated_at": "2026-12-10T10:00:00Z",
	}
	maps.Copy(c, set)
	return c
}

// fakeClusterState is the state of fakeCluster(nil), with set's attributes
// on top.
func fakeClusterState(set map[string]any) map[string]any {
	s := map[string]any{
		"id": testClusterID, "name": "prod-eu", "organization_id": testClusterID, "cloud_provider": "hetzner",
		"region": "nbg1", "tier": "dedicated", "multi_region": false, "kubernetes_minor": "1.37",
		"maintenance_weekday": 1, "maintenance_hour_utc": 3, "autoscaling_enabled": false, "server_type": "cx23",
		"component_bundle_version": "stable", "status": "running", "kubernetes_version": "v1.37.1+rke2r1",
		"kubeconfig": fakeKubeconfig, "endpoint": "https://api.prod-eu.example:6443",
	}
	maps.Copy(s, set)
	return s
}

func newFakeClusterAPI(t *testing.T, cluster map[string]any) *fakeClusterAPI {
	f := &fakeClusterAPI{cluster: cluster}
	path := "/api/v1/clusters/" + testClusterID
	answer := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.cluster)
	}
	// change counts a change, applied by the time it is answered.
	change := func() {
		f.cluster["generation"] = f.cluster["generation"].(int) + 1
		if f.loseChanges {
			return
		}
		f.cluster["observed_generation"] = f.cluster["generation"]
		f.cluster["update_error"] = nil
		if f.failChanges {
			f.cluster["update_error"] = "The change could not be applied to the cluster."
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/clusters", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&f.created)
		answer(w)
	})
	mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reads++
		if f.reads == f.pendingFailsAt && f.cluster["observed_generation"] != f.cluster["generation"] {
			f.cluster["observed_generation"] = f.cluster["generation"]
			f.cluster["update_error"] = "The node type change could not be completed."
		}
		answer(w)
	})
	mux.HandleFunc("PATCH "+path, func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.patches = append(f.patches, body)
		if f.rejectPatches {
			http.Error(w, `{"detail": "conflict"}`, http.StatusConflict)
			return
		}
		maps.Copy(f.cluster, body)
		change()
		answer(w)
	})
	mux.HandleFunc("POST "+path+"/server-type/retry", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.failRetryRequests {
			http.Error(w, `{"detail": "unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		change()
		if f.failRetryJobs {
			f.cluster["update_error"] = "The node type change could not be completed."
		}
		answer(w)
	})
	mux.HandleFunc("PATCH "+path+"/component-bundle", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body struct{ Version string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.cluster["component_bundle_version"] = body.Version
		change()
		answer(w)
	})
	mux.HandleFunc("GET "+path+"/kubeconfig", func(w http.ResponseWriter, _ *http.Request) {
		if f.kubeconfigStatus != 0 {
			http.Error(w, `{"detail": "unavailable"}`, f.kubeconfigStatus)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"filename": "prod-eu-kubeconfig.yaml", "content": fakeKubeconfig})
	})
	mux.HandleFunc("/", http.NotFound)
	f.recordingAPI = newRecordingAPI(t, mux)
	return f
}

// updateResource applies an update of a mengi_cluster from the state prior
// to planned, as Terraform does once it has planned it, with the provider
// talking to the API at apiURL. It returns the new state's attributes and
// the apply's diagnostics.
func updateResource(t *testing.T, apiURL string, prior, planned map[string]any) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	t.Helper()
	server, schemas := configuredProvider(t, apiURL)
	typ := schemas.ResourceSchemas["mengi_cluster"].ValueType()
	// What the API reports comes after the apply.
	planned = maps.Clone(planned)
	for _, computed := range []string{"status", "kubernetes_version", "egress_ip", "kubeconfig", "endpoint"} {
		planned[computed] = unknown{}
	}
	plannedValue := dynamicValue(t, typ, configValue(t, "mengi_cluster", typ, planned))
	applied, err := server.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     "mengi_cluster",
		PriorState:   dynamicValue(t, typ, configValue(t, "mengi_cluster", typ, prior)),
		PlannedState: plannedValue,
		Config:       plannedValue,
	})
	if err != nil {
		t.Fatal(err)
	}
	return stateAttributes(t, typ, applied.NewState), applied.Diagnostics
}

// planUpdate plans a change of a mengi_cluster whose state is prior to the
// attributes set, and returns the plan's diagnostics.
func planUpdate(t *testing.T, prior, set map[string]any) []*tfprotov6.Diagnostic {
	t.Helper()
	server := protocolServer(t)
	typ := providerSchemas(t).ResourceSchemas["mengi_cluster"].ValueType()
	config := map[string]any{"name": prior["name"], "cloud_provider": prior["cloud_provider"], "region": prior["region"]}
	maps.Copy(config, set)
	proposed := maps.Clone(prior)
	maps.Copy(proposed, set)
	plan, err := server.PlanResourceChange(context.Background(), &tfprotov6.PlanResourceChangeRequest{
		TypeName:         "mengi_cluster",
		PriorState:       dynamicValue(t, typ, configValue(t, "mengi_cluster", typ, prior)),
		ProposedNewState: dynamicValue(t, typ, configValue(t, "mengi_cluster", typ, proposed)),
		Config:           dynamicValue(t, typ, configValue(t, "mengi_cluster", typ, config)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return plan.Diagnostics
}
