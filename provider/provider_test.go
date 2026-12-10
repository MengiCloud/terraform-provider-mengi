package provider

import "testing"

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
		"https://example.com/mengi/api/v1?x=1", "https://example.com/mengi/api/v1#top",
	} {
		if got, err := serverURL(in); err == nil {
			t.Errorf("serverURL(%q) = %q; want an error", in, got)
		}
	}
}
