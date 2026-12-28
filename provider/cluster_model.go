package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/hashicorp/terraform-plugin-framework-timeouts/resource/timeouts"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/oapi-codegen/nullable"
	"gopkg.in/yaml.v3"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// clusterResourceModel is a cluster as the mengi_cluster resource shows it.
type clusterResourceModel struct {
	ID                 types.String `tfsdk:"id"`
	Name               types.String `tfsdk:"name"`
	OrganizationID     types.String `tfsdk:"organization_id"`
	CloudProvider      types.String `tfsdk:"cloud_provider"`
	Region             types.String `tfsdk:"region"`
	Tier               types.String `tfsdk:"tier"`
	CloudCredentialID  types.String `tfsdk:"cloud_credential_id"`
	MultiRegion        types.Bool   `tfsdk:"multi_region"`
	KubernetesMinor    types.String `tfsdk:"kubernetes_minor"`
	MaintenanceWeekday types.Int64  `tfsdk:"maintenance_weekday"`
	MaintenanceHourUTC types.Int64  `tfsdk:"maintenance_hour_utc"`
	clusterStepValues
	Status            types.String   `tfsdk:"status"`
	KubernetesVersion types.String   `tfsdk:"kubernetes_version"`
	EgressIP          types.String   `tfsdk:"egress_ip"`
	Kubeconfig        types.String   `tfsdk:"kubeconfig"`
	Endpoint          types.String   `tfsdk:"endpoint"`
	Timeouts          timeouts.Value `tfsdk:"timeouts"`
}

// clusterStepValues are the settings a job applies after the API stored
// them. A change that is still pending, or failed, leaves the API holding
// values the cluster does not run.
type clusterStepValues struct {
	AutoscalingEnabled     types.Bool   `tfsdk:"autoscaling_enabled"`
	MinNodes               types.Int64  `tfsdk:"min_nodes"`
	MaxNodes               types.Int64  `tfsdk:"max_nodes"`
	ServerType             types.String `tfsdk:"server_type"`
	RegionLocations        types.List   `tfsdk:"region_locations"`
	ComponentBundleVersion types.String `tfsdk:"component_bundle_version"`
	DNSCredentialID        types.String `tfsdk:"dns_credential_id"`
}

// The API's defaults for a new cluster. The schema sends them, so a setting
// reads back as it was planned.
const (
	defaultClusterTier        = "dedicated"
	defaultComponentBundle    = "stable"
	defaultMaintenanceWeekday = 1 // Tuesday
	defaultMaintenanceHourUTC = 3
)

// A step is the part of a change one job applies. The API keeps a step's
// new values stored even when the step failed, and a PATCH that sends them
// again changes nothing, so a failed step is queued again through its own
// route, which always queues its job.
type clusterStep struct {
	values  func(clusterStepValues) []attr.Value                // the attributes it applies
	take    func(dst *clusterStepValues, src clusterStepValues) // copies them from src
	requeue func(context.Context, *client.ClientWithResponses, uuid.UUID, *client.ClusterResponse) (*client.ClusterResponse, error)
}

