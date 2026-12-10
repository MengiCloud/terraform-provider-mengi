package provider

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// What the waits after a create and a delete are after.
var (
	clusterRunning = target{
		name: "running",
		statuses: map[string]phase{
			string(client.ClusterStatusRunning):  phaseDone,
			string(client.ClusterStatusError):    phaseFailed,
			string(client.ClusterStatusDeleting): phaseFailed,
		},
		gone: phaseFailed,
	}
	clusterDeleted = target{
		name:     "deleted",
		statuses: map[string]phase{string(client.ClusterStatusError): phaseFailed},
		gone:     phaseDone,
	}
	// A change of the cluster's settings, as waitForChange reports it.
	clusterUpToDate = target{
		name: "up to date",
		statuses: map[string]phase{
			changeApplied:                        phaseDone,
			changeNotApplied:                     phaseFailed,
			string(client.ClusterStatusDeleting): phaseFailed,
		},
		gone: phaseFailed,
	}
)

const (
	changeApplied    = "applied"
	changeNotApplied = "not applied"
	changeApplying   = "applying"

	clusterCreateTimeout = 60 * time.Minute
	clusterUpdateTimeout = 60 * time.Minute
	clusterDeleteTimeout = 30 * time.Minute
)

var (
	// The API's rules for a cluster name, which it would otherwise apply
	// after lower-casing and trimming it.
	clusterName   = regexp.MustCompile(`^[a-z][a-z0-9-]*[a-z0-9]$`)
	clusterRegion = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	minorVersion  = regexp.MustCompile(`^\d+\.\d+$`)
)

func newClusterResource() resource.Resource { return &clusterResource{} }

type clusterResource struct{ api *client.ClientWithResponses }

var (
	_ resource.ResourceWithConfigure      = &clusterResource{}
	_ resource.ResourceWithImportState    = &clusterResource{}
	_ resource.ResourceWithValidateConfig = &clusterResource{}
	_ resource.ResourceWithModifyPlan     = &clusterResource{}
)

func (r *clusterResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster"
}

func (r *clusterResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.api = apiClient(req.ProviderData, &resp.Diagnostics)
}

func (r *clusterResource) Schema(ctx context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = clusterResourceSchema(ctx)
}

