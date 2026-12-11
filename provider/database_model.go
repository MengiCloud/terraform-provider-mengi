package provider

import (
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// databaseModel is a managed database as the mengi_database resource and
// data source show it.
type databaseModel struct {
	ID             types.String `tfsdk:"id"`
	Name           types.String `tfsdk:"name"`
	ClusterID      types.String `tfsdk:"cluster_id"`
	OrganizationID types.String `tfsdk:"organization_id"`
	Engine         types.String `tfsdk:"engine"`
	EngineVersion  types.String `tfsdk:"engine_version"`
	Tier           types.String `tfsdk:"tier"`
	DatabaseName   types.String `tfsdk:"database_name"`
	databaseSettings
	Status               types.String `tfsdk:"status"`
	Replicas             types.Int64  `tfsdk:"replicas"`
	ConnectionHost       types.String `tfsdk:"connection_host"`
	ConnectionPort       types.Int64  `tfsdk:"connection_port"`
	ConnectionSecretName types.String `tfsdk:"connection_secret_name"`
	ExternalHost         types.String `tfsdk:"external_host"`
	CredentialSecrets    types.Object `tfsdk:"credential_secrets"`
}

// credentialSecretsAttrTypes are the fields of credential_secrets: the name
// of the secret holding each of the database's credentials, exactly as the
// API names them. The names, never the values: a deployment references one
// through an environment variable's secret_ref.
var credentialSecretsAttrTypes = map[string]attr.Type{
	"host":          types.StringType,
	"port":          types.StringType,
	"database":      types.StringType,
	"user":          types.StringType,
	"password":      types.StringType,
	"url":           types.StringType,
	"external_host": types.StringType,
	"external_url":  types.StringType,
}

// databaseSettings are the settings an update changes in place. The others
// are fixed when the database is created: changing one replaces it.
type databaseSettings struct {
	StorageSizeGB       types.Int64    `tfsdk:"storage_size_gb"`
	CPURequest          types.Float64  `tfsdk:"cpu_request"`
	MemoryRequestMB     types.Int64    `tfsdk:"memory_request_mb"`
	MaxConnections      types.Int64    `tfsdk:"max_connections"`
	Extensions          []types.String `tfsdk:"extensions"`
	ExternalAccess      types.Bool     `tfsdk:"external_access"`
	BackupEnabled       types.Bool     `tfsdk:"backup_enabled"`
	BackupSchedule      types.String   `tfsdk:"backup_schedule"`
	BackupRetentionDays types.Int64    `tfsdk:"backup_retention_days"`
}

// databaseResourceModel adds what only the resource has: a setting the API
// takes when it creates a database but does not read back, and the timeouts
// of the waits.
type databaseResourceModel struct {
	databaseModel
	RestoreFromDatabaseID types.String   `tfsdk:"restore_from_database_id"`
	Timeouts              timeouts.Value `tfsdk:"timeouts"`
}

// The API's defaults. The schema sends them, so a setting reads back as it
// was planned.
const (
	defaultDatabaseTier                = "single"
	defaultDatabaseName                = "app"
	defaultDatabaseStorageGB           = 10
	defaultDatabaseCPURequest          = 0.5
	defaultDatabaseMemoryMB            = 512
	defaultDatabaseMaxConnections      = 100
	defaultDatabaseExternalAccess      = false
	defaultDatabaseBackupEnabled       = true
	defaultDatabaseBackupSchedule      = "0 2 * * *"
	defaultDatabaseBackupRetentionDays = 14
)

// request sets every in-place setting to s. The API keeps a setting sent as
// null, so extensions left out are sent as an empty list, which clears them.
func (s databaseSettings) request() client.DatabaseUpdate {
	extensions := s.Extensions
	if extensions == nil {
		extensions = []types.String{}
	}
	return client.DatabaseUpdate{
		StorageSizeGb:       nullableInt(s.StorageSizeGB),
		CpuRequest:          nullableFloat(s.CPURequest),
		MemoryRequestMb:     nullableInt(s.MemoryRequestMB),
		MaxConnections:      nullableInt(s.MaxConnections),
		Extensions:          listRequest(extensions, types.String.ValueString),
		ExternalAccess:      nullableBool(s.ExternalAccess),
		BackupEnabled:       nullableBool(s.BackupEnabled),
		BackupSchedule:      nullableString(s.BackupSchedule),
		BackupRetentionDays: nullableInt(s.BackupRetentionDays),
	}
}

// createRequest is the whole configuration. An engine version left out is
// sent empty, which the API reads as its default version.
func (m databaseResourceModel) createRequest() (client.DatabaseCreate, error) {
	clusterID, err := uuid.Parse(m.ClusterID.ValueString())
	if err != nil {
		return client.DatabaseCreate{}, fmt.Errorf("cluster_id %q is not a UUID", m.ClusterID.ValueString())
	}
	restoreFrom := nullable.NewNullNullable[uuid.UUID]()
	if !m.RestoreFromDatabaseID.IsNull() {
		source, err := uuid.Parse(m.RestoreFromDatabaseID.ValueString())
		if err != nil {
			return client.DatabaseCreate{}, fmt.Errorf("restore_from_database_id %q is not a UUID",
				m.RestoreFromDatabaseID.ValueString())
		}
		restoreFrom = nullable.NewNullableWithValue(source)
	}
	u := m.databaseSettings.request()
	return client.DatabaseCreate{
		ClusterId:             clusterID,
		Name:                  m.Name.ValueString(),
		Engine:                client.DatabaseEngine(m.Engine.ValueString()),
		EngineVersion:         m.EngineVersion.ValueString(),
		Tier:                  new(client.DatabaseTier(m.Tier.ValueString())),
		DatabaseName:          new(m.DatabaseName.ValueString()),
		StorageSizeGb:         new(int(m.StorageSizeGB.ValueInt64())),
		CpuRequest:            u.CpuRequest,
		MemoryRequestMb:       u.MemoryRequestMb,
		MaxConnections:        u.MaxConnections,
		Extensions:            u.Extensions,
		ExternalAccess:        new(m.ExternalAccess.ValueBool()),
		BackupEnabled:         new(m.BackupEnabled.ValueBool()),
		BackupSchedule:        u.BackupSchedule,
		BackupRetentionDays:   u.BackupRetentionDays,
		RestoreFromDatabaseId: restoreFrom,
	}, nil
}

// credentialSecretsFromAPI maps the API's secret names onto the model; a
// response without them (an older API) leaves the object null.
func credentialSecretsFromAPI(c *client.DatabaseCredentialSecrets) types.Object {
	if c == nil {
		return types.ObjectNull(credentialSecretsAttrTypes)
	}
	return types.ObjectValueMust(credentialSecretsAttrTypes, map[string]attr.Value{
		"host":          types.StringValue(c.Host),
		"port":          types.StringValue(c.Port),
		"database":      types.StringValue(c.Database),
		"user":          types.StringValue(c.User),
		"password":      types.StringValue(c.Password),
		"url":           types.StringValue(c.Url),
		"external_host": types.StringValue(c.ExternalHost),
		"external_url":  types.StringValue(c.ExternalUrl),
	})
}

// databaseFromAPI is the database a response describes. Its external host
// is shown only while external access is on: the API keeps the last one.
func databaseFromAPI(d *client.DatabaseResponse) databaseModel {
	externalAccess := d.ExternalAccess != nil && *d.ExternalAccess
	externalHost := types.StringNull()
	if externalAccess {
		externalHost = stringValue(d.ExternalHost)
	}
	return databaseModel{
		CredentialSecrets: credentialSecretsFromAPI(d.CredentialSecrets),
		ID:                types.StringValue(d.Id.String()),
		Name:              types.StringValue(d.Name),
		ClusterID:         types.StringValue(d.ClusterId.String()),
		OrganizationID:    uuidString(d.OrganizationId),
		Engine:            types.StringValue(string(d.Engine)),
		EngineVersion:     types.StringValue(d.EngineVersion),
		Tier:              types.StringValue(string(d.Tier)),
		DatabaseName:      types.StringValue(d.DatabaseName),
		databaseSettings: databaseSettings{
			StorageSizeGB:       types.Int64Value(int64(d.StorageSizeGb)),
			CPURequest:          floatValue(d.CpuRequest),
			MemoryRequestMB:     intValue(d.MemoryRequestMb),
			MaxConnections:      intValue(d.MaxConnections),
			Extensions:          listValue(d.Extensions, types.StringValue),
			ExternalAccess:      types.BoolValue(externalAccess),
			BackupEnabled:       types.BoolValue(d.BackupEnabled),
			BackupSchedule:      stringValue(d.BackupSchedule),
			BackupRetentionDays: intValue(d.BackupRetentionDays),
		},
		Status:               types.StringValue(string(d.Status)),
		Replicas:             types.Int64Value(int64(d.Replicas)),
		ConnectionHost:       stringValue(d.ConnectionHost),
		ConnectionPort:       intValue(d.ConnectionPort),
		ConnectionSecretName: stringValue(d.ConnectionSecretName),
		ExternalHost:         externalHost,
	}
}

// withAPI is m with everything the API reads back taken from d.
func (m databaseResourceModel) withAPI(d *client.DatabaseResponse) databaseResourceModel {
	m.databaseModel = databaseFromAPI(d)
	return m
}
