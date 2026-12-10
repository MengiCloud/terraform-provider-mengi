package provider

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/knownvalue"
	"github.com/hashicorp/terraform-plugin-testing/statecheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/hashicorp/terraform-plugin-testing/tfjsonpath"
	"github.com/hashicorp/terraform-plugin-testing/tfversion"
	"github.com/oapi-codegen/nullable"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

const secretAddress = "mengi_secret.test"

func TestAccSecret(t *testing.T) {
	name := accSecretName()
	org := os.Getenv(envAccOrganizationID)
	config := func(value string) string {
		return fmt.Sprintf(`
resource "mengi_secret" "test" {
  name            = %q
  organization_id = %q
  value           = %q
}`, name, org, value)
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: config("first"),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(secretAddress, "id", org+"/"+name),
					resource.TestCheckResourceAttr(secretAddress, "key", name),
					resource.TestCheckResourceAttr(secretAddress, "organization_id", org),
					accSecretValueIs(t, "first"),
				),
			},
			{
				ResourceName:      secretAddress,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// Changed outside Terraform: the next plan sets it back.
				PreConfig:          func() { accPutSecret(t, org, name, "changed outside Terraform") },
				Config:             config("first"),
				PlanOnly:           true,
				ExpectNonEmptyPlan: true,
			},
			{
				Config: config("second"),
				Check:  accSecretValueIs(t, "second"),
			},
		},
	})
}

// TestAccSecretWriteOnly also leaves organization_id out, so the secret
// lands in the personal organization of the API key's user.
func TestAccSecretWriteOnly(t *testing.T) {
	name := accSecretName()
	var org string // read from the state: the API picks it
	config := func(value string, version int) string {
		return fmt.Sprintf(`
resource "mengi_secret" "test" {
  name             = %q
  value_wo         = %q
  value_wo_version = %d
}`, name, value, version)
	}
	notStored := []statecheck.StateCheck{
		statecheck.ExpectKnownValue(secretAddress, tfjsonpath.New("value_wo"), knownvalue.Null()),
		statecheck.ExpectKnownValue(secretAddress, tfjsonpath.New("value"), knownvalue.Null()),
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		TerraformVersionChecks:   []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)},
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: config("write-only one", 1),
				Check: resource.ComposeAggregateTestCheckFunc(
					func(s *terraform.State) error {
						org = s.RootModule().Resources[secretAddress].Primary.Attributes["organization_id"]
						if !uuidPattern.MatchString(org) {
							return fmt.Errorf("organization_id = %q; want the personal organization's ID", org)
						}
						return nil
					},
					accSecretValueIs(t, "write-only one"),
					accNotInState("write-only one"),
				),
				ConfigStateChecks: notStored,
			},
			{
				// Terraform cannot see a new write-only value: same version,
				// nothing to do.
				Config:   config("write-only two", 1),
				PlanOnly: true,
			},
			{
				PreConfig: func() {
					if got := accSecretValue(t, org, name); got != "write-only one" {
						t.Fatalf("a plan with the same version sent the new value: API holds %q", got)
					}
				},
				Config: config("write-only two", 2),
				Check: resource.ComposeAggregateTestCheckFunc(
					accSecretValueIs(t, "write-only two"),
					accNotInState("write-only two"),
				),
				ConfigStateChecks: notStored,
			},
		},
	})
}

func accSecretValue(t *testing.T, org, name string) string {
	t.Helper()
	orgID := uuid.MustParse(org)
	out, err := accAPI(t).GetSecretValueApiV1SecretsSecretNameValueGetWithResponse(context.Background(), name,
		&client.GetSecretValueApiV1SecretsSecretNameValueGetParams{OrganizationId: &orgID})
	if err == nil && out.JSON200 == nil {
		err = apiError("read secret value", out.StatusCode(), out.Body)
	}
	if err != nil {
		t.Fatal(err)
	}
	return out.JSON200.Value
}

// accSecretValueIs checks the value the API holds for the secret in the state.
func accSecretValueIs(t *testing.T, want string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		org, name, err := parseSecretID(s.RootModule().Resources[secretAddress].Primary.ID)
		if err != nil {
			return err
		}
		if got := accSecretValue(t, org.String(), name); got != want {
			return fmt.Errorf("the API holds %q; want %q", got, want)
		}
		return nil
	}
}

func accPutSecret(t *testing.T, org, name, value string) {
	t.Helper()
	orgID := uuid.MustParse(org)
	out, err := accAPI(t).UpdateSecretApiV1SecretsSecretNamePutWithResponse(context.Background(), name,
		&client.UpdateSecretApiV1SecretsSecretNamePutParams{OrganizationId: &orgID},
		client.SecretUpdate{Value: nullable.NewNullableWithValue(value)})
	if err == nil && out.JSON200 == nil {
		err = apiError("update secret", out.StatusCode(), out.Body)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// accNotInState fails when any attribute in the state holds secret.
func accNotInState(secret string) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		for address, rs := range s.RootModule().Resources {
			for attr, v := range rs.Primary.Attributes {
				if strings.Contains(v, secret) {
					return fmt.Errorf("%s.%s holds the write-only value", address, attr)
				}
			}
		}
		return nil
	}
}
