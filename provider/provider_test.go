package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
)

func TestServerURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://api.mengi.cloud/api/v1":   "https://api.mengi.cloud",
		"https://api.mengi.cloud/api/v1/":  "https://api.mengi.cloud",
		"http://127.0.0.1:39999/api/v1":    "http://127.0.0.1:39999",
		"http://localhost:39999/api/v1":    "http://localhost:39999",
		"http://[::1]:39999/api/v1":        "http://[::1]:39999",
		"https://example.com/mengi/api/v1": "https://example.com/mengi",
	} {
		if got, err := serverURL(in); err != nil || got != want {
			t.Errorf("serverURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, in := range []string{
		"https://api.mengi.cloud", "api.mengi.cloud/api/v1", "ftp://x/api/v1", "",
		// The API key would cross the network in plain text.
		"http://api.mengi.cloud/api/v1", "http://10.0.0.5/api/v1", "http://localhost.example.com/api/v1",
		// The client would resolve the API's paths against the host's root,
		// not /mengi.
		"https://example.com/mengi/api/v1?x=1", "https://example.com/mengi/api/v1?",
		"https://example.com/mengi/api/v1#top",
	} {
		if got, err := serverURL(in); err == nil {
			t.Errorf("serverURL(%q) = %q; want an error", in, got)
		}
	}
}

// A redirect is not followed: Go would send the request body, a secret's
// value included, to wherever it points, and the API key too when it
// points to the same host name, whatever the port or scheme.
func TestRedirectsAreNotFollowed(t *testing.T) {
	var mu sync.Mutex
	var reached []string
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		reached = append(reached, fmt.Sprintf("%s %s, Authorization %q, body %s", r.Method, r.URL, r.Header.Get("Authorization"), body))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"name": "DB_PASSWORD", "key": "DB_PASSWORD", "organization_id": %q}`, testTeamOrgID)
	}))
	t.Cleanup(elsewhere.Close)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	t.Cleanup(api.Close)

	_, diags := createResource(t, api.URL+"/api/v1", "mengi_secret",
		map[string]any{"name": "DB_PASSWORD", "organization_id": testTeamOrgID, "value": "s3cret"})
	if len(errorsAt(diags, "")) == 0 {
		t.Error("create succeeded through the redirect; want an error")
	}
	mu.Lock()
	defer mu.Unlock()
	if len(reached) > 0 {
		t.Errorf("the redirect's target got %q", reached)
	}
}

// The provider identifies itself on every API call: by default as
// terraform-provider-mengi/<version> (+terraform <cli version>), or, when
// New was given WithUserAgent, with that string verbatim — the Pulumi bridge
// sends pulumi-mengi/<version>.
func TestUserAgent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		opts   []Option
		wantUA string
	}{
		{"default", nil, "terraform-provider-mengi/1.2.3 (+terraform 1.9.8)"},
		{"WithUserAgent", []Option{WithUserAgent("pulumi-mengi/4.5.6")}, "pulumi-mengi/4.5.6"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.Header.Get("User-Agent")
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{}`)
			}))
			t.Cleanup(api.Close)

			ctx := context.Background()
			server, err := providerserver.NewProtocol6WithError(New("1.2.3", tc.opts...)())()
			if err != nil {
				t.Fatal(err)
			}
			schemas, err := server.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
			if err != nil {
				t.Fatal(err)
			}
			providerType := schemas.Provider.ValueType()
			configured, err := server.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{
				TerraformVersion: "1.9.8",
				Config: dynamicValue(t, providerType, configValue(t, "provider", providerType,
					map[string]any{"api_url": api.URL + "/api/v1", "api_key": "test-key"})),
			})
			if err != nil {
				t.Fatal(err)
			}
			if errs := errorsAt(configured.Diagnostics, ""); len(errs) > 0 {
				t.Fatalf("configure: %v", errs)
			}
			dsType := schemas.DataSourceSchemas["mengi_organization"].ValueType()
			// The read's answer does not matter; the request must have gone out.
			_, _ = server.ReadDataSource(ctx, &tfprotov6.ReadDataSourceRequest{
				TypeName: "mengi_organization",
				Config:   dynamicValue(t, dsType, configValue(t, "mengi_organization", dsType, map[string]any{"slug": "team"})),
			})
			if got != tc.wantUA {
				t.Errorf("User-Agent = %q; want %q", got, tc.wantUA)
			}
		})
	}
}
