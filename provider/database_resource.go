package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/float64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// What the waits after a create, an update and a delete are after. A
// database waits in pending while its cluster gets ready, then provisions;
// a change to a running one shows updating until it is applied.
var (
	databaseRunning = target{
		name: "running",
		statuses: map[string]phase{
			string(client.DatabaseStatusRunning):  phaseDone,
			string(client.DatabaseStatusError):    phaseFailed,
			string(client.DatabaseStatusDeleting): phaseFailed,
		},
		gone: phaseFailed,
	}
	databaseDeleted = target{name: "deleted", gone: phaseDone}
)

func newDatabaseResource() resource.Resource { return &databaseResource{} }

type databaseResource struct{ api *client.ClientWithResponses }

var (
	_ resource.ResourceWithConfigure      = &databaseResource{}
	_ resource.ResourceWithImportState    = &databaseResource{}
	_ resource.ResourceWithValidateConfig = &databaseResource{}
	_ resource.ResourceWithModifyPlan     = &databaseResource{}
)

func (r *databaseResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_database"
}

func (r *databaseResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (r *databaseResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = databaseResourceSchema(ctx)
}

var (
	cronSchedule    = regexp.MustCompile(`^\S+( \S+){4}$`)
	extensionName   = regexp.MustCompile(`^[^,\s]+$`)
	postgresVersion = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	// mysqlDatabaseName is the part of the API's rule for a MySQL database
	// name that needs no list of reserved words.
	mysqlDatabaseName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
)

// mysqlVersions are the MySQL versions the platform runs.
var mysqlVersions = []string{"8.0", "8.4"}

const (
	maxDatabaseNameLength = 255
	minMySQLStorageGB     = 10
)

// resourceOnlyDatabaseAttributes are the resource's attributes the data
// source does not have.
var resourceOnlyDatabaseAttributes = []string{"restore_from_database_id", "timeouts"}

func databaseResourceSchema(ctx context.Context) schema.Schema {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	keepString := []planmodifier.String{stringplanmodifier.UseStateForUnknown()}
	keepInt := []planmodifier.Int64{int64planmodifier.UseStateForUnknown()}
	return schema.Schema{
		Description: "A managed PostgreSQL or MySQL database on a Mengi Cloud cluster. Create and update wait " +
			"until the database runs. A create that fails deletes what it created and reports the reason. " +
			"Changing `name`, `cluster_id`, `engine`, `engine_version`, `tier`, `database_name` or " +
			"`restore_from_database_id` replaces the database, which deletes its data: " +
			"`lifecycle { prevent_destroy = true }` guards against that. A database whose last change failed " +
			"(status `error`) gets the change again on the next apply, which retries it. Destroying a member of " +
			"a replication group fails and deletes nothing: the API refuses it (409), because a group goes only " +
			"as a whole. The password is not " +
			"part of it: it is in the Kubernetes secret `connection_secret_name` in the cluster, and among the " +
			"organization's secrets named in `credential_secrets` for deployments to reference.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "ID of the database, which is also the import ID.",
				PlanModifiers: keepString,
			},
			"name": schema.StringAttribute{
				Required:    true,
				Description: "Name of the database instance, unique within its organization.",
				Validators: []validator.String{
					stringvalidator.LengthAtMost(maxDatabaseNameLength),
					stringvalidator.RegexMatches(notBlank, "must not be blank"),
				},
				PlanModifiers: replace,
			},
			"cluster_id": schema.StringAttribute{
				Required:      true,
				Description:   "ID of the cluster the database runs on.",
				Validators:    []validator.String{isUUID()},
				PlanModifiers: replace,
			},
			"organization_id": schema.StringAttribute{
				Computed:      true,
				Description:   "ID of the organization that owns the database: the one that owns its cluster.",
				PlanModifiers: keepString,
			},
			"engine": schema.StringAttribute{
				Required:      true,
				Description:   "`postgresql` or `mysql`.",
				Validators:    []validator.String{stringvalidator.OneOf(string(client.Postgresql), string(client.Mysql))},
				PlanModifiers: replace,
			},
			"engine_version": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: fmt.Sprintf("Version of the database engine: a PostgreSQL version such as `17`, or "+
					"MySQL `%s`. Unset picks the platform's default version.", strings.Join(mysqlVersions, "` or `")),
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(), stringplanmodifier.RequiresReplace()},
			},
			"tier": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultDatabaseTier),
				Description: "`single` runs one instance; `ha` runs three with automatic failover, on a " +
					"production-tier or autoscaling cluster. Each tier has its own monthly fee. Defaults to `single`.",
				Validators: []validator.String{stringvalidator.OneOf(
					string(client.Single), string(client.Ha))},
				PlanModifiers: replace,
			},
			"database_name": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultDatabaseName),
				Description: "Name of the database inside the instance. For MySQL: letters, digits and underscores, " +
					"not starting with a digit, at most 64 characters, and not a word MySQL reserves. " +
					"Defaults to `app`.",
				Validators: []validator.String{
					stringvalidator.LengthAtMost(maxDatabaseNameLength),
					stringvalidator.RegexMatches(noSpaces, "must not be empty or contain spaces"),
				},
				PlanModifiers: replace,
			},
			"storage_size_gb": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(defaultDatabaseStorageGB),
				Description: fmt.Sprintf("Storage of each instance, in GB. It can grow but not shrink: the API "+
					"refuses a smaller size. MySQL needs at least %d. Defaults to %d.",
					minMySQLStorageGB, defaultDatabaseStorageGB),
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
			"cpu_request": schema.Float64Attribute{
				Optional: true,
				Computed: true,
				Default:  float64default.StaticFloat64(defaultDatabaseCPURequest),
				Description: fmt.Sprintf("CPU reserved for each instance, in vCPUs, with at most %d decimals. "+
					"Defaults to %v.", cpuDecimals, defaultDatabaseCPURequest),
				Validators: []validator.Float64{
					floatCheck{description: "must be more than 0", ok: func(v float64) bool { return v > 0 }},
					floatCheck{
						description: fmt.Sprintf("must have at most %d decimals, which is what the API keeps", cpuDecimals),
						ok:          func(v float64) bool { return hasAtMostDecimals(v, cpuDecimals) },
					},
				},
			},
			"memory_request_mb": schema.Int64Attribute{
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(defaultDatabaseMemoryMB),
				Description: fmt.Sprintf("Memory reserved for each instance, in MB. Defaults to %d.", defaultDatabaseMemoryMB),
				Validators:  []validator.Int64{int64validator.AtLeast(1)},
			},
			"max_connections": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(defaultDatabaseMaxConnections),
				Description: fmt.Sprintf("Most client connections the database accepts. Defaults to %d.",
					defaultDatabaseMaxConnections),
				Validators: []validator.Int64{int64validator.AtLeast(1)},
			},
			"extensions": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "PostgreSQL extensions to load when the server starts, such as `pg_stat_statements`. " +
					"MySQL ignores them.",
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.NoNullValues(),
					listvalidator.ValueStringsAre(stringvalidator.RegexMatches(extensionName,
						"must be one name, without commas or spaces")),
				},
			},
			"external_access": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(defaultDatabaseExternalAccess),
				Description: "Whether the database is reachable from outside the cluster, at `external_host`. Defaults to false.",
			},
			"backup_enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(defaultDatabaseBackupEnabled),
				Description: "Whether scheduled backups run. Defaults to true.",
			},
			"backup_schedule": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultDatabaseBackupSchedule),
				Description: fmt.Sprintf("When backups run, as a cron schedule of five fields. Defaults to `%s`: "+
					"daily at 02:00.", defaultDatabaseBackupSchedule),
				Validators: []validator.String{stringCheck{
					description: "must be a cron schedule of five fields separated by single spaces, such as 0 2 * * *",
					ok:          cronSchedule.MatchString,
				}},
			},
			"backup_retention_days": schema.Int64Attribute{
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(defaultDatabaseBackupRetentionDays),
				Description: fmt.Sprintf("Days a backup is kept. Defaults to %d.", defaultDatabaseBackupRetentionDays),
				Validators:  []validator.Int64{int64validator.AtLeast(1)},
			},
			"restore_from_database_id": schema.StringAttribute{
				Optional: true,
				Description: "ID of a PostgreSQL database of the same organization to start as a copy of: the new " +
					"database recovers the latest state the source's backups hold. The source needs backups with at " +
					"least one completed, and this database needs `backup_enabled`. Only a create reads it, so an " +
					"imported database leaves it unset.",
				Validators:    []validator.String{isUUID()},
				PlanModifiers: replace,
			},
			"status": schema.StringAttribute{
				Computed:    true,
				Description: "Status of the database, such as `running`, `updating` or `error`.",
			},
			"replicas": schema.Int64Attribute{
				Computed:      true,
				Description:   "Number of instances: 1 for `single`, 3 for `ha`.",
				PlanModifiers: keepInt,
			},
			"connection_host": schema.StringAttribute{
				Computed:      true,
				Description:   "Host name deployments in the cluster connect to.",
				PlanModifiers: keepString,
			},
			"connection_port": schema.Int64Attribute{
				Computed:      true,
				Description:   "Port to connect to.",
				PlanModifiers: keepInt,
			},
			"connection_secret_name": schema.StringAttribute{
				Computed:      true,
				Description:   "Name of the Kubernetes secret in the cluster that holds the connection credentials.",
				PlanModifiers: keepString,
			},
			"external_host": schema.StringAttribute{
				Computed:    true,
				Description: "Host name to connect to from outside the cluster, while `external_access` is on.",
			},
			"credential_secrets": schema.SingleNestedAttribute{
				Computed: true,
				Description: "Names of the secrets that hold the database's credentials, as the API names them. " +
					"Reference one from a deployment's `environment_variables.secret_ref`, for example " +
					"`credential_secrets.url` as `DATABASE_URL`. The names, never the values.",
				Attributes: map[string]schema.Attribute{
					"host": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the host name inside the cluster.",
					},
					"port": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the port.",
					},
					"database": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the database name.",
					},
					"user": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the user name.",
					},
					"password": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the password.",
					},
					"url": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the full connection URL, with user and password, for use inside the cluster.",
					},
					"external_host": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the public host name, while `external_access` is on.",
					},
					"external_url": schema.StringAttribute{
						Computed:    true,
						Description: "Secret holding the public connection URL, while `external_access` is on.",
					},
				},
			},
			"timeouts": databaseTimeouts(ctx),
		},
	}
}

