package projects_test

// The create route's HTTP contract (#333): who may reach it, which `{mode}`
// answers it, and what it does with a body.
//
// The database effects are asserted in
// internal/application/projectprovisioning/provisioner_postgres_integration_test.go
// against a real PostgreSQL. This file covers the layer above that: a caller
// without the permission must never reach the provisioner at all, which is a
// property no database assertion can show.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/go-chi/chi/v5"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// stubProvisioner records what the handler passed down. Each hook defaults to a
// t.Fatal via the constructors below, so a route that reaches the wrong half of
// the interface fails loudly instead of silently returning a zero value.
type stubProvisioner struct {
	provision   func(context.Context, projectprovisioning.Request) (projectprovisioning.Result, error)
	deprovision func(context.Context, objectids.ProjectID) (projectprovisioning.Result, error)
}

func (s stubProvisioner) Provision(
	ctx context.Context,
	request projectprovisioning.Request,
) (projectprovisioning.Result, error) {
	return s.provision(ctx, request)
}

func (s stubProvisioner) Deprovision(ctx context.Context, projectID objectids.ProjectID, _ ...projectprovisioning.DeprovisionOption) (projectprovisioning.Result, error) {
	return s.deprovision(ctx, projectID)
}

// provisionerFunc builds a stub whose Provision is the given function and whose
// Deprovision must never be called.
func provisionerFunc(
	t *testing.T,
	provision func(context.Context, projectprovisioning.Request) (projectprovisioning.Result, error),
) stubProvisioner {
	t.Helper()
	return stubProvisioner{
		provision: provision,
		deprovision: func(context.Context, objectids.ProjectID) (projectprovisioning.Result, error) {
			t.Fatal("the create route called Deprovision")
			return projectprovisioning.Result{}, nil
		},
	}
}

// unreachableProvisioner fails the test if either half is reached.
func unreachableProvisioner(t *testing.T) stubProvisioner {
	t.Helper()
	return stubProvisioner{
		provision: func(context.Context, projectprovisioning.Request) (projectprovisioning.Result, error) {
			t.Fatal("provisioning ran for a request that must be refused")
			return projectprovisioning.Result{}, nil
		},
		deprovision: func(context.Context, objectids.ProjectID) (projectprovisioning.Result, error) {
			t.Fatal("deprovisioning ran for a request that must be refused")
			return projectprovisioning.Result{}, nil
		},
	}
}

// createRouter mounts the real Routes() so the middleware under test is the one
// production wires, not a re-declaration of it.
func createRouter(
	t *testing.T,
	resolver auth.PermissionResolver,
	provisioner handler.ProjectProvisioner,
) *chi.Mux {
	t.Helper()
	options := []handler.Option{}
	if resolver != nil {
		options = append(options, handler.WithPermissionResolver(resolver))
	}
	if provisioner != nil {
		options = append(options, handler.WithProvisioner(provisioner))
	}
	router := chi.NewRouter()
	router.Mount("/projects", handler.NewHandler(nil, options...).Routes())
	return router
}

func createBody(t *testing.T, payload map[string]any) *bytes.Reader {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.NewReader(encoded)
}

// grantingResolver answers with the requested permissions for the given mode.
func grantingResolver(mode string, permissions ...string) auth.PermissionResolver {
	return permissionResolverFunc(func(
		_ context.Context, _ auth.User, requestedMode, _ string,
	) (auth.PermissionResolution, error) {
		if requestedMode != mode {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7)}, nil
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(7), Permissions: permissions}, nil
	})
}

