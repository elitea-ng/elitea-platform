package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	platformauth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// membershipResolver admits the caller to the projects it lists, with the
// permission the project's model list needs, and answers the way every
// resolver answers a project the caller does not belong to: denied.
type membershipResolver struct {
	projects map[string]bool
	asked    []string
}

func (m *membershipResolver) ResolvePermissions(
	_ context.Context, _ platformauth.User, _ string, projectID string,
) (platformauth.PermissionResolution, error) {
	m.asked = append(m.asked, projectID)
	if !m.projects[projectID] {
		return platformauth.PermissionResolution{}, platformauth.ErrPermissionDenied
	}
	return platformauth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{runtimeCapabilitiesProjectPermission}}, nil
}

func capabilitiesRequest(target string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	return request.WithContext(platformauth.ContextWithUser(request.Context(), platformauth.User{ID: "00000000-0000-0000-0000-000000000011"}))
}

// Issue 4233: the capability answer may speak of a project's own models only
// to a member of that project. Without a project it is open to any signed-in
// caller as before; a project the caller does not belong to answers 403 and the
// handler, which reads that project's models, is never reached.
func TestRuntimeCapabilitiesRouteGatesTheProject(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		target string
		status int
		served bool
	}{
		{"no project is the deployment's answer", "/runtime_capabilities", http.StatusOK, true},
		{"a project of the caller", "/runtime_capabilities?project_id=00000000-0000-0000-0000-000000000007", http.StatusOK, true},
		{"a project of somebody else", "/runtime_capabilities?project_id=00000000-0000-0000-0000-000000000008", http.StatusForbidden, false},
		{"a malformed project", "/runtime_capabilities?project_id=abc", http.StatusBadRequest, false},
		{"a zero project", "/runtime_capabilities?project_id=00000000-0000-0000-0000-000000000000", http.StatusBadRequest, false},
		{"an empty project", "/runtime_capabilities?project_id=", http.StatusBadRequest, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolver := &membershipResolver{projects: map[string]bool{"00000000-0000-0000-0000-000000000007": true}}
			served := false
			route := runtimeCapabilitiesRoute(resolver, func(w http.ResponseWriter, _ *http.Request) {
				served = true
				w.WriteHeader(http.StatusOK)
			})
			response := httptest.NewRecorder()
			route.ServeHTTP(response, capabilitiesRequest(tc.target))
			if response.Code != tc.status {
				t.Errorf("status=%d, want %d: %s", response.Code, tc.status, response.Body.String())
			}
			if served != tc.served {
				t.Errorf("handler reached=%v, want %v", served, tc.served)
			}
		})
	}
}
