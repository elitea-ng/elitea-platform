package configurations_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

const toolsInRequestsPath = "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009"

// ADR-0073, story 4812: "Tools in requests" of a project's model is written
// through the same route and with the same permission as the neighbouring model
// settings (the maximum input, the context window). A caller who may not update
// a configuration cannot change it, and the mutator is never reached.
func TestToolsInRequestsOfAProjectModelNeedsThePermissionToUpdateIt(t *testing.T) {
	for _, held := range []string{
		handler.CurrentConfigurationListPermission,
		handler.CurrentConfigurationGetPermission,
		handler.CurrentConfigurationCreatePermission,
		handler.CurrentConfigurationDeletePermission,
	} {
		mutator := &currentConfigurationMutatorStub{}
		route := newCurrentConfigurationMutationRoute(t, mutator, permissionResolverFunc(
			func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
				return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42), Permissions: []string{held}}, nil
			},
		))
		response := httptest.NewRecorder()
		route.ServeHTTP(response, currentMutationRequest(http.MethodPut, toolsInRequestsPath, `{"data":{"tools_in_requests":"send_all"}}`))
		if response.Code != http.StatusForbidden || mutator.calls != 0 {
			t.Errorf("holding only %q: status %d, mutator calls %d, want 403 and none", held, response.Code, mutator.calls)
		}
	}
}

// The caller who may update the row changes the value, and the change is
// announced as a models change, so every agent that uses the model reads it from
// its next run (the audit of the neighbouring settings is this announcement and
// the version trail of the row; none of them has an event of its own).
func TestToolsInRequestsOfAProjectModelIsWrittenAndAnnounced(t *testing.T) {
	var written any
	mutator := &currentConfigurationMutatorStub{
		update: func(_ context.Context, request configurationapp.CurrentConfigurationUpdateRequest) (configurationapp.CurrentConfiguration, error) {
			written = request.Data["tools_in_requests"]
			return configurationapp.CurrentConfiguration{
				ID: objectids.ConfigurationIDFromTestNumber(9), ProjectID: objectids.ProjectIDFromTestNumber(7),
				EliteaTitle: "weak", Type: "llm_model", Section: "llm",
				Data: map[string]any{"tools_in_requests": "send_all"}, Meta: map[string]any{}, Source: "user",
			}, nil
		},
	}
	changes := &recordedChanges{}
	route := credentialChangeRoute(t, mutator, currentMutationReader{}, handler.CurrentConfigurationUpdatePermission, changes)
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentMutationRequest(http.MethodPut, toolsInRequestsPath, `{"data":{"tools_in_requests":"send_all"}}`))
	if response.Code != http.StatusOK {
		t.Fatalf("status %d body %s", response.Code, response.Body.String())
	}
	if written != "send_all" {
		t.Fatalf("the mutator got %v", written)
	}
	if len(changes.models) != 1 || changes.models[0] != objectids.ProjectIDFromTestNumber(7) {
		t.Fatalf("models changes %v, want project 7 once", changes.models)
	}
}