// databaseTimeouts are how long the waits for a create, an update and a
// delete may take, each a duration such as 45m.
func databaseTimeouts(ctx context.Context) schema.Attribute {
	a := timeouts.Attributes(ctx, timeouts.Opts{
		Create: true,
		Update: true,
		Delete: true,
		CreateDescription: fmt.Sprintf("How long a create waits for the database to run, such as `45m`. "+
			"Defaults to `%s`.", shortDuration(createTimeout)),
		UpdateDescription: fmt.Sprintf("How long an update waits for the database to run again. "+
			"Defaults to `%s`.", shortDuration(createTimeout)),
		DeleteDescription: fmt.Sprintf("How long a delete waits for the database to be gone. Defaults to "+
			"`%s`. A destroy reads it from the state, so a new value needs an apply first.",
			shortDuration(deleteTimeout)),
	}).(schema.SingleNestedAttribute)
	a.Description = "How long the provider waits for the database, per operation."
	return a
}

// shortDuration writes d as a timeout is configured: 30m, not 30m0s.
func shortDuration(d time.Duration) string { return strings.TrimSuffix(d.String(), "0s") }

// isKnown reports whether v is set to a value known at plan time.
func isKnown(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

func (r *databaseResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var c databaseEngineConfig
	for name, target := range map[string]any{
		"engine":                   &c.engine,
		"engine_version":           &c.engineVersion,
		"database_name":            &c.databaseName,
		"storage_size_gb":          &c.storageSizeGB,
		"backup_enabled":           &c.backupEnabled,
		"restore_from_database_id": &c.restoreFrom,
	} {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(name), target)...)
	}
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(c.validate()...)
	}
}