var clusterSteps = []clusterStep{
	{
		values: func(v clusterStepValues) []attr.Value {
			return []attr.Value{v.AutoscalingEnabled, v.MinNodes, v.MaxNodes}
		},
		take: func(dst *clusterStepValues, src clusterStepValues) {
			dst.AutoscalingEnabled, dst.MinNodes, dst.MaxNodes = src.AutoscalingEnabled, src.MinNodes, src.MaxNodes
		},
		requeue: func(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, stored *client.ClusterResponse) (*client.ClusterResponse, error) {
			out, err := api.UpdateClusterAutoscalingApiV1ClustersClusterIdAutoscalingPatchWithResponse(ctx, id,
				client.AutoscalingUpdate{
					AutoscalingEnabled: stored.AutoscalingEnabled != nil && *stored.AutoscalingEnabled,
					MinNodes:           stored.MinNodes,
					MaxNodes:           stored.MaxNodes,
				})
			if err != nil {
				return nil, err
			}
			return clusterAnswer("retry autoscaling change", out.StatusCode(), out.Body, out.JSON200)
		},
	},
	{
		values: func(v clusterStepValues) []attr.Value { return []attr.Value{v.ServerType} },
		take:   func(dst *clusterStepValues, src clusterStepValues) { dst.ServerType = src.ServerType },
		requeue: func(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, _ *client.ClusterResponse) (*client.ClusterResponse, error) {
			out, err := api.RetryClusterServerTypeApiV1ClustersClusterIdServerTypeRetryPostWithResponse(ctx, id)
			if err != nil {
				return nil, err
			}
			return clusterAnswer("retry server type change", out.StatusCode(), out.Body, out.JSON200)
		},
	},
	{
		values: func(v clusterStepValues) []attr.Value { return []attr.Value{v.RegionLocations} },
		take:   func(dst *clusterStepValues, src clusterStepValues) { dst.RegionLocations = src.RegionLocations },
		requeue: func(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, stored *client.ClusterResponse) (*client.ClusterResponse, error) {
			out, err := api.UpdateClusterRegionLocationsApiV1ClustersClusterIdRegionLocationsPatchWithResponse(ctx, id,
				client.RegionLocationsUpdate{RegionLocations: stored.RegionLocations.GetOrEmpty()})
			if err != nil {
				return nil, err
			}
			return clusterAnswer("retry region locations change", out.StatusCode(), out.Body, out.JSON200)
		},
	},
	{
		// The component bundle and the DNS credential are both applied by
		// re-registering the cluster, which the bundle route queues.
		values: func(v clusterStepValues) []attr.Value {
			return []attr.Value{v.ComponentBundleVersion, v.DNSCredentialID}
		},
		take: func(dst *clusterStepValues, src clusterStepValues) {
			dst.ComponentBundleVersion, dst.DNSCredentialID = src.ComponentBundleVersion, src.DNSCredentialID
		},
		requeue: func(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID, stored *client.ClusterResponse) (*client.ClusterResponse, error) {
			out, err := api.UpdateClusterComponentBundleApiV1ClustersClusterIdComponentBundlePatchWithResponse(ctx, id,
				client.ComponentBundleUpdate{Version: componentBundle(stored)})
			if err != nil {
				return nil, err
			}
			return clusterAnswer("retry component bundle change", out.StatusCode(), out.Body, out.JSON200)
		},
	},
}

func clusterAnswer(op string, status int, body []byte, c *client.ClusterResponse) (*client.ClusterResponse, error) {
	if c == nil {
		return nil, apiError(op, status, body)
	}
	return c, nil
}

// clusterSettled reports whether every change of the cluster's settings is
// applied: none pending, none failed.
func clusterSettled(c *client.ClusterResponse) bool {
	return observedGeneration(c) >= generation(c) && c.UpdateError.GetOrEmpty() == ""
}

func generation(c *client.ClusterResponse) int {
	if c.Generation == nil {
		return 0
	}
	return *c.Generation
}

func observedGeneration(c *client.ClusterResponse) int {
	if c.ObservedGeneration == nil {
		return 0
	}
	return *c.ObservedGeneration
}

func componentBundle(c *client.ClusterResponse) string {
	if c.ComponentBundleVersion == nil {
		return defaultComponentBundle
	}
	return *c.ComponentBundleVersion
}

// clusterResourceFromAPI is the cluster c describes, with kubeconfig its
// kubeconfig ("" for none). While a change of c's settings is pending or
// failed, the API holds values the cluster does not run; with applied, the
// state that holds what it runs, the step attributes come from applied
// instead, so that the next plan shows the change again. kubernetes_minor
// always comes from the API: it changes only when an upgrade completes.
// Timeouts are the caller's: the API has none.
func clusterResourceFromAPI(c *client.ClusterResponse, kubeconfig string, applied *clusterResourceModel) clusterResourceModel {
	m := clusterResourceModel{
		ID:                 types.StringValue(c.Id.String()),
		Name:               types.StringValue(c.Name),
		OrganizationID:     uuidString(c.OrganizationId),
		CloudProvider:      types.StringValue(c.Provider),
		Region:             types.StringValue(c.Region),
		Tier:               types.StringValue(string(c.Tier)),
		CloudCredentialID:  uuidString(c.CloudCredentialId),
		MultiRegion:        types.BoolValue(c.MultiRegion != nil && *c.MultiRegion),
		KubernetesMinor:    stringValue(c.KubernetesMinor),
		MaintenanceWeekday: types.Int64Value(intOr(c.MaintenanceWeekday, defaultMaintenanceWeekday)),
		MaintenanceHourUTC: types.Int64Value(intOr(c.MaintenanceHourUtc, defaultMaintenanceHourUTC)),
		clusterStepValues: clusterStepValues{
			AutoscalingEnabled:     types.BoolValue(c.AutoscalingEnabled != nil && *c.AutoscalingEnabled),
			MinNodes:               intValue(c.MinNodes),
			MaxNodes:               intValue(c.MaxNodes),
			ServerType:             stringValue(c.ServerType),
			RegionLocations:        stringList(c.RegionLocations),
			ComponentBundleVersion: types.StringValue(componentBundle(c)),
			DNSCredentialID:        uuidString(c.DnsCredentialId),
		},
		Status:            types.StringValue(string(c.Status)),
		KubernetesVersion: stringValue(c.KubernetesVersion),
		EgressIP:          stringValue(c.EgressIp),
		Kubeconfig:        types.StringNull(),
		Endpoint:          types.StringNull(),
	}
	if kubeconfig != "" {
		m.Kubeconfig = types.StringValue(kubeconfig)
		if server := kubeconfigServer(kubeconfig); server != "" {
			m.Endpoint = types.StringValue(server)
		}
	}
	if applied != nil && !clusterSettled(c) {
		m.clusterStepValues = applied.clusterStepValues
	}
	return m
}

