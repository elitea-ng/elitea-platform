package configurations_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type currentConfigurationReaderStub struct {
	list  func(context.Context, configurationapp.CurrentConfigurationListRequest) (configurationapp.CurrentConfigurationListResult, error)
	get   func(context.Context, objectids.ProjectID, objectids.ConfigurationID) (configurationapp.CurrentConfiguration, error)
	calls int
}

func (stub *currentConfigurationReaderStub) List(
	ctx context.Context,
	request configurationapp.CurrentConfigurationListRequest,
) (configurationapp.CurrentConfigurationListResult, error) {
	stub.calls++
	if stub.list == nil {
		return configurationapp.CurrentConfigurationListResult{}, nil
	}
	return stub.list(ctx, request)
}

func (stub *currentConfigurationReaderStub) Get(
	ctx context.Context,
	projectID objectids.ProjectID,
	configurationID objectids.ConfigurationID,
) (configurationapp.CurrentConfiguration, error) {
	stub.calls++
	if stub.get == nil {
		return configurationapp.CurrentConfiguration{}, nil
	}
	return stub.get(ctx, projectID, configurationID)
}

type currentReadPrincipalValidatorFunc func(context.Context, auth.User) (auth.User, error)

func (function currentReadPrincipalValidatorFunc) ValidatePrincipal(ctx context.Context, user auth.User) (auth.User, error) {
	return function(ctx, user)
}

func TestCurrentConfigurationReadRouteBindsExactCurrentPathsAndPermissions(t *testing.T) {
	if handler.CurrentConfigurationListPath != "/api/v2/configurations/configurations/{projectID}" ||
		handler.CurrentConfigurationDetailsPath != "/api/v2/configurations/configuration/{projectID}/{configID}" ||
		handler.CurrentConfigurationReadMode != auth.PermissionModeDefault ||
		handler.CurrentConfigurationListPermission != "configurations.configurations.list" ||
		handler.CurrentConfigurationGetPermission != "configurations.configuration.details" {
		t.Fatalf(
			"current contract drifted: list=%q details=%q mode=%q permissions=%q,%q",
			handler.CurrentConfigurationListPath,
			handler.CurrentConfigurationDetailsPath,
			handler.CurrentConfigurationReadMode,
			handler.CurrentConfigurationListPermission,
			handler.CurrentConfigurationGetPermission,
		)
	}

	reader := &currentConfigurationReaderStub{}
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
		return user, nil
	})
	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{}, nil
	})
	authConfig := apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}}

	for name, test := range map[string]struct {
		reader          handler.CurrentConfigurationReader
		publicProjectID objectids.ProjectID
		authConfig      apimw.AuthConfig
		permissions     auth.PermissionResolver
		noTracing       bool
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
		"missing tracing rule": {
			reader: reader, publicProjectID: objectids.ProjectIDFromTestNumber(1), authConfig: authConfig, permissions: permissions, noTracing: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			tracing := testTracingRule(t, true)
			if test.noTracing {
				tracing = handler.TracingRule{}
			}
			if _, err := handler.NewCurrentConfigurationReadRoute(
				test.reader,
				test.publicProjectID,
				test.authConfig,
				test.permissions,
				tracing,
			); !errors.Is(err, handler.ErrInvalidCurrentConfigurationReadRoute) {
				t.Fatalf("error = %v, want %v", err, handler.ErrInvalidCurrentConfigurationReadRoute)
			}
		})
	}
}