// databaseEngineConfig is the part of a configuration whose rules depend on
// the engine or on each other.
type databaseEngineConfig struct {
	engine, engineVersion, databaseName, restoreFrom types.String
	storageSizeGB                                    types.Int64
	backupEnabled                                    types.Bool
}

// validate refuses what the API would refuse, or would accept and never get
// running: a PostgreSQL version that is no version, a MySQL version the
// platform does not run.
func (c databaseEngineConfig) validate() diag.Diagnostics {
	var diags diag.Diagnostics
	if isKnown(c.restoreFrom) && c.backupEnabled.Equal(types.BoolValue(false)) {
		diags.AddAttributeError(path.Root("backup_enabled"), "Backups needed",
			"A copy made with restore_from_database_id reads the source's backups and needs backup_enabled.")
	}
	if !isKnown(c.engine) {
		return diags
	}
	switch c.engine.ValueString() {
	case string(client.Postgresql):
		if isKnown(c.engineVersion) && !postgresVersion.MatchString(c.engineVersion.ValueString()) {
			diags.AddAttributeError(path.Root("engine_version"), "Invalid PostgreSQL version",
				fmt.Sprintf("Set a PostgreSQL version such as 17 or 16.4; got %q.", c.engineVersion.ValueString()))
		}
	case string(client.Mysql):
		if isKnown(c.engineVersion) && !slices.Contains(mysqlVersions, c.engineVersion.ValueString()) {
			diags.AddAttributeError(path.Root("engine_version"), "Unsupported MySQL version",
				fmt.Sprintf("The platform runs MySQL %s; got %q.", strings.Join(mysqlVersions, " and "),
					c.engineVersion.ValueString()))
		}
		if isKnown(c.storageSizeGB) && c.storageSizeGB.ValueInt64() < minMySQLStorageGB {
			diags.AddAttributeError(path.Root("storage_size_gb"), "Too little storage for MySQL",
				fmt.Sprintf("MySQL databases need at least %d GB of storage.", minMySQLStorageGB))
		}
		if isKnown(c.databaseName) && !mysqlDatabaseName.MatchString(c.databaseName.ValueString()) {
			diags.AddAttributeError(path.Root("database_name"), "Invalid MySQL database name",
				"A MySQL database name may only contain letters, digits and underscores, cannot start with a "+
					"digit and is at most 64 characters.")
		}
		if isKnown(c.restoreFrom) {
			diags.AddAttributeError(path.Root("restore_from_database_id"), "Not for MySQL",
				"Only PostgreSQL databases can start as a copy of another database.")
		}
	}
	return diags
}

