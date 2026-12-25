package configurations_test

import (
	"context"

	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// recordedChanges records what a write path announced (issue #3515).
type recordedChanges struct {
	mu     sync.Mutex
	rows   []string
	vaults []objectids.ProjectID
	models []objectids.ProjectID
}

func (r *recordedChanges) RowChanged(_ context.Context, owner objectids.ProjectID, configurationID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rows = append(r.rows, configurationIDOf(owner, configurationID))
}

func (r *recordedChanges) VaultChanged(_ context.Context, owner objectids.ProjectID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.vaults = append(r.vaults, owner)
}

func (r *recordedChanges) ModelsChanged(_ context.Context, owner objectids.ProjectID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.models = append(r.models, owner)
}

func configurationIDOf(owner objectids.ProjectID, configurationID string) string {
	return owner.String() + "/" + configurationID
}

// sectionReader answers one row of a fixed section, so the delete path can
// tell a credential row from another before it removes it.
type sectionReader struct{ section string }

func (sectionReader) List(
	context.Context, configurationapp.CurrentConfigurationListRequest,
) (configurationapp.CurrentConfigurationListResult, error) {
	return configurationapp.CurrentConfigurationListResult{}, nil
}

func (r sectionReader) Get(_ context.Context, projectID objectids.ProjectID, id objectids.ConfigurationID) (configurationapp.CurrentConfiguration, error) {
	return configurationapp.CurrentConfiguration{
		ID: id, ProjectID: projectID, Type: "open_ai", Section: r.section,
	}, nil
}

func credentialChangeRoute(
	t *testing.T, mutator handler.CurrentConfigurationMutator, reader handler.CurrentConfigurationReader,
	permission string, changes *recordedChanges,
) *handler.CurrentConfigurationMutationRoute {
	t.Helper()
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
		return user, nil
	})
	route, err := handler.NewCurrentConfigurationMutationRoute(
		mutator, reader,
		apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}},
		allowCurrentMutationPermission(permission, objectids.UserIDFromTestNumber(42)),
		testTracingRule(t, true),
	)
	if err != nil {
		t.Fatal(err)
	}
	return route.WithCredentialChanges(changes)
}

// An update of an ai_credentials row announces the row by its id after the
// write; an update of a model row announces a models change (issue #3501);
// an update of another section announces nothing.
func TestCurrentConfigurationUpdateAnnouncesACredentialRow(t *testing.T) {
	for _, tc := range []struct {
		section string
		want    int
		models  int
	}{{"ai_credentials", 1, 0}, {"credentials", 0, 0}, {"llm", 0, 1}, {"embedding", 0, 1}} {
		changes := &recordedChanges{}
		mutator := &currentConfigurationMutatorStub{
			update: func(context.Context, configurationapp.CurrentConfigurationUpdateRequest) (configurationapp.CurrentConfiguration, error) {
				return configurationapp.CurrentConfiguration{
					ID: objectids.ConfigurationIDFromTestNumber(9), ProjectID: objectids.ProjectIDFromTestNumber(7),
					EliteaTitle: "openai", Type: "open_ai", Section: tc.section,
					Data: map[string]any{}, Meta: map[string]any{}, Source: "user",
				}, nil
			},
		}
		route := credentialChangeRoute(t, mutator, currentMutationReader{}, handler.CurrentConfigurationUpdatePermission, changes)
		response := httptest.NewRecorder()
		route.ServeHTTP(response, currentMutationRequest(http.MethodPut, "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009", `{"shared":true}`))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d body %s", tc.section, response.Code, response.Body.String())
		}
		if len(changes.rows) != tc.want || len(changes.vaults) != 0 || len(changes.models) != tc.models {
			t.Fatalf("%s: announced rows %v vaults %v models %v, want %d row and %d models",
				tc.section, changes.rows, changes.vaults, changes.models, tc.want, tc.models)
		}
		if tc.models == 1 && changes.models[0] != objectids.ProjectIDFromTestNumber(7) {
			t.Fatalf("%s: models change of %v, want project 7", tc.section, changes.models)
		}
		if tc.want == 1 && changes.rows[0] != objectids.ProjectIDFromTestNumber(7).String()+"/00000000-0000-0000-0000-000000000009" {
			t.Fatalf("announced %q", changes.rows[0])
		}
	}
}

// A delete announces the credential row it removed, only after the delete
// succeeded.
func TestCurrentConfigurationDeleteAnnouncesACredentialRowAfterTheDelete(t *testing.T) {
	changes := &recordedChanges{}
	fail := true
	mutator := &currentConfigurationMutatorStub{
		delete: func(context.Context, configurationapp.CurrentConfigurationDeleteRequest) error {
			if fail {
				return configurationapp.ErrCurrentConfigurationNotFound
			}
			return nil
		},
	}
	reader := sectionReader{section: "ai_credentials"}
	route := credentialChangeRoute(t, mutator, reader, handler.CurrentConfigurationDeletePermission, changes)

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentMutationRequest(http.MethodDelete, "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009", ""))
	if response.Code == http.StatusNoContent || len(changes.rows) != 0 {
		t.Fatalf("a failed delete answered %d and announced %v", response.Code, changes.rows)
	}

	fail = false
	response = httptest.NewRecorder()
	route.ServeHTTP(response, currentMutationRequest(http.MethodDelete, "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009", ""))
	if response.Code != http.StatusNoContent {
		t.Fatalf("status %d", response.Code)
	}
	if len(changes.rows) != 1 || changes.rows[0] != objectids.ProjectIDFromTestNumber(7).String()+"/00000000-0000-0000-0000-000000000009" {
		t.Fatalf("announced %v, want project 7 and row 9", changes.rows)
	}

	// The delete of a model row announces a models change (issue #3501).
	models := &recordedChanges{}
	route = credentialChangeRoute(t, mutator, sectionReader{section: "llm"}, handler.CurrentConfigurationDeletePermission, models)
	response = httptest.NewRecorder()
	route.ServeHTTP(response, currentMutationRequest(http.MethodDelete, "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009", ""))
	if response.Code != http.StatusNoContent || len(models.models) != 1 || models.models[0] != objectids.ProjectIDFromTestNumber(7) || len(models.rows) != 0 {
		t.Fatalf("model delete: status %d models %v rows %v", response.Code, models.models, models.rows)
	}
}

// Without a notifier the route works as before.
func TestCurrentConfigurationMutationWithoutNotifier(t *testing.T) {
	mutator := &currentConfigurationMutatorStub{delete: func(context.Context, configurationapp.CurrentConfigurationDeleteRequest) error {
		return nil
	}}
	route := newCurrentConfigurationMutationRoute(t, mutator, allowCurrentMutationPermission(handler.CurrentConfigurationDeletePermission, objectids.UserIDFromTestNumber(42)))
	route = route.WithCredentialChanges(nil)
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentMutationRequest(http.MethodDelete, "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009", ""))
	if response.Code != http.StatusNoContent {
		t.Fatalf("status %d", response.Code)
	}
}