func TestCurrentConfigurationListRoutePreservesQueryAndResponseContract(t *testing.T) {
	createdAt := time.Date(2026, time.July, 22, 12, 0, 0, 0, time.UTC)
	options := map[string]any{}
	reader := &currentConfigurationReaderStub{
		list: func(_ context.Context, request configurationapp.CurrentConfigurationListRequest) (configurationapp.CurrentConfigurationListResult, error) {
			if request.ProjectID != objectids.ProjectIDFromTestNumber(7) || request.PublicProjectID != objectids.ProjectIDFromTestNumber(1) ||
				len(request.IDs) != 2 || request.IDs[0] != objectids.ConfigurationIDFromTestNumber(9) || request.IDs[1] != objectids.ConfigurationIDFromTestNumber(8) ||
				request.Offset != 0 || request.Limit != 25 ||
				!request.IncludeShared || request.SharedOffset != -3 || request.SharedLimit != 0 ||
				request.Query != "docs" || request.SortBy != "label" || request.SortOrder != "asc" {
				t.Fatalf("unexpected list request: %+v", request)
			}
			if strings.Join(request.Types, ",") != "github,confluence" ||
				strings.Join(request.Sections, ",") != "integration,toolkit" {
				t.Fatalf("filters were not preserved: types=%v sections=%v", request.Types, request.Sections)
			}
			return configurationapp.CurrentConfigurationListResult{
				CurrentConfigurationPage: configurationapp.CurrentConfigurationPage{
					Total: 1, Offset: 0, Limit: 25,
					Items: []configurationapp.CurrentConfiguration{{
						ID: objectids.ConfigurationIDFromTestNumber(9), ProjectID: objectids.ProjectIDFromTestNumber(7),
						EliteaTitle: "team_docs", Type: "confluence", Section: "integration",
						Data: map[string]any{"url": "https://example.invalid"}, Meta: map[string]any{},
						Source: "user", CreatedAt: createdAt, Options: &options,
					}},
				},
				Shared: &configurationapp.CurrentConfigurationPage{Items: []configurationapp.CurrentConfiguration{}, Limit: 20},
			}, nil
		},
	}
	permissionCalls := 0
	permissions := permissionResolverFunc(func(_ context.Context, user auth.User, mode, projectID string) (auth.PermissionResolution, error) {
		permissionCalls++
		if user.UserID != "00000000-0000-0000-0000-000000000011" || mode != auth.PermissionModeDefault || projectID != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("permission input user=%+v mode=%q project=%q", user, mode, projectID)
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentConfigurationListPermission}}, nil
	})
	route := newCurrentConfigurationReadRoute(t, reader, permissions)

	request := currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007?ids=00000000-0000-0000-0000-000000000009,00000000-0000-0000-0000-000000000008,00000000-0000-0000-0000-000000000009&type=github&type=confluence&section=integration&section=toolkit&offset=not-an-int&limit=25&include_shared=TrUe&shared_offset=-3&shared_limit=bad&query=docs&sort_by=label&sort_order=asc",
		"10.0.0.8:43120",
	)
	response := httptest.NewRecorder()
	route.ServeHTTP(response, request)

	if response.Code != http.StatusOK || reader.calls != 1 || permissionCalls != 1 {
		t.Fatalf("status=%d reader_calls=%d permission_calls=%d body=%s", response.Code, reader.calls, permissionCalls, response.Body.String())
	}
	for _, fragment := range []string{
		`"total":1`, `"offset":0`, `"limit":25`, `"items":[{`,
		`"elitea_title":"team_docs"`, `"data":{"url":"https://example.invalid"}`,
		`"is_pinned":false`, `"options":{}`, `"shared":{"total":0,"items":[]`,
	} {
		if !strings.Contains(response.Body.String(), fragment) {
			t.Fatalf("response %s does not contain %s", response.Body.String(), fragment)
		}
	}
	if strings.Contains(response.Body.String(), `"name"`) {
		t.Fatalf("prototype field leaked into current response: %s", response.Body.String())
	}
}

