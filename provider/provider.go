// Package provider is the Mengi Cloud Terraform provider. It lives outside
// internal/ so the Pulumi bridge can import it.
package provider

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

const (
	defaultAPIURL  = "https://api.mengi.cloud/api/v1"
	apiPathPrefix  = "/api/v1"
	envAPIURL      = "MENGI_API_URL"
	envAPIKey      = "MENGI_API_KEY"
	requestTimeout = time.Minute
)

// New returns the provider factory; version is the provider's release version.
// Options change how the provider identifies itself to the API.
func New(version string, opts ...Option) func() provider.Provider {
	p := &mengiProvider{version: version}
	for _, opt := range opts {
		opt(p)
	}
	return func() provider.Provider { return p }
}

// Option configures the provider New builds.
type Option func(*mengiProvider)

// WithUserAgent sets the User-Agent the provider sends on every API call,
// used verbatim instead of the default terraform-provider-mengi/<version>
// (+terraform <version>). The Pulumi bridge uses it to identify as
// pulumi-mengi/<version>.
func WithUserAgent(userAgent string) Option {
	return func(p *mengiProvider) { p.userAgent = userAgent }
}

type mengiProvider struct {
	version   string
	userAgent string
}

type providerModel struct {
	APIURL types.String `tfsdk:"api_url"`
	APIKey types.String `tfsdk:"api_key"`
}

func (p *mengiProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "mengi"
	resp.Version = p.version
}

func (p *mengiProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manage Mengi Cloud resources through the Mengi Cloud API.",
		Attributes: map[string]schema.Attribute{
			"api_url": schema.StringAttribute{
				Optional:    true,
				Description: fmt.Sprintf("Base URL of the Mengi Cloud API, ending in %s. It must use https, except on this machine (localhost or a loopback address). Defaults to the %s environment variable, then %s.", apiPathPrefix, envAPIURL, defaultAPIURL),
			},
			"api_key": schema.StringAttribute{
				Optional:    true,
				Sensitive:   true,
				Description: fmt.Sprintf("API key, created under Settings, API Keys. Defaults to the %s environment variable.", envAPIKey),
			},
		},
	}
}

func (p *mengiProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var cfg providerModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if cfg.APIURL.IsUnknown() || cfg.APIKey.IsUnknown() {
		resp.Diagnostics.AddError("Provider settings not known yet",
			"api_url and api_key must be known when the plan is made; they cannot come from a resource that is not created yet.")
		return
	}
	apiURL := firstSet(cfg.APIURL.ValueString(), os.Getenv(envAPIURL), defaultAPIURL)
	apiKey := firstSet(cfg.APIKey.ValueString(), os.Getenv(envAPIKey))
	if apiKey == "" {
		resp.Diagnostics.AddAttributeError(path.Root("api_key"), "Missing API key",
			fmt.Sprintf("Set api_key in the provider block or the %s environment variable.", envAPIKey))
		return
	}
	if _, err := serverURL(apiURL); err != nil {
		resp.Diagnostics.AddAttributeError(path.Root("api_url"), "Invalid API URL", err.Error())
		return
	}
	userAgent := p.userAgent
	if userAgent == "" {
		userAgent = fmt.Sprintf("terraform-provider-mengi/%s (+terraform %s)", p.version, req.TerraformVersion)
	}
	api, err := newClient(apiURL, apiKey, userAgent)
	if err != nil {
		resp.Diagnostics.AddError("Cannot create the API client", err.Error())
		return
	}
	resp.ResourceData, resp.DataSourceData = api, api
}

// newClient returns an API client for the documented API URL (…/api/v1)
// that authenticates with apiKey.
func newClient(apiURL, apiKey, userAgent string) (*client.ClientWithResponses, error) {
	server, err := serverURL(apiURL)
	if err != nil {
		return nil, err
	}
	return client.NewClientWithResponses(server,
		client.WithHTTPClient(&http.Client{Timeout: requestTimeout, CheckRedirect: refuseRedirect}),
		client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
			r.Header.Set("Authorization", "Bearer "+apiKey)
			r.Header.Set("User-Agent", userAgent)
			return nil
		}))
}

// refuseRedirect stops at a redirect, which the API does not send: Go would
// send the request body, a secret's value included, to wherever it points,
// and the API key too when it points to the same host name, whatever the
// port or scheme.
func refuseRedirect(req *http.Request, _ []*http.Request) error {
	return fmt.Errorf("the API redirected to %s; set api_url to the URL the API answers on", req.URL.Redacted())
}

// serverURL turns the documented API URL (…/api/v1) into the generated
// client's server URL: the spec's paths already start with /api/v1.
func serverURL(apiURL string) (string, error) {
	u, err := url.Parse(strings.TrimRight(apiURL, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return "", fmt.Errorf("%q is not an http(s) URL", apiURL)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return "", fmt.Errorf("%q must use https: over http the API key crosses the network in plain text", apiURL)
	}
	if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("%q must not have a query or a fragment", apiURL)
	}
	if !strings.HasSuffix(u.Path, apiPathPrefix) {
		return "", fmt.Errorf("%q must end in %s, for example %s", apiURL, apiPathPrefix, defaultAPIURL)
	}
	u.Path = strings.TrimSuffix(u.Path, apiPathPrefix)
	return u.String(), nil
}

// isLoopback reports whether host is this machine, where http is enough.
func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func firstSet(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func (p *mengiProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{
		newSecretResource,
		newDeploymentResource,
		newClusterResource,
		newDatabaseResource,
	}
}

func (p *mengiProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{
		newClusterDataSource,
		newOrganizationDataSource,
		newDatabaseDataSource,
		newDeploymentDataSource,
	}
}