func clusterResourceSchema(ctx context.Context) schema.Schema {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	nodes := func(description string) schema.Int64Attribute {
		return schema.Int64Attribute{
			Optional:      true,
			Computed:      true,
			Description:   description,
			Validators:    []validator.Int64{int64validator.Between(1, 100)},
			PlanModifiers: []planmodifier.Int64{int64planmodifier.UseStateForUnknown()},
		}
	}
	return schema.Schema{
		Description: "A Kubernetes cluster in Mengi Cloud. Create waits until the cluster runs; a create that fails " +
			"deletes the cluster and reports the reason. The node settings, the maintenance window, the component " +
			"bundle and the DNS credential change in place, and an update waits until Mengi Cloud has applied the " +
			"change. A change that fails or does not finish in time leaves the settings from before it in the " +
			"state, so it shows as a change again and the next update tries it again. Raising `kubernetes_minor` " +
			"by one upgrades the cluster, after any other change. Changing `name`, `organization_id`, " +
			"`cloud_provider`, `region`, `tier`, `cloud_credential_id` or `multi_region` replaces the cluster. " +
			"Shared clusters are not managed by this resource.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Computed:      true,
				Description:   "ID of the cluster, which is also the import ID.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"name": schema.StringAttribute{
				Required: true,
				Description: "Name of the cluster, unique in its organization: 3 to 63 lower-case letters, digits " +
					"and `-`, starting with a letter, ending with a letter or digit, without `--`. Changing it " +
					"replaces the cluster.",
				Validators: []validator.String{
					stringvalidator.LengthBetween(3, 63),
					stringvalidator.RegexMatches(clusterName,
						"must be lower-case letters, digits and '-', starting with a letter and ending with a letter or digit"),
					stringCheck{
						description: "must not contain '--'",
						ok:          func(s string) bool { return !strings.Contains(s, "--") },
					},
				},
				PlanModifiers: replace,
			},
			"organization_id": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "ID of the organization that owns the cluster and is billed for it. Defaults to the " +
					"personal organization of the API key's user. Changing it replaces the cluster.",
				Validators: []validator.String{isUUID()},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
					stringplanmodifier.RequiresReplace(),
				},
			},
			"cloud_provider": schema.StringAttribute{
				Required: true,
				Description: "Cloud provider the cluster runs at: `aws`, `azure`, `gcp`, `hetzner`, `scaleway`, " +
					"`digitalocean` or `thalassa`. Changing it replaces the cluster.",
				Validators: []validator.String{stringvalidator.OneOf(
					"aws", "azure", "gcp", "hetzner", "scaleway", "digitalocean", "thalassa")},
				PlanModifiers: replace,
			},
			"region": schema.StringAttribute{
				Required: true,
				Description: "Region or zone of the cloud provider the cluster runs in, such as `nbg1` or " +
					"`europe-west4`. A multi-region cluster's region is the first of its `region_locations`. " +
					"Changing it replaces the cluster.",
				Validators: []validator.String{stringvalidator.RegexMatches(clusterRegion,
					"must be 1 to 63 lower-case letters, digits and '-', starting and ending with a letter or digit")},
				PlanModifiers: replace,
			},
			"tier": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultClusterTier),
				Description: "`dedicated` or `production`, which runs more nodes, has a load balancer of its own " +
					"and comes with an SLA. Defaults to `dedicated`. Changing it replaces the cluster.",
				Validators:    []validator.String{stringvalidator.OneOf(string(client.Dedicated), string(client.Production))},
				PlanModifiers: replace,
			},
			"cloud_credential_id": schema.StringAttribute{
				Optional: true,
				Description: "ID of a validated cloud credential of `cloud_provider`: the cluster then runs in your " +
					"own cloud account. Unset, it runs in Mengi Cloud's. Changing it replaces the cluster.",
				Validators:    []validator.String{isUUID()},
				PlanModifiers: replace,
			},
			"multi_region": schema.BoolAttribute{
				Optional: true,
				Computed: true,
				Default:  booldefault.StaticBool(false),
				Description: "Whether the worker nodes are spread over several datacenters, `region_locations`. " +
					"Hetzner production clusters only. Defaults to false. Changing it replaces the cluster.",
				PlanModifiers: []planmodifier.Bool{boolplanmodifier.RequiresReplace()},
			},
			"region_locations": schema.ListAttribute{
				Optional:    true,
				ElementType: types.StringType,
				Description: "Datacenters a multi-region cluster's worker nodes are spread over: 1 to 3 of `fsn1`, " +
					"`nbg1` and `hel1`, the first one `region`. Required with `multi_region`. A change moves the " +
					"worker nodes, which may recreate servers.",
				Validators: []validator.List{
					listvalidator.SizeBetween(1, 3),
					listvalidator.UniqueValues(),
					listvalidator.NoNullValues(),
					listvalidator.ValueStringsAre(stringvalidator.OneOf("fsn1", "nbg1", "hel1")),
				},
			},
			"server_type": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Server type of the worker nodes, such as `cx33` on Hetzner. Unset at create, the " +
					"tier's default. A change replaces the worker nodes one at a time.",
				Validators:    []validator.String{stringvalidator.LengthBetween(1, 50)},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"autoscaling_enabled": schema.BoolAttribute{
				Optional:    true,
				Computed:    true,
				Default:     booldefault.StaticBool(false),
				Description: "Whether the number of worker nodes follows the load. Defaults to false.",
			},
			"min_nodes": nodes("Fewest worker nodes, 1 to 100. Needs `autoscaling_enabled`: for a fixed number " +
				"of worker nodes, set `min_nodes` and `max_nodes` both to it. Unset keeps the current value; a " +
				"cluster created with autoscaling gets the tier's default."),
			"max_nodes": nodes("Most worker nodes, 1 to 100, at least `min_nodes`. Needs `autoscaling_enabled`. " +
				"Unset keeps the current value; a cluster created with autoscaling gets the tier's default."),
			"kubernetes_minor": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Description: "Kubernetes minor version, such as `1.36`. Unset at create, the cloud provider's " +
					"default. Setting it to the next minor version upgrades the cluster: one minor version at a " +
					"time, never down. It changes once an upgrade completes.",
				Validators: []validator.String{stringvalidator.RegexMatches(minorVersion,
					"must be a minor version such as 1.36")},
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()},
			},
			"component_bundle_version": schema.StringAttribute{
				Optional: true,
				Computed: true,
				Default:  stringdefault.StaticString(defaultComponentBundle),
				Description: "Release channel of the components Mengi Cloud runs in the cluster, such as its " +
					"ingress and certificates: `stable` or `latest`. Defaults to `stable`.",
				Validators: []validator.String{stringvalidator.OneOf("stable", "latest")},
			},
			"maintenance_weekday": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(defaultMaintenanceWeekday),
				Description: fmt.Sprintf("Day of the week scheduled node updates start on, in UTC, Monday = 0. "+
					"Defaults to %d (Tuesday).", defaultMaintenanceWeekday),
				Validators: []validator.Int64{int64validator.Between(0, 6)},
			},
			"maintenance_hour_utc": schema.Int64Attribute{
				Optional: true,
				Computed: true,
				Default:  int64default.StaticInt64(defaultMaintenanceHourUTC),
				Description: fmt.Sprintf("Hour of the day scheduled node updates start in, in UTC, 0 to 23. "+
					"Defaults to %d.", defaultMaintenanceHourUTC),
				Validators: []validator.Int64{int64validator.Between(0, 23)},
			},
			"dns_credential_id": schema.StringAttribute{
				Optional: true,
				Description: "ID of a validated DNS credential whose domain the cluster manages DNS records in. " +
					"Unset, none: removing it detaches the credential.",
				Validators: []validator.String{isUUID()},
			},
			"status": schema.StringAttribute{
				Computed:    true,
				Description: "Status of the cluster, such as `running`, `upgrading` or `error`.",
			},
			"kubernetes_version": schema.StringAttribute{
				Computed: true,
				Description: "Kubernetes release the cluster was built with or last upgraded to, as its cloud " +
					"provider names it.",
			},
			"egress_ip": schema.StringAttribute{
				Computed:    true,
				Description: "Fixed IP address the cluster's outbound traffic comes from, when it has one.",
			},
			"kubeconfig": schema.StringAttribute{
				Computed:  true,
				Sensitive: true,
				Description: "Kubeconfig with administrator access to the cluster; null until it has one, and " +
					"when the API key's user is not an administrator of the cluster's organization.",
			},
			"endpoint": schema.StringAttribute{
				Computed:    true,
				Sensitive:   true,
				Description: "URL of the cluster's Kubernetes API server, from `kubeconfig`.",
			},
		},
		Blocks: map[string]schema.Block{
			"timeouts": describedBlock("How long a create, an update and a delete wait for Mengi Cloud, each as a "+
				"duration such as `90m`.", timeouts.Block(ctx, timeouts.Opts{
				Create: true,
				Update: true,
				Delete: true,
				CreateDescription: "How long a create waits for the cluster to run, such as `90m`. Defaults to " +
					minutes(clusterCreateTimeout) + ".",
				UpdateDescription: "How long an update waits for Mengi Cloud to apply the change and an upgrade. " +
					"Defaults to " + minutes(clusterUpdateTimeout) + ". Mengi Cloud goes on applying a change that " +
					"takes longer, and the next update waits for it again.",
				DeleteDescription: "How long a delete waits for the cluster to be gone. Defaults to " +
					minutes(clusterDeleteTimeout) + ".",
			})),
		},
	}
}

