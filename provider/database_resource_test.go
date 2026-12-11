package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-testing/helper/acctest"
	"github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

const databaseAddress = "mengi_database.test"

// accDatabaseName is a name the stack's fake worker drives and that no
// other test uses.
func accDatabaseName(suffix string) string {
	return "tfacc-" + acctest.RandString(8) + suffix
}

func accDatabaseConfig(name, settings string) string {
	return fmt.Sprintf(`
resource "mengi_database" "test" {
  name       = %q
  cluster_id = %q
%s
}`, name, os.Getenv(envAccClusterID), settings)
}

// accDatabaseIs checks the database at address as the API reports it.
func accDatabaseIs(t *testing.T, check func(*client.DatabaseResponse) error) resource.TestCheckFunc {
	return func(s *terraform.State) error {
		rs, ok := s.RootModule().Resources[databaseAddress]
		if !ok {
			return fmt.Errorf("%s is not in the state", databaseAddress)
		}
		d, gone, err := getDatabase(context.Background(), accAPI(t), uuid.MustParse(rs.Primary.ID))
		if err == nil && gone {
			err = fmt.Errorf("%s (%s) is gone", databaseAddress, rs.Primary.ID)
		}
		if err != nil {
			return err
		}
		return check(d)
	}
}

// accDatabases lists every database the API key's user can see.
func accDatabases(t *testing.T) []client.DatabaseResponse {
	t.Helper()
	api := accAPI(t)
	var all []client.DatabaseResponse
	for {
		skip, limit := len(all), 100
		out, err := api.ListDatabasesApiV1DatabasesGetWithResponse(context.Background(),
			&client.ListDatabasesApiV1DatabasesGetParams{Skip: &skip, Limit: &limit})
		if err == nil && out.JSON200 == nil {
			err = apiError("list databases", out.StatusCode(), out.Body)
		}
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, out.JSON200.Databases...)
		if len(out.JSON200.Databases) == 0 || len(all) >= out.JSON200.Total {
			return all
		}
	}
}

