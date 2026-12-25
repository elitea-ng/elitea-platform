package configurations_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	configurationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/configurations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type currentModelDefaultWrite struct {
	ProjectID       objectids.ProjectID
	Name            string
	TargetProjectID objectids.ProjectID
	Section         string
}

type currentModelDefaultWriterStub struct {
	mu     sync.Mutex
	writes []currentModelDefaultWrite
	err    error
}

func (stub *currentModelDefaultWriterStub) SetCurrentModelDefault(
	_ context.Context,
	selection configurationapp.CurrentModelDefaultSelection,
) error {
	stub.mu.Lock()
	defer stub.mu.Unlock()
	stub.writes = append(stub.writes, currentModelDefaultWrite{
		ProjectID:       selection.ProjectID,
		Name:            selection.Name,
		TargetProjectID: selection.TargetProjectID,
		Section:         selection.Section,
	})
	return stub.err
}

func (stub *currentModelDefaultWriterStub) snapshot() []currentModelDefaultWrite {
	stub.mu.Lock()
	defer stub.mu.Unlock()
	return append([]currentModelDefaultWrite(nil), stub.writes...)
}

func TestCurrentModelDefaultRouteBindsCurrentPathAndUpdatePermission(t *testing.T) {
	if handler.CurrentModelDefaultPath != "/api/v2/configurations/models/{projectID}" ||
		handler.CurrentModelDefaultMode != auth.PermissionModeDefault ||
		handler.CurrentModelDefaultPermission != "configurations.configuration.update" {
		t.Fatalf(
			"current model-default contract drifted: path=%q mode=%q permission=%q",
			handler.CurrentModelDefaultPath,
			handler.CurrentModelDefaultMode,
			handler.CurrentModelDefaultPermission,
		)
	}

	writer := &currentModelDefaultWriterStub{}
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })
	permissions := permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{}, nil
	})
	authConfig := apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}}

	for name, test := range map[string]struct {
		writer      handler.CurrentModelDefaultWriter
		authConfig  apimw.AuthConfig
		permissions auth.PermissionResolver
	}{
		"missing writer":       {authConfig: authConfig, permissions: permissions},
		"missing principal":    {writer: writer, authConfig: apimw.AuthConfig{FormSessions: authtest.FormSessions{}}, permissions: permissions},
		"no credential reader": {writer: writer, authConfig: apimw.AuthConfig{PrincipalValidator: principal}, permissions: permissions},
		"missing permissions":  {writer: writer, authConfig: authConfig},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := handler.NewCurrentModelDefaultRoute(
				test.writer,
				test.authConfig,
				test.permissions,
			); !errors.Is(err, handler.ErrInvalidCurrentModelDefaultRoute) {
				t.Fatalf("error = %v, want %v", err, handler.ErrInvalidCurrentModelDefaultRoute)
			}
		})
	}
}

func TestCurrentModelDefaultRoutePreservesBodyAndResponseContract(t *testing.T) {
	writer := &currentModelDefaultWriterStub{}
	permissionCalls := 0
	permissions := permissionResolverFunc(func(_ context.Context, user auth.User, mode, projectID string) (auth.PermissionResolution, error) {
		permissionCalls++
		if user.UserID != "00000000-0000-0000-0000-000000000011" || mode != auth.PermissionModeDefault || projectID != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("permission input user=%+v mode=%q project=%q", user, mode, projectID)
		}
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentModelDefaultPermission}}, nil
	})
	route := newCurrentModelDefaultRoute(t, writer, permissions)

	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentModelDefaultRequest(
		`{"name":"gpt-5.1","target_project_id":"00000000-0000-0000-0000-000000000002","extra":"ignored"}`,
	))
	if response.Code != http.StatusOK || response.Body.String() != "{\"result\":\"success\"}\n" || permissionCalls != 1 {
		t.Fatalf("status=%d permission_calls=%d body=%q", response.Code, permissionCalls, response.Body.String())
	}
	writes := writer.snapshot()
	if len(writes) != 1 || writes[0] != (currentModelDefaultWrite{
		ProjectID: objectids.ProjectIDFromTestNumber(7), Name: "gpt-5.1", TargetProjectID: objectids.ProjectIDFromTestNumber(2), Section: "llm",
	}) {
		t.Fatalf("writes=%+v", writes)
	}
}

func TestCurrentModelDefaultRoutePreservesOptionalSectionWithoutVisibilityLookup(t *testing.T) {
	writer := &currentModelDefaultWriterStub{}
	permissions := allowCurrentModelDefaultPermission()
	route := newCurrentModelDefaultRoute(t, writer, permissions)

	for _, body := range []string{
		`{"name":"not-in-catalog","target_project_id":"00000000-0000-0000-0000-000000000003","section":"embedding"}`,
		`{"name":"nullable-section","target_project_id":"00000000-0000-0000-0000-000000000001","section":null}`,
	} {
		response := httptest.NewRecorder()
		route.ServeHTTP(response, currentModelDefaultRequest(body))
		if response.Code != http.StatusOK {
			t.Fatalf("body=%s status=%d response=%s", body, response.Code, response.Body.String())
		}
	}

	writes := writer.snapshot()
	if len(writes) != 2 ||
		writes[0].Name != "not-in-catalog" || writes[0].TargetProjectID != objectids.ProjectIDFromTestNumber(3) || writes[0].Section != "embedding" ||
		writes[1].Name != "nullable-section" || writes[1].TargetProjectID != objectids.ProjectIDFromTestNumber(1) || writes[1].Section != "None" {
		t.Fatalf("writes=%+v", writes)
	}
}