// describedBlock is the timeouts block with a description, which
// timeouts.Block leaves out.
func describedBlock(description string, b schema.Block) schema.Block {
	block := b.(schema.SingleNestedBlock)
	block.Description = description
	return block
}

// minutes is a timeout as a timeouts block takes it, such as `60m`.
func minutes(d time.Duration) string { return fmt.Sprintf("`%dm`", int(d.Minutes())) }

func (r *clusterResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var config clusterResourceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &config)...)
	if !resp.Diagnostics.HasError() {
		resp.Diagnostics.Append(config.validate()...)
	}
}

// validate refuses, at plan time, settings the API refuses when they are
// applied. A value not known yet passes.
func (m clusterResourceModel) validate() diag.Diagnostics {
	var diags diag.Diagnostics
	if !m.AutoscalingEnabled.IsUnknown() && !m.AutoscalingEnabled.ValueBool() {
		for _, a := range []struct {
			name  string
			value types.Int64
		}{{"min_nodes", m.MinNodes}, {"max_nodes", m.MaxNodes}} {
			if !a.value.IsNull() {
				diags.AddAttributeError(path.Root(a.name), "Needs autoscaling_enabled",
					a.name+" applies to a cluster with autoscaling_enabled = true. For a fixed number of worker "+
						"nodes, turn autoscaling on and set min_nodes and max_nodes both to it.")
			}
		}
	}
	if isSet(m.MinNodes) && isSet(m.MaxNodes) && m.MinNodes.ValueInt64() > m.MaxNodes.ValueInt64() {
		diags.AddAttributeError(path.Root("min_nodes"), "min_nodes above max_nodes",
			fmt.Sprintf("min_nodes (%d) must be at most max_nodes (%d).", m.MinNodes.ValueInt64(), m.MaxNodes.ValueInt64()))
	}
	if m.MultiRegion.IsUnknown() {
		return diags
	}
	if !m.MultiRegion.ValueBool() {
		if !m.RegionLocations.IsNull() {
			diags.AddAttributeError(path.Root("region_locations"), "Needs multi_region",
				"region_locations applies to multi-region clusters only: set multi_region = true, or leave "+
					"region_locations out.")
		}
		return diags
	}
	tier := m.Tier
	if tier.IsNull() {
		tier = types.StringValue(defaultClusterTier)
	}
	if (!tier.IsUnknown() && tier.ValueString() != string(client.Production)) ||
		(!m.CloudProvider.IsUnknown() && m.CloudProvider.ValueString() != "hetzner") {
		diags.AddAttributeError(path.Root("multi_region"), "Multi-region needs a Hetzner production cluster",
			"multi_region applies to clusters with cloud_provider = \"hetzner\" and tier = \"production\".")
	}
	switch {
	case m.RegionLocations.IsNull():
		diags.AddAttributeError(path.Root("region_locations"), "Missing region_locations",
			"A multi-region cluster spreads its worker nodes over region_locations: set them.")
	case isSet(m.RegionLocations) && len(m.RegionLocations.Elements()) > 0 && isSet(m.Region):
		first, ok := m.RegionLocations.Elements()[0].(types.String)
		if ok && isSet(first) && first.ValueString() != m.Region.ValueString() {
			diags.AddAttributeError(path.Root("region"), "Region is not the first location",
				fmt.Sprintf("A multi-region cluster's region is its first location: set region to %q, or put %q "+
					"first in region_locations.", first.ValueString(), m.Region.ValueString()))
		}
	}
	return diags
}