// TestAccDatabase creates a database, imports it, changes it in place,
// refuses to shrink its storage and replaces it with another engine. The
// library checks after each apply that the next plan is empty.
func TestAccDatabase(t *testing.T) {
	name := accDatabaseName("")
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{
				Config: accDatabaseConfig(name, `
  engine          = "postgresql"
  engine_version  = "17"
  extensions      = ["pg_stat_statements"]
  backup_schedule = "0 3 * * *"`),
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(databaseAddress, "status", "running"),
					resource.TestCheckResourceAttr(databaseAddress, "organization_id", os.Getenv(envAccOrganizationID)),
					resource.TestCheckResourceAttr(databaseAddress, "tier", "single"),
					resource.TestCheckResourceAttr(databaseAddress, "replicas", "1"),
					resource.TestCheckResourceAttr(databaseAddress, "database_name", "app"),
					resource.TestCheckResourceAttr(databaseAddress, "storage_size_gb", "10"),
					resource.TestCheckResourceAttr(databaseAddress, "backup_enabled", "true"),
					resource.TestCheckResourceAttr(databaseAddress, "backup_retention_days", "14"),
					resource.TestCheckResourceAttr(databaseAddress, "connection_port", "5432"),
					resource.TestCheckResourceAttrSet(databaseAddress, "connection_host"),
					resource.TestCheckResourceAttrSet(databaseAddress, "connection_secret_name"),
					resource.TestCheckResourceAttrSet(databaseAddress, "credential_secrets.host"),
					resource.TestCheckResourceAttrSet(databaseAddress, "credential_secrets.port"),
					resource.TestCheckResourceAttrSet(databaseAddress, "credential_secrets.url"),
					resource.TestCheckResourceAttrSet(databaseAddress, "credential_secrets.password"),
					resource.TestCheckNoResourceAttr(databaseAddress, "external_host"),
					accDatabaseIs(t, func(d *client.DatabaseResponse) error {
						switch {
						case d.CredentialSecrets == nil || d.CredentialSecrets.Url == "":
							return fmt.Errorf("credential_secrets = %+v; want the names the API returned", d.CredentialSecrets)
						case d.EngineVersion != "17":
							return fmt.Errorf("engine_version = %q; want 17", d.EngineVersion)
						case !slices.Equal(d.Extensions.MustGet(), []string{"pg_stat_statements"}):
							return fmt.Errorf("extensions = %v; want [pg_stat_statements]", d.Extensions.MustGet())
						case d.BackupSchedule.MustGet() != "0 3 * * *":
							return fmt.Errorf("backup_schedule = %q; want 0 3 * * *", d.BackupSchedule.MustGet())
						}
						return nil
					}),
				),
			},
			{
				ResourceName:      databaseAddress,
				ImportState:       true,
				ImportStateVerify: true,
			},
			{
				// Every setting that changes in place, at once; removing
				// the extensions clears them.
				Config: accDatabaseConfig(name, `
  engine                = "postgresql"
  engine_version        = "17"
  storage_size_gb       = 20
  cpu_request           = 0.75
  memory_request_mb     = 1024
  max_connections       = 200
  backup_enabled        = false
  backup_schedule       = "0 3 * * *"
  backup_retention_days = 7
  external_access       = true
  timeouts              = { update = "5m" }`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(databaseAddress, plancheck.ResourceActionUpdate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(databaseAddress, "status", "running"),
					resource.TestCheckResourceAttr(databaseAddress, "external_host", "203.0.113.10"),
					resource.TestCheckNoResourceAttr(databaseAddress, "extensions.#"),
					accDatabaseIs(t, func(d *client.DatabaseResponse) error {
						got := fmt.Sprint(d.StorageSizeGb, d.CpuRequest.MustGet(), d.MemoryRequestMb.MustGet(),
							d.MaxConnections.MustGet(), d.BackupEnabled, d.BackupRetentionDays.MustGet(),
							*d.ExternalAccess, len(d.Extensions.GetOrEmpty()))
						if want := fmt.Sprint(20, 0.75, 1024, 200, false, 7, true, 0); got != want {
							return fmt.Errorf("storage, cpu, memory, connections, backups, retention, external "+
								"access, extensions = %s; want %s", got, want)
						}
						return nil
					}),
				),
			},
			{
				Config: accDatabaseConfig(name, `
  engine          = "postgresql"
  engine_version  = "17"
  storage_size_gb = 10
  external_access = true`),
				ExpectError: regexp.MustCompile(`Storage\s+can\s+only\s+be\s+increased`),
			},
			{
				Config: accDatabaseConfig(name, `
  engine          = "mysql"
  engine_version  = "8.4"
  database_name   = "shop"
  storage_size_gb = 20`),
				ConfigPlanChecks: resource.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(databaseAddress, plancheck.ResourceActionDestroyBeforeCreate),
				}},
				Check: resource.ComposeAggregateTestCheckFunc(
					resource.TestCheckResourceAttr(databaseAddress, "status", "running"),
					resource.TestCheckResourceAttr(databaseAddress, "engine", "mysql"),
					resource.TestCheckResourceAttr(databaseAddress, "connection_port", "3306"),
					resource.TestCheckResourceAttr(databaseAddress, "external_access", "false"),
				),
			},
		},
	})
}

// A deployment connects to the database through the secret name the API
// returns: no naming rule in the configuration.
func TestAccDeploymentConnectsToDatabaseViaSecretRef(t *testing.T) {
	name := accDatabaseName("")
	deployment := accDeploymentName("")
	cluster := os.Getenv(envAccClusterID)
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: fmt.Sprintf(`
resource "mengi_database" "test" {
  name       = %q
  cluster_id = %q
  engine     = "postgresql"
}

resource "mengi_deployment" "app" {
  name         = %q
  cluster_id   = %q
  docker_image = "nginx:1.27"

  environment_variables = [
    { name = "DATABASE_URL", secret_ref = mengi_database.test.credential_secrets.url },
  ]
}`, name, cluster, deployment, cluster),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestCheckResourceAttrSet(databaseAddress, "credential_secrets.url"),
				resource.TestCheckResourceAttrPair("mengi_deployment.app", "environment_variables.0.secret_ref",
					databaseAddress, "credential_secrets.url"),
				accDeploymentIs(t, "mengi_deployment.app", func(d *client.DeploymentResponse) error {
					envs := d.EnvironmentVariables.GetOrEmpty()
					if len(envs) != 1 || envs[0].Name != "DATABASE_URL" || envs[0].SecretRef.GetOrEmpty() == "" {
						return fmt.Errorf("environment_variables = %+v; want one DATABASE_URL from the database's url secret", envs)
					}
					return nil
				}),
			),
		}},
	})
}

