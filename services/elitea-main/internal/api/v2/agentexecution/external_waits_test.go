package agentexecution

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/conditionwait"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/externalwait"
)

const (
	waitResponse = "22222222-2222-4222-8222-222222222222"
	waitUUID     = "3a3a3a3a-3333-4333-8333-3b3b3b3b3b3b"
)

type fakeWaits struct {
	err      error
	selector conditionwait.Selector
	waitID   string
	calls    int
	check    conditionwait.CheckResult
	cont     conditionwait.ContinueResult
	listed   []conditionwait.WaitDetail
}

func (f *fakeWaits) Waits(_ context.Context, selector conditionwait.Selector) ([]conditionwait.WaitDetail, error) {
	f.selector, f.calls = selector, f.calls+1
	return f.listed, f.err
}

func (f *fakeWaits) CheckNow(_ context.Context, selector conditionwait.Selector, waitID string) (conditionwait.CheckResult, error) {
	f.selector, f.waitID, f.calls = selector, waitID, f.calls+1
	return f.check, f.err
}

func (f *fakeWaits) ContinueNow(_ context.Context, selector conditionwait.Selector, waitID string) (conditionwait.ContinueResult, error) {
	f.selector, f.waitID, f.calls = selector, waitID, f.calls+1
	return f.cont, f.err
}

func externalWaitRoute(t *testing.T, waits *fakeWaits, permissions ...string) http.Handler {
	t.Helper()
	config := apimw.AuthConfig{
		PrincipalValidator: currentStartPrincipalValidatorFunc(func(_ context.Context, u auth.User) (auth.User, error) { return u, nil }),
		FormSessions:       authtest.FormSessions{},
	}
	resolver := currentStartPermissionResolverFunc(func(_ context.Context, _ auth.User, mode, project string) (auth.PermissionResolution, error) {
		if mode != auth.PermissionModeDefault || project != "00000000-0000-0000-0000-000000000007" {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{}}, nil
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: append([]string{}, permissions...)}, nil
	})
	handler, err := NewCurrentExternalWaitRoute(waits, config, resolver)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func callWaits(handler http.Handler, method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	request.RemoteAddr = "10.0.0.8:43120"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func TestExternalWaitRoutesAnswerTheirStatuses(t *testing.T) {
	base := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000007/" + waitResponse + "/external-waits"
	cases := []struct {
		name    string
		err     error
		method  string
		path    string
		status  int
		code    string
		headers map[string]string
	}{
		{"list", nil, http.MethodGet, base, http.StatusOK, "", nil},
		{"check", nil, http.MethodPost, base + "/" + waitUUID + "/check", http.StatusOK, "", nil},
		{"continue", nil, http.MethodPost, base + "/" + waitUUID + "/continue", http.StatusOK, "", nil},
		{"too soon", &conditionwait.TooSoonError{RetryAfter: 41500 * time.Millisecond}, http.MethodPost,
			base + "/" + waitUUID + "/check", http.StatusTooManyRequests, "external_wait_check_too_soon", map[string]string{"Retry-After": "42"}},
		{"not open", conditionwait.ErrWaitNotOpen, http.MethodPost, base + "/" + waitUUID + "/continue", http.StatusConflict,
			"external_wait_not_open", nil},
		{"unknown wait", conditionwait.ErrWaitNotFound, http.MethodPost, base + "/" + waitUUID + "/check", http.StatusNotFound,
			"external_wait_not_found", nil},
		{"not allowed", conditionwait.ErrNotAllowed, http.MethodPost, base + "/" + waitUUID + "/continue", http.StatusForbidden, "", nil},
		{"wait id not a uuid", nil, http.MethodPost, base + "/not-a-uuid/check", http.StatusNotFound, "external_wait_not_found", nil},
		{"outage", errors.New("database down"), http.MethodPost, base + "/" + waitUUID + "/check", http.StatusInternalServerError, "", nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			waits := &fakeWaits{err: tc.err, check: conditionwait.CheckResult{WaitID: waitUUID},
				cont: conditionwait.ContinueResult{WaitID: waitUUID}}
			handler := externalWaitRoute(t, waits, "models.applications.task.get", "models.chat.messages.create")
			response := callWaits(handler, tc.method, tc.path, "")
			if response.Code != tc.status {
				t.Fatalf("status = %d, body = %s", response.Code, response.Body.String())
			}
			if tc.code != "" {
				var body map[string]any
				if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil || body["error"] != tc.code {
					t.Fatalf("body = %s", response.Body.String())
				}
			}
			for header, want := range tc.headers {
				if got := response.Header().Get(header); got != want {
					t.Fatalf("%s = %q, want %q", header, got, want)
				}
			}
			if tc.name == "wait id not a uuid" {
				if waits.calls != 0 {
					t.Fatal("a malformed wait id reached the use case")
				}
			}
		})
	}
}

