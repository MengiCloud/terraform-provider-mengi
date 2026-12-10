package provider

import (
	"context"
	"fmt"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	dsschema "github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

func newDeploymentDataSource() datasource.DataSource { return &deploymentDataSource{} }

type deploymentDataSource struct{ api *client.ClientWithResponses }

func (d *deploymentDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_deployment"
}

func (d *deploymentDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

// Schema is the resource's, every attribute computed but the ID: both fill
// the same deploymentModel, so they cannot drift apart.
func (d *deploymentDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	attrs := dataSourceAttributes(deploymentResourceSchema().Attributes)
	attrs["id"] = dsschema.StringAttribute{
		Required:    true,
		Description: "ID of the deployment.",
		Validators:  []validator.String{isUUID()},
	}
	resp.Schema = dsschema.Schema{
		Description: "Reads a deployment by its ID.",
		Attributes:  attrs,
	}
}

func (d *deploymentDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var id types.String
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("id"), &id)...)
	if resp.Diagnostics.HasError() {
		return
	}
	found, gone, err := getDeployment(ctx, d.api, uuid.MustParse(id.ValueString()))
	if err == nil && gone {
		err = fmt.Errorf("no deployment with ID %s, or the API key's user cannot see it", id.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the deployment", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, deploymentFromAPI(found))...)
}

// dataSourceAttributes is the data source form of resource attributes: the
// same names, types and descriptions, all computed.
func dataSourceAttributes(attrs map[string]schema.Attribute) map[string]dsschema.Attribute {
	out := make(map[string]dsschema.Attribute, len(attrs))
	for name, a := range attrs {
		out[name] = dataSourceAttribute(a)
	}
	return out
}

func dataSourceAttribute(a schema.Attribute) dsschema.Attribute {
	switch a := a.(type) {
	case schema.StringAttribute:
		return dsschema.StringAttribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description}
	case schema.Int64Attribute:
		return dsschema.Int64Attribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description}
	case schema.Float64Attribute:
		return dsschema.Float64Attribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description}
	case schema.BoolAttribute:
		return dsschema.BoolAttribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description}
	case schema.ListAttribute:
		return dsschema.ListAttribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description,
			ElementType: a.ElementType}
	case schema.ListNestedAttribute:
		return dsschema.ListNestedAttribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description,
			NestedObject: dsschema.NestedAttributeObject{Attributes: dataSourceAttributes(a.NestedObject.Attributes)}}
	case schema.SingleNestedAttribute:
		return dsschema.SingleNestedAttribute{Computed: true, Sensitive: a.Sensitive, Description: a.Description,
			Attributes: dataSourceAttributes(a.Attributes)}
	}
	panic(fmt.Sprintf("dataSourceAttribute: no data source form for %T", a))
}
