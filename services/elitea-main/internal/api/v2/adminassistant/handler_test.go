package adminassistant

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/faults"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal/accesssignaltest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin"
	executionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/executions"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const personID = "0198a000-0000-7000-8000-000000000001"

func person(kind auth.CredentialKind, ref int64) auth.User {
	return auth.User{ID: personID, UserID: personID, CredentialKind: kind, BrowserSessionRef: ref}
}

func call(t *testing.T, cfg Config, user auth.User, method, target string) (int, string) {
	t.Helper()
	router := chi.NewRouter()
	New(cfg).Register(router)
	request := httptest.NewRequest(method, target, nil).WithContext(
		auth.ContextWithAuthenticatedUser(context.Background(), user, auth.AuthenticationSourceSession))
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return response.Code, body.Code
}

func on(context.Context) agenticadmin.State {
	return agenticadmin.State{Enabled: true, AssistantEnabled: true}
}

func TestThePanelOpensForABrowserSessionOnly(t *testing.T) {
	cfg := Config{Settings: on}
	for name, user := range map[string]auth.User{
		"a token":               person(auth.CredentialKindMCP, 0),
		"a run token":           person(auth.CredentialKindRun, 0),
		"a session with no row": person(auth.CredentialKindSession, 0),
	} {
		status, code := call(t, cfg, user, http.MethodPost, PanelPath)
		if status != http.StatusForbidden || code != string(faults.AdminMcpPlanBrowserOnly) {
			t.Errorf("%s: %d %s", name, status, code)
		}
	}
	status, code := call(t, cfg, person(auth.CredentialKindSealed, 7), http.MethodPost, PanelPath)
	if status != http.StatusForbidden || code != string(faults.AdminAssistantSealedSession) {
		t.Errorf("a sealed session: %d %s", status, code)
	}
}

func TestThePanelDoesNotOpenWithTheSwitchOffOrForcedOff(t *testing.T) {
	for name, settings := range map[string]func(context.Context) agenticadmin.State{
		"enabled off":   func(context.Context) agenticadmin.State { return agenticadmin.State{AssistantEnabled: true} },
		"assistant off": func(context.Context) agenticadmin.State { return agenticadmin.State{Enabled: true} },
		"forced off": func(context.Context) agenticadmin.State {
			return agenticadmin.State{Enabled: true, AssistantEnabled: true, ForcedOff: true}
		},
	} {
		status, code := call(t, Config{Settings: settings}, person(auth.CredentialKindSession, 7), http.MethodPost, PanelPath)
		if status != http.StatusForbidden || code != string(faults.AdminAssistantSwitchedOff) {
			t.Errorf("%s: %d %s", name, status, code)
		}
	}
}

func TestTheEventsOfATurnAreForABrowserSessionOnly(t *testing.T) {
	authorizer := TurnEvents{Settings: on}
	for name, user := range map[string]auth.User{
		"a token":     person(auth.CredentialKindMCP, 0),
		"a run token": person(auth.CredentialKindRun, 0),
	} {
		ctx := auth.ContextWithAuthenticatedUser(context.Background(), user, auth.AuthenticationSourceToken)
		if err := authorizer.AuthorizeExecutionEvents(ctx, "p", "e"); err != executionapi.ErrExecutionEventsForbidden {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := authorizer.AuthorizeExecutionEvents(context.Background(), "p", "e"); err != executionapi.ErrExecutionEventsForbidden {
		t.Errorf("nobody: %v", err)
	}
}

// A refused opening raises the refusal signal of the administration agents, with
// the person and a reason of a closed set.
func TestARefusedOpeningRaisesASecuritySignal(t *testing.T) {
	recorder := &accesssignaltest.Recorder{}
	router := chi.NewRouter()
	New(Config{Settings: func(context.Context) agenticadmin.State { return agenticadmin.State{} }}).Register(router)
	request := httptest.NewRequest(http.MethodPost, PanelPath, nil).WithContext(
		auth.ContextWithAuthenticatedUser(context.Background(), person(auth.CredentialKindSession, 7), auth.AuthenticationSourceSession))
	accesssignaltest.Wrap(router, recorder, "").ServeHTTP(httptest.NewRecorder(), request)
	got := recorder.Refusals()
	if len(got) != 1 || got[0].Kind != accesssignal.KindAgentAdminRefused || got[0].Reason != "console_assistant_switched_off" {
		t.Fatalf("signals: %+v", got)
	}
	if got[0].UserGUID.String() != personID {
		t.Fatalf("the signal names %s", got[0].UserGUID)
	}
}
