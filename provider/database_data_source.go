package provider

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

func newDatabaseDataSource() datasource.DataSource { return &databaseDataSource{} }

type databaseDataSource struct{ api *client.ClientWithResponses }

func (d *databaseDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_database"
}

func (d *databaseDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

// Schema is the resource's, every attribute computed but the ID and without
// what only the resource has: both fill the same databaseModel, so they
// cannot drift apart.
func (d *databaseDataSource) Schema(ctx context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := databaseResourceSchema(ctx).Attributes
	for _, name := range resourceOnlyDatabaseAttributes {
		delete(attrs, name)
	}
	dsAttrs := dataSourceAttributes(attrs)
	dsAttrs["id"] = dsschema.StringAttribute{
		Required:    true,
		Description: "ID of the database.",
		Validators:  []validator.String{isUUID()},
	}
	dsAttrs["tier"] = dsschema.StringAttribute{
		Computed: true,
		Description: "`single` runs one instance; `ha` runs three with automatic failover; `replicated` is a " +
			"member of a replication group.",
	}
	resp.Schema = dsschema.Schema{
		Description: "Reads a managed database by its ID, for example to connect a deployment to it. The " +
			"credentials are not part of it; `credential_secrets` names the secrets that hold them.",
		Attributes: dsAttrs,
	}
}

func (d *databaseDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, gone, err := getDatabase(ctx, d.api, uuid.MustParse(id.ValueString()))
	if err == nil && gone {
		err = fmt.Errorf("no database with ID %s, or the API key's user cannot see it", id.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the database", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, databaseFromAPI(found))...)
}
