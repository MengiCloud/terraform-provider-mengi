package surface

import (
	"context"
	"slices"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	fwprovider "github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/setplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/provider"
)

func replacing(s Surface, object string) []string {
	var paths []string
	for path, f := range s.Objects[object] {
		if f.Replaces {
			paths = append(paths, path)
		}
	}
	slices.Sort(paths)
	return paths
}

// The resources' descriptions name the arguments whose change replaces
// them; the surface must name the same.
func TestFromProviderFindsWhatReplacesMengiResources(t *testing.T) {
	s, err := FromProvider(context.Background(), provider.New("test")())
	if err != nil {
		t.Fatal(err)
	}
	for object, want := range map[string][]string{
		"resource mengi_deployment": {"cluster_id", "deployment_type", "helm_chart_name", "helm_repo_url"},
		"resource mengi_secret":     {"name", "organization_id"},
	} {
		if got := replacing(s, object); !slices.Equal(got, want) {
			t.Errorf("%s: replaced by %v, want %v", object, got, want)
		}
	}
	if f := s.Objects["resource mengi_secret"]["value_wo"]; f.Output != None || f.Input != Optional || !f.WriteOnly {
		t.Errorf("value_wo is %+v, want a write-only argument", f)
	}
	if f := s.Objects["provider"]["api_key"]; !f.Sensitive {
		t.Errorf("the provider's api_key is %+v, want sensitive", f)
	}
}

// A nested attribute, a block or a collection that replaces the resource is
// found too.
func TestFromProviderFindsNestedReplacements(t *testing.T) {
	s, err := FromProvider(context.Background(), &testProvider{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"disks.device", "network.subnet", "tags", "zone"}
	if got := replacing(s, "resource test_thing"); !slices.Equal(got, want) {
		t.Errorf("replaced by %v, want %v", got, want)
	}
	for path, want := range map[string]Field{
		"disks":         {Type: "list(object)", Input: Optional, Output: Optional},
		"disks.size_gb": {Type: "number", Input: Required, Output: Optional},
		"network":       {Type: "list(block)", Input: Optional, Output: Optional},
		"labels":        {Type: "map(string)", Input: Optional, Output: Optional},
		"id":            {Type: "string", Output: Optional},
	} {
		if got := s.Objects["resource test_thing"][path]; got != want {
			t.Errorf("%s is %+v, want %+v", path, got, want)
		}
	}
}

type testProvider struct{}

func (*testProvider) Metadata(_ context.Context, _ fwprovider.MetadataRequest, resp *fwprovider.MetadataResponse) {
	resp.TypeName = "test"
}

func (*testProvider) Schema(context.Context, fwprovider.SchemaRequest, *fwprovider.SchemaResponse) {}

func (*testProvider) Configure(context.Context, fwprovider.ConfigureRequest, *fwprovider.ConfigureResponse) {
}

func (*testProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{func() resource.Resource { return thing{} }}
}

func (*testProvider) DataSources(context.Context) []func() datasource.DataSource { return nil }

type thing struct{}

func (thing) Metadata(_ context.Context, _ resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = "test_thing"
}

func (thing) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	replace := []planmodifier.String{stringplanmodifier.RequiresReplace()}
	resp.Schema = schema.Schema{
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true,
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"zone":   schema.StringAttribute{Required: true, PlanModifiers: replace},
			"size":   schema.Int64Attribute{Optional: true},
			"labels": schema.MapAttribute{Optional: true, ElementType: types.StringType},
			"tags": schema.SetAttribute{Optional: true, ElementType: types.StringType,
				PlanModifiers: []planmodifier.Set{setplanmodifier.RequiresReplace()}},
			"token": schema.StringAttribute{Optional: true, WriteOnly: true},
			"disks": schema.ListNestedAttribute{Optional: true, NestedObject: schema.NestedAttributeObject{
				Attributes: map[string]schema.Attribute{
					"device":  schema.StringAttribute{Optional: true, PlanModifiers: replace},
					"size_gb": schema.Int64Attribute{Required: true},
				},
			}},
		},
		Blocks: map[string]schema.Block{
			"network": schema.ListNestedBlock{NestedObject: schema.NestedBlockObject{
				Attributes: map[string]schema.Attribute{
					"subnet": schema.StringAttribute{Optional: true, PlanModifiers: replace},
					"mtu":    schema.Int64Attribute{Optional: true},
				},
			}},
		},
	}
}

func (thing) Create(context.Context, resource.CreateRequest, *resource.CreateResponse) {}
func (thing) Read(context.Context, resource.ReadRequest, *resource.ReadResponse)       {}
func (thing) Update(context.Context, resource.UpdateRequest, *resource.UpdateResponse) {}
func (thing) Delete(context.Context, resource.DeleteRequest, *resource.DeleteResponse) {}
