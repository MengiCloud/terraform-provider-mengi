package provider

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// Acceptance tests (TF_ACC=1, `make testacc`) run against the local stack
// scripts/acc-stack.sh brings up. Its fake worker drives every deployment
// and database named tfacc-*: running after about 2 s, error when the name
// contains -fail, and gone some seconds after a delete. A database whose
// name contains -stuck stays updating after a change.

var testAccProtoV6ProviderFactories = map[string]func() (tfprotov6.ProviderServer, error){
	"mengi": providerserver.NewProtocol6WithError(New("test")()),
}

// The stack's fixtures, from .acc/env.
const (
	envAccOrganizationID   = "MENGI_ACC_ORGANIZATION_ID"
	envAccOrganizationSlug = "MENGI_ACC_ORGANIZATION_SLUG"
	envAccClusterID        = "MENGI_ACC_CLUSTER_ID"
	envAccClusterName      = "MENGI_ACC_CLUSTER_NAME"
	envAccDatabaseID       = "MENGI_ACC_DATABASE_ID"
)

func testAccPreCheck(t *testing.T) {
	t.Helper()
	var missing []string
	for _, name := range []string{envAPIURL, envAPIKey, envAccOrganizationID, envAccOrganizationSlug,
		envAccClusterID, envAccClusterName, envAccDatabaseID} {
		if os.Getenv(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("acceptance tests need %s. Run them with `make testacc`, which reads .acc/env "+
			"(scripts/acc-stack.sh up writes it).", strings.Join(missing, ", "))
	}
}

// accAPI is a client of the stack, for checks that ask the API directly.
func accAPI(t *testing.T) *client.ClientWithResponses {
	t.Helper()
	api, err := newClient(os.Getenv(envAPIURL), os.Getenv(envAPIKey), "terraform-provider-mengi/acceptance-test")
	if err != nil {
		t.Fatal(err)
	}
	return api
}

// accDeploymentName and accSecretName are names the stack's fake worker
// drives and that no other test uses.
func accDeploymentName(suffix string) string {
	return "tfacc-" + acctest.RandString(8) + suffix
}

func accSecretName() string {
	return "TFACC_" + strings.ToUpper(acctest.RandString(8))
}

// testAccCheckDestroyed asks the API for every secret, deployment and
// database the test's state managed: each must be gone.
func testAccCheckDestroyed(t *testing.T) func(*terraform.State) error {
	return func(s *terraform.State) error {
		api := accAPI(t)
		for address, rs := range s.RootModule().Resources {
			if strings.HasPrefix(address, "data.") {
				continue // read, not managed: what it reads stays
			}
			var status int
			switch rs.Type {
			case "mengi_secret":
				org, name, err := parseSecretID(rs.Primary.ID)
				if err != nil {
					return err
				}
				out, err := api.GetSecretApiV1SecretsSecretNameGetWithResponse(context.Background(), name,
					&client.GetSecretApiV1SecretsSecretNameGetParams{OrganizationId: &org})
				if err != nil {
					return err
				}
				status = out.StatusCode()
			case "mengi_deployment":
				out, err := api.GetDeploymentApiV1DeploymentsDeploymentIdGetWithResponse(context.Background(),
					uuid.MustParse(rs.Primary.ID))
				if err != nil {
					return err
				}
				status = out.StatusCode()
			case "mengi_database":
				out, err := api.GetDatabaseApiV1DatabasesDatabaseIdGetWithResponse(context.Background(),
					uuid.MustParse(rs.Primary.ID))
				if err != nil {
					return err
				}
				status = out.StatusCode()
			default:
				continue
			}
			if status != http.StatusNotFound {
				return fmt.Errorf("%s (%s) still exists: GET answered %d", address, rs.Primary.ID, status)
			}
		}
		return nil
	}
}

// accDeployments lists every deployment the API key's user can see.
func accDeployments(t *testing.T) []client.DeploymentResponse {
	t.Helper()
	api := accAPI(t)
	var all []client.DeploymentResponse
	for {
		skip, limit := len(all), 100
		out, err := api.ListDeploymentsApiV1DeploymentsGetWithResponse(context.Background(),
			&client.ListDeploymentsApiV1DeploymentsGetParams{Skip: &skip, Limit: &limit})
		if err == nil && out.JSON200 == nil {
			err = apiError("list deployments", out.StatusCode(), out.Body)
		}
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, out.JSON200.Deployments...)
		if len(out.JSON200.Deployments) == 0 || len(all) >= out.JSON200.Total {
			return all
		}
	}
}

// accDeploymentIs checks the deployment at address as the API reports it.
func accDeploymentIs(t *testing.T, address string, check func(*client.DeploymentResponse) error) func(*terraform.State) error {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[address]
		if !ok {
			return fmt.Errorf("%s is not in the state", address)
		}
		d, gone, err := getDeployment(context.Background(), accAPI(t), uuid.MustParse(rs.Primary.ID))
		if err == nil && gone {
			err = fmt.Errorf("%s (%s) is gone", address, rs.Primary.ID)
		}
		if err != nil {
			return err
		}
		return check(d)
	}
}
