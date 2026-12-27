package connectorrequests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/connectorapproval"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
)

type noGrants struct{}

func (noGrants) ApprovedConnectors(context.Context, objectids.ProjectID) ([]connectorapproval.ApprovedConnector, error) {
	return nil, nil
}

func catalogueAnswer(t *testing.T, scope platformconfig.ToolkitTargetScope, governed bool) map[string]any {
	t.Helper()
	gate, err := connectorapproval.NewGate(func(context.Context) (platformconfig.CatalogueSettings, error) {
		return platformconfig.CatalogueSettings{ToolkitTargetScope: scope}, nil
	}, noGrants{}, governed)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/connector_catalogue/1", nil)
	routes := chi.NewRouteContext()
	routes.URLParams.Add("projectID", "00000000-0000-0000-0000-000000000001")
	request = request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routes))
	recorder := httptest.NewRecorder()
	NewHandler(&createStore{}, gate).Catalogue(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status %d %s", recorder.Code, recorder.Body)
	}
	var answer map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
		t.Fatal(err)
	}
	return answer
}

// The catalogue answer names the scope in force, so a form can tell a person
// that a list is required before they save (ADR-0044 amendment 2).
func TestCatalogueNamesTheToolkitTargetScopeInForce(t *testing.T) {
	for _, tc := range []struct {
		name     string
		scope    platformconfig.ToolkitTargetScope
		governed bool
		want     string
	}{
		{"open by default", platformconfig.ToolkitTargetScopeOpen, false, "open"},
		{"set to required", platformconfig.ToolkitTargetScopeRequired, false, "required"},
		{"forced by the governed profile", platformconfig.ToolkitTargetScopeOpen, true, "required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := catalogueAnswer(t, tc.scope, tc.governed)["toolkit_target_scope"]; got != tc.want {
				t.Fatalf("toolkit_target_scope = %v, want %s", got, tc.want)
			}
		})
	}
}
