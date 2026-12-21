package api_test

// The reason of a dangerous action is required, through the router (ADR-0059
// R4.8, issue 2554). One case per marked entry of the action table, driven by
// a browser session of a person whose standing roles open every action and
// whose sign-in is recent:
//
//   - without a reason the request answers 400 `reason_required` and the
//     handler is not reached;
//   - with a reason code the request passes the reason check (a later layer
//     answers what it answers without a database);
//   - no response carries the retired Elitea-Reason-Missing header.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// retiredReasonMissingHeader is the R3.8 warning-period header; the constant
// is gone, the name stays here so a regression is caught.
const retiredReasonMissingHeader = "Elitea-Reason-Missing"

func sendWithReason(t *testing.T, e elevationRouter, scenario elevationScenario, method, path, body string,
	header http.Header,
) (status int, code string, missingHeader string) {
	t.Helper()
	if body == "" {
		body = "{}"
	}
	ctx := context.WithValue(context.WithValue(context.Background(), scenarioKey{}, scenario),
		signedInKey{}, time.Now().Add(-time.Minute))
	request := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	request.AddCookie(&http.Cookie{Name: elevationTestFormCookie, Value: "1"})
	for name, values := range header {
		for _, value := range values {
			request.Header.Add(name, value)
		}
	}
	w := httptest.NewRecorder()
	e.handler.ServeHTTP(w, request)
	var decoded struct {
		Code  string `json:"code"`
		Error any    `json:"error"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &decoded)
	if nested, ok := decoded.Error.(map[string]any); ok && decoded.Code == "" {
		decoded.Code, _ = nested["code"].(string)
	}
	return w.Code, decoded.Code, w.Header().Get(retiredReasonMissingHeader)
}

func TestEveryMarkedActionRequiresAReasonThroughTheRouter(t *testing.T) {
	router := newElevationRouter(t)
	scenario := standingSuperAdmin(t)
	reasonHeaders := http.Header{
		adminaccess.ReasonCodeHeader: {adminaccess.ReasonIncident},
		adminaccess.ReasonHeader:     {"INC-1"},
	}
	marked := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if !entry.Reason {
			continue
		}
		marked++
		t.Run(entry.Key(), func(t *testing.T) {
			path, body := entryRequest(entry)
			var status int
			var code, missing string
			// The handler of a ReasonInHandler classifier asks for the reason
			// of a save that widens, from the stored row (the Postgres tests
			// of agentic_administration cover it); the middleware leaves it.
			if !adminaccess.ReasonInHandler[entry.Classifier] {
				status, code, missing = sendWithReason(t, router, scenario, entry.Method, path, body, nil)
				if status != http.StatusBadRequest || code != adminaccess.CodeReasonRequired {
					t.Errorf("without a reason = %d %q, want 400 %s", status, code, adminaccess.CodeReasonRequired)
				}
				if missing != "" {
					t.Errorf("without a reason answered %s: %q", retiredReasonMissingHeader, missing)
				}
			}
			status, code, missing = sendWithReason(t, router, scenario, entry.Method, path, body, reasonHeaders)
			if code == adminaccess.CodeReasonRequired || code == adminaccess.CodeReasonInvalid {
				t.Errorf("with a reason = %d %q, want the reason check passed", status, code)
			}
			if missing != "" {
				t.Errorf("with a reason answered %s: %q", retiredReasonMissingHeader, missing)
			}
		})
	}
	if marked < 30 {
		t.Fatalf("found %d marked entries; the action table was not read", marked)
	}
}

// A caller who may not do the action at all is refused for that (403), never
// asked for a reason: a missing permission must not surface as
// reason_required, which would tell an unauthorized caller what the action
// wants. The person holds one unrelated read permission.
func TestAMissingPermissionIsRefusedBeforeTheReasonIsAsked(t *testing.T) {
	router := newElevationRouter(t)
	scenario := elevationScenario{standing: []string{adminaccess.SecuritySignalsView}}
	checked := 0
	for _, entry := range adminaccess.ActionTable().Entries() {
		if !entry.Reason || adminaccess.HoldsEntryPermission(scenario.standing, []adminaccess.Action{entry}) {
			continue
		}
		checked++
		t.Run(entry.Key(), func(t *testing.T) {
			path, body := entryRequest(entry)
			status, code, _ := sendWithReason(t, router, scenario, entry.Method, path, body, nil)
			if code == adminaccess.CodeReasonRequired || code == adminaccess.CodeReasonInvalid {
				t.Errorf("a caller without %s was asked for a reason: %d %q", entry.Permission, status, code)
			}
			if status != http.StatusForbidden {
				t.Errorf("a caller without %s got %d %q, want 403", entry.Permission, status, code)
			}
		})
	}
	if checked < 30 {
		t.Fatalf("checked %d marked entries; the action table was not read", checked)
	}
}