// An engine version left out is the platform's default, and stays so: the
// plan after the apply is empty.
func TestAccDatabaseDefaultVersion(t *testing.T) {
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{{
			Config: accDatabaseConfig(accDatabaseName(""), `  engine = "postgresql"`),
			Check: resource.ComposeAggregateTestCheckFunc(
				resource.TestMatchResourceAttr(databaseAddress, "engine_version", regexp.MustCompile(`^[0-9]+$`)),
				resource.TestCheckResourceAttr(databaseAddress, "status", "running"),
			),
		}},
	})
}

// A database that fails to start fails the apply with the API's reason and
// leaves nothing behind.
func TestAccDatabaseFailedCreate(t *testing.T) {
	name := accDatabaseName("-fail")
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		Steps: []resource.TestStep{{
			Config: accDatabaseConfig(name, `
  engine         = "postgresql"
  engine_version = "17"`),
			// Terraform wraps the message, so any space may be a line break.
			ExpectError: regexp.MustCompile(`(?s)Database failed and was deleted.*` +
				`did\s+not\s+become\s+running:\s+status\s+"error":\s+fake\s+worker:\s+the\s+database.*` +
				`The\s+database\s+was\s+deleted,\s+so\s+nothing\s+is\s+left\s+behind`),
		}},
	})
	// Not a CheckDestroy: the library skips that when the state is empty,
	// which is what a failed create leaves.
	for _, d := range accDatabases(t) {
		if d.Name == name {
			t.Errorf("database %s (%s) is left behind with status %s", name, d.Id, d.Status)
		}
	}
}

// A change the platform never confirms leaves the database updating: the
// update's wait ends at its timeout with an error that says so, and the
// database can still be destroyed.
func TestAccDatabaseUpdateTimesOut(t *testing.T) {
	name := accDatabaseName("-stuck")
	config := func(storage int) string {
		return accDatabaseConfig(name, fmt.Sprintf(`
  engine          = "postgresql"
  engine_version  = "17"
  storage_size_gb = %d
  timeouts        = { update = "6s" }`, storage))
	}
	resource.ParallelTest(t, resource.TestCase{
		PreCheck:                 func() { testAccPreCheck(t) },
		ProtoV6ProviderFactories: testAccProtoV6ProviderFactories,
		CheckDestroy:             testAccCheckDestroyed(t),
		Steps: []resource.TestStep{
			{Config: config(10)},
			{
				Config: config(20),
				ExpectError: regexp.MustCompile(`(?s)Database did not run after the update.*` +
					`did\s+not\s+become\s+running\s+within\s+6s\s+\(status\s+"updating"\).*` +
					`keeps\s+the\s+new\s+settings.*contact\s+Mengi\s+Cloud\s+support`),
			},
		},
	})
}

