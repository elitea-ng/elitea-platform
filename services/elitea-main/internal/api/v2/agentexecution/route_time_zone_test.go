package agentexecution

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	agentexecutionapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/agentexecution"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Issue 4932: the zone of the person's device travels with every request that
// starts a chat turn, and nothing else decides it. The route passes the name
// as it came; the service decides whether it is a zone it knows.
func TestTheTimeZoneOfTheDeviceReachesTheServiceOnEveryTurnStart(t *testing.T) {
	withZone := func(body string) string {
		return strings.Replace(body, "{", `{"time_zone":"America/New_York",`, 1)
	}
	cases := []struct {
		name string
		run  func(*currentStartUseCaseStub, http.Handler) *httptest.ResponseRecorder
		got  func(*currentStartUseCaseStub) string
	}{
		{
			"application send",
			func(_ *currentStartUseCaseStub, route http.Handler) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				route.ServeHTTP(response, currentStartRequest(withZone(validCurrentStartBody())))
				return response
			},
			func(useCase *currentStartUseCaseStub) string { return useCase.request.TimeZone },
		},
		{
			"model send",
			func(_ *currentStartUseCaseStub, route http.Handler) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				route.ServeHTTP(response, currentAdhocStartRequest(withZone(validCurrentAdhocStartBody())))
				return response
			},
			func(useCase *currentStartUseCaseStub) string { return useCase.adhocRequest.TimeZone },
		},
		{
			"regeneration and edit",
			func(_ *currentStartUseCaseStub, route http.Handler) *httptest.ResponseRecorder {
				response := httptest.NewRecorder()
				route.ServeHTTP(response, currentRegenerationRequest(withZone(validCurrentRegenerationBody())))
				return response
			},
			func(useCase *currentStartUseCaseStub) string { return useCase.regenerationRequest.TimeZone },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
				ExecutionID: "execution-1", CommandID: "command-1",
				ResponseMessageID: "30e0913e-10d4-43db-b8d0-c7b79480935a", Created: true,
			}}
			permissions := currentStartPermissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
				return auth.PermissionResolution{
					UserID:      objectids.UserIDFromTestNumber(11),
					Permissions: []string{CurrentApplicationStartPermission, CurrentRegenerationPermission},
				}, nil
			})
			route := newCurrentStartRoute(t, useCase, permissions)
			response := tc.run(useCase, route)
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
			}
			if got := tc.got(useCase); got != "America/New_York" {
				t.Fatalf("time zone = %q, want America/New_York", got)
			}
		})
	}
}

// A request without the field is a request as before: the zone is empty and
// the service answers UTC.
func TestARequestWithoutATimeZoneStartsAsBefore(t *testing.T) {
	useCase := &currentStartUseCaseStub{outcome: agentexecutionapp.CurrentApplicationStartOutcome{
		ExecutionID: "execution-1", CommandID: "command-1", ResponseMessageID: "response-1", Created: true,
	}}
	route := newCurrentStartRoute(t, useCase, allowCurrentStartPermission())
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentStartRequest(validCurrentStartBody()))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", response.Code, response.Body.String())
	}
	if got := useCase.request.TimeZone; got != "" {
		t.Fatalf("time zone = %q, want none", got)
	}
}
