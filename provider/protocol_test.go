package provider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
)

// These tests drive the provider through the protocol Terraform speaks to
// it, without Terraform and without the API: what they check is what a user
// sees in `terraform validate` and in the registry docs.

func protocolServer(t *testing.T) tfprotov6.ProviderServer {
	t.Helper()
	server, err := providerserver.NewProtocol6WithError(New("test")())()
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func providerSchemas(t *testing.T) *tfprotov6.GetProviderSchemaResponse {
	t.Helper()
	resp, err := protocolServer(t).GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		t.Errorf("schema diagnostic: %s: %s", d.Summary, d.Detail)
	}
	return resp
}

// TestEveryAttributeIsDescribed guards the registry docs: tfplugindocs
// writes an attribute without a description as a bare name.
func TestEveryAttributeIsDescribed(t *testing.T) {
	resp := providerSchemas(t)
	schemas := map[string]*tfprotov6.Schema{"provider": resp.Provider}
	for name, s := range resp.ResourceSchemas {
		schemas["resource "+name] = s
	}
	for name, s := range resp.DataSourceSchemas {
		schemas["data source "+name] = s
	}
	// Named rather than counted, so that resources added alongside keep it
	// passing.
	for _, name := range []string{"mengi_secret", "mengi_deployment", "mengi_cluster", "mengi_database"} {
		if resp.ResourceSchemas[name] == nil {
			t.Fatalf("resource %s has no schema", name)
		}
	}
	if len(resp.DataSourceSchemas) != 4 {
		t.Fatalf("got %d data sources; want 4", len(resp.DataSourceSchemas))
	}
	for name, s := range schemas {
		if strings.TrimSpace(s.Block.Description) == "" {
			t.Errorf("%s has no description", name)
		}
		for _, a := range s.Block.Attributes {
			checkDescribed(t, name+"."+a.Name, a)
		}
	}
}

func checkDescribed(t *testing.T, where string, a *tfprotov6.SchemaAttribute) {
	if strings.TrimSpace(a.Description) == "" {
		t.Errorf("%s has no description", where)
	}
	if a.NestedType != nil {
		for _, nested := range a.NestedType.Attributes {
			checkDescribed(t, where+"."+nested.Name, nested)
		}
	}
}