// ModifyPlan refuses a kubernetes_minor the cluster cannot move to in one
// apply, before anything else of the change is applied. A plan that
// replaces the cluster creates a new one, whose version the API checks.
func (r *clusterResource) ModifyPlan(ctx context.Context, req resource.ModifyPlanRequest, resp *resource.ModifyPlanResponse) {
	if req.State.Raw.IsNull() || req.Plan.Raw.IsNull() {
		return
	}
	var plan, state clusterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() || plan.replaces(state) || !isSet(plan.KubernetesMinor) ||
		plan.KubernetesMinor.Equal(state.KubernetesMinor) {
		return
	}
	if problem := minorStepProblem(state.KubernetesVersion.ValueString(), plan.KubernetesMinor.ValueString()); problem != "" {
		resp.Diagnostics.AddAttributeError(path.Root("kubernetes_minor"), "Cannot move to this Kubernetes version",
			problem)
	}
}

func (r *clusterResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan clusterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	createTimeout, diags := plan.Timeouts.Create(ctx, clusterCreateTimeout)
	resp.Diagnostics.Append(diags...)
	deleteTimeout, diags := plan.Timeouts.Delete(ctx, clusterDeleteTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	rsp, err := r.api.CreateClusterApiV1ClustersPost(ctx, plan.createRequest())
	created, err := readAccepted("create cluster", http.StatusOK, rsp, err,
		func(c *client.ClusterResponse) bool { return c.Id != uuid.Nil })
	var unconfirmed *unconfirmedCreate
	switch {
	case errors.As(err, &unconfirmed):
		// Without its ID the provider can neither wait for it nor delete it.
		resp.Diagnostics.AddError("Cluster may exist without being in the state",
			fmt.Sprintf("Creating the cluster %q: %s.\n\nLook for it in Mengi Cloud, then import it or delete it "+
				"before applying again.", plan.Name.ValueString(), err))
		return
	case err != nil:
		resp.Diagnostics.AddError("Cannot create the cluster", err.Error())
		return
	}
	what := fmt.Sprintf("cluster %q (%s)", created.Name, created.Id)
	deadline := time.Now().Add(createTimeout)
	c, err := waitForCluster(ctx, r.api, created.Id, what, clusterRunning, createTimeout)
	if err == nil {
		c, err = r.setAfterCreate(ctx, plan, c, what, deadline, createTimeout)
	}
	if err == nil {
		kubeconfig, err := getKubeconfig(ctx, r.api, created.Id)
		if err != nil {
			// The cluster runs: the next refresh reads its kubeconfig.
			resp.Diagnostics.AddWarning("Cannot read the cluster's kubeconfig",
				fmt.Sprintf("The cluster %q runs, but reading its kubeconfig failed: %s. The next refresh reads it.",
					created.Name, err))
		}
		state := clusterResourceFromAPI(c, kubeconfig, nil)
		state.Timeouts = plan.Timeouts
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		return
	}
	// Delete what failed, even while Terraform is being interrupted, so that
	// a failed apply leaves nothing behind to be billed or to take the name
	// the next attempt needs.
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteTimeout)
	defer cancel()
	if cleanupErr := deleteCluster(cleanupCtx, r.api, created.Id, what, deleteTimeout); cleanupErr != nil {
		if c == nil {
			c = created
		}
		// Saved with the error, Terraform marks it tainted: the next apply
		// replaces it.
		state := clusterResourceFromAPI(c, "", nil)
		state.Timeouts = plan.Timeouts
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		resp.Diagnostics.AddError("Cluster failed and could not be deleted",
			fmt.Sprintf("%s.\n\nDeleting it failed too: %s.\n\nIt is in the state as tainted, so the next apply "+
				"replaces it.", err, cleanupErr))
		return
	}
	resp.Diagnostics.AddError("Cluster failed and was deleted",
		fmt.Sprintf("%s.\n\nThe cluster was deleted, so nothing is left behind. Fix the cause and apply again.", err))
}

