package provider

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAPIErrorSaysWhatTheAPISaid(t *testing.T) {
	for _, c := range []struct {
		name, body, want string
	}{
		{"refusal", `{"detail": "Docker image is required for Docker deployments"}`,
			"create deployment: HTTP 400: Docker image is required for Docker deployments"},
		{"validation", `{"detail": [{"type": "greater_than_equal", "loc": ["body", "volumes", 0, "sizeGb"],
			"msg": "Volumes on this cluster must be at least 10 GB."}, {"loc": ["query", "limit"], "msg": "too big"}]}`,
			"create deployment: HTTP 400: volumes.0.sizeGb: Volumes on this cluster must be at least 10 GB.; query.limit: too big"},
		{"not JSON", "<html>Bad Gateway</html>\n", "create deployment: HTTP 400: <html>Bad Gateway</html>"},
		{"long body", strings.Repeat("x", 600), "create deployment: HTTP 400: " + strings.Repeat("x", 500) + "…"},
		// Terraform refuses a diagnostic that is not UTF-8, and with it the
		// whole answer: the API's explanation, and the state of an apply.
		{"cut inside a character", strings.Repeat("x", 499) + "é and more",
			"create deployment: HTTP 400: " + strings.Repeat("x", 499) + "…"},
		{"not UTF-8", "Bad \xffGateway", "create deployment: HTTP 400: Bad \uFFFDGateway"},
		{"detail not UTF-8", "{\"detail\": {\"error\": \"Bad \xffGateway\"}}",
			"create deployment: HTTP 400: {\"error\": \"Bad \uFFFDGateway\"}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := apiError("create deployment", 400, []byte(c.body)).Error(); got != c.want {
				t.Errorf("got  %q\nwant %q", got, c.want)
			}
		})
	}
}

func TestSecretImportID(t *testing.T) {
	org, name, err := parseSecretID(testClusterID + "/DB_PASSWORD")
	if err != nil || org.String() != testClusterID || name != "DB_PASSWORD" {
		t.Errorf("got %v, %q, %v; want %s, DB_PASSWORD", org, name, err, testClusterID)
	}
	for _, id := range []string{
		"DB_PASSWORD",                  // no organization
		testClusterID + "/db_password", // the API would upper-case it
		"acme/DB_PASSWORD",             // not a UUID
		strings.ToUpper(testClusterID) + "/DB_PASSWORD",
	} {
		if _, _, err := parseSecretID(id); err == nil {
			t.Errorf("parseSecretID(%q) succeeded; want an error", id)
		}
	}
}

// get makes one request with a real HTTP client, so the errors retryable
// sees are the ones the network gives.
func get(t *testing.T, client *http.Client, url string) error {
	t.Helper()
	resp, err := client.Get(url)
	if err == nil {
		resp.Body.Close()
		t.Fatalf("GET %s succeeded; want a transport error", url)
	}
	return fmt.Errorf("read deployment: %w", err)
}

// A poll that failed on the way may pass when repeated; one that can never
// pass, such as a wrong api_url or an untrusted certificate, must fail the
// apply at once instead of waiting out the timeout.
func TestRetryable(t *testing.T) {
	refused := func(t *testing.T) error {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		l.Close()
		return get(t, http.DefaultClient, "http://"+addr+"/")
	}
	untrusted := func(t *testing.T) error {
		server := httptest.NewUnstartedServer(http.NotFoundHandler())
		server.Config.ErrorLog = log.New(io.Discard, "", 0) // the refused handshake
		server.StartTLS()
		defer server.Close()
		return get(t, http.DefaultClient, server.URL)
	}
	hungUp := func(t *testing.T) error { // the server closes the connection without answering
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		go func() {
			if c, err := l.Accept(); err == nil {
				// After the request: closed before it, the client may fail
				// with "server closed idle connection" instead.
				_, _ = http.ReadRequest(bufio.NewReader(c))
				c.Close()
			}
		}()
		return get(t, &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}, "http://"+l.Addr().String()+"/")
	}
	timedOut := func(t *testing.T) error {
		release := make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
		defer server.Close()
		defer close(release)
		return get(t, &http.Client{Timeout: 10 * time.Millisecond}, server.URL)
	}
	wrongScheme := func(t *testing.T) error { return get(t, http.DefaultClient, "ftp://127.0.0.1/") }
	wrap := func(err error) func(*testing.T) error {
		return func(*testing.T) error {
			return fmt.Errorf("read deployment: %w", &url.Error{Op: "Get", URL: "https://api.mengi.cloud/api/v1/x", Err: err})
		}
	}
	answered := func(status int) func(*testing.T) error {
		return func(*testing.T) error { return apiError("read deployment", status, nil) }
	}
	reset := wrap(&net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)})
	for _, c := range []struct {
		name string
		err  func(*testing.T) error
		want bool
	}{
		{"server error", answered(http.StatusBadGateway), true},
		{"rate limited", answered(http.StatusTooManyRequests), true},
		{"timeout", timedOut, true},
		{"connection reset", reset, true},
		{"connection closed without an answer", hungUp, true},
		{"temporary DNS failure", wrap(&net.DNSError{Err: "server misbehaving", Name: "api.mengi.cloud", IsTemporary: true}), true},
		{"DNS timeout", wrap(&net.DNSError{Err: "i/o timeout", Name: "api.mengi.cloud", IsTimeout: true}), true},
		{"refused request", answered(http.StatusForbidden), false},
		{"connection refused", refused, false},
		{"untrusted certificate", untrusted, false},
		{"no such host", wrap(&net.DNSError{Err: "no such host", Name: "api.mengi.clod", IsNotFound: true}), false},
		{"not an http URL", wrongScheme, false},
		{"unreadable answer", func(*testing.T) error { return errors.New("json: cannot unmarshal string into Go value") }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := c.err(t)
			if got := retryable(err); got != c.want {
				t.Errorf("retryable(%v) = %v; want %v", err, got, c.want)
			}
		})
	}
}
