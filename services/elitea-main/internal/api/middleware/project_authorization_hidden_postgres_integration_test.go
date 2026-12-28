package middleware_test

// The admin assistant's hidden project (ADR-0064 section 4, issue 3829) is
// opened by nobody through a project route: the standing super_admin, who
// opens every other project (the control), is refused by the same gate.
//
// It runs on the real schema: 001_initial.sql and the shared corpus.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
)

func TestTheHiddenProjectIsRefusedToTheStandingSuperAdmin(t *testing.T) {
	pool := newProjectAccessDatabase(t)
	ordinary := objectids.ProjectIDFromTestNumber(4301)
	hidden := objectids.ProjectIDFromTestNumber(4302)
	for _, statement := range []string{
		fmt.Sprintf(`INSERT INTO centry.project (id, name, owner_id) VALUES
			('%s', 'ordinary', '00000000-0000-0000-0000-000000000001'),
			('%s', 'hidden', '00000000-0000-0000-0000-000000000001')`, ordinary, hidden),
		`INSERT INTO public.auth_core__user (email, name) VALUES ('hidden-super@autotest.local', 'Super')`,
		`INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT account.id, role.id FROM public.auth_core__user account
			JOIN public.auth_core__role role ON role.mode = 'administration' AND role.name = 'super_admin'
			WHERE account.email = 'hidden-super@autotest.local'`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
	// The marker of a project whose provisioning did not end (no ready_at): it
	// is already hidden and already refused.
	if _, err := pool.Exec(t.Context(),
		`INSERT INTO `+assistantproject.Table+` (singleton, project_guid) VALUES (true, $1)`, hidden); err != nil {
		t.Fatalf("name the hidden project: %v", err)
	}
	var id objectids.UserID
	if err := pool.QueryRow(t.Context(),
		`SELECT id FROM public.auth_core__user WHERE email = 'hidden-super@autotest.local'`).Scan(&id); err != nil {
		t.Fatalf("read the person: %v", err)
	}
	router := chi.NewRouter()
	router.With(apimw.RequireProjectAccess(pool)).Get("/p/{projectID}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	for project, want := range map[objectids.ProjectID]int{ordinary: http.StatusOK, hidden: http.StatusForbidden} {
		principal := auth.User{ID: fmt.Sprint(id), UserID: fmt.Sprint(id), CredentialKind: auth.CredentialKindSession}
		request := httptest.NewRequest(http.MethodGet, "/p/"+project.String(), nil)
		request = request.WithContext(auth.ContextWithUser(request.Context(), principal))
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != want {
			t.Fatalf("the super_admin on project %s: %d %s, want %d", project, recorder.Code, recorder.Body.String(), want)
		}
	}
}