// setAfterCreate sets what a create cannot, the maintenance window and the
// DNS credential, on the running cluster c, where the plan's differ from
// c's, and waits until that change is applied: until deadline, the end of
// the create's timeout.
func (r *clusterResource) setAfterCreate(ctx context.Context, plan clusterResourceModel, c *client.ClusterResponse,
	what string, deadline time.Time, timeout time.Duration) (*client.ClusterResponse, error) {
	cur := clusterResourceFromAPI(c, "", nil)
	want := cur
	want.MaintenanceWeekday, want.MaintenanceHourUTC = plan.MaintenanceWeekday, plan.MaintenanceHourUTC
	want.DNSCredentialID = plan.DNSCredentialID
	change, changed := settingsChange(want, cur)
	if !changed {
		return c, nil
	}
	answer, err := r.patch(ctx, c.Id, change)
	if err != nil {
		return c, err
	}
	return waitForChange(ctx, r.api, c.Id, what, generation(answer), deadline, timeout)
}

func (r *clusterResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var state clusterResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	id := uuid.MustParse(state.ID.ValueString())
	c, gone, err := getCluster(ctx, r.api, id)
	if err != nil {
		resp.Diagnostics.AddError("Cannot read the cluster", err.Error())
		return
	}
	// A cluster being deleted is on its way out: the next plan creates it
	// again rather than updating it, which the API would refuse.
	if gone || c.Status == client.ClusterStatusDeleting {
		resp.State.RemoveResource(ctx)
		return
	}
	kubeconfig, err := getKubeconfig(ctx, r.api, id)
	if err != nil {
		kubeconfig = state.Kubeconfig.ValueString()
		resp.Diagnostics.AddWarning("Cannot read the cluster's kubeconfig",
			fmt.Sprintf("Reading the kubeconfig of the cluster %q failed: %s. The state keeps the one from before; "+
				"the next refresh reads it again.", c.Name, err))
	}
	// Right after an import the state holds only the ID: there is no
	// applied state to keep, so everything comes from the API.
	applied := &state
	if state.Name.IsNull() {
		applied = nil
		// The tier cannot be configured as shared, so the next plan would
		// replace, that is delete, the cluster.
		if c.Tier == client.Shared {
			resp.Diagnostics.AddError("Cannot import the cluster",
				fmt.Sprintf("The cluster %q is a shared cluster, which this resource does not manage: "+
					"it can only be read.", c.Name))
			return
		}
	}
	read := clusterResourceFromAPI(c, kubeconfig, applied)
	read.Timeouts = state.Timeouts
	resp.Diagnostics.Append(resp.State.Set(ctx, read)...)
}

