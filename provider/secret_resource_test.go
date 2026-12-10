package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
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
				// An import does not read the value: the configuration may
				// set it with value_wo.
				ResourceName:            secretAddress,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"value"},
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
				// The import leaves the value out of the state too.
				ResourceName:            secretAddress,
				ImportState:             true,
				ImportStateVerify:       true,
				ImportStateVerifyIgnore: []string{"value_wo_version"},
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

const (
	testPersonalOrgID = "11111111-1111-4111-8111-111111111111"
	testTeamOrgID     = "22222222-2222-4222-8222-222222222222"
)

// secretsAPIValue is the value of every secret secretsAPI holds.
const secretsAPIValue = "value held by the fake API"

// newSecretsAPI returns an API whose secret create answers without
// organization_id, which the spec allows.
func newSecretsAPI(t *testing.T, organizations http.HandlerFunc) *recordingAPI {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/secrets", func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"name": %q, "key": %q}`, body.Name, body.Name)
	})
	mux.HandleFunc("GET /api/v1/organizations", organizations)
	mux.HandleFunc("GET /api/v1/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name": %q, "key": %q, "organization_id": %q}`,
			r.PathValue("name"), r.PathValue("name"), r.URL.Query().Get("organization_id"))
	})
	mux.HandleFunc("GET /api/v1/secrets/{name}/value", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"name": %q, "key": %q, "value": %q}`, r.PathValue("name"), r.PathValue("name"), secretsAPIValue)
	})
	mux.HandleFunc("DELETE /api/v1/secrets/{name}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"message": "deleted"}`)
	})
	return newRecordingAPI(t, mux)
}

func listOrganizations(w http.ResponseWriter, _ *http.Request) {
	org := func(id, slug string, personal bool) string {
		return fmt.Sprintf(`{"id": %q, "slug": %q, "name": %q, "is_personal": %t, "is_system": false,
			"avatar_url": null, "created_at": "2026-12-01T00:00:00Z", "updated_at": "2026-12-01T00:00:00Z"}`,
			id, slug, slug, personal)
	}
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"organizations": [%s, %s], "total": 2}`,
		org(testTeamOrgID, "team", false), org(testPersonalOrgID, "personal", true))
}

func stringAttr(t *testing.T, attrs map[string]tftypes.Value, name string) string {
	t.Helper()
	var s string
	if v, ok := attrs[name]; !ok || !v.IsKnown() || v.IsNull() {
		t.Fatalf("%s = %v; want a known string", name, attrs[name])
	} else if err := v.As(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// organization_id left out lands the secret in the personal organization;
// the state says so even when the create's answer does not.
func TestSecretWithoutOrganizationIsThePersonalOrganizations(t *testing.T) {
	api := newSecretsAPI(t, listOrganizations)
	attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_secret",
		map[string]any{"name": "DB_PASSWORD", "value": "s3cret"})
	if errs := errorsAt(diags, ""); len(errs) > 0 {
		t.Fatalf("create: %v", errs)
	}
	if got := stringAttr(t, attrs, "organization_id"); got != testPersonalOrgID {
		t.Errorf("organization_id = %q; want the personal organization %s", got, testPersonalOrgID)
	}
	if got := stringAttr(t, attrs, "id"); got != testPersonalOrgID+"/DB_PASSWORD" {
		t.Errorf("id = %q; want %s/DB_PASSWORD", got, testPersonalOrgID)
	}
}

// A secret whose organization cannot be found out is not left behind
// untracked: the create deletes it again and fails.
func TestSecretWhoseOrganizationIsUnknownIsDeleted(t *testing.T) {
	api := newSecretsAPI(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"detail": "unavailable"}`, http.StatusServiceUnavailable)
	})
	attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_secret",
		map[string]any{"name": "DB_PASSWORD", "value": "s3cret"})
	if len(errorsAt(diags, "")) == 0 {
		t.Fatalf("create succeeded with state %v; want an error", attrs)
	}
	if attrs != nil {
		t.Errorf("state %v saved; want none", attrs)
	}
	// Without organization_id, as it was created: the API resolves both to
	// the same organization.
	if !api.got("DELETE /api/v1/secrets/DB_PASSWORD") {
		t.Errorf("requests %v; want the secret deleted again", api.all())
	}
}

// An imported secret's value stays out of the state: the import cannot tell
// whether the configuration sets it with value_wo, which the state must
// never hold. A configuration with value sends it again on the next apply.
func TestImportedSecretValueIsNotInTheState(t *testing.T) {
	api := newSecretsAPI(t, listOrganizations)
	attrs := importResource(t, api.URL+"/api/v1", "mengi_secret", testTeamOrgID+"/DB_PASSWORD")
	for name, v := range attrs {
		if strings.Contains(v.String(), secretsAPIValue) {
			t.Errorf("%s = %s holds the secret's value", name, v)
		}
	}
	if got := stringAttr(t, attrs, "key"); got != "DB_PASSWORD" {
		t.Errorf("key = %q; want DB_PASSWORD", got)
	}
	if got := stringAttr(t, attrs, "organization_id"); got != testTeamOrgID {
		t.Errorf("organization_id = %q; want %s", got, testTeamOrgID)
	}
}

// answering returns an API URL whose every answer has status and
// contentType, with body.
func answering(t *testing.T, status int, contentType, body string) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		w.WriteHeader(status)
		fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/api/v1"
}

