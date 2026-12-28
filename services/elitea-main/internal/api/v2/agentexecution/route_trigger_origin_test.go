package agentexecution

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	executiondomain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/execution"
)

// The start route stamps how the run began (shared 0140): a browser session
// is the chat composer (manual), an access token is a programmatic client
// (api). Both are a person acting; only the execution row and
// /analytics_execution tell them apart.
func TestCurrentStartRouteStampsTheTriggerOrigin(t *testing.T) {
	asToken := func(request *http.Request) *http.Request {
		authtest.BearerToken(request, "00000000-0000-0000-0000-000000000011", "00000000-0000-0000-0000-000000000011")
		return request
	}
	cases := []struct {
		name    string
		request *http.Request
		adhoc   bool
		want    executiondomain.TriggerOrigin
	}{
		{"application start from a session", currentStartRequest(validCurrentStartBody()), false, executiondomain.TriggerOriginManual},
		{"application start from a token", asToken(currentStartRequest(validCurrentStartBody())), false, executiondomain.TriggerOriginAPI},
		{"ad-hoc start from a session", currentAdhocStartRequest(validCurrentAdhocStartBody()), true, executiondomain.TriggerOriginManual},
		{"ad-hoc start from a token", asToken(currentAdhocStartRequest(validCurrentAdhocStartBody())), true, executiondomain.TriggerOriginAPI},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
				ExecutionID: "execution-1", CommandID: "command-1", ResponseMessageID: "response-1", Created: true,
			}}
			route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
			response := httptest.NewRecorder()
			route.ServeHTTP(response, tc.request)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
			}
			got := useCase.request.TriggerOrigin
			if tc.adhoc {
				got = useCase.adhocRequest.TriggerOrigin
			}
			if got != tc.want {
				t.Fatalf("trigger origin = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestStartTriggerOriginReadsTheCredentialKind(t *testing.T) {
	if got := startTriggerOrigin(auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011", AuthType: "session"}); got != executiondomain.TriggerOriginManual {
		t.Fatalf("session = %q, want manual", got)
	}
	if got := startTriggerOrigin(auth.User{ID: "00000000-0000-0000-0000-000000000011", UserID: "00000000-0000-0000-0000-000000000011", TokenID: "00000000-0000-0000-0000-000000000005", AuthType: "token"}); got != executiondomain.TriggerOriginAPI {
		t.Fatalf("token = %q, want api", got)
	}
}

// Regenerate and continue carry the caller's trigger origin like the start
// route: a PAT/API caller is never `manual`, so a token-driven regenerate or
// continue gets no personal memory (which Main allows only for a manual chat
// turn).
func TestRegenerateAndContinueStampTheCallersTriggerOrigin(t *testing.T) {
	asToken := func(request *http.Request) *http.Request {
		authtest.BearerToken(request, "00000000-0000-0000-0000-000000000011", "00000000-0000-0000-0000-000000000011")
		return request
	}
	for _, tc := range []struct {
		name       string
		request    *http.Request
		isContinue bool
		want       executiondomain.TriggerOrigin
	}{
		{"regenerate from a session", currentRegenerationRequest(validCurrentRegenerationBody()), false, executiondomain.TriggerOriginManual},
		{"regenerate from a PAT", asToken(currentRegenerationRequest(validCurrentRegenerationBody())), false, executiondomain.TriggerOriginAPI},
		{"continue from a session", currentContinuationRequest(validCurrentContinuationBody()), true, executiondomain.TriggerOriginManual},
		{"continue from a PAT", asToken(currentContinuationRequest(validCurrentContinuationBody())), true, executiondomain.TriggerOriginAPI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
				ExecutionID: "execution-1", CommandID: "command-1",
				ResponseMessageID: "30e0913e-10d4-43db-b8d0-c7b79480935a", Created: true,
			}}
			permissions := currentStartPermissionResolverFunc(func(
				context.Context, auth.User, string, string,
			) (auth.PermissionResolution, error) {
				return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{
					CurrentApplicationStartPermission, CurrentRegenerationPermission,
				}}, nil
			})
			route := newCurrentStartRoute(t, useCase, permissions)
			response := httptest.NewRecorder()
			route.ServeHTTP(response, tc.request)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
			}
			got := useCase.regenerationRequest.TriggerOrigin
			if tc.isContinue {
				got = useCase.continuationRequest.TriggerOrigin
			}
			if got != tc.want {
				t.Fatalf("trigger origin = %q, want %q", got, tc.want)
			}
		})
	}
}
