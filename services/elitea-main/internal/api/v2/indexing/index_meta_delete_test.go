package indexing_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indexing"
	indexmetaapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/indexmeta"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

type currentIndexMetaDeleteStub struct {
	request indexmetaapp.DeleteRequest
	err     error
	calls   int
}

func (s *currentIndexMetaDeleteStub) Delete(
	_ context.Context,
	request indexmetaapp.DeleteRequest,
) error {
	s.calls++
	s.request = request
	return s.err
}

func TestCurrentIndexMetaDeleteRoutePreservesCurrentContract(t *testing.T) {
	if handler.CurrentIndexMetaDeletePath !=
		"/api/v2/elitea_core/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}" ||
		handler.CurrentIndexMetaDeletePermission !=
			"models.applications.index_meta.delete" ||
		handler.CurrentIndexMetaDeleteMode != auth.PermissionModeDefault {
		t.Fatalf(
			"path=%q permission=%q mode=%q",
			handler.CurrentIndexMetaDeletePath,
			handler.CurrentIndexMetaDeletePermission,
			handler.CurrentIndexMetaDeleteMode,
		)
	}
	deleter := &currentIndexMetaDeleteStub{}
	route := newCurrentIndexMetaDeleteRoute(
		t,
		deleter,
		permissionResolverFunc(func(
			_ context.Context,
			user auth.User,
			mode, projectID string,
		) (auth.PermissionResolution, error) {
			if user.UserID != "00000000-0000-0000-0000-000000000011" || mode != auth.PermissionModeDefault ||
				projectID != "00000000-0000-0000-0000-000000000007" {
				t.Fatalf(
					"user=%+v mode=%q project=%q",
					user,
					mode,
					projectID,
				)
			}
			return auth.PermissionResolution{
				UserID: objectids.UserIDFromTestNumber(11),
				Permissions: []string{
					handler.CurrentIndexMetaDeletePermission,
				},
			}, nil
		}),
	)
	response := httptest.NewRecorder()
	route.ServeHTTP(
		response,
		currentIndexMetaDeleteRequest(
			"/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009/meta-1",
		),
	)
	if response.Code != http.StatusOK ||
		response.Body.String() != "{\"ok\":true}\n" ||
		deleter.calls != 1 ||
		deleter.request != (indexmetaapp.DeleteRequest{
			ProjectID: objectids.ProjectIDFromTestNumber(7), ActorUserID: objectids.UserIDFromTestNumber(11), ToolkitID: objectids.ToolkitIDFromTestNumber(9),
			IndexMetaID: "meta-1",
		}) {
		t.Fatalf(
			"status=%d body=%q calls=%d request=%+v",
			response.Code,
			response.Body.String(),
			deleter.calls,
			deleter.request,
		)
	}
}

func TestCurrentIndexMetaDeleteRouteAuthorizesBeforeDelete(t *testing.T) {
	for name, test := range map[string]struct {
		remote      string
		forged      bool
		permissions []string
		want        int
	}{
		"forged X-Auth-* identity without a session": {
			remote: "192.0.2.8:443",
			forged: true,
			permissions: []string{
				handler.CurrentIndexMetaDeletePermission,
			},
			want: http.StatusUnauthorized,
		},
		"viewer denied": {
			remote: "10.0.0.8:43120",
			want:   http.StatusForbidden,
		},
		"editor permission accepted": {
			remote: "10.0.0.8:43120",
			permissions: []string{
				handler.CurrentIndexMetaDeletePermission,
			},
			want: http.StatusOK,
		},
	} {
		t.Run(name, func(t *testing.T) {
			deleter := &currentIndexMetaDeleteStub{}
			route := newCurrentIndexMetaDeleteRoute(
				t,
				deleter,
				permissionResolverFunc(func(
					context.Context,
					auth.User,
					string,
					string,
				) (auth.PermissionResolution, error) {
					return auth.PermissionResolution{
						UserID:      objectids.UserIDFromTestNumber(11),
						Permissions: test.permissions,
					}, nil
				}),
			)
			request := currentIndexMetaDeleteRequest(
				"/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009/meta-1",
			)
			request.RemoteAddr = test.remote
			if test.forged {
				// The retired edge projection, and no session (#1359).
				request.Header.Del("Cookie")
				authtest.ForgeXAuth(request, "00000000-0000-0000-0000-000000000011")
			}
			response := httptest.NewRecorder()
			route.ServeHTTP(response, request)
			wantCalls := 0
			if test.want == http.StatusOK {
				wantCalls = 1
			}
			if response.Code != test.want || deleter.calls != wantCalls {
				t.Fatalf(
					"status=%d want=%d calls=%d want=%d body=%q",
					response.Code,
					test.want,
					deleter.calls,
					wantCalls,
					response.Body.String(),
				)
			}
		})
	}
}

