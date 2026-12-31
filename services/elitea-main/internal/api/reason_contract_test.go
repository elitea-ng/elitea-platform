package api

// v2.yaml documents the reason of a dangerous action on each marked route it
// documents (ADR-0059 R3.8a, issue 2539): the two request headers and a 400
// that documents `reason_required` and `reason_invalid`. Since the sunset
// removal (R4.8) the reason is required: an operation with no body field for
// the code takes the REQUIRED header parameter, and no response carries
// Elitea-Reason-Missing. Many marked routes are not in the spec yet; a marked
// route that is must carry all of it, and no unmarked operation may claim the
// headers.

import (
	"regexp"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/api/openapi"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

var specPlaceholder = regexp.MustCompile(`\{[^}]+\}`)

// reasonSpecKey normalises "METHOD /path/{x}" so the router's and the spec's
// placeholder names compare equal.
func reasonSpecKey(method, path string) string {
	return strings.ToUpper(method) + " " + specPlaceholder.ReplaceAllString(path, "{}")
}

func hasParameterRef(op *openapi3.Operation, name string) bool {
	for _, p := range op.Parameters {
		if p.Ref == "#/components/parameters/"+name {
			return true
		}
	}
	return false
}

// bodyDeclaresReasonCode reports whether the operation's JSON request body has
// a `reason_code` property.
func bodyDeclaresReasonCode(op *openapi3.Operation) bool {
	if op.RequestBody == nil || op.RequestBody.Value == nil {
		return false
	}
	media := op.RequestBody.Value.Content.Get("application/json")
	if media == nil || media.Schema == nil || media.Schema.Value == nil {
		return false
	}
	return media.Schema.Value.Properties["reason_code"] != nil
}

// documentsReasonRequired reports whether the 400 of op names reason_required:
// through the shared ReasonInvalid response, or in an inline example.
func documentsReasonRequired(spec *openapi3.T, op *openapi3.Operation) bool {
	response := op.Responses.Value("400")
	if response == nil {
		return false
	}
	value := response.Value
	if response.Ref != "" {
		value = spec.Components.Responses[strings.TrimPrefix(response.Ref, "#/components/responses/")].Value
	}
	if value == nil {
		return false
	}
	for _, media := range value.Content {
		if _, ok := media.Examples["reason_required"]; ok {
			return true
		}
	}
	return false
}

func TestTheSpecDocumentsTheReasonOnEveryMarkedOperation(t *testing.T) {
	spec, err := openapi3.NewLoader().LoadFromData(openapi.SpecYAML)
	if err != nil {
		t.Fatal(err)
	}
	marked := map[string]bool{}
	for _, entry := range adminaccess.ActionTable().Entries() {
		if entry.Reason {
			marked[reasonSpecKey(entry.Method, strings.TrimPrefix(entry.Pattern, "/api/v2"))] = true
		}
	}
	documented := 0
	for path, item := range spec.Paths.Map() {
		for method, op := range item.Operations() {
			key := reasonSpecKey(method, path)
			claims := hasParameterRef(op, "EliteaReasonCode") || hasParameterRef(op, "EliteaReasonCodeRequired") ||
				hasParameterRef(op, "EliteaReason")
			for code, response := range op.Responses.Map() {
				if response.Value != nil && response.Value.Headers["Elitea-Reason-Missing"] != nil {
					t.Errorf("%s (%s) %s still documents the Elitea-Reason-Missing header, which is no longer sent", key, op.OperationID, code)
				}
			}
			if !marked[key] {
				if claims {
					t.Errorf("%s documents the reason headers and no entry of the action table asks for a reason", key)
				}
				continue
			}
			documented++
			wantCode := "EliteaReasonCodeRequired"
			if bodyDeclaresReasonCode(op) {
				wantCode = "EliteaReasonCode"
			}
			if !hasParameterRef(op, wantCode) || !hasParameterRef(op, "EliteaReason") {
				t.Errorf("%s (%s) is marked and must reference the %s and EliteaReason header parameters", key, op.OperationID, wantCode)
			}
			if op.Responses.Value("400") == nil {
				t.Errorf("%s (%s) documents no 400 for reason_invalid and reason_required", key, op.OperationID)
			} else if !documentsReasonRequired(spec, op) {
				t.Errorf("%s (%s) documents no reason_required example on its 400", key, op.OperationID)
			}
		}
	}
	if documented < 12 {
		t.Errorf("found %d documented marked operations, want at least the 12 v2.yaml has", documented)
	}
	if code := spec.Components.Schemas["ActionReasonCode"]; code == nil || len(code.Value.Enum) != len(adminaccess.ActionReasonCodes()) {
		t.Errorf("ActionReasonCode is not the enum of adminaccess.ActionReasonCodes")
	} else {
		for i, want := range adminaccess.ActionReasonCodes() {
			if code.Value.Enum[i] != want {
				t.Errorf("ActionReasonCode[%d] = %v, want %s", i, code.Value.Enum[i], want)
			}
		}
	}
}
