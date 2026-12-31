package configurations_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type currentModelCatalogReaderStub struct {
	get   func(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error)
	calls int
}

func (stub *currentModelCatalogReaderStub) Get(
	ctx context.Context,
	query configurationapp.CurrentModelCatalogQuery,
) (configurationapp.CurrentModelCatalogResponse, error) {
	stub.calls++
	if stub.get == nil {
		return configurationapp.CurrentModelCatalogResponse{}, nil
	}
	return stub.get(ctx, query)
}

func TestCurrentModelCatalogRouteBindsCurrentPathAndSafeReadPermission(t *testing.T) {
	if handler.CurrentModelCatalogPath != "/api/v2/configurations/models/{projectID}" ||
		handler.CurrentModelCatalogMode != auth.PermissionModeDefault ||
		handler.CurrentModelCatalogPermission != "configurations.configurations.list" {
		t.Fatalf(
			"current model route drifted: path=%q mode=%q permission=%q",
			handler.CurrentModelCatalogPath,
			handler.CurrentModelCatalogMode,
			handler.CurrentModelCatalogPermission,
		)
	}

	reader := &currentModelCatalogReaderStub{}
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })
	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{}, nil
	})
	authConfig := apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}}

	for name, test := range map[string]struct {
		reader          handler.CurrentModelCatalogReader
		publicProjectID objectids.ProjectID
		authConfig      apimw.AuthConfig
		permissions     auth.PermissionResolver
	}{
		"missing reader":         {publicProjectID: objectids.ProjectIDFromTestNumber(1), authConfig: authConfig, permissions: permissions},
		"missing public project": {reader: reader, authConfig: authConfig, permissions: permissions},
		"missing principal": {
			reader: reader, publicProjectID: objectids.ProjectIDFromTestNumber(1),
			authConfig: apimw.AuthConfig{FormSessions: authtest.FormSessions{}}, permissions: permissions,
		},
		"no credential reader": {
			reader: reader, publicProjectID: objectids.ProjectIDFromTestNumber(1),
			authConfig: apimw.AuthConfig{PrincipalValidator: principal}, permissions: permissions,
		},
		"missing permissions": {reader: reader, publicProjectID: objectids.ProjectIDFromTestNumber(1), authConfig: authConfig},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := handler.NewCurrentModelCatalogRoute(
				test.reader,
				test.publicProjectID,
				test.authConfig,
				test.permissions,
			); !errors.Is(err, handler.ErrInvalidCurrentModelCatalogRoute) {
				t.Fatalf("error = %v, want %v", err, handler.ErrInvalidCurrentModelCatalogRoute)
			}
		})
	}
}

func TestCurrentModelCatalogRoutePreservesSelectionAndResponse(t *testing.T) {
	reader := &currentModelCatalogReaderStub{
		get: func(_ context.Context, query configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
			if query.ProjectID != objectids.ProjectIDFromTestNumber(7) || query.PublicProjectID != objectids.ProjectIDFromTestNumber(1) ||
				query.Section != configurationapp.CurrentModelSectionEmbedding || !query.IncludeShared {
				t.Fatalf("unexpected model query: %+v", query)
			}
			name := "embed-current"
			projectID := objectids.ProjectIDFromTestNumber(7)
			return configurationapp.CurrentModelCatalogResponse{
				Total: 1,
				Items: []configurationapp.CurrentModelCatalogItem{{
					Name: name, ProjectID: projectID, Shared: false, Default: true,
				}},
				DefaultModelName:      &name,
				DefaultModelProjectID: &projectID,
			}, nil
		},
	}
	permissionCalls := 0
	permissions := permissionResolverFunc(func(_ context.Context, user auth.User, mode, projectID string) (auth.PermissionResolution, error) {
		permissionCalls++
		if user.UserID != "00000000-0000-0000-0000-000000000011" || mode != auth.PermissionModeDefault || projectID != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("permission input user=%+v mode=%q project=%q", user, mode, projectID)
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentModelCatalogPermission}}, nil
	})
	route := newCurrentModelCatalogRoute(t, reader, permissions)

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007?section=EmBeDdInG&include_shared=TrUe",
		"10.0.0.8:43120",
	))

	if response.Code != http.StatusOK || reader.calls != 1 || permissionCalls != 1 {
		t.Fatalf("status=%d reader_calls=%d permission_calls=%d body=%s", response.Code, reader.calls, permissionCalls, response.Body.String())
	}
	for _, fragment := range []string{
		`"total":1`, `"name":"embed-current"`, `"project_id":"00000000-0000-0000-0000-000000000007"`,
		`"shared":false`, `"default":true`, `"default_model_name":"embed-current"`,
	} {
		if !strings.Contains(response.Body.String(), fragment) {
			t.Fatalf("response %s does not contain %s", response.Body.String(), fragment)
		}
	}
}