// Update first applies the settings, then an upgrade: the API refuses an
// upgrade together with other changes. Everything it sends follows from the
// cluster as read, so an apply that stopped anywhere, on a timeout, an
// interrupt or a failed change, carries on with the next one: a pending
// change is waited for, a failed one queued again and a new one sent.
func (r *clusterResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, prior clusterResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &prior)...)
	if resp.Diagnostics.HasError() {
		return
	}
	updateTimeout, diags := plan.Timeouts.Update(ctx, clusterUpdateTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	deadline := time.Now().Add(updateTimeout)
	id := uuid.MustParse(prior.ID.ValueString())
	what := fmt.Sprintf("cluster %q (%s)", prior.Name.ValueString(), id)
	applied := prior
	var latest *client.ClusterResponse
	// retrying: failed steps are being queued again. A retry that succeeds
	// clears the failure of the steps not yet queued, so the API's values
	// say nothing of them until they are.
	retrying := false
	// fail saves what the cluster runs: the framework would save the plan.
	fail := func(err error) {
		state := applied
		if latest != nil {
			state = clusterResourceFromAPI(latest, prior.Kubeconfig.ValueString(), &applied)
			if retrying {
				state.clusterStepValues = applied.clusterStepValues
			}
		}
		state.Timeouts = plan.Timeouts
		resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
		resp.Diagnostics.AddError("Cannot update the cluster", changeErrorDetail(err))
	}
	// wait waits for generation, keeping the last cluster read.
	wait := func(generation int) error {
		c, err := waitForChange(ctx, r.api, id, what, generation, deadline, updateTimeout)
		if c != nil {
			latest = c
		}
		return err
	}

	c, gone, err := getCluster(ctx, r.api, id)
	if err == nil && gone {
		err = fmt.Errorf("%s is gone", what)
	}
	if err != nil {
		fail(err)
		return
	}
	latest = c
	// A change still being applied, from an apply that stopped waiting, is
	// waited for first: its result decides what this apply sends, and a
	// change sent now would clear its failure. A failure is queued again.
	if observedGeneration(c) < generation(c) {
		if err := wait(generation(c)); err != nil && !errors.As(err, new(*changeFailed)) {
			fail(err)
			return
		}
		c = latest
	}
	// What the cluster runs: the API's values once its changes are settled,
	// which may be newer than the state's when they were made elsewhere.
	applied = clusterResourceFromAPI(c, prior.Kubeconfig.ValueString(), &prior)
	cur := clusterResourceFromAPI(c, "", nil)
	change, changed := settingsChange(plan, cur)
	requeue := failedSteps(plan, cur, applied, c.UpdateError.GetOrEmpty() != "")
	// Failed changes first, one at a time and each applied before anything
	// else is sent: the API forgets a failure at the next change, and with
	// it that the cluster still runs the settings from before.
	retrying = len(requeue) > 0
	for _, step := range requeue {
		answer, err := step.requeue(ctx, r.api, id, latest)
		if err != nil {
			fail(err)
			return
		}
		latest = answer
		if err := wait(generation(answer)); err != nil {
			fail(err)
			return
		}
		step.take(&applied.clusterStepValues, clusterResourceFromAPI(latest, "", nil).clusterStepValues)
	}
	retrying = false
	if changed {
		answer, err := r.patch(ctx, id, change)
		if err != nil {
			fail(err)
			return
		}
		latest = answer
		if err := wait(generation(answer)); err != nil {
			fail(err)
			return
		}
		applied = clusterResourceFromAPI(latest, prior.Kubeconfig.ValueString(), nil)
	}

	if isSet(plan.KubernetesMinor) && plan.KubernetesMinor.ValueString() != latest.KubernetesMinor.GetOrEmpty() {
		answer, err := r.patch(ctx, id, client.ClusterUpdate{
			KubernetesMinor: nullable.NewNullableWithValue(plan.KubernetesMinor.ValueString()),
		})
		if err != nil {
			fail(err)
			return
		}
		latest = answer
		if err := wait(generation(answer)); err != nil {
			fail(err)
			return
		}
	}

	kubeconfig, err := getKubeconfig(ctx, r.api, id)
	if err != nil {
		kubeconfig = prior.Kubeconfig.ValueString()
		resp.Diagnostics.AddWarning("Cannot read the cluster's kubeconfig",
			fmt.Sprintf("The change is applied, but reading the kubeconfig failed: %s. The state keeps the one "+
				"from before; the next refresh reads it again.", err))
	}
	state := clusterResourceFromAPI(latest, kubeconfig, nil)
	state.Timeouts = plan.Timeouts
	resp.Diagnostics.Append(resp.State.Set(ctx, state)...)
}