// validateResource validates a resource configuration the way Terraform
// does before planning; attributes left out of config are null.
func validateResource(t *testing.T, typeName string, config map[string]any) []*tfprotov6.Diagnostic {
	t.Helper()
	server := protocolServer(t)
	s := providerSchemas(t).ResourceSchemas[typeName]
	value := configValue(t, typeName, s.ValueType(), config)
	resp, err := server.ValidateResourceConfig(context.Background(), &tfprotov6.ValidateResourceConfigRequest{
		TypeName:           typeName,
		Config:             dynamicValue(t, s.ValueType(), value),
		ClientCapabilities: &tfprotov6.ValidateResourceConfigClientCapabilities{WriteOnlyAttributesAllowed: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp.Diagnostics
}

func validateDataSource(t *testing.T, typeName string, config map[string]any) []*tfprotov6.Diagnostic {
	t.Helper()
	server := protocolServer(t)
	s := providerSchemas(t).DataSourceSchemas[typeName]
	value := configValue(t, typeName, s.ValueType(), config)
	resp, err := server.ValidateDataResourceConfig(context.Background(), &tfprotov6.ValidateDataResourceConfigRequest{
		TypeName: typeName,
		Config:   dynamicValue(t, s.ValueType(), value),
	})
	if err != nil {
		t.Fatal(err)
	}
	return resp.Diagnostics
}

func dynamicValue(t *testing.T, typ tftypes.Type, v tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	dv, err := tfprotov6.NewDynamicValue(typ, v)
	if err != nil {
		t.Fatal(err)
	}
	return &dv
}

// unknown stands for a value not known until apply, such as another
// resource's computed attribute.
type unknown struct{}

// configValue builds a configuration of type typ from Go values: string,
// int, float64, bool, []any, map[string]any, unknown{} or nil (null).
func configValue(t *testing.T, where string, typ tftypes.Type, v any) tftypes.Value {
	t.Helper()
	switch v.(type) {
	case nil:
		return tftypes.NewValue(typ, nil)
	case unknown:
		return tftypes.NewValue(typ, tftypes.UnknownValue)
	}
	switch typ := typ.(type) {
	case tftypes.Object:
		given, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("%s: want a map[string]any, got %T", where, v)
		}
		for name := range given {
			if _, ok := typ.AttributeTypes[name]; !ok {
				t.Fatalf("%s has no attribute %q", where, name)
			}
		}
		values := make(map[string]tftypes.Value, len(typ.AttributeTypes))
		for name, attrType := range typ.AttributeTypes {
			values[name] = configValue(t, where+"."+name, attrType, given[name])
		}
		return tftypes.NewValue(typ, values)
	case tftypes.List:
		items, ok := v.([]any)
		if !ok {
			t.Fatalf("%s: want a []any, got %T", where, v)
		}
		values := make([]tftypes.Value, len(items))
		for i, item := range items {
			values[i] = configValue(t, where, typ.ElementType, item)
		}
		return tftypes.NewValue(typ, values)
	}
	return tftypes.NewValue(typ, v)
}

// errorsAt returns the summaries of the errors on the attribute name (a
// top-level one, or an attribute nested anywhere under it); name "" means
// errors anywhere.
func errorsAt(diags []*tfprotov6.Diagnostic, name string) []string {
	var found []string
	for _, d := range diags {
		if d.Severity != tfprotov6.DiagnosticSeverityError {
			continue
		}
		if name == "" || (d.Attribute != nil && len(d.Attribute.Steps()) > 0 &&
			d.Attribute.Steps()[0] == tftypes.AttributeName(name)) {
			found = append(found, d.Summary+": "+d.Detail)
		}
	}
	return found
}

// configuredProvider returns the provider, configured to talk to the API at
// apiURL, and its schemas.
func configuredProvider(t *testing.T, apiURL string) (tfprotov6.ProviderServer, *tfprotov6.GetProviderSchemaResponse) {
	t.Helper()
	server := protocolServer(t)
	schemas := providerSchemas(t)
	providerType := schemas.Provider.ValueType()
	configured, err := server.ConfigureProvider(context.Background(), &tfprotov6.ConfigureProviderRequest{
		Config: dynamicValue(t, providerType, configValue(t, "provider", providerType,
			map[string]any{"api_url": apiURL, "api_key": "test-key"})),
	})
	if err != nil {
		t.Fatal(err)
	}
	if errs := errorsAt(configured.Diagnostics, ""); len(errs) > 0 {
		t.Fatalf("configure: %v", errs)
	}
	return server, schemas
}

// stateAttributes returns the attributes of a state the provider answered
// with; nil when it is null, as after a delete or a read that found nothing.
func stateAttributes(t *testing.T, typ tftypes.Type, state *tfprotov6.DynamicValue) map[string]tftypes.Value {
	t.Helper()
	if state == nil {
		return nil
	}
	v, err := state.Unmarshal(typ)
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]tftypes.Value
	if !v.IsNull() {
		if err := v.As(&attrs); err != nil {
			t.Fatal(err)
		}
	}
	return attrs
}

// readResource refreshes a typeName resource whose state holds attrs, as a
// plan does, with the provider talking to the API at apiURL. It returns the
// attributes of the state the read saves (nil when it removed the resource)
// and the read's diagnostics.
func readResource(t *testing.T, apiURL, typeName string, attrs map[string]any) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	t.Helper()
	server, schemas := configuredProvider(t, apiURL)
	typ := schemas.ResourceSchemas[typeName].ValueType()
	read, err := server.ReadResource(context.Background(), &tfprotov6.ReadResourceRequest{
		TypeName: typeName, CurrentState: dynamicValue(t, typ, configValue(t, typeName, typ, attrs)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return stateAttributes(t, typ, read.NewState), read.Diagnostics
}

// destroyResource destroys a typeName resource whose state holds attrs, as
// `terraform destroy` does, with the provider talking to the API at apiURL.
// It returns the attributes of the state the apply leaves (nil when the
// resource is gone from it) and the apply's diagnostics.
func destroyResource(t *testing.T, apiURL, typeName string, attrs map[string]any) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	t.Helper()
	server, schemas := configuredProvider(t, apiURL)
	typ := schemas.ResourceSchemas[typeName].ValueType()
	none := dynamicValue(t, typ, tftypes.NewValue(typ, nil))
	applied, err := server.ApplyResourceChange(context.Background(), &tfprotov6.ApplyResourceChangeRequest{
		TypeName:     typeName,
		PriorState:   dynamicValue(t, typ, configValue(t, typeName, typ, attrs)),
		PlannedState: none,
		Config:       none,
	})
	if err != nil {
		t.Fatal(err)
	}
	return stateAttributes(t, typ, applied.NewState), applied.Diagnostics
}

// createResource plans and applies a create of typeName the way Terraform
// does, with the provider talking to the API at apiURL. It returns the new
// state's attributes (nil when the apply saved none) and the diagnostics of
// the apply.
func createResource(t *testing.T, apiURL, typeName string, config map[string]any) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	t.Helper()
	ctx := context.Background()
	server, schemas := configuredProvider(t, apiURL)
	typ := schemas.ResourceSchemas[typeName].ValueType()
	cfg := dynamicValue(t, typ, configValue(t, typeName, typ, config))
	none := dynamicValue(t, typ, tftypes.NewValue(typ, nil))
	plan, err := server.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
		TypeName: typeName, PriorState: none, ProposedNewState: cfg, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	if errs := errorsAt(plan.Diagnostics, ""); len(errs) > 0 {
		t.Fatalf("plan: %v", errs)
	}
	applied, err := server.ApplyResourceChange(ctx, &tfprotov6.ApplyResourceChangeRequest{
		TypeName: typeName, PriorState: none, PlannedState: plan.PlannedState, Config: cfg,
	})
	if err != nil {
		t.Fatal(err)
	}
	return stateAttributes(t, typ, applied.NewState), applied.Diagnostics
}

// importResource imports typeName by id and reads it, as `terraform import`
// does, with the provider talking to the API at apiURL. It returns the
// attributes of the state the read saves.
func importResource(t *testing.T, apiURL, typeName, id string) map[string]tftypes.Value {
	t.Helper()
	ctx := context.Background()
	server, schemas := configuredProvider(t, apiURL)
	imported, err := server.ImportResourceState(ctx, &tfprotov6.ImportResourceStateRequest{TypeName: typeName, ID: id})
	if err != nil {
		t.Fatal(err)
	}
	if errs := errorsAt(imported.Diagnostics, ""); len(errs) > 0 || len(imported.ImportedResources) != 1 {
		t.Fatalf("import: %v, %d resources", errs, len(imported.ImportedResources))
	}
	read, err := server.ReadResource(ctx, &tfprotov6.ReadResourceRequest{
		TypeName:     typeName,
		CurrentState: imported.ImportedResources[0].State,
		Private:      imported.ImportedResources[0].Private,
	})
	if err != nil {
		t.Fatal(err)
	}
	if errs := errorsAt(read.Diagnostics, ""); len(errs) > 0 {
		t.Fatalf("read: %v", errs)
	}
	state, err := read.NewState.Unmarshal(schemas.ResourceSchemas[typeName].ValueType())
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]tftypes.Value
	if err := state.As(&attrs); err != nil {
		t.Fatal(err)
	}
	return attrs
}

// recordingAPI is a fake API that answers with a handler and records the
// requests it gets.
type recordingAPI struct {
	*httptest.Server
	mu       sync.Mutex
	requests []string // "METHOD /path?query"
}

func newRecordingAPI(t *testing.T, handler http.Handler) *recordingAPI {
	api := &recordingAPI{}
	api.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		api.mu.Lock()
		api.requests = append(api.requests, r.Method+" "+r.URL.RequestURI())
		api.mu.Unlock()
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(api.Close)
	return api
}

// all returns the requests the API got, in order.
func (a *recordingAPI) all() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

func (a *recordingAPI) got(request string) bool { return slices.Contains(a.all(), request) }

// cutOff answers a create with HTTP 201 and a body that ends before its
// Content-Length says, as when the connection drops in the middle of it.
func cutOff(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", "1000")
	w.WriteHeader(http.StatusCreated)
	fmt.Fprint(w, `{"id": "`)
}
