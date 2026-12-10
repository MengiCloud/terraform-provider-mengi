package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

func newOrganizationDataSource() datasource.DataSource { return &organizationDataSource{} }

type organizationDataSource struct{ api *client.ClientWithResponses }

type organizationModel struct {
	ID         types.String `tfsdk:"id"`
	Slug       types.String `tfsdk:"slug"`
	Name       types.String `tfsdk:"name"`
	IsPersonal types.Bool   `tfsdk:"is_personal"`
	Role       types.String `tfsdk:"role"`
}

func (d *organizationDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_organization"
}

func (d *organizationDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (d *organizationDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Reads an organization the API key's user is a member of, by its ID or its slug.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "ID of the organization. Exactly one of `id` and `slug` must be set.",
				Validators:  []validator.String{isUUID()},
			},
			"slug": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "Short name of the organization, as in its URLs. Exactly one of `id` and `slug` must be set.",
				Validators:  []validator.String{stringvalidator.LengthAtLeast(1)},
			},
			"name": schema.StringAttribute{Computed: true, Description: "Display name of the organization."},
			"is_personal": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether this is the user's personal organization rather than a team.",
			},
			"role": schema.StringAttribute{
				Computed:    true,
				Description: "The API key's user's role in the organization: `owner`, `admin` or `member`.",
			},
		},
	}
}

func (d *organizationDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("slug")),
	}
}

func (d *organizationDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config organizationModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var found organizationModel
	var err error
	if !config.ID.IsNull() {
		found, err = d.byID(ctx, config.ID.ValueString())
	} else {
		found, err = d.bySlug(ctx, config.Slug.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the organization", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, found)...)
}

// byID looks through the user's organizations: the API reads one only by
// its slug.
func (d *organizationDataSource) byID(ctx context.Context, id string) (organizationModel, error) {
	out, err := d.api.ListOrganizationsApiV1OrganizationsGetWithResponse(ctx)
	if err == nil && out.JSON200 == nil {
		err = apiError("list organizations", out.StatusCode(), out.Body)
	}
	if err != nil {
		return organizationModel{}, err
	}
	for _, o := range out.JSON200.Organizations {
		if o.Id.String() == id {
			return organizationModel{
				ID:         types.StringValue(o.Id.String()),
				Slug:       types.StringValue(o.Slug),
				Name:       types.StringValue(o.Name),
				IsPersonal: types.BoolPointerValue(o.IsPersonal),
				Role:       enumValue(o.CurrentUserRole),
			}, nil
		}
	}
	return organizationModel{}, fmt.Errorf("the API key's user is not a member of an organization with ID %s", id)
}

func (d *organizationDataSource) bySlug(ctx context.Context, slug string) (organizationModel, error) {
	out, err := d.api.GetOrganizationApiV1OrganizationsSlugGetWithResponse(ctx, slug)
	switch {
	case err != nil:
		return organizationModel{}, err
	case out.StatusCode() == http.StatusNotFound:
		return organizationModel{}, fmt.Errorf("no organization with slug %q", slug)
	case out.StatusCode() == http.StatusForbidden:
		return organizationModel{}, fmt.Errorf("the API key's user is not a member of the organization %q", slug)
	case out.JSON200 == nil:
		return organizationModel{}, apiError("read organization", out.StatusCode(), out.Body)
	}
	o := out.JSON200
	return organizationModel{
		ID:         types.StringValue(o.Id.String()),
		Slug:       types.StringValue(o.Slug),
		Name:       types.StringValue(o.Name),
		IsPersonal: types.BoolPointerValue(o.IsPersonal),
		Role:       enumValue(o.CurrentUserRole),
	}, nil
}

// personalOrganizationID is the ID of the API key's user's personal
// organization, where the API puts what is created without an organization.
func personalOrganizationID(ctx context.Context, api *client.ClientWithResponses) (string, error) {
	out, err := api.ListOrganizationsApiV1OrganizationsGetWithResponse(ctx)
	if err == nil && out.JSON200 == nil {
		err = apiError("list organizations", out.StatusCode(), out.Body)
	}
	if err != nil {
		return "", err
	}
	for _, o := range out.JSON200.Organizations {
		if o.IsPersonal != nil && *o.IsPersonal {
			return o.Id.String(), nil
		}
	}
	return "", errors.New("the API key's user has no personal organization")
}