func TestCurrentConfigurationDetailsRouteMapsNotFoundAndExactDTO(t *testing.T) {
	createdAt := time.Date(2026, time.July, 22, 12, 0, 0, 0, time.UTC)
	options := map[string]any{"embedding_model": []any{}}
	reader := &currentConfigurationReaderStub{
		get: func(_ context.Context, projectID objectids.ProjectID, configurationID objectids.ConfigurationID) (configurationapp.CurrentConfiguration, error) {
			if projectID != objectids.ProjectIDFromTestNumber(7) {
				t.Fatalf("project id = %s, want 7", projectID)
			}
			if configurationID == objectids.ConfigurationIDFromTestNumber(404) {
				return configurationapp.CurrentConfiguration{}, configurationapp.ErrCurrentConfigurationNotFound
			}
			if configurationID != objectids.ConfigurationIDFromTestNumber(9) {
				t.Fatalf("configuration id = %d, want 9", configurationID)
			}
			return configurationapp.CurrentConfiguration{
				ID: objectids.ConfigurationIDFromTestNumber(9), ProjectID: objectids.ProjectIDFromTestNumber(7),
				EliteaTitle: "team_docs", Type: "confluence", Section: "integration",
				Data: map[string]any{}, Meta: map[string]any{}, Source: "user",
				CreatedAt: createdAt, Options: &options,
			}, nil
		},
	}
	permissions := permissionResolverFunc(func(_ context.Context, _ auth.User, mode, projectID string) (auth.PermissionResolution, error) {
		if mode != auth.PermissionModeDefault || projectID != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("permission mode=%q project=%q", mode, projectID)
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentConfigurationGetPermission}}, nil
	})
	route := newCurrentConfigurationReadRoute(t, reader, permissions)

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009",
		"10.0.0.8:43120",
	))
	if response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), `"elitea_title":"team_docs"`) ||
		!strings.Contains(response.Body.String(), `"options":{"embedding_model":[]}`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}

	notFound := httptest.NewRecorder()
	route.ServeHTTP(notFound, currentReadRequest(
		http.MethodGet,
		"/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000404",
		"10.0.0.8:43120",
	))
	if notFound.Code != http.StatusNotFound || notFound.Body.String() != "{\"error\":\"Configuration not found\"}\n" {
		t.Fatalf("status=%d body=%q", notFound.Code, notFound.Body.String())
	}
}

func TestCurrentConfigurationReadRouteRejectsBeforeServiceAndOtherMethods(t *testing.T) {
	reader := &currentConfigurationReaderStub{}
	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11)}, nil
	})
	route := newCurrentConfigurationReadRoute(t, reader, permissions)

	for name, test := range map[string]struct {
		method     string
		path       string
		remoteAddr string
		forged     bool
		wantStatus int
	}{
		"forged X-Auth-* identity without a session": {
			method: http.MethodGet, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007",
			remoteAddr: "192.0.2.9:443", forged: true, wantStatus: http.StatusUnauthorized,
		},
		"permission denied": {
			method: http.MethodGet, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007",
			remoteAddr: "10.0.0.8:43120", wantStatus: http.StatusForbidden,
		},
		"invalid project before resolver": {
			method: http.MethodGet, path: "/api/v2/configurations/configurations/not-an-id",
			remoteAddr: "10.0.0.8:43120", wantStatus: http.StatusForbidden,
		},
		"post is not exposed": {
			method: http.MethodPost, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007",
			remoteAddr: "10.0.0.8:43120", wantStatus: http.StatusMethodNotAllowed,
		},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := currentReadRequest(test.method, test.path, test.remoteAddr)
			if test.forged {
				request.Header.Del("Cookie")
				authtest.ForgeXAuth(request, "00000000-0000-0000-0000-000000000011")
			}
			route.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.wantStatus, response.Body.String())
			}
		})
	}
	if reader.calls != 0 {
		t.Fatalf("denied requests reached service %d times", reader.calls)
	}
}

func newCurrentConfigurationReadRoute(
	t *testing.T,
	reader handler.CurrentConfigurationReader,
	permissions auth.PermissionResolver,
) *handler.CurrentConfigurationReadRoute {
	t.Helper()
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) {
		if user.ID != "00000000-0000-0000-0000-000000000011" || user.UserID != "00000000-0000-0000-0000-000000000011" || user.AuthType != "session" {
			t.Fatalf("unexpected forwarded principal: %+v", user)
		}
		return user, nil
	})
	route, err := handler.NewCurrentConfigurationReadRoute(
		reader,
		objectids.ProjectIDFromTestNumber(1),
		apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}},
		permissions,
		testTracingRule(t, true),
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func currentReadRequest(method, path, remoteAddress string) *http.Request {
	request := httptest.NewRequest(method, path, nil)
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	request.RemoteAddr = remoteAddress
	return request
}