// ModifyPlan plans what the schema cannot say on its own. A database whose
// last change failed is changed again, even when the configuration did not
// change: the API retries a failed change when it is made again. And
// external_host follows external_access: off means none, and unchanged
// keeps the one the database has.
func (r *databaseResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var state databaseResourceModel
	var plannedAccess types.Bool
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	resp.Diagnostics.Append(req.Plan.GetAttribute(ctx, path.Root("external_access"), &plannedAccess)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if state.Status.ValueString() == string(client.DatabaseStatusError) {
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, path.Root("status"), types.StringUnknown())...)
	}
	externalHost := path.Root("external_host")
	switch {
	case plannedAccess.IsUnknown():
	case !plannedAccess.ValueBool():
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, externalHost, types.StringNull())...)
	case !state.ExternalHost.IsNull(): // the state has a host only while external access is on
		resp.Diagnostics.Append(resp.Plan.SetAttribute(ctx, externalHost, state.ExternalHost)...)
	}
}

func (r *databaseResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan databaseResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := plan.Timeouts.Create(ctx, createTimeout)
	resp.Diagnostics.Append(diags...)
	cleanupTimeout, diags := plan.Timeouts.Delete(ctx, deleteTimeout)
	resp.Diagnostics.Append(diags...)
	body, err := plan.createRequest()
	if err != nil {
		resp.Diagnostics.AddError("Invalid configuration", err.Error())
	}
	if resp.Diagnostics.HasError() {
		return
	}
	rsp, err := r.api.CreateDatabaseApiV1DatabasesPost(ctx, body)
	created, err := readCreated("create database", rsp, err,
		func(d *client.DatabaseResponse) bool { return d.Id != uuid.Nil })
	var unconfirmed *unconfirmedCreate
	switch {
	case errors.As(err, &unconfirmed):
		// Without its ID the provider can neither wait for it nor delete it.
		resp.Diagnostics.AddError("Database may exist without being in the state",
			fmt.Sprintf("Creating the database %q on cluster %s: %s.\n\nLook for it in Mengi Cloud, then import "+
				"it or delete it before applying again: applying again as it is fails on its name, which must "+
				"be unique.", plan.Name.ValueString(), plan.ClusterID.ValueString(), err))
		return
	case err != nil:
		resp.Diagnostics.AddError("Cannot create the database", err.Error())
		return
	}
	what := fmt.Sprintf("database %q (%s)", created.Name, created.Id)
	d, err := waitForDatabase(ctx, r.api, created.Id, what, databaseRunning, timeout)
	if err == nil {
		resp.Diagnostics.Append(resp.State.Set(ctx, plan.withAPI(d))...)
		return
	}
	// Delete what failed, even while Terraform is being interrupted, so that
	// a failed apply leaves nothing behind to be billed or to hold the name.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	if cleanupErr := deleteDatabase(cleanupCtx, r.api, created.Id, what, cleanupTimeout); cleanupErr != nil {
		if d == nil {
			d = created
		}
		// Saved with the error, Terraform marks it tainted: the next apply
		// replaces it.
		resp.Diagnostics.Append(resp.State.Set(ctx, plan.withAPI(d))...)
		resp.Diagnostics.AddError("Database failed and could not be deleted",
			fmt.Sprintf("%s.\n\nDeleting it failed too: %s.\n\nIt is in the state as tainted, so the next apply "+
				"replaces it.", err, cleanupErr))
		return
	}
	resp.Diagnostics.AddError("Database failed and was deleted",
		fmt.Sprintf("%s.\n\nThe database was deleted, so nothing is left behind. Fix the cause and apply again.", err))
}