func TestDatabaseConfigValidation(t *testing.T) {
	db := func(set map[string]any) map[string]any {
		config := map[string]any{"name": "shop", "cluster_id": testClusterID, "engine": "postgresql"}
		maps.Copy(config, set)
		return config
	}
	mysql := func(set map[string]any) map[string]any {
		config := db(set)
		config["engine"] = "mysql"
		return config
	}
	runValidationCases(t, func(config map[string]any) []*tfprotov6.Diagnostic {
		return validateResource(t, "mengi_database", config)
	}, []validationCase{
		{"defaults", db(nil), ""},
		{"every setting", db(map[string]any{
			"engine_version": "17", "tier": "ha", "database_name": "shop", "storage_size_gb": 50,
			"cpu_request": 1.5, "memory_request_mb": 2048, "max_connections": 300,
			"extensions": []any{"pg_stat_statements"}, "external_access": true, "backup_enabled": true,
			"backup_schedule": "30 1 * * 0", "backup_retention_days": 30, "restore_from_database_id": testClusterID,
			"timeouts": map[string]any{"create": "45m", "update": "1h", "delete": "10m"},
		}), ""},
		{"engine not known yet", db(map[string]any{"engine": unknown{}, "engine_version": "8.4"}), ""},
		{"unknown engine", db(map[string]any{"engine": "mariadb"}), "engine"},
		{"PostgreSQL minor version", db(map[string]any{"engine_version": "16.4"}), ""},
		{"empty version", db(map[string]any{"engine_version": ""}), "engine_version"},
		{"PostgreSQL version that is no version", db(map[string]any{"engine_version": "latest"}), "engine_version"},
		{"MySQL version", mysql(map[string]any{"engine_version": "8.0"}), ""},
		{"MySQL version the platform does not run", mysql(map[string]any{"engine_version": "9.2"}), "engine_version"},
		{"MySQL with too little storage", mysql(map[string]any{"storage_size_gb": 5}), "storage_size_gb"},
		{"PostgreSQL with little storage", db(map[string]any{"storage_size_gb": 5}), ""},
		{"MySQL database name with a dash", mysql(map[string]any{"database_name": "my-shop"}), "database_name"},
		{"PostgreSQL database name with a dash", db(map[string]any{"database_name": "my-shop"}), ""},
		{"MySQL copy", mysql(map[string]any{"restore_from_database_id": testClusterID}), "restore_from_database_id"},
		{"copy without backups", db(map[string]any{"restore_from_database_id": testClusterID,
			"backup_enabled": false}), "backup_enabled"},
		{"replicated tier", db(map[string]any{"tier": "replicated"}), "tier"},
		{"blank name", db(map[string]any{"name": " "}), "name"},
		{"upper-case cluster ID", db(map[string]any{"cluster_id": strings.ToUpper(testClusterID)}), "cluster_id"},
		{"no CPU", db(map[string]any{"cpu_request": 0.0}), "cpu_request"},
		{"five CPU decimals", db(map[string]any{"cpu_request": 0.12345}), "cpu_request"},
		{"no extensions", db(map[string]any{"extensions": []any{}}), "extensions"},
		{"extensions in one item", db(map[string]any{"extensions": []any{"pg_stat_statements,pg_cron"}}), "extensions"},
		{"cron schedule of six fields", db(map[string]any{"backup_schedule": "0 0 2 * * *"}), "backup_schedule"},
		{"no backup retention", db(map[string]any{"backup_retention_days": 0}), "backup_retention_days"},
		{"timeout that is no duration", db(map[string]any{"timeouts": map[string]any{"create": "soon"}}), "timeouts"},
	})
}

// fakeDatabase is a database as a fake API keeps it: a JSON object, which
// a PATCH changes and every GET returns.
type fakeDatabase struct {
	t       *testing.T
	fields  map[string]any
	patches []map[string]any
	refusal string // when set, a PATCH is refused with HTTP 422 and this detail
}

func newFakeDatabase(t *testing.T, status string) *fakeDatabase {
	return &fakeDatabase{t: t, fields: map[string]any{
		"id": testDatabaseID, "user_id": testClusterID, "organization_id": testClusterID,
		"cluster_id": testClusterID, "name": "shop", "engine": "postgresql", "engine_version": "17",
		"tier": "single", "status": status, "storage_size_gb": 10, "replicas": 1, "database_name": "app",
		"cpu_request": 0.5, "memory_request_mb": 512, "max_connections": 100, "external_access": true,
		"external_host": "203.0.113.10", "backup_enabled": true, "backup_schedule": "0 2 * * *",
		"backup_retention_days": 14, "connection_host": "db-rw.example", "connection_port": 5432,
		"connection_secret_name": "db-app", "created_at": "2026-12-10T00:00:00Z", "updated_at": "2026-12-10T00:00:00Z",
		"replication_group_id": nil,
		"credential_secrets": map[string]any{
			"host": "db_0b7e3f42_DB_SHOP_HOST", "port": "db_0b7e3f42_DB_SHOP_PORT",
			"database": "db_0b7e3f42_DB_SHOP_DATABASE", "user": "db_0b7e3f42_DB_SHOP_USER",
			"password": "db_0b7e3f42_DB_SHOP_PASSWORD", "url": "db_0b7e3f42_DB_SHOP_URL",
			"external_host": "db_0b7e3f42_DB_SHOP_EXTERNAL_HOST", "external_url": "db_0b7e3f42_DB_SHOP_EXTERNAL_URL",
		},
	}}
}