// TestCurrentConfigurationReadRouteWithholdsAnotherMembersUnsharedRow is the
// route half of #922: a `shared: false` row belongs to the member who created
// it, so the project page must not list it for anybody else and the detail
// route must not serve it by id either.
//
// The two halves are asserted together on purpose. Filtering only the list
// would leave the id as the whole access control.
func TestCurrentConfigurationReadRouteWithholdsAnotherMembersUnsharedRow(t *testing.T) {
	var viewer = objectids.UserIDFromTestNumber(11)
	other := objectids.UserIDFromTestNumber(12)
	own := viewer

	var listViewer *objectids.UserID
	rows := map[objectids.ConfigurationID]configurationapp.CurrentConfiguration{
		// Another member's private row.
		objectids.ConfigurationIDFromTestNumber(9): {ID: objectids.ConfigurationIDFromTestNumber(9), ProjectID: objectids.ProjectIDFromTestNumber(7), EliteaTitle: "member_private", Type: "aha", Section: "credentials", AuthorID: &other},
		// Another member's SHARED row: a project credential, visible to all.
		objectids.ConfigurationIDFromTestNumber(10): {ID: objectids.ConfigurationIDFromTestNumber(10), ProjectID: objectids.ProjectIDFromTestNumber(7), EliteaTitle: "team_shared", Type: "aha", Section: "credentials", AuthorID: &other, Shared: true},
		// The viewer's own private row.
		objectids.ConfigurationIDFromTestNumber(11): {ID: objectids.ConfigurationIDFromTestNumber(11), ProjectID: objectids.ProjectIDFromTestNumber(7), EliteaTitle: "my_private", Type: "aha", Section: "credentials", AuthorID: &own},
		// A row nobody authored — the shape the seeds write.
		objectids.ConfigurationIDFromTestNumber(12): {ID: objectids.ConfigurationIDFromTestNumber(12), ProjectID: objectids.ProjectIDFromTestNumber(7), EliteaTitle: "seeded", Type: "aha", Section: "credentials"},
	}
	reader := &currentConfigurationReaderStub{
		list: func(_ context.Context, request configurationapp.CurrentConfigurationListRequest) (configurationapp.CurrentConfigurationListResult, error) {
			listViewer = request.ViewerID
			return configurationapp.CurrentConfigurationListResult{}, nil
		},
		get: func(_ context.Context, _ objectids.ProjectID, configurationID objectids.ConfigurationID) (configurationapp.CurrentConfiguration, error) {
			row, ok := rows[configurationID]
			if !ok {
				return configurationapp.CurrentConfiguration{}, configurationapp.ErrCurrentConfigurationNotFound
			}
			row.Data = map[string]any{}
			row.Meta = map[string]any{}
			return row, nil
		},
	}
	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{
			handler.CurrentConfigurationListPermission,
			handler.CurrentConfigurationGetPermission,
		}}, nil
	})
	route := newCurrentConfigurationReadRoute(t, reader, permissions)

	listResponse := httptest.NewRecorder()
	route.ServeHTTP(listResponse, currentReadRequest(
		http.MethodGet, "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007", "10.0.0.8:43120"))
	if listResponse.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listResponse.Code, listResponse.Body.String())
	}
	if listViewer == nil || *listViewer != viewer {
		t.Fatalf("list request carried viewer %v, want %s", listViewer, viewer)
	}

	for name, test := range map[string]struct {
		configurationID objectids.ConfigurationID
		wantStatus      int
	}{
		"another member's private row is not served": {configurationID: objectids.ConfigurationIDFromTestNumber(9), wantStatus: http.StatusNotFound},
		"a shared row is served":                     {configurationID: objectids.ConfigurationIDFromTestNumber(10), wantStatus: http.StatusOK},
		"the viewer's own private row is served":     {configurationID: objectids.ConfigurationIDFromTestNumber(11), wantStatus: http.StatusOK},
		"an unauthored row is served":                {configurationID: objectids.ConfigurationIDFromTestNumber(12), wantStatus: http.StatusOK},
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			route.ServeHTTP(response, currentReadRequest(
				http.MethodGet,
				"/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/"+test.configurationID.String(),
				"10.0.0.8:43120",
			))
			if response.Code != test.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", response.Code, test.wantStatus, response.Body.String())
			}
		})
	}
}