func intOr(v *int, fallback int64) int64 {
	if v == nil {
		return fallback
	}
	return int64(*v)
}

// stringList reads an absent or empty list as null, as the schema refuses
// an empty one.
func stringList(n nullable.Nullable[[]string]) types.List {
	items, err := n.Get()
	if err != nil || len(items) == 0 {
		return types.ListNull(types.StringType)
	}
	values := make([]attr.Value, len(items))
	for i, item := range items {
		values[i] = types.StringValue(item)
	}
	return types.ListValueMust(types.StringType, values)
}

// stringsOf is the items of a known list of strings.
func stringsOf(l types.List) []string {
	items := make([]string, len(l.Elements()))
	for i, item := range l.Elements() {
		items[i] = item.(types.String).ValueString()
	}
	return items
}

// isSet reports whether v is a value a request can send: known and not
// null.
func isSet(v attr.Value) bool { return !v.IsNull() && !v.IsUnknown() }

// Optional request fields from plan values. What is null or not known is
// left out, so that the API's default applies.

func sentString(v types.String) nullable.Nullable[string] {
	if !isSet(v) {
		return nil
	}
	return nullable.NewNullableWithValue(v.ValueString())
}

func sentInt(v types.Int64) nullable.Nullable[int] {
	if !isSet(v) {
		return nil
	}
	return nullable.NewNullableWithValue(int(v.ValueInt64()))
}

func sentBool(v types.Bool) *bool {
	if !isSet(v) {
		return nil
	}
	b := v.ValueBool()
	return &b
}

func sentUUID(v types.String) nullable.Nullable[uuid.UUID] {
	if !isSet(v) {
		return nil
	}
	return nullable.NewNullableWithValue(uuid.MustParse(v.ValueString()))
}

// replaces reports whether the plan m replaces the cluster in state: it
// changes, or may change, an attribute whose schema requires replacing it.
func (m clusterResourceModel) replaces(state clusterResourceModel) bool {
	return !m.Name.Equal(state.Name) || !m.OrganizationID.Equal(state.OrganizationID) ||
		!m.CloudProvider.Equal(state.CloudProvider) || !m.Region.Equal(state.Region) || !m.Tier.Equal(state.Tier) ||
		!m.CloudCredentialID.Equal(state.CloudCredentialID) || !m.MultiRegion.Equal(state.MultiRegion)
}

// createRequest is the new cluster the plan describes. The maintenance
// window and the DNS credential are not part of it: a PATCH sets them once
// the cluster runs.
func (m clusterResourceModel) createRequest() client.ClusterCreate {
	tier := client.ClusterTier(m.Tier.ValueString())
	bundle := client.ClusterCreateComponentBundleVersion(m.ComponentBundleVersion.ValueString())
	multiRegion := m.MultiRegion.ValueBool()
	body := client.ClusterCreate{
		Name:                   m.Name.ValueString(),
		OrganizationId:         sentUUID(m.OrganizationID),
		Provider:               sentString(m.CloudProvider),
		Region:                 sentString(m.Region),
		Tier:                   &tier,
		ServerType:             sentString(m.ServerType),
		KubernetesVersion:      sentString(m.KubernetesMinor),
		ComponentBundleVersion: &bundle,
		AutoscalingEnabled:     sentBool(m.AutoscalingEnabled),
		MinNodes:               sentInt(m.MinNodes),
		MaxNodes:               sentInt(m.MaxNodes),
		MultiRegion:            &multiRegion,
	}
	if isSet(m.RegionLocations) {
		body.RegionLocations = nullable.NewNullableWithValue(stringsOf(m.RegionLocations))
	}
	if isSet(m.CloudCredentialID) {
		byoc := true
		body.UseByoc = &byoc
		body.CloudCredentialId = sentUUID(m.CloudCredentialID)
	}
	return body
}