// gatewayPage is how a gateway in front of the API may answer, such as its
// login page: HTTP 200, but not the API's answer.
const gatewayPage = "<html><body>Sign in</body></html>"

func secretState(value any) map[string]any {
	return map[string]any{"id": testTeamOrgID + "/DB_PASSWORD", "name": "DB_PASSWORD",
		"organization_id": testTeamOrgID, "value": value, "key": "DB_PASSWORD"}
}

// A refresh that does not get the secret fails rather than keep the state as
// it was, which would hide a change made outside Terraform; one the API
// answers with 404 removes it.
func TestSecretReadNeedsTheSecret(t *testing.T) {
	for name, value := range map[string]any{"value": "s3cret", "value_wo": nil} {
		t.Run(name, func(t *testing.T) {
			_, diags := readResource(t, answering(t, http.StatusOK, "text/html", gatewayPage), "mengi_secret",
				secretState(value))
			if len(errorsAt(diags, "")) == 0 {
				t.Error("read of a gateway's page succeeded; want an error")
			}
			attrs, diags := readResource(t, answering(t, http.StatusNotFound, "application/json", `{"detail": "Not Found"}`),
				"mengi_secret", secretState(value))
			if errs := errorsAt(diags, ""); len(errs) > 0 || attrs != nil {
				t.Errorf("read of a 404: state %v, errors %v; want the resource removed", attrs, errs)
			}
		})
	}
}

// A create answered with another status than the API's 201, such as a
// gateway's page, did not reach the API as far as the provider can tell: it
// fails without deleting a secret of that name, which may be another's.
func TestSecretCreateNotAcceptedDeletesNothing(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/secrets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, gatewayPage)
	})
	mux.HandleFunc("DELETE /api/v1/secrets/{name}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"status": "deleted", "message": "deleted"}`)
	})
	api := newRecordingAPI(t, mux)
	attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_secret",
		map[string]any{"name": "DB_PASSWORD", "organization_id": testTeamOrgID, "value": "s3cret"})
	if errs := errorsAt(diags, ""); len(errs) == 0 || attrs != nil {
		t.Errorf("create: state %v, errors %v; want an error and no state", attrs, errs)
	}
	if got := api.all(); !slices.Equal(got, []string{"POST /api/v1/secrets"}) {
		t.Errorf("requests %v; want only the create", got)
	}
}

// A refresh whose 200 the provider cannot read fails without the answer in
// the error: it may hold the secret's value all the same.
func TestSecretReadErrorLeavesTheValueOut(t *testing.T) {
	const value = "value served as text"
	_, diags := readResource(t, answering(t, http.StatusOK, "text/plain",
		`{"name": "DB_PASSWORD", "key": "DB_PASSWORD", "value": "`+value+`"}`), "mengi_secret", secretState("s3cret"))
	errs := errorsAt(diags, "")
	if len(errs) == 0 {
		t.Fatal("read of an answer that is not JSON succeeded; want an error")
	}
	for _, e := range errs {
		if strings.Contains(e, value) {
			t.Errorf("error %q holds the secret's value", e)
		}
	}
}

// A destroy the API does not confirm fails and keeps the secret in the
// state: it may still exist.
func TestSecretDeleteNeedsTheAPIsConfirmation(t *testing.T) {
	attrs, diags := destroyResource(t, answering(t, http.StatusOK, "text/html", gatewayPage), "mengi_secret",
		secretState("s3cret"))
	if len(errorsAt(diags, "")) == 0 || attrs == nil {
		t.Errorf("destroy answered by a gateway's page: state %v, errors %v; want an error and the secret kept",
			attrs, errorsAt(diags, ""))
	}
	attrs, diags = destroyResource(t, newSecretsAPI(t, listOrganizations).URL+"/api/v1", "mengi_secret",
		secretState("s3cret"))
	if errs := errorsAt(diags, ""); len(errs) > 0 || attrs != nil {
		t.Errorf("destroy the API confirms: state %v, errors %v; want the secret gone", attrs, errs)
	}
}

// A create the API accepted (HTTP 201) with an answer that does not identify
// the secret made one all the same: the provider deletes it again, in the
// organization it asked for, and fails, so that none is left untracked.
func TestSecretCreateAcceptedWithoutItsIdentityIsDeleted(t *testing.T) {
	for name, answer := range map[string]http.HandlerFunc{
		"empty answer": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{}`)
		},
		"answer cut off": cutOff,
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("POST /api/v1/secrets", answer)
			mux.HandleFunc("DELETE /api/v1/secrets/{name}", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"status": "deleted", "message": "deleted"}`)
			})
			api := newRecordingAPI(t, mux)
			attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_secret",
				map[string]any{"name": "DB_PASSWORD", "organization_id": testTeamOrgID, "value": "s3cret"})
			if errs := errorsAt(diags, ""); len(errs) == 0 || attrs != nil {
				t.Errorf("create: state %v, errors %v; want an error and no state", attrs, errs)
			}
			if !api.got("DELETE /api/v1/secrets/DB_PASSWORD?organization_id=" + testTeamOrgID) {
				t.Errorf("requests %v; want the secret deleted again from %s", api.all(), testTeamOrgID)
			}
		})
	}
}