const testDatabaseID = "0b7e3f42-5c1d-4e8a-9f60-2d4c8a1b3e57"

// state is the resource's state for the database as it is now.
func (f *fakeDatabase) state() map[string]any {
	s := maps.Clone(f.fields)
	for _, apiOnly := range []string{"user_id", "created_at", "updated_at", "replication_group_id"} {
		delete(s, apiOnly)
	}
	return s
}

// api answers GET, PATCH and DELETE of the database. A PATCH answers
// updating, and the database runs by the next GET; a DELETE removes it.
func (f *fakeDatabase) api() *recordingAPI {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(f.fields); err != nil {
			f.t.Error(err)
		}
	}
	gone := false
	mux.HandleFunc("GET /api/v1/databases/"+testDatabaseID, func(w http.ResponseWriter, r *http.Request) {
		if gone {
			http.NotFound(w, r)
			return
		}
		answer(w)
	})
	mux.HandleFunc("DELETE /api/v1/databases/"+testDatabaseID, func(w http.ResponseWriter, _ *http.Request) {
		gone = true
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PATCH /api/v1/databases/"+testDatabaseID, func(w http.ResponseWriter, r *http.Request) {
		var patch map[string]any
		body, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(body, &patch); err != nil {
			f.t.Error(err)
		}
		f.patches = append(f.patches, patch)
		if f.refusal != "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnprocessableEntity)
			if err := json.NewEncoder(w).Encode(map[string]string{"detail": f.refusal}); err != nil {
				f.t.Error(err)
			}
			return
		}
		maps.Copy(f.fields, patch)
		f.fields["status"] = "updating"
		answer(w)
		f.fields["status"] = "running"
	})
	mux.HandleFunc("/", http.NotFound)
	return newRecordingAPI(f.t, mux)
}