// settingsChange is the PATCH that takes the settings the API stores, cur,
// to the plan's: every setting whose planned value is known, set and
// different. A null DNS credential is a value too: it detaches the one cur
// has. Changed is false when nothing differs. kubernetes_minor is never
// part of it: an upgrade is refused together with other changes.
func settingsChange(plan, cur clusterResourceModel) (u client.ClusterUpdate, changed bool) {
	differs := func(planned, stored attr.Value) bool {
		d := isSet(planned) && !planned.Equal(stored)
		changed = changed || d
		return d
	}
	if differs(plan.AutoscalingEnabled, cur.AutoscalingEnabled) {
		u.AutoscalingEnabled = nullable.NewNullableWithValue(plan.AutoscalingEnabled.ValueBool())
	}
	if differs(plan.MinNodes, cur.MinNodes) {
		u.MinNodes = sentInt(plan.MinNodes)
	}
	if differs(plan.MaxNodes, cur.MaxNodes) {
		u.MaxNodes = sentInt(plan.MaxNodes)
	}
	if differs(plan.ServerType, cur.ServerType) {
		u.ServerType = sentString(plan.ServerType)
	}
	if differs(plan.RegionLocations, cur.RegionLocations) {
		u.RegionLocations = nullable.NewNullableWithValue(stringsOf(plan.RegionLocations))
	}
	if differs(plan.ComponentBundleVersion, cur.ComponentBundleVersion) {
		u.ComponentBundleVersion = nullable.NewNullableWithValue(
			client.ClusterUpdateComponentBundleVersion(plan.ComponentBundleVersion.ValueString()))
	}
	if differs(plan.MaintenanceWeekday, cur.MaintenanceWeekday) {
		u.MaintenanceWeekday = sentInt(plan.MaintenanceWeekday)
	}
	if differs(plan.MaintenanceHourUTC, cur.MaintenanceHourUTC) {
		u.MaintenanceHourUtc = sentInt(plan.MaintenanceHourUTC)
	}
	if !plan.DNSCredentialID.IsUnknown() && !plan.DNSCredentialID.Equal(cur.DNSCredentialID) {
		changed = true
		u.DnsCredentialId = sentUUID(plan.DNSCredentialID)
		if plan.DNSCredentialID.IsNull() {
			u.DnsCredentialId = nullable.NewNullNullable[uuid.UUID]()
		}
	}
	return u, changed
}

// failedSteps are the steps to queue again for the plan: after a failed
// change, those with a setting the API stores as planned but the state
// does not hold as applied. A step the plan changes another setting of is
// left to the change: its job applies the step as then stored, so queuing
// the obsolete values first could fail again and block the correction.
func failedSteps(plan, cur, applied clusterResourceModel, failed bool) []clusterStep {
	if !failed {
		return nil
	}
	var steps []clusterStep
	for _, step := range clusterSteps {
		planned, stored, held := step.values(plan.clusterStepValues), step.values(cur.clusterStepValues),
			step.values(applied.clusterStepValues)
		retry, corrected := false, false
		for i := range planned {
			if planned[i].IsUnknown() {
				continue
			}
			if planned[i].Equal(stored[i]) {
				retry = retry || !planned[i].Equal(held[i])
			} else {
				corrected = true
			}
		}
		if retry && !corrected {
			steps = append(steps, step)
		}
	}
	return steps
}

// kubeconfigServer is the API server URL of the kubeconfig's current
// context's cluster, or of its first cluster; "" when it has none.
func kubeconfigServer(kubeconfig string) string {
	var k struct {
		CurrentContext string `yaml:"current-context"`
		Contexts       []struct {
			Name    string `yaml:"name"`
			Context struct {
				Cluster string `yaml:"cluster"`
			} `yaml:"context"`
		} `yaml:"contexts"`
		Clusters []struct {
			Name    string `yaml:"name"`
			Cluster struct {
				Server string `yaml:"server"`
			} `yaml:"cluster"`
		} `yaml:"clusters"`
	}
	if yaml.Unmarshal([]byte(kubeconfig), &k) != nil || len(k.Clusters) == 0 {
		return ""
	}
	current := ""
	for _, c := range k.Contexts {
		if c.Name == k.CurrentContext {
			current = c.Context.Cluster
		}
	}
	for _, c := range k.Clusters {
		if c.Name == current {
			return c.Cluster.Server
		}
	}
	return k.Clusters[0].Cluster.Server
}