// TestCreateProjectIsGated is the acceptance criterion "a caller without the
// permission gets 403".
//
// The provisioner fails the test if it is ever reached, so this asserts that
// provisioning does not RUN, not merely that the response says 403. A gate that
// answered 403 after creating the tenant would pass a status-only check.
func TestCreateProjectIsGated(t *testing.T) {
	unreachable := unreachableProvisioner(t)

	for name, test := range map[string]struct {
		resolver auth.PermissionResolver
		user     *auth.User
		want     int
	}{
		"unauthenticated": {
			resolver: grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
			user:     nil,
			want:     http.StatusUnauthorized,
		},
		// Fail-closed: a Handler built without a resolver must refuse rather
		// than run ungated.
		"no resolver": {
			resolver: nil,
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
		"resolver grants nothing": {
			resolver: grantingResolver(auth.PermissionModeAdministration),
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
		// The caller holds a neighbouring projects permission but not create.
		"wrong permission": {
			resolver: grantingResolver(auth.PermissionModeAdministration, "projects.projects.project.view"),
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
		// Holding the permission in the DEFAULT mode must not reach an
		// administration-mode route. 0069 deliberately grants it only centrally.
		"right permission in the wrong mode": {
			resolver: grantingResolver(auth.PermissionModeDefault, handler.CreateProjectPermission),
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
	} {
		t.Run(name, func(t *testing.T) {
			router := createRouter(t, test.resolver, unreachable)
			request := httptest.NewRequest(
				http.MethodPost, "/projects/project/administration",
				createBody(t, map[string]any{"name": "Refused"}),
			)
			request.Header.Set("Content-Type", "application/json")
			if test.user != nil {
				request = withUser(request, *test.user)
			}
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, request)

			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body=%s",
					recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
}

// TestCreateProjectAnswersOnlyTheAdministrationMode reproduces the reference's
// route table: the legacy runtime registers create on AdminAPI alone, and
// ProjectAPI has no `post`, so `POST /projects/project/default` is a 404 there.
func TestCreateProjectAnswersOnlyTheAdministrationMode(t *testing.T) {
	unreachable := unreachableProvisioner(t)
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
		unreachable,
	)

	for _, mode := range []string{"default", "developer", "Administration"} {
		t.Run(mode, func(t *testing.T) {
			request := withUser(
				httptest.NewRequest(http.MethodPost, "/projects/project/"+mode,
					createBody(t, map[string]any{"name": "Wrong Mode"})),
				auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			)
			request.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, request)

			if recorder.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want 404; body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

// TestCreateProjectPassesTheAuthenticatedOwnerAndHardcodedRole pins the two
// values the reference refuses to take from a request body: the owner is
// `g.auth.id`, and the granted role list is the literal ['admin'].
//
// A caller that could name either one could create a project owned by someone
// else, or hand itself a role of its choosing.
func TestCreateProjectPassesTheAuthenticatedOwnerAndHardcodedRole(t *testing.T) {
	var captured projectprovisioning.Request
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
		provisionerFunc(t, func(
			_ context.Context, request projectprovisioning.Request,
		) (projectprovisioning.Result, error) {
			captured = request
			return projectprovisioning.Result{ProjectID: objectids.ProjectIDFromTestNumber(42)}, nil
		}),
	)

	request := withUser(
		httptest.NewRequest(http.MethodPost, "/projects/project/administration",
			createBody(t, map[string]any{
				"name": "Owned Project",
				// Both ignored on purpose.
				"owner_id": 999,
				"roles":    []string{"super_admin"},
				// A bare string, which ProjectCreatePD also accepts.
				"project_admin_email": "admin@example.test",
			})),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
	)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201; body=%s", recorder.Code, recorder.Body.String())
	}
	if captured.OwnerID != objectids.UserIDFromTestNumber(7) {
		t.Errorf("owner id = %s, want 7 (the authenticated caller, not the body's 999)", captured.OwnerID)
	}
	if len(captured.AdminRoles) != 1 || captured.AdminRoles[0] != "admin" {
		t.Errorf("admin roles = %v, want [admin]", captured.AdminRoles)
	}
	if len(captured.AdminEmails) != 1 || captured.AdminEmails[0] != "admin@example.test" {
		t.Errorf("admin emails = %v, want [admin@example.test]", captured.AdminEmails)
	}

	var body struct {
		ID            *string `json:"id"`
		Steps         []any   `json:"steps"`
		RollbackSteps []any   `json:"rollback_steps"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if want := objectids.ProjectIDFromTestNumber(42).String(); body.ID == nil || *body.ID != want {
		t.Errorf("response id = %v, want %s", body.ID, want)
	}
	if body.Steps == nil || body.RollbackSteps == nil {
		t.Error("steps and rollback_steps must be arrays, never null")
	}
}

// TestCreateProjectAppliesTheReferenceQuotaDefaults pins ProjectCreatePD's
// defaults. A Go zero value reaching these columns would give a new project a
// VCU ceiling of 0 rather than 5000 — a project that cannot spend anything.
func TestCreateProjectAppliesTheReferenceQuotaDefaults(t *testing.T) {
	var captured projectprovisioning.Request
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
		provisionerFunc(t, func(
			_ context.Context, request projectprovisioning.Request,
		) (projectprovisioning.Result, error) {
			captured = request
			return projectprovisioning.Result{ProjectID: objectids.ProjectIDFromTestNumber(1)}, nil
		}),
	)

	request := withUser(
		httptest.NewRequest(http.MethodPost, "/projects/project/administration",
			// Only cpu_limit is supplied, and it is supplied as 0 — which must
			// survive as 0 rather than being replaced by the -1 default.
			createBody(t, map[string]any{"name": "Defaults", "cpu_limit": 0})),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
	)
	request.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(httptest.NewRecorder(), request)

	want := projectprovisioning.DefaultLimits()
	want.CPULimit = 0
	if captured.Limits != want {
		t.Errorf("limits = %+v, want %+v", captured.Limits, want)
	}
}

// TestCreateProjectRejectsAnEmptyName mirrors ProjectCreatePD's
// `constr(min_length=1)`.
func TestCreateProjectRejectsAnEmptyName(t *testing.T) {
	unreachable := unreachableProvisioner(t)
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
		unreachable,
	)

	for _, payload := range []map[string]any{{}, {"name": ""}, {"name": "   "}} {
		request := withUser(
			httptest.NewRequest(http.MethodPost, "/projects/project/administration",
				createBody(t, payload)),
			auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
		)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()

		router.ServeHTTP(recorder, request)

		if recorder.Code != http.StatusBadRequest {
			t.Errorf("payload %v: status = %d, want 400", payload, recorder.Code)
		}
	}
}

// Creating a project applies the reserved-name rule that renaming applies, with
// the same case and whitespace handling. A name that only contains the prefix
// further in is allowed.
func TestCreateProjectAppliesTheReservedNameRule(t *testing.T) {
	var provisioned []string
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
		provisionerFunc(t, func(_ context.Context, request projectprovisioning.Request) (projectprovisioning.Result, error) {
			provisioned = append(provisioned, request.Name)
			return projectprovisioning.Result{ProjectID: objectids.ProjectIDFromTestNumber(9)}, nil
		}),
	)
	post := func(name string) *httptest.ResponseRecorder {
		request := withUser(
			httptest.NewRequest(http.MethodPost, "/projects/project/administration", createBody(t, map[string]any{"name": name})),
			auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
		)
		request.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		return recorder
	}
	for _, name := range []string{"project_user_00000000-0000-0000-0000-000000000005", "PROJECT_USER_5", "  Project_User_x", "\tproject_user_"} {
		if recorder := post(name); recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), "reserved_project_name") {
			t.Errorf("%q: status %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
	if len(provisioned) != 0 {
		t.Fatalf("provisioned %v", provisioned)
	}
	for _, name := range []string{"Team A", "my_project_user_1", "project user 1"} {
		if recorder := post(name); recorder.Code != http.StatusCreated {
			t.Errorf("%q: status %d %s", name, recorder.Code, recorder.Body.String())
		}
	}
}

// TestDeleteProjectIsGated is the same fail-closed argument for the delete
// route, which is the destructive one: it drops a tenant schema with CASCADE.
func TestDeleteProjectIsGated(t *testing.T) {
	unreachable := unreachableProvisioner(t)

	for name, test := range map[string]struct {
		resolver auth.PermissionResolver
		user     *auth.User
		want     int
	}{
		"unauthenticated": {
			resolver: grantingResolver(auth.PermissionModeAdministration, handler.DeleteProjectPermission),
			user:     nil,
			want:     http.StatusUnauthorized,
		},
		"no resolver": {
			resolver: nil,
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
		// Holding CREATE does not confer DELETE. They are separate strings in
		// the reference and separate rows in the grant migration.
		"create permission only": {
			resolver: grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
		"right permission in the wrong mode": {
			resolver: grantingResolver(auth.PermissionModeDefault, handler.DeleteProjectPermission),
			user:     &auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
			want:     http.StatusForbidden,
		},
	} {
		t.Run(name, func(t *testing.T) {
			router := createRouter(t, test.resolver, unreachable)
			request := httptest.NewRequest(
				http.MethodDelete, "/projects/project/administration/"+objectids.ProjectIDFromTestNumber(42).String(), nil)
			if test.user != nil {
				request = withUser(request, *test.user)
			}
			recorder := httptest.NewRecorder()

			router.ServeHTTP(recorder, request)

			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body=%s",
					recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
}

// TestDeleteProjectReportsAFailedRemovalAsAnError pins the deviation from the
// reference, which answers 200 no matter what its steps did. A delete that left
// the project behind must not read as a success.
func TestDeleteProjectReportsAFailedRemovalAsAnError(t *testing.T) {
	failing := stubProvisioner{
		provision: func(context.Context, projectprovisioning.Request) (projectprovisioning.Result, error) {
			t.Fatal("the delete route called Provision")
			return projectprovisioning.Result{}, nil
		},
		deprovision: func(_ context.Context, projectID objectids.ProjectID) (projectprovisioning.Result, error) {
			if projectID != objectids.ProjectIDFromTestNumber(42) {
				t.Errorf("project id = %s, want %s", projectID, objectids.ProjectIDFromTestNumber(42))
			}
			return projectprovisioning.Result{ProjectID: projectID},
				projectprovisioning.ErrProjectNotRemoved
		},
	}
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.DeleteProjectPermission),
		failing,
	)
	request := withUser(
		httptest.NewRequest(http.MethodDelete, "/projects/project/administration/"+objectids.ProjectIDFromTestNumber(42).String(), nil),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
	)
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500; body=%s", recorder.Code, recorder.Body.String())
	}
}

func deleteWith(t *testing.T, result projectprovisioning.Result, err error) *httptest.ResponseRecorder {
	t.Helper()
	stub := stubProvisioner{
		provision: func(context.Context, projectprovisioning.Request) (projectprovisioning.Result, error) {
			t.Fatal("the delete route called Provision")
			return projectprovisioning.Result{}, nil
		},
		deprovision: func(context.Context, objectids.ProjectID) (projectprovisioning.Result, error) { return result, err },
	}
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.DeleteProjectPermission), stub)
	request := withUser(
		httptest.NewRequest(http.MethodDelete, "/projects/project/administration/"+objectids.ProjectIDFromTestNumber(42).String(), nil),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
	)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// Active work is retryable: 409 with advice, and no step list because nothing ran.
func TestDeleteProjectAnswersConflictWhileWorkIsActive(t *testing.T) {
	recorder := deleteWith(t, projectprovisioning.Result{}, projectprovisioning.ErrProjectWorkActive)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409; body=%s", recorder.Code, recorder.Body.String())
	}
	body := recorder.Body.String()
	if !strings.Contains(body, "stop them or wait") || !strings.Contains(body, "retry") {
		t.Fatalf("the 409 does not tell the caller to stop or wait and retry: %s", body)
	}
}

// A delete that lost a race to another delete of the same project finds no
// row: 404, the same as any other id with no project.
func TestDeleteProjectAnswersNotFoundToTheLoserOfTwoDeletes(t *testing.T) {
	recorder := deleteWith(t, projectprovisioning.Result{}, projectprovisioning.ErrProjectNotFound)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", recorder.Code, recorder.Body.String())
	}
}

// The project is gone but its vectors are not: 202 Accepted listing the
// pending step and carrying the per-step detail; the cleanup journal retries
// it.
func TestDeleteProjectListsTheVectorStepItCouldNotFinish(t *testing.T) {
	failed := false
	result := projectprovisioning.Result{
		ProjectID: objectids.ProjectIDFromTestNumber(42),
		Pending:   []string{projectprovisioning.StepVectorData},
		RollbackSteps: []projectprovisioning.StepStatus{
			{Step: projectprovisioning.StepVectorData, Initialized: true, OK: &failed, Msg: "step vector_data did not complete"},
		},
	}
	err := errors.New("vector_data: elitea-vector unavailable")

	recorder := deleteWith(t, result, err)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Steps   []projectprovisioning.StepStatus `json:"steps"`
		Pending []string                         `json:"pending"`
		Message string                           `json:"message"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v; body=%s", err, recorder.Body.String())
	}
	if len(body.Steps) != 1 || body.Steps[0].Step != projectprovisioning.StepVectorData {
		t.Errorf("steps = %+v", body.Steps)
	}
	if len(body.Pending) != 1 || body.Pending[0] != projectprovisioning.StepVectorData {
		t.Errorf("pending = %v, want the vector step", body.Pending)
	}
	if !strings.Contains(body.Message, "continues in the background") {
		t.Errorf("message does not say the cleanup continues: %q", body.Message)
	}
}

// Every pending step is listed whichever combination arrives, the status is 202
// whenever anything was left, and the body never carries the underlying errors.
func TestDeleteProjectListsEveryPendingStepWithoutLeakingErrors(t *testing.T) {
	failed := false
	result := projectprovisioning.Result{
		ProjectID: objectids.ProjectIDFromTestNumber(42),
		Pending: []string{
			projectprovisioning.StepArtifactBuckets, projectprovisioning.StepProjectSchema,
			projectprovisioning.StepVectorData,
		},
		RollbackSteps: []projectprovisioning.StepStatus{
			{Step: projectprovisioning.StepArtifactBuckets, Initialized: true, OK: &failed, Msg: "x"},
			{Step: projectprovisioning.StepProjectSchema, Initialized: true, OK: &failed, Msg: "z"},
			{Step: projectprovisioning.StepVectorData, Initialized: true, OK: &failed, Msg: "y"},
		},
	}
	err := errors.Join(
		projectprovisioning.ErrTenantSchemaNotRemoved,
		projectprovisioning.ErrArtifactsNotRemoved,
		errors.New("vector_data: dial tcp 10.0.0.9:9443: secret-detail"),
	)

	recorder := deleteWith(t, result, err)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202; body=%s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Steps   []projectprovisioning.StepStatus `json:"steps"`
		Pending []string                         `json:"pending"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v; body=%s", err, recorder.Body.String())
	}
	if len(body.Pending) != 3 {
		t.Errorf("pending = %v, want the three steps", body.Pending)
	}
	for _, leak := range []string{"secret-detail", "10.0.0.9"} {
		if strings.Contains(recorder.Body.String(), leak) {
			t.Errorf("the body leaks the underlying error (%s): %s", leak, recorder.Body.String())
		}
	}
	if len(body.Steps) != 3 {
		t.Errorf("steps=%d, want the 3 steps", len(body.Steps))
	}
}

// A delete whose budget ran out before a step ran has no error at all, only a
// pending list: still 202. A delete with nothing pending is 200.
func TestDeleteProjectAnswers202ForPendingWithoutAnErrorAnd200WhenDone(t *testing.T) {
	pending := deleteWith(t, projectprovisioning.Result{
		ProjectID: objectids.ProjectIDFromTestNumber(42), Pending: []string{projectprovisioning.StepArtifactBuckets},
	}, nil)
	if pending.Code != http.StatusAccepted {
		t.Fatalf("pending without an error: status = %d, want 202; body=%s", pending.Code, pending.Body.String())
	}
	if !strings.Contains(pending.Body.String(), `"pending":["artifact_buckets"]`) {
		t.Fatalf("the 202 does not list the pending step: %s", pending.Body.String())
	}

	done := deleteWith(t, projectprovisioning.Result{ProjectID: objectids.ProjectIDFromTestNumber(42)}, nil)
	if done.Code != http.StatusOK {
		t.Fatalf("nothing pending: status = %d, want 200; body=%s", done.Code, done.Body.String())
	}
	if strings.Contains(done.Body.String(), "pending") {
		t.Fatalf("a finished delete carries a pending list: %s", done.Body.String())
	}
}

// A delete that did not happen is a 500 that says so, whatever the cause; the
// leftovers of a delete that did happen are never one.
func TestDeleteProjectFailuresBeforeTheDecisionAreServerErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"not removed": {projectprovisioning.ErrProjectNotRemoved, "was not removed"},
		"unknown":     {errors.New("boom"), "was not removed"},
	} {
		recorder := deleteWith(t, projectprovisioning.Result{}, tc.err)
		if recorder.Code != http.StatusInternalServerError {
			t.Errorf("%s: status = %d, want 500", name, recorder.Code)
		}
		if !strings.Contains(recorder.Body.String(), tc.want) {
			t.Errorf("%s: body does not mention %q: %s", name, tc.want, recorder.Body.String())
		}
	}
}

// TestDeleteProjectAnswersNotFoundForAnUnknownProject keeps "no such project"
// distinct from "deleted nothing", which the reference conflates: its
// `delete_project` returns a 2-tuple that the caller wraps as
// `{'steps': (None, 404)}` with a 200 status.
func TestDeleteProjectAnswersNotFoundForAnUnknownProject(t *testing.T) {
	missing := stubProvisioner{
		provision: func(context.Context, projectprovisioning.Request) (projectprovisioning.Result, error) {
			t.Fatal("the delete route called Provision")
			return projectprovisioning.Result{}, nil
		},
		deprovision: func(context.Context, objectids.ProjectID) (projectprovisioning.Result, error) {
			return projectprovisioning.Result{}, projectprovisioning.ErrProjectNotFound
		},
	}
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.DeleteProjectPermission),
		missing,
	)
	request := withUser(
		httptest.NewRequest(http.MethodDelete, "/projects/project/administration/999", nil),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
	)
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404; body=%s", recorder.Code, recorder.Body.String())
	}
}

// TestCreateProjectWithoutAProvisionerIsUnavailable proves a misconfigured
// deployment reports a missing dependency rather than a missing endpoint — and,
// more importantly, never answers 201 without provisioning anything.
func TestCreateProjectWithoutAProvisionerIsUnavailable(t *testing.T) {
	router := createRouter(t,
		grantingResolver(auth.PermissionModeAdministration, handler.CreateProjectPermission),
		nil,
	)
	request := withUser(
		httptest.NewRequest(http.MethodPost, "/projects/project/administration",
			createBody(t, map[string]any{"name": "No Backend"})),
		auth.User{ID: objectids.UserIDFromTestNumber(7).String(), UserID: objectids.UserIDFromTestNumber(7).String()},
	)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body=%s", recorder.Code, recorder.Body.String())
	}
}