// planAndApply plans and applies a change of a mengi_database whose state is
// prior to config, the way Terraform does: an attribute config leaves out
// keeps its prior value when it is computed and is null otherwise. It
// returns the planned and the applied state's attributes, and the apply's
// diagnostics.
func planAndApply(t *testing.T, apiURL string, prior, config map[string]any) (planned, applied map[string]tftypes.Value, diags []*tfprotov6.Diagnostic) {
	t.Helper()
	ctx := context.Background()
	const typeName = "mengi_database"
	server, schemas := configuredProvider(t, apiURL)
	s := schemas.ResourceSchemas[typeName]
	typ := s.ValueType()
	proposed := map[string]any{}
	for _, a := range s.Block.Attributes {
		if v, ok := config[a.Name]; ok {
			proposed[a.Name] = v
		} else if a.Computed {
			proposed[a.Name] = prior[a.Name]
		}
	}
	priorState := dynamicValue(t, typ, configValue(t, typeName, typ, prior))
	cfg := dynamicValue(t, typ, configValue(t, typeName, typ, config))
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: typeName, PriorState: priorState, Config: cfg,
		ProposedNewState: dynamicValue(t, typ, configValue(t, typeName, typ, proposed)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if errs := errorsAt(plan.Diagnostics, ""); len(errs) > 0 {
		t.Fatalf("plan: %v", errs)
	}
	apply, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: typeName, PriorState: priorState, PlannedState: plan.PlannedState, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	return stateAttributes(t, typ, plan.PlannedState), stateAttributes(t, typ, apply.NewState), apply.Diagnostics
}

// databaseConfig is the configuration that matches a fakeDatabase's state.
func databaseConfig(set map[string]any) map[string]any {
	config := map[string]any{"name": "shop", "cluster_id": testClusterID, "engine": "postgresql",
		"engine_version": "17", "external_access": true}
	maps.Copy(config, set)
	return config
}

// The API retries a change that failed when it is made again. An apply of
// an unchanged configuration makes it again for a database in error, with
// every setting as configured, and waits until the database runs.
func TestDatabaseInErrorIsChangedAgain(t *testing.T) {
	db := newFakeDatabase(t, "error")
	api := db.api()
	planned, applied, diags := planAndApply(t, api.URL+"/api/v1", db.state(), databaseConfig(nil))
	if errs := errorsAt(diags, ""); len(errs) > 0 {
		t.Fatalf("apply: %v", errs)
	}
	if planned["status"].IsKnown() {
		t.Errorf("planned status %v; want it unknown, which makes Terraform apply", planned["status"])
	}
	want := map[string]any{"storage_size_gb": 10.0, "cpu_request": 0.5, "memory_request_mb": 512.0,
		"max_connections": 100.0, "extensions": []any{}, "external_access": true, "backup_enabled": true,
		"backup_schedule": "0 2 * * *", "backup_retention_days": 14.0}
	if len(db.patches) != 1 || fmt.Sprint(db.patches[0]) != fmt.Sprint(want) {
		t.Errorf("PATCH bodies %v; want one, %v", db.patches, want)
	}
	if !applied["status"].Equal(tftypes.NewValue(tftypes.String, "running")) {
		t.Errorf("status after the apply %v; want running", applied["status"])
	}
}

// A change the database cannot take is refused with the API's reason, a
// message where the spec documents a list of problems.
func TestDatabaseChangeRefusedSaysWhy(t *testing.T) {
	db := newFakeDatabase(t, "running")
	db.refusal = "Storage can only be increased; the database has 10 GB"
	api := db.api()
	_, _, diags := planAndApply(t, api.URL+"/api/v1", db.state(),
		databaseConfig(map[string]any{"storage_size_gb": 5}))
	errs := errorsAt(diags, "")
	if len(errs) != 1 || !strings.Contains(errs[0], "HTTP 422: "+db.refusal) {
		t.Errorf("errors %q; want one with the API's reason", errs)
	}
}

// Deleting a member of a replication group deletes every member, which the
// configuration does not hold: a destroy deletes the database only when the
// API says it is in no group.
func TestDatabaseInReplicationGroupIsNotDeleted(t *testing.T) {
	for name, group := range map[string]func(fields map[string]any){
		"member":            func(fields map[string]any) { fields["replication_group_id"] = testClusterID },
		"membership unsaid": func(fields map[string]any) { delete(fields, "replication_group_id") },
	} {
		t.Run(name, func(t *testing.T) {
			db := newFakeDatabase(t, "running")
			group(db.fields)
			api := db.api()
			_, diags := destroyResource(t, api.URL+"/api/v1", "mengi_database", db.state())
			errs := errorsAt(diags, "")
			if len(errs) != 1 || !strings.Contains(errs[0], "replication group") {
				t.Errorf("errors %q; want one about the replication group", errs)
			}
			if slices.ContainsFunc(api.all(), func(r string) bool { return strings.HasPrefix(r, "DELETE ") }) {
				t.Errorf("requests %v; want no delete", api.all())
			}
		})
	}
}

// The credential secret names are whatever the API returned: the provider
// maps them onto the model, it does not reconstruct a naming rule. The names
// here deliberately follow no rule.
func TestDatabaseCredentialSecretNamesComeFromTheAPI(t *testing.T) {
	raw := `{
		"id": "` + testDatabaseID + `",
		"credential_secrets": {
			"host": "api-says-host", "port": "api-says-port", "database": "api-says-database",
			"user": "api-says-user", "password": "api-says-password", "url": "api-says-url",
			"external_host": "api-says-external-host", "external_url": "api-says-external-url"
		}
	}`
	var d client.DatabaseResponse
	if err := json.Unmarshal([]byte(raw), &d); err != nil {
		t.Fatal(err)
	}
	m := databaseFromAPI(&d)
	attrs := m.CredentialSecrets.Attributes()
	if len(attrs) != len(credentialSecretsAttrTypes) {
		t.Fatalf("credential_secrets has %d attributes; want %d", len(attrs), len(credentialSecretsAttrTypes))
	}
	for field, want := range map[string]string{
		"host": "api-says-host", "port": "api-says-port", "database": "api-says-database",
		"user": "api-says-user", "password": "api-says-password", "url": "api-says-url",
		"external_host": "api-says-external-host", "external_url": "api-says-external-url",
	} {
		got, ok := attrs[field].(types.String)
		if !ok || got.ValueString() != want {
			t.Errorf("credential_secrets.%s = %v; want %q", field, attrs[field], want)
		}
	}
}

// A response without credential_secrets (an older API) leaves the object
// null instead of failing.
func TestDatabaseWithoutCredentialSecretsStaysNull(t *testing.T) {
	var d client.DatabaseResponse
	if err := json.Unmarshal([]byte(`{"id": "`+testDatabaseID+`"}`), &d); err != nil {
		t.Fatal(err)
	}
	if m := databaseFromAPI(&d); !m.CredentialSecrets.IsNull() {
		t.Errorf("credential_secrets = %v; want null", m.CredentialSecrets)
	}
}

func TestDatabaseInNoReplicationGroupIsDeleted(t *testing.T) {
	db := newFakeDatabase(t, "running")
	api := db.api()
	if _, diags := destroyResource(t, api.URL+"/api/v1", "mengi_database", db.state()); len(errorsAt(diags, "")) > 0 {
		t.Fatalf("destroy: %v", errorsAt(diags, ""))
	}
	if !slices.Contains(api.all(), "DELETE /api/v1/databases/"+testDatabaseID) {
		t.Errorf("requests %v; want the delete", api.all())
	}
}

// A change of the timeouts alone changes nothing the API holds: the apply
// sends nothing and keeps the new timeouts.
func TestDatabaseTimeoutsAloneSendNothing(t *testing.T) {
	db := newFakeDatabase(t, "running")
	api := db.api()
	_, applied, diags := planAndApply(t, api.URL+"/api/v1", db.state(),
		databaseConfig(map[string]any{"timeouts": map[string]any{"update": "1h"}}))
	if errs := errorsAt(diags, ""); len(errs) > 0 {
		t.Fatalf("apply: %v", errs)
	}
	if slices.ContainsFunc(api.all(), func(r string) bool { return !strings.HasPrefix(r, "GET ") }) {
		t.Errorf("requests %v; want no change sent", api.all())
	}
	var timeouts map[string]tftypes.Value
	if err := applied["timeouts"].As(&timeouts); err != nil || !timeouts["update"].Equal(tftypes.NewValue(tftypes.String, "1h")) {
		t.Errorf("timeouts after the apply %v (%v); want update 1h", applied["timeouts"], err)
	}
}

// external_host follows external_access: turning that off plans no host,
// keeping it on plans the one the database has, so that what reads it
// does not change.
func TestDatabaseExternalHostFollowsExternalAccess(t *testing.T) {
	for access, want := range map[bool]tftypes.Value{
		false: tftypes.NewValue(tftypes.String, nil),
		true:  tftypes.NewValue(tftypes.String, "203.0.113.10"),
	} {
		t.Run(fmt.Sprint(access), func(t *testing.T) {
			db := newFakeDatabase(t, "running")
			api := db.api()
			planned, applied, diags := planAndApply(t, api.URL+"/api/v1", db.state(),
				databaseConfig(map[string]any{"external_access": access, "max_connections": 200}))
			if errs := errorsAt(diags, ""); len(errs) > 0 {
				t.Fatalf("apply: %v", errs)
			}
			if !planned["external_host"].Equal(want) || !applied["external_host"].Equal(want) {
				t.Errorf("external_host planned %v, applied %v; want %v", planned["external_host"],
					applied["external_host"], want)
			}
		})
	}
}

// A create the API accepted (HTTP 201) with an answer that does not identify
// the database may have made one, which the provider can neither wait for
// nor delete: it says which database to look for.
func TestDatabaseCreateAcceptedWithoutItsID(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/databases", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprint(w, `{"name": "shop"}`)
	})
	mux.HandleFunc("/", http.NotFound)
	api := newRecordingAPI(t, mux)
	attrs, diags := createResource(t, api.URL+"/api/v1", "mengi_database",
		map[string]any{"name": "shop", "cluster_id": testClusterID, "engine": "postgresql"})
	errs := errorsAt(diags, "")
	if len(errs) == 0 || attrs != nil {
		t.Fatalf("create: state %v, errors %v; want an error and no state", attrs, errs)
	}
	if got := api.all(); !slices.Equal(got, []string{"POST /api/v1/databases"}) {
		t.Errorf("requests %v; want only the create", got)
	}
	if !strings.Contains(errs[0], `"shop"`) || !strings.Contains(errs[0], testClusterID) {
		t.Errorf("error %q; want it to name the database and its cluster", errs[0])
	}
}