func TestCurrentModelDefaultRouteRejectsInvalidInputAndPermissionBeforeWrite(t *testing.T) {
	for name, body := range map[string]string{
		"missing name":      `{"target_project_id":"00000000-0000-0000-0000-000000000002"}`,
		"numeric name":      `{"name":2,"target_project_id":"00000000-0000-0000-0000-000000000002"}`,
		"missing target":    `{"name":"gpt"}`,
		"number as target":  `{"name":"gpt","target_project_id":2}`,
		"number as text":    `{"name":"gpt","target_project_id":"2"}`,
		"fractional target": `{"name":"gpt","target_project_id":2.1}`,
		"exponent string":   `{"name":"gpt","target_project_id":"2e0"}`,
		"upper-case GUID":   `{"name":"gpt","target_project_id":"00000000-0000-0000-0000-00000000000A"}`,
		"nil GUID":          `{"name":"gpt","target_project_id":"00000000-0000-0000-0000-000000000000"}`,
		"numeric section":   `{"name":"gpt","target_project_id":"00000000-0000-0000-0000-000000000002","section":3}`,
	} {
		t.Run(name, func(t *testing.T) {
			writer := &currentModelDefaultWriterStub{}
			route := newCurrentModelDefaultRoute(t, writer, allowCurrentModelDefaultPermission())
			response := httptest.NewRecorder()
			route.ServeHTTP(response, currentModelDefaultRequest(body))
			if response.Code != http.StatusBadRequest ||
				!strings.Contains(response.Body.String(), `"error":"invalid request body"`) ||
				len(writer.snapshot()) != 0 {
				t.Fatalf("status=%d writes=%+v body=%s", response.Code, writer.snapshot(), response.Body.String())
			}
		})
	}

	deniedWriter := &currentModelDefaultWriterStub{}
	denied := newCurrentModelDefaultRoute(t, deniedWriter, permissionResolverFunc(
		func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
			return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentConfigurationListPermission}}, nil
		},
	))
	response := httptest.NewRecorder()
	denied.ServeHTTP(response, currentModelDefaultRequest(`{"name":"gpt","target_project_id":"00000000-0000-0000-0000-000000000002"}`))
	if response.Code != http.StatusForbidden || len(deniedWriter.snapshot()) != 0 {
		t.Fatalf("status=%d writes=%+v body=%s", response.Code, deniedWriter.snapshot(), response.Body.String())
	}
}

func TestCurrentModelDefaultRouteMapsVaultFailureWithoutLeak(t *testing.T) {
	writer := &currentModelDefaultWriterStub{err: errors.New("vault-database-password-canary")}
	route := newCurrentModelDefaultRoute(t, writer, allowCurrentModelDefaultPermission())
	response := httptest.NewRecorder()
	route.ServeHTTP(response, currentModelDefaultRequest(`{"name":"secret-name-canary","target_project_id":"00000000-0000-0000-0000-000000000002"}`))
	if response.Code != http.StatusBadRequest || response.Body.String() != "{\"result\":\"error\"}\n" ||
		strings.Contains(response.Body.String(), "canary") {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
}

func TestCurrentModelDefaultRouteIsSafeForConcurrentRequests(t *testing.T) {
	writer := &currentModelDefaultWriterStub{}
	route := newCurrentModelDefaultRoute(t, writer, allowCurrentModelDefaultPermission())
	const requests = 32
	statuses := make(chan int, requests)
	var group sync.WaitGroup
	group.Add(requests)
	for index := 0; index < requests; index++ {
		go func() {
			defer group.Done()
			response := httptest.NewRecorder()
			route.ServeHTTP(response, currentModelDefaultRequest(`{"name":"gpt","target_project_id":"00000000-0000-0000-0000-000000000002"}`))
			statuses <- response.Code
		}()
	}
	group.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("status=%d", status)
		}
	}
	if writes := writer.snapshot(); len(writes) != requests {
		t.Fatalf("writes=%d want=%d", len(writes), requests)
	}
}

func newCurrentModelDefaultRoute(
	t *testing.T,
	writer handler.CurrentModelDefaultWriter,
	permissions auth.PermissionResolver,
) *handler.CurrentModelDefaultRoute {
	t.Helper()
	principal := currentReadPrincipalValidatorFunc(func(_ context.Context, user auth.User) (auth.User, error) { return user, nil })
	route, err := handler.NewCurrentModelDefaultRoute(
		writer,
		apimw.AuthConfig{PrincipalValidator: principal, FormSessions: authtest.FormSessions{}},
		permissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}

func allowCurrentModelDefaultPermission() auth.PermissionResolver {
	return permissionResolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(11), Permissions: []string{handler.CurrentModelDefaultPermission}}, nil
	})
}

func currentModelDefaultRequest(body string) *http.Request {
	request := httptest.NewRequest(
		http.MethodPost,
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007",
		bytes.NewBufferString(body),
	)
	request.Header.Set("Content-Type", "application/json")
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	request.RemoteAddr = "10.0.0.8:43120"
	return request
}