func TestCurrentIndexMetaDeleteRouteReadsOnlyCanonicalGUIDs(t *testing.T) {
	const (
		project = "00000000-0000-0000-0000-000000000007"
		toolkit = "00000000-0000-0000-0000-000000000009"
		nilGUID = "00000000-0000-0000-0000-000000000000"
	)
	hugeNumber := strings.Repeat("9", 4_301)
	for name, test := range map[string]struct {
		project string
		toolkit string
		err     error
		want    int
		calls   int
	}{
		"canonical GUIDs": {
			project: project, toolkit: toolkit,
			want: http.StatusOK, calls: 1,
		},
		"the application refuses the request": {
			project: project, toolkit: toolkit,
			err:  indexmetaapp.ErrInvalidCurrentIndexMetaRequest,
			want: http.StatusBadRequest, calls: 1,
		},
		"a number is not a project": {
			project: "7", toolkit: toolkit,
			want: http.StatusNotFound,
		},
		"a number is not a toolkit": {
			project: project, toolkit: "9",
			want: http.StatusNotFound,
		},
		"leading zeros are not a GUID": {
			project: "0007", toolkit: "0009",
			want: http.StatusNotFound,
		},
		"unicode decimals are not a GUID": {
			project: "٧", toolkit: "९",
			want: http.StatusNotFound,
		},
		"the nil project GUID": {
			project: nilGUID, toolkit: toolkit,
			want: http.StatusNotFound,
		},
		"the nil toolkit GUID": {
			project: project, toolkit: nilGUID,
			want: http.StatusNotFound,
		},
		"an upper-case project GUID": {
			project: "00000000-0000-0000-0000-00000000000A", toolkit: toolkit,
			want: http.StatusNotFound,
		},
		"an upper-case toolkit GUID": {
			project: project, toolkit: "00000000-0000-0000-0000-00000000000B",
			want: http.StatusNotFound,
		},
		"negative is not a GUID": {
			project: "-7", toolkit: toolkit,
			want: http.StatusNotFound,
		},
		"nonnumeric is not a GUID": {
			project: "seven", toolkit: toolkit,
			want: http.StatusNotFound,
		},
		"a huge number is not a GUID": {
			project: hugeNumber, toolkit: toolkit,
			want: http.StatusNotFound,
		},
	} {
		t.Run(name, func(t *testing.T) {
			deleter := &currentIndexMetaDeleteStub{err: test.err}
			route := newCurrentIndexMetaDeleteRoute(
				t,
				deleter,
				permissionResolverFunc(func(
					context.Context,
					auth.User,
					string,
					string,
				) (auth.PermissionResolution, error) {
					return auth.PermissionResolution{
						UserID: objectids.UserIDFromTestNumber(11),
						Permissions: []string{
							handler.CurrentIndexMetaDeletePermission,
						},
					}, nil
				}),
			)
			response := httptest.NewRecorder()
			route.ServeHTTP(
				response,
				currentIndexMetaDeleteRequest(
					"/api/v2/elitea_core/index_meta/prompt_lib/"+
						test.project+"/"+test.toolkit+"/meta-1",
				),
			)
			if response.Code != test.want || deleter.calls != test.calls {
				t.Fatalf(
					"status=%d want=%d calls=%d want=%d body=%q",
					response.Code,
					test.want,
					deleter.calls,
					test.calls,
					response.Body.String(),
				)
			}
		})
	}
}