func TestCurrentModelCatalogRouteDefaultsToLLMAndFailsClosed(t *testing.T) {
	reader := &currentModelCatalogReaderStub{
		get: func(_ context.Context, query configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
			if query.Section != configurationapp.CurrentModelSectionLLM || query.IncludeShared {
				t.Fatalf("unexpected default query: %+v", query)
			}
			return configurationapp.CurrentModelCatalogResponse{}, configurationapp.ErrInvalidCurrentModelCatalogRequest
		},
	}
	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentModelCatalogPermission}}, nil
	})
	route := newCurrentModelCatalogRoute(t, reader, permissions)

	invalid := httptest.NewRecorder()
	route.ServeHTTP(invalid, currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007",
		"10.0.0.8:43120",
	))
	if invalid.Code != http.StatusBadRequest || invalid.Body.String() != "{\"error\":\"invalid model catalog request\"}\n" {
		t.Fatalf("status=%d body=%q", invalid.Code, invalid.Body.String())
	}

	unknownReader := &currentModelCatalogReaderStub{}
	unknown := newCurrentModelCatalogRoute(t, unknownReader, permissions)
	unknownResponse := httptest.NewRecorder()
	unknown.ServeHTTP(unknownResponse, currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007?section=unknown-current-section",
		"10.0.0.8:43120",
	))
	if unknownResponse.Code != http.StatusOK || unknownReader.calls != 0 ||
		unknownResponse.Body.String() != "{\"total\":0,\"items\":[],\"default_model_name\":null,\"default_model_project_id\":null}\n" {
		t.Fatalf("unknown status=%d calls=%d body=%q", unknownResponse.Code, unknownReader.calls, unknownResponse.Body.String())
	}

	deniedReader := &currentModelCatalogReaderStub{}
	denied := newCurrentModelCatalogRoute(t, deniedReader, permissionResolverFunc(
		func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11)}, nil
		},
	))
	response := httptest.NewRecorder()
	denied.ServeHTTP(response, currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007",
		"10.0.0.8:43120",
	))
	if response.Code != http.StatusForbidden || deniedReader.calls != 0 {
		t.Fatalf("status=%d service_calls=%d body=%s", response.Code, deniedReader.calls, response.Body.String())
	}
}

func newCurrentModelCatalogRoute(
	t *testing.T,
	reader handler.CurrentModelCatalogReader,
	permissions auth.PermissionResolver,
) *handler.CurrentModelCatalogRoute {
	t.Helper()
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })
	route, err := handler.NewCurrentModelCatalogRoute(
		reader,
		objectids.ProjectIDFromTestNumber(1),
		apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}},
		permissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

// A caller that leaves while the catalogue is read is not a failure: 499, no
// body, DEBUG. A real failure (a database error, the request's own deadline)
// stays a 500 at ERROR, and so does a cancellation that is not the request's.
func TestCurrentModelCatalogRouteAnswersAbandonedReadsWith499(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentModelCatalogPermission}}, nil
	})
	const path = "/api/v2/configurations/models/00000000-0000-0000-0000-000000000007"
	serve := func(t *testing.T, readErr error, cancelRequest bool) *httptest.ResponseRecorder {
		t.Helper()
		logs.Reset()
		reader := &currentModelCatalogReaderStub{
			get: func(context.Context, configurationapp.CurrentModelCatalogQuery) (configurationapp.CurrentModelCatalogResponse, error) {
				return configurationapp.CurrentModelCatalogResponse{}, readErr
			},
		}
		request := currentReadRequest(http.MethodGet, path, "10.0.0.8:43120")
		if cancelRequest {
			ctx, cancel := context.WithCancel(request.Context())
			cancel()
			request = request.WithContext(ctx)
		}
		response := httptest.NewRecorder()
		newCurrentModelCatalogRoute(t, reader, permissions).ServeHTTP(response, request)
		return response
	}

	gone := serve(t, context.Canceled, true)
	if gone.Code != 499 || gone.Body.Len() != 0 {
		t.Fatalf("an abandoned read: status=%d body=%q, want 499 and no body", gone.Code, gone.Body.String())
	}
	if strings.Contains(logs.String(), "level=ERROR") || !strings.Contains(logs.String(), "level=DEBUG") {
		t.Fatalf("an abandoned read must log at debug only: %s", logs.String())
	}

	failed := serve(t, errors.New("connection reset by peer"), false)
	if failed.Code != http.StatusInternalServerError || !strings.Contains(logs.String(), "level=ERROR") {
		t.Fatalf("a database error: status=%d log=%s, want 500 at ERROR", failed.Code, logs.String())
	}
	// context.Canceled from somewhere else while the request is alive is not
	// a caller leaving.
	internal := serve(t, context.Canceled, false)
	if internal.Code != http.StatusInternalServerError {
		t.Fatalf("a cancellation inside the service while the caller waits: status=%d, want 500", internal.Code)
	}
	// The request's own deadline is a failure, not a departure.
	deadline := serve(t, context.DeadlineExceeded, false)
	if deadline.Code != http.StatusInternalServerError {
		t.Fatalf("a deadline: status=%d, want 500", deadline.Code)
	}
}