func TestExternalWaitRoutesAreGatedByTheLedgersPermissions(t *testing.T) {
	base := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000007/" + waitResponse + "/external-waits"
	// Continue now needs the decision permission; Check now and the list the read one.
	waits := &fakeWaits{}
	onlyRead := externalWaitRoute(t, waits, "models.applications.task.get")
	if response := callWaits(onlyRead, http.MethodPost, base+"/"+waitUUID+"/continue", ""); response.Code != http.StatusForbidden || waits.calls != 0 {
		t.Fatalf("continue without the decision permission: %d (calls %d)", response.Code, waits.calls)
	}
	if response := callWaits(onlyRead, http.MethodPost, base+"/"+waitUUID+"/check", ""); response.Code != http.StatusOK {
		t.Fatalf("check with the read permission: %d", response.Code)
	}
	onlyDecide := externalWaitRoute(t, waits, "models.chat.messages.create")
	if response := callWaits(onlyDecide, http.MethodGet, base, ""); response.Code != http.StatusForbidden {
		t.Fatalf("list without the read permission: %d", response.Code)
	}
	// The actions take no body and no query.
	if response := callWaits(onlyRead, http.MethodPost, base+"/"+waitUUID+"/check?x=1", ""); response.Code != http.StatusBadRequest {
		t.Fatalf("query accepted: %d", response.Code)
	}
}

func TestTheWaitListNamesTheCardAndTheChecks(t *testing.T) {
	checked := time.Date(2026, 12, 20, 14, 5, 0, 0, time.UTC)
	summary := externalwait.Summary(externalwait.Evaluate(externalwait.Snapshot{CheckRuns: []externalwait.CheckRun{
		{ID: 1, Name: "a", Status: "completed", Conclusion: "success"}, {ID: 2, Name: "b", Status: "in_progress"}}}, nil))
	waits := &fakeWaits{listed: []conditionwait.WaitDetail{{WaitID: waitUUID, Spec: externalwait.Spec{Repository: "o/n", PRNumber: 123},
		SHA: strings.Repeat("a", 40), LastCheckedAt: checked, WaitUntil: checked.Add(time.Hour), Summary: summary, CanContinue: true,
		InterruptKey: strings.Repeat("b", 64), ToolCallID: "call-1", AgentPath: []string{"Reviewer"}}, {WaitID: waitUUID}}}
	handler := externalWaitRoute(t, waits, "models.applications.task.get")
	response := callWaits(handler, http.MethodGet, "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000007/"+waitResponse+"/external-waits", "")
	var body externalWaitList
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &body) != nil || len(body.Waits) != 2 {
		t.Fatalf("list = %d %s", response.Code, response.Body.String())
	}
	first, second := body.Waits[0], body.Waits[1]
	if first.State != "waiting" || *first.PRNumber != 123 || first.Checks == nil || first.Checks.Running != 1 || first.Checks.Passed != 1 ||
		*first.LastCheckedAt != "2026-12-20T14:05:00Z" || !first.CanContinue || first.AgentPath[0] != "Reviewer" ||
		first.InterruptKey != strings.Repeat("b", 64) {
		t.Fatalf("first = %+v", first)
	}
	// Before the first poll there are no counts, and no invented ones; a root
	// wait has an empty path, not null.
	if second.Checks != nil || second.LastCheckedAt != nil || second.AgentPath == nil || strings.Contains(response.Body.String(), `"agent_path":null`) {
		t.Fatalf("second = %+v in %s", second, response.Body.String())
	}
	if waits.selector.ActorUserID != (objectids.UserIDFromTestNumber(11)) || waits.selector.ProjectID != objectids.ProjectIDFromTestNumber(7) || waits.selector.ResponseMessageID != waitResponse {
		t.Fatalf("selector = %+v", waits.selector)
	}
}