func TestCurrentIndexMetaDeleteRouteCurrentErrorsAndSafeCleanupDivergence(
	t *testing.T,
) {
	for name, test := range map[string]struct {
		err       error
		want      int
		wantError string
	}{
		"metadata missing": {
			err:       indexmetaapp.ErrCurrentIndexMetaNotFound,
			want:      http.StatusNotFound,
			wantError: "index_meta meta-1 not found",
		},
		"toolkit validation": {
			err:       indexmetaapp.ErrCurrentIndexMetaToolkitMissing,
			want:      http.StatusBadRequest,
			wantError: "Toolkit id is missing for toolkit None",
		},
		"index storage validation": {
			err:       indexmetaapp.ErrCurrentIndexMetaTargetMissing,
			want:      http.StatusBadRequest,
			wantError: "Index storage is not available for toolkit 00000000-0000-0000-0000-000000000009",
		},
		"cleanup toolkit disappears": {
			err: &indexmetaapp.ScheduleToolkitMissingError{
				ProjectID: objectids.ProjectIDFromTestNumber(7),
				ToolkitID: objectids.ToolkitIDFromTestNumber(9),
				IndexName: "Docs",
			},
			want:      http.StatusNotFound,
			wantError: "Toolkit 00000000-0000-0000-0000-000000000009 not found (project_id=00000000-0000-0000-0000-000000000007, index_name='Docs')",
		},
		"index storage failure": {
			err:       indexmetaapp.ErrCurrentIndexMetaUnavailable,
			want:      http.StatusBadRequest,
			wantError: "Error occurred while deleting index_meta",
		},
		"schedule failure intentionally redacts current raw exception": {
			err: &indexmetaapp.ScheduleCleanupError{
				ProjectID: objectids.ProjectIDFromTestNumber(7),
				ToolkitID: objectids.ToolkitIDFromTestNumber(9),
				IndexName: "Docs",
			},
			want: http.StatusBadRequest,
			wantError: "Error during index deletion (Toolkit 00000000-0000-0000-0000-000000000009, project_id=00000000-0000-0000-0000-000000000007, index_name='Docs') " +
				"current index metadata schedule cleanup failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			deleter := &currentIndexMetaDeleteStub{err: test.err}
			route := newCurrentIndexMetaDeleteRoute(
				t,
				deleter,
				permissionResolverFunc(func(
					context.Context,
					auth.User,
					string,
					string,
				) (auth.PermissionResolution, error) {
					return auth.PermissionResolution{
						UserID: objectids.UserIDFromTestNumber(11),
						Permissions: []string{
							handler.CurrentIndexMetaDeletePermission,
						},
					}, nil
				}),
			)
			response := httptest.NewRecorder()
			route.ServeHTTP(
				response,
				currentIndexMetaDeleteRequest(
					"/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000009/meta-1",
				),
			)
			var body struct {
				OK    bool   `json:"ok"`
				Error string `json:"error"`
			}
			err := json.Unmarshal(response.Body.Bytes(), &body)
			if err != nil || response.Code != test.want || body.OK ||
				body.Error != test.wantError {
				t.Fatalf(
					"status=%d want=%d body=%q decoded=%+v err=%v",
					response.Code,
					test.want,
					response.Body.String(),
					body,
					err,
				)
			}
		})
	}
}

func currentIndexMetaDeleteRequest(path string) *http.Request {
	request := httptest.NewRequest(http.MethodDelete, path, nil)
	authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
	request.RemoteAddr = "10.0.0.8:43120"
	return request
}

func newCurrentIndexMetaDeleteRoute(
	t *testing.T,
	deleter handler.CurrentIndexMetaDeleter,
	permissions auth.PermissionResolver,
) *handler.CurrentIndexMetaDeleteRoute {
	t.Helper()
	route, err := handler.NewCurrentIndexMetaDeleteRoute(
		deleter,
		apimw.AuthConfig{
			PrincipalValidator: principalValidatorFunc(func(
				_ context.Context,
				user auth.User,
			) (auth.User, error) {
				if user.ID != "00000000-0000-0000-0000-000000000011" {
					return auth.User{}, errors.New("unexpected user")
				}
				return user, nil
			}),
			FormSessions: authtest.FormSessions{},
		},
		permissions,
	)
	if err != nil {
		t.Fatal(err)
	}
	return route
}
