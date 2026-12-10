package provider

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

func newDatabaseDataSource() datasource.DataSource { return &databaseDataSource{} }

type databaseDataSource struct{ api *client.ClientWithResponses }

type databaseModel struct {
	ID                   types.String   `tfsdk:"id"`
	Name                 types.String   `tfsdk:"name"`
	ClusterID            types.String   `tfsdk:"cluster_id"`
	OrganizationID       types.String   `tfsdk:"organization_id"`
	Engine               types.String   `tfsdk:"engine"`
	EngineVersion        types.String   `tfsdk:"engine_version"`
	Tier                 types.String   `tfsdk:"tier"`
	Status               types.String   `tfsdk:"status"`
	DatabaseName         types.String   `tfsdk:"database_name"`
	StorageSizeGB        types.Int64    `tfsdk:"storage_size_gb"`
	Replicas             types.Int64    `tfsdk:"replicas"`
	CPURequest           types.Float64  `tfsdk:"cpu_request"`
	MemoryRequestMB      types.Int64    `tfsdk:"memory_request_mb"`
	MaxConnections       types.Int64    `tfsdk:"max_connections"`
	Extensions           []types.String `tfsdk:"extensions"`
	ConnectionHost       types.String   `tfsdk:"connection_host"`
	ConnectionPort       types.Int64    `tfsdk:"connection_port"`
	ConnectionSecretName types.String   `tfsdk:"connection_secret_name"`
	ExternalAccess       types.Bool     `tfsdk:"external_access"`
	ExternalHost         types.String   `tfsdk:"external_host"`
	BackupEnabled        types.Bool     `tfsdk:"backup_enabled"`
	BackupSchedule       types.String   `tfsdk:"backup_schedule"`
	BackupRetentionDays  types.Int64    `tfsdk:"backup_retention_days"`
}

func databaseFromAPI(d *client.DatabaseResponse) databaseModel {
	return databaseModel{
		ID:                   types.StringValue(d.Id.String()),
		Name:                 types.StringValue(d.Name),
		ClusterID:            types.StringValue(d.ClusterId.String()),
		OrganizationID:       uuidString(d.OrganizationId),
		Engine:               types.StringValue(string(d.Engine)),
		EngineVersion:        types.StringValue(d.EngineVersion),
		Tier:                 types.StringValue(string(d.Tier)),
		Status:               types.StringValue(string(d.Status)),
		DatabaseName:         types.StringValue(d.DatabaseName),
		StorageSizeGB:        types.Int64Value(int64(d.StorageSizeGb)),
		Replicas:             types.Int64Value(int64(d.Replicas)),
		CPURequest:           floatValue(d.CpuRequest),
		MemoryRequestMB:      intValue(d.MemoryRequestMb),
		MaxConnections:       intValue(d.MaxConnections),
		Extensions:           listValue(d.Extensions, types.StringValue),
		ConnectionHost:       stringValue(d.ConnectionHost),
		ConnectionPort:       intValue(d.ConnectionPort),
		ConnectionSecretName: stringValue(d.ConnectionSecretName),
		ExternalAccess:       types.BoolPointerValue(d.ExternalAccess),
		ExternalHost:         stringValue(d.ExternalHost),
		BackupEnabled:        types.BoolValue(d.BackupEnabled),
		BackupSchedule:       stringValue(d.BackupSchedule),
		BackupRetentionDays:  intValue(d.BackupRetentionDays),
	}
}

func (d *databaseDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_database"
}

func (d *databaseDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (d *databaseDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	str := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: description}
	}
	num := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{Computed: true, Description: description}
	}
	resp.Schema = schema.Schema{
		Description: "Reads a managed database by its ID, for example to connect a deployment to it. The " +
			"credentials are not part of it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Required:    true,
				Description: "ID of the database.",
				Validators:  []validator.String{isUUID()},
			},
			"name":            str("Name of the database instance."),
			"cluster_id":      str("ID of the cluster the database runs on."),
			"organization_id": str("ID of the organization that owns the database."),
			"engine":          str("`postgresql` or `mysql`."),
			"engine_version":  str("Version of the database engine."),
			"tier":            str("`single`, `replicated` or `ha`."),
			"status":          str("Status of the database, such as `running` or `provisioning`."),
			"database_name":   str("Name of the database inside the instance."),
			"storage_size_gb": num("Storage size, in GB."),
			"replicas":        num("Number of instances."),
			"cpu_request": schema.Float64Attribute{
				Computed:    true,
				Description: "CPU reserved for each instance, in vCPUs.",
			},
			"memory_request_mb": num("Memory reserved for each instance, in MB."),
			"max_connections":   num("Most client connections the database accepts."),
			"extensions": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "Database extensions that are installed.",
			},
			"connection_host": str("Host name deployments in the cluster connect to."),
			"connection_port": num("Port deployments in the cluster connect to."),
			"connection_secret_name": str("Name of the Kubernetes secret in the cluster that holds the " +
				"connection credentials."),
			"external_access": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the database is reachable from outside the cluster.",
			},
			"external_host": str("Host name to connect to from outside the cluster, when `external_access` is on."),
			"backup_enabled": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether scheduled backups run.",
			},
			"backup_schedule":       str("When backups run."),
			"backup_retention_days": num("Days a backup is kept."),
		},
	}
}

func (d *databaseDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	out, err := d.api.GetDatabaseApiV1DatabasesDatabaseIdGetWithResponse(ctx, uuid.MustParse(id.ValueString()))
	switch {
	case err != nil:
	case out.StatusCode() == http.StatusNotFound:
		err = fmt.Errorf("no database with ID %s, or the API key's user cannot see it", id.ValueString())
	case out.JSON200 == nil:
		err = apiError("read database", out.StatusCode(), out.Body)
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the database", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, databaseFromAPI(out.JSON200))...)
}
