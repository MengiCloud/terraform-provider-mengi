package provider

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-validators/datasourcevalidator"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

func newClusterDataSource() datasource.DataSource { return &clusterDataSource{} }

type clusterDataSource struct{ api *client.ClientWithResponses }

type clusterModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	CloudProvider      types.String `tfsdk:"cloud_provider"`
	Region             types.String `tfsdk:"region"`
	Tier               types.String `tfsdk:"tier"`
	Status             types.String `tfsdk:"status"`
	OrganizationID     types.String `tfsdk:"organization_id"`
	KubernetesVersion  types.String `tfsdk:"kubernetes_version"`
	KubernetesMinor    types.String `tfsdk:"kubernetes_minor"`
	ServerType         types.String `tfsdk:"server_type"`
	AutoscalingEnabled types.Bool   `tfsdk:"autoscaling_enabled"`
	MinNodes           types.Int64  `tfsdk:"min_nodes"`
	MaxNodes           types.Int64  `tfsdk:"max_nodes"`
	EgressIP           types.String `tfsdk:"egress_ip"`
}

func clusterFromAPI(c *client.ClusterResponse) clusterModel {
	return clusterModel{
		ID:                 types.StringValue(c.Id.String()),
		Name:               types.StringValue(c.Name),
		CloudProvider:      types.StringValue(c.Provider),
		Region:             types.StringValue(c.Region),
		Tier:               types.StringValue(string(c.Tier)),
		Status:             types.StringValue(string(c.Status)),
		OrganizationID:     uuidString(c.OrganizationId),
		KubernetesVersion:  stringValue(c.KubernetesVersion),
		KubernetesMinor:    stringValue(c.KubernetesMinor),
		ServerType:         stringValue(c.ServerType),
		AutoscalingEnabled: types.BoolPointerValue(c.AutoscalingEnabled),
		MinNodes:           intValue(c.MinNodes),
		MaxNodes:           intValue(c.MaxNodes),
		EgressIP:           stringValue(c.EgressIp),
	}
}

func (d *clusterDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster"
}

func (d *clusterDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (d *clusterDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	computed := func(description string) schema.StringAttribute {
		return schema.StringAttribute{Computed: true, Description: description}
	}
	resp.Schema = schema.Schema{
		Description: "Reads a Kubernetes cluster by its ID or its name, for example to deploy to it.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Optional:    true,
				Computed:    true,
				Description: "ID of the cluster. Exactly one of `id` and `name` must be set.",
				Validators:  []validator.String{isUUID()},
			},
			"name": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Name of the cluster, in lower case as the API stores it. Exactly one of `id` and " +
					"`name` must be set.",
				Validators: []validator.String{stringCheck{
					description: "must be lower case, as the API stores cluster names",
					ok:          func(s string) bool { return s == strings.ToLower(s) },
				}},
			},
			"cloud_provider":     computed("Cloud provider the cluster runs at, such as `hetzner` or `aws`."),
			"region":             computed("Region the cluster runs in."),
			"tier":               computed("`shared`, `dedicated` or `production`."),
			"status":             computed("Status of the cluster, such as `running` or `provisioning`."),
			"organization_id":    computed("ID of the organization that owns the cluster."),
			"kubernetes_version": computed("Kubernetes release the cluster was built with or last upgraded to."),
			"kubernetes_minor":   computed("Kubernetes minor version the owner chose, such as `1.33`."),
			"server_type":        computed("Server type of the worker nodes."),
			"autoscaling_enabled": schema.BoolAttribute{
				Computed:    true,
				Description: "Whether the number of worker nodes follows the load.",
			},
			"min_nodes": schema.Int64Attribute{Computed: true, Description: "Fewest worker nodes when autoscaling."},
			"max_nodes": schema.Int64Attribute{Computed: true, Description: "Most worker nodes when autoscaling."},
			"egress_ip": computed("Fixed IP address the cluster's outbound traffic comes from, when it has one."),
		},
	}
}

func (d *clusterDataSource) ConfigValidators(context.Context) []datasource.ConfigValidator {
	return []datasource.ConfigValidator{
		datasourcevalidator.ExactlyOneOf(path.MatchRoot("id"), path.MatchRoot("name")),
	}
}

func (d *clusterDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var config clusterModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var found *client.ClusterResponse
	var err error
	if !config.ID.IsNull() {
		found, err = d.byID(ctx, uuid.MustParse(config.ID.ValueString()))
	} else {
		found, err = d.byName(ctx, config.Name.ValueString())
	}
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the cluster", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, clusterFromAPI(found))...)
}

func (d *clusterDataSource) byID(ctx context.Context, id uuid.UUID) (*client.ClusterResponse, error) {
	out, err := d.api.GetClusterApiV1ClustersClusterIdGetWithResponse(ctx, id, nil)
	switch {
	case err != nil:
		return nil, err
	case out.StatusCode() == http.StatusNotFound:
		return nil, fmt.Errorf("no cluster with ID %s, or the API key's user cannot see it", id)
	case out.JSON200 == nil:
		return nil, apiError("read cluster", out.StatusCode(), out.Body)
	}
	return out.JSON200, nil
}

func (d *clusterDataSource) byName(ctx context.Context, name string) (*client.ClusterResponse, error) {
	out, err := d.api.ListClustersApiV1ClustersGetWithResponse(ctx, nil) // nil params: the API returns all clusters
	if err == nil && out.JSON200 == nil {
		err = apiError("list clusters", out.StatusCode(), out.Body)
	}
	if err != nil {
		return nil, err
	}
	var matches []client.ClusterResponse
	for _, c := range out.JSON200.Clusters {
		if c.Name == name {
			matches = append(matches, c)
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("no cluster named %q that the API key's user can see", name)
	case 1:
		return &matches[0], nil
	}
	return nil, fmt.Errorf("%d clusters are named %q; read the one you mean by its id", len(matches), name)
}