// patch sends a change of the cluster's settings; the answer has the
// generation the change got.
func (r *clusterResource) patch(ctx context.Context, id uuid.UUID, change client.ClusterUpdate) (*client.ClusterResponse, error) {
	out, err := r.api.UpdateClusterApiV1ClustersClusterIdPatchWithResponse(ctx, id, change)
	if err != nil {
		return nil, err
	}
	return clusterAnswer("update cluster", out.StatusCode(), out.Body, out.JSON200)
}

func (r *clusterResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var state clusterResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}
	deleteTimeout, diags := state.Timeouts.Delete(ctx, clusterDeleteTimeout)
	resp.Diagnostics.Append(diags...)
	if resp.Diagnostics.HasError() {
		return
	}
	what := fmt.Sprintf("cluster %q (%s)", state.Name.ValueString(), state.ID.ValueString())
	if err := deleteCluster(ctx, r.api, uuid.MustParse(state.ID.ValueString()), what, deleteTimeout); err != nil {
		resp.Diagnostics.AddError("Cannot delete the cluster", err.Error())
	}
}

func (r *clusterResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if !uuidPattern.MatchString(req.ID) {
		resp.Diagnostics.AddError("Invalid import ID",
			fmt.Sprintf("Import a cluster by its ID, a UUID in lower case; got %q.", req.ID))
		return
	}
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

// waitForCluster polls the cluster until t is reached or cannot be, and
// returns the last response read (nil once it is gone).
func waitForCluster(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string,
	t target, timeout time.Duration) (*client.ClusterResponse, error) {
	var last *client.ClusterResponse
	_, err := waitFor(ctx, what, t, timeout, pollInterval, func(ctx context.Context) (observation, error) {
		c, gone, err := getCluster(ctx, api, id)
		if err != nil || gone {
			return observation{gone: gone}, err
		}
		last = c
		return observation{status: string(c.Status), detail: c.ErrorMessage.GetOrEmpty()}, nil
	})
	return last, err
}

// changeFailed is a change of the cluster's settings Mengi Cloud could not
// apply. The cluster keeps running. The reason is the API's, a sentence
// that says what failed.
type changeFailed struct{ reason string }

func (e *changeFailed) Error() string { return strings.TrimSuffix(e.reason, ".") }

// changeNotDone is a change still being applied when the wait for it ended.
type changeNotDone struct {
	generation, observed int
	timeout              time.Duration
}

func (e *changeNotDone) Error() string {
	return fmt.Sprintf("Mengi Cloud has not finished applying the change (generation %d, applied up to %d) within %s",
		e.generation, e.observed, e.timeout)
}

// changeStatus is how far the change that got generation is, as the target
// clusterUpToDate reads it.
func changeStatus(c *client.ClusterResponse, generation int) string {
	switch {
	case c.Status == client.ClusterStatusDeleting:
		return string(c.Status)
	case observedGeneration(c) < generation:
		return changeApplying
	case c.UpdateError.GetOrEmpty() != "":
		return changeNotApplied
	}
	return changeApplied
}

// waitForChange waits until every change of the cluster's settings up to
// generation is applied, and returns the last response read. It waits
// until deadline, the end of the apply's timeout, which errors name. A
// change that failed is a *changeFailed, one still going on at the
// deadline a *changeNotDone.
func waitForChange(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string,
	generation int, deadline time.Time, timeout time.Duration) (*client.ClusterResponse, error) {
	var last *client.ClusterResponse
	_, err := waitFor(ctx, what, clusterUpToDate, time.Until(deadline), pollInterval, func(ctx context.Context) (observation, error) {
		c, gone, err := getCluster(ctx, api, id)
		if err != nil || gone {
			return observation{gone: gone}, err
		}
		last = c
		return observation{status: changeStatus(c, generation)}, nil
	})
	if err == nil || last == nil {
		return last, err
	}
	switch status := changeStatus(last, generation); {
	case status == changeNotApplied:
		return last, &changeFailed{reason: last.UpdateError.GetOrEmpty()}
	case status == changeApplying && ctx.Err() == nil && !time.Now().Before(deadline):
		return last, &changeNotDone{generation: generation, observed: observedGeneration(last), timeout: timeout}
	}
	return last, err
}

// changeErrorDetail explains a failed update: what failed and what the
// next apply does about it.
func changeErrorDetail(err error) string {
	var failed *changeFailed
	var notDone *changeNotDone
	switch {
	case errors.As(err, &failed):
		return err.Error() + ".\n\nThe state keeps the settings from before the change, so the next plan shows it " +
			"again; apply again to retry."
	case errors.As(err, &notDone):
		return err.Error() + ". It goes on applying it.\n\nThe state keeps the settings from before the change, so " +
			"the next plan shows it again; apply again to keep waiting."
	}
	return err.Error()
}

// deleteCluster deletes the cluster and waits until the API has removed
// it. Deleting one that is already gone succeeds.
func deleteCluster(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, what string,
	timeout time.Duration) error {
	out, err := api.DeleteClusterApiV1ClustersClusterIdDeleteWithResponse(ctx, id)
	switch {
	case err != nil:
		return err
	case out.StatusCode() == http.StatusNotFound:
		return nil
	case out.StatusCode() != http.StatusOK:
		return apiError("delete cluster", out.StatusCode(), out.Body)
	}
	_, err = waitForCluster(ctx, api, id, what, clusterDeleted, timeout)
	return err
}