func (r *databaseResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state databaseResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	d, gone, err := getDatabase(ctx, r.api, uuid.MustParse(state.ID.ValueString()))
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the database", err.Error())
		return
	}
	// A database being deleted is on its way out: the next plan creates it
	// again rather than updating it, which the API would refuse.
	if gone || d.Status == client.DatabaseStatusDeleting {
		resp.State.RemoveResource(ctx)
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, state.withAPI(d))...)
}

func (r *databaseResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state databaseResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := plan.Timeouts.Update(ctx, createTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	body := plan.databaseSettings.request()
	retry := state.Status.ValueString() == string(client.DatabaseStatusError)
	if !retry && reflect.DeepEqual(body, state.databaseSettings.request()) {
		// Only the timeouts changed, which the API does not hold.
		state.Timeouts = plan.Timeouts
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		return
	}
	id := uuid.MustParse(state.ID.ValueString())
	rsp, err := r.api.UpdateDatabaseApiV1DatabasesDatabaseIdPatch(ctx, id, body)
	updated, err := readOK[client.DatabaseResponse]("update database", rsp, err)
	if err != nil {
		resp.Diagnostics.AddError("Cannot update the database", err.Error())
		return
	}
	what := fmt.Sprintf("database %q (%s)", updated.Name, id)
	d, err := waitForDatabase(ctx, r.api, id, what, databaseRunning, timeout)
	if d == nil {
		d = updated
	}
	// The API holds the new settings either way; the state says so, with
	// the status the database reached.
	resp.Diagnostics.Append(resp.State.Set(ctx, plan.withAPI(d))...)
	if err != nil {
		resp.Diagnostics.AddError("Database did not run after the update",
			fmt.Sprintf("%s.\n\nThe database keeps the new settings. %s", err, afterFailedUpdate(d.Status)))
	}
}

// afterFailedUpdate says what to do about a database an update left in
// status.
func afterFailedUpdate(status client.DatabaseStatus) string {
	switch status {
	case client.DatabaseStatusError:
		return "Fix the cause and apply again: the next apply makes the change again, which retries it."
	case client.DatabaseStatusUpdating:
		return "The platform has not confirmed that it applied the change, and refuses other changes until it " +
			"has. Apply again later; if the database stays updating, contact Mengi Cloud support."
	}
	return "Apply again to wait for it once more."
}

func (r *databaseResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state databaseResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	timeout, diags := state.Timeouts.Delete(ctx, deleteTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := uuid.MustParse(state.ID.ValueString())
	what := fmt.Sprintf("database %q (%s)", state.Name.ValueString(), id)
	d, gone, err := getDatabase(ctx, r.api, id)
	switch {
	case err != nil:
		resp.Diagnostics.AddError("Cannot delete the database", err.Error())
		return
	case gone:
		return
	// The API refuses deleting a member of a replication group on its own
	// (409), so only a database it says is in none is deleted here.
	case !d.ReplicationGroupId.IsSpecified():
		resp.Diagnostics.AddError("Cannot delete the database",
			fmt.Sprintf("The API did not say whether the %s is a member of a replication group, and a member "+
				"can only go with its whole group. Nothing was deleted.", what))
		return
	case !d.ReplicationGroupId.IsNull():
		resp.Diagnostics.AddError("Database is in a replication group",
			fmt.Sprintf("The %s is a member of a replication group, which the API deletes only as a whole "+
				"(deleting the member alone answers 409). Nothing was deleted. Delete the group in Mengi Cloud, "+
				"or remove the database from the state to stop managing it.", what))
		return
	}
	if err := deleteDatabase(ctx, r.api, id, what, timeout); err != nil {
		resp.Diagnostics.AddError("Cannot delete the database", err.Error())
	}
}

func (r *databaseResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !uuidPattern.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("Import a database by its ID, a UUID in lower case; got %q.", req.ID))
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// getDatabase reads a database; gone means the API answered 404.
func getDatabase(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID) (d *client.DatabaseResponse, gone bool, err error) {
	out, err := api.GetDatabaseApiV1DatabasesDatabaseIdGetWithResponse(ctx, id)
	switch {
	case err != nil:
		return nil, false, err
	case out.StatusCode() == http.StatusNotFound:
		return nil, true, nil
	case out.JSON200 == nil:
		return nil, false, apiError("read database", out.StatusCode(), out.Body)
	}
	return out.JSON200, false, nil
}

// waitForDatabase polls the database until t is reached or cannot be, and
// returns the last response read (nil once it is gone).
func waitForDatabase(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string,
	t target, timeout time.Duration) (*client.DatabaseResponse, error) {
	var last *client.DatabaseResponse
	_, err := waitFor(ctx, what, t, timeout, pollInterval, func(ctx context.Context) (observation, error) {
		d, gone, err := getDatabase(ctx, api, id)
		if err != nil || gone {
			return observation{gone: gone}, err
		}
		last = d
		return observation{status: string(d.Status), detail: d.ErrorMessage.GetOrEmpty()}, nil
	})
	return last, err
}

// deleteDatabase deletes the database and waits until the API has removed
// it. Deleting one that is already gone succeeds.
func deleteDatabase(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string, timeout time.Duration) error {
	out, err := api.DeleteDatabaseApiV1DatabasesDatabaseIdDeleteWithResponse(ctx, id)
	if err != nil {
		return err
	}
	if out.StatusCode() != http.StatusNoContent && out.StatusCode() != http.StatusNotFound {
		return apiError("delete database", out.StatusCode(), out.Body)
	}
	_, err = waitForDatabase(ctx, api, id, what, databaseDeleted, timeout)
	return err
}