// kubernetesMinorOf reads the major and minor of a Kubernetes version in
// any form the API writes it: "1.36", "v1.36.5" and longer.
var kubernetesMinorOf = regexp.MustCompile(`^v?(\d+)\.(\d+)(\.|$)`)

func parseMinor(version string) (major, minor int, ok bool) {
	m := kubernetesMinorOf.FindStringSubmatch(version)
	if m == nil {
		return 0, 0, false
	}
	major, errMajor := strconv.Atoi(m[1])
	minor, errMinor := strconv.Atoi(m[2])
	return major, minor, errMajor == nil && errMinor == nil
}

// minorStepProblem says why a cluster that runs Kubernetes running cannot
// be set to the minor target in one apply; "" when it can. The API upgrades
// one minor at a time and never downgrades, and stepping through several
// minors at once would hide a failed step in the middle.
func minorStepProblem(running, target string) string {
	major, minor, ok := parseMinor(running)
	wantMajor, wantMinor, wantOK := parseMinor(target)
	if !ok || !wantOK || (wantMajor == major && (wantMinor == minor || wantMinor == minor+1)) {
		return ""
	}
	if wantMajor < major || (wantMajor == major && wantMinor < minor) {
		return fmt.Sprintf("The cluster runs Kubernetes %d.%d, and Kubernetes cannot be downgraded. Set "+
			"kubernetes_minor to %d.%d, or to %d.%d to upgrade.", major, minor, major, minor, major, minor+1)
	}
	if wantMajor != major {
		return fmt.Sprintf("The cluster runs Kubernetes %d.%d. Upgrade one minor version at a time: set %d.%d first.",
			major, minor, major, minor+1)
	}
	if wantMinor-minor > maxListedMinorSteps {
		return fmt.Sprintf("The cluster runs Kubernetes %d.%d. Upgrade one minor version at a time: set %d.%d, "+
			"apply, then raise it by one minor version per apply up to %d.%d.", major, minor, major, minor+1,
			wantMajor, wantMinor)
	}
	var steps []string
	for m := minor + 1; m <= wantMinor; m++ {
		steps = append(steps, fmt.Sprintf("%d.%d", major, m))
	}
	return fmt.Sprintf("The cluster runs Kubernetes %d.%d. Upgrade one minor version at a time: set %s.",
		major, minor, strings.Join(steps, ", apply, then "))
}

// maxListedMinorSteps is the most upgrade steps minorStepProblem lists one
// by one.
const maxListedMinorSteps = 3

// getCluster reads a cluster; gone means the API answered 404.
func getCluster(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID) (c *client.ClusterResponse, gone bool, err error) {
	out, err := api.GetClusterApiV1ClustersClusterIdGetWithResponse(ctx, id, nil)
	switch {
	case err != nil:
		return nil, false, err
	case out.StatusCode() == http.StatusNotFound:
		return nil, true, nil
	case out.JSON200 == nil:
		return nil, false, apiError("read cluster", out.StatusCode(), out.Body)
	}
	return out.JSON200, false, nil
}

// getKubeconfig reads the cluster's administrator kubeconfig; "" when it
// has none yet, or the API key's user may not have it: only an
// administrator of the cluster's organization may, while any member may
// create and read the cluster.
func getKubeconfig(ctx context.Context, api *client.ClientWithResponses, id uuid.UUID) (string, error) {
	out, err := api.DownloadClusterKubeconfigApiV1ClustersClusterIdKubeconfigGetWithResponse(ctx, id)
	switch {
	case err != nil:
		return "", err
	case out.StatusCode() == http.StatusNotFound, out.StatusCode() == http.StatusForbidden:
		return "", nil
	case out.StatusCode() != http.StatusOK:
		return "", apiError("read kubeconfig", out.StatusCode(), out.Body)
	}
	var file struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(out.Body, &file); err != nil {
		return "", fmt.Errorf("read kubeconfig: the answer cannot be read: %w", err)
	}
	return file.Content, nil
}
