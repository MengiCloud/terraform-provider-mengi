package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"syscall"

	"github.com/hashicorp/terraform-plugin-framework/diag"

	"github.com/MengiCloud/terraform-provider-mengi/internal/client"
)

// apiClient is the client the provider's Configure handed over; nil before
// the provider is configured (Terraform validates configurations that way).
func apiClient(providerData any, diags *diag.Diagnostics) *client.ClientWithResponses {
	if providerData == nil {
		return nil
	}
	api, ok := providerData.(*client.ClientWithResponses)
	if !ok {
		diags.AddError("Unexpected provider data",
			fmt.Sprintf("Expected *client.ClientWithResponses, got %T. Please report this to the provider developers.", providerData))
	}
	return api
}

// apiError describes a failed API call by its HTTP status and the API's own
// explanation, which is what a user can act on.
func apiError(op string, status int, body []byte) error {
	return &apiStatusError{op: op, status: status, detail: errorDetail(body)}
}

type apiStatusError struct {
	op     string
	status int
	detail string
}

func (e *apiStatusError) Error() string {
	return fmt.Sprintf("%s: HTTP %d: %s", e.op, e.status, e.detail)
}

// unconfirmedCreate is a create the API accepted, with its documented
// status, whose answer does not identify what it created: the answer cannot
// be read, or lacks the object's identity. Unlike a refused create, the
// object may exist.
type unconfirmedCreate struct {
	status int
	cause  string
}

func (e *unconfirmedCreate) Error() string {
	return fmt.Sprintf("the API accepted it (HTTP %d), but %s", e.status, e.cause)
}

// readCreated reads the answer to a create, as the client's send method
// returned it, into T. A 201 that cannot be read, or whose T is not
// identified, is an *unconfirmedCreate; the generated parser would return
// only its error, which a caller cannot tell from a refused create. Any
// other status, a gateway's 200 page included, is a refused create.
func readCreated[T any](op string, rsp *http.Response, err error, identified func(*T) bool) (*T, error) {
	return readAccepted(op, http.StatusCreated, rsp, err, identified)
}

// readAccepted is readCreated for a create the API answers with accepted
// instead of 201.
func readAccepted[T any](op string, accepted int, rsp *http.Response, err error, identified func(*T) bool) (*T, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rsp.Body.Close() }()
	body, err := io.ReadAll(rsp.Body)
	if rsp.StatusCode != accepted {
		if err != nil {
			return nil, err
		}
		return nil, apiError(op, rsp.StatusCode, body)
	}
	var created T
	if err == nil {
		err = json.Unmarshal(body, &created)
	}
	switch {
	case err != nil:
		return nil, &unconfirmedCreate{rsp.StatusCode, "its answer cannot be read: " + err.Error()}
	case !identified(&created):
		return nil, &unconfirmedCreate{rsp.StatusCode, "its answer does not identify what it created"}
	}
	return &created, nil
}

// readOK reads the answer to a call whose success is HTTP 200 into T. Any
// other status is an apiError with the API's explanation; the generated
// parser fails instead on a 422 whose detail is a message rather than the
// list of problems the spec documents.
func readOK[T any](op string, rsp *http.Response, err error) (*T, error) {
	if err != nil {
		return nil, err
	}
	defer func() { _ = rsp.Body.Close() }()
	body, err := io.ReadAll(rsp.Body)
	if err != nil {
		return nil, err
	}
	if rsp.StatusCode != http.StatusOK {
		return nil, apiError(op, rsp.StatusCode, body)
	}
	var out T
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("%s: the answer cannot be read: %w", op, err)
	}
	return &out, nil
}

// retryable reports whether a failed API call may succeed when repeated: the
// request or its answer was lost on the way, or the API was briefly unable
// to answer. Anything else fails at once, so that a wrong api_url or an
// untrusted certificate is reported now rather than after the wait's
// timeout: a refused connection or request, an unknown host, a TLS failure,
// an answer the client cannot read.
func retryable(err error) bool {
	var status *apiStatusError
	if errors.As(err, &status) {
		return status.status >= http.StatusInternalServerError || status.status == http.StatusTooManyRequests
	}
	// Before net.Error: a DNS error is one, and a missing host is not
	// temporary.
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return dns.IsTemporary || dns.IsTimeout
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return true
	}
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

const maxErrorBody = 500

// errorDetail reads the API's error body: {"detail": "..."} for a refused
// request, {"detail": [{"loc": [...], "msg": "..."}]} for an invalid one.
func errorDetail(body []byte) string {
	var e struct {
		Detail json.RawMessage `json:"detail"`
	}
	if json.Unmarshal(body, &e) != nil || len(e.Detail) == 0 {
		text := validUTF8(strings.TrimSpace(string(body)))
		if len(text) > maxErrorBody {
			// Not inside a character: drop the part of one the cut leaves.
			text = strings.ToValidUTF8(text[:maxErrorBody], "") + "…"
		}
		return text
	}
	var message string
	if json.Unmarshal(e.Detail, &message) == nil {
		return message
	}
	var problems []struct {
		Loc []any  `json:"loc"`
		Msg string `json:"msg"`
	}
	if json.Unmarshal(e.Detail, &problems) == nil && len(problems) > 0 {
		parts := make([]string, len(problems))
		for i, p := range problems {
			loc := p.Loc
			if len(loc) > 0 && loc[0] == "body" {
				loc = loc[1:]
			}
			names := make([]string, len(loc))
			for j, l := range loc {
				names[j] = fmt.Sprint(l)
			}
			parts[i] = strings.Join(names, ".") + ": " + p.Msg
		}
		return strings.Join(parts, "; ")
	}
	return validUTF8(string(e.Detail))
}

// validUTF8 replaces what is not UTF-8 in an API's answer: Terraform refuses
// a diagnostic that is not, and with it the whole answer of the provider,
// including the state of an apply.
func validUTF8(s string) string { return strings.ToValidUTF8(s, "\uFFFD") }
