package provider

import (
	"context"
	"fmt"
	"math"
	"net"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// Validators that refuse, at plan time, values the API would accept but store
// differently from how they were sent (upper-cased, trimmed, dropped). Applied
// anyway, such a value makes the next plan differ from the configuration.

// uuidPattern is a UUID as the API writes it: lower case.
var uuidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

func isUUID() validator.String {
	return stringvalidator.RegexMatches(uuidPattern, "must be a UUID in lower case")
}

// dnsLabel is one label of a host name: letters, digits and '-', 1 to 63
// characters, not starting or ending with '-'.
var dnsLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

// isFQDN is the API's rule for a custom domain: at least two labels, at most
// 253 characters.
func isFQDN(s string) bool {
	labels := strings.Split(s, ".")
	if len(s) > 253 || len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if !dnsLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// isIPAddress is the API's rule for a custom domain's target: an IPv4 or IPv6
// address as written, without a zone or surrounding spaces.
func isIPAddress(s string) bool {
	return net.ParseIP(s) != nil
}

// hasAtMostDecimals reports whether v has at most n decimal places; the API
// rounds a CPU request to 4.
func hasAtMostDecimals(v float64, n int) bool {
	scaled := v * math.Pow10(n)
	return math.Abs(scaled-math.Round(scaled)) < 1e-6
}

// stringCheck refuses a known string for which ok is false.
type stringCheck struct {
	description string
	ok          func(string) bool
}

func (v stringCheck) Description(context.Context) string         { return v.description }
func (v stringCheck) MarkdownDescription(context.Context) string { return v.description }

func (v stringCheck) ValidateString(_ context.Context, req validator.StringRequest, resp *validator.StringResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() || v.ok(req.ConfigValue.ValueString()) {
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
		fmt.Sprintf("%s, got %q.", v.description, req.ConfigValue.ValueString()))
}

// floatCheck refuses a known number for which ok is false.
type floatCheck struct {
	description string
	ok          func(float64) bool
}

func (v floatCheck) Description(context.Context) string         { return v.description }
func (v floatCheck) MarkdownDescription(context.Context) string { return v.description }

func (v floatCheck) ValidateFloat64(_ context.Context, req validator.Float64Request, resp *validator.Float64Response) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() || v.ok(req.ConfigValue.ValueFloat64()) {
		return
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Invalid value",
		fmt.Sprintf("%s, got %v.", v.description, req.ConfigValue.ValueFloat64()))
}

// notEmptyObject refuses an object whose attributes are all null: the API
// stores it as absent.
type notEmptyObject struct{}

func (notEmptyObject) Description(context.Context) string {
	return "must set at least one attribute"
}

func (v notEmptyObject) MarkdownDescription(ctx context.Context) string { return v.Description(ctx) }

func (notEmptyObject) ValidateObject(_ context.Context, req validator.ObjectRequest, resp *validator.ObjectResponse) {
	if req.ConfigValue.IsNull() || req.ConfigValue.IsUnknown() {
		return
	}
	for _, a := range req.ConfigValue.Attributes() {
		if !a.IsNull() {
			return
		}
	}
	resp.Diagnostics.AddAttributeError(req.Path, "Empty object",
		"Set at least one attribute, or leave the whole attribute out: the API stores an empty object as absent.")
}
