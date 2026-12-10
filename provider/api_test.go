package provider

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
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

func TestRetryable(t *testing.T) {
	lost := &url.Error{Op: "Get", URL: "http://api/x", Err: errors.New("connection reset by peer")}
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"lost on the way", fmt.Errorf("read deployment: %w", lost), true},
		{"bad gateway", apiError("read deployment", http.StatusBadGateway, nil), true},
		{"rate limited", apiError("read deployment", http.StatusTooManyRequests, nil), true},
		{"refused", apiError("read deployment", http.StatusForbidden, nil), false},
		{"unreadable answer", errors.New("json: cannot unmarshal string into Go value"), false},
	} {
		if got := retryable(c.err); got != c.want {
			t.Errorf("%s: retryable(%v) = %v; want %v", c.name, c.err, got, c.want)
		}
	}
}
