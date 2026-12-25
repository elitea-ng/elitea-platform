package api

// What a native-client bearer (desktop, mobile, the Pi extension) may call
// (#4299).
//
// A native bearer is authenticated by the native validator and brings no
// permission of its own: it is the person's, resolved like their browser
// session, with one difference: at an administration-mode ROUTE gate it holds
// nothing (ADR-0059 decision 7, "Native sessions"). The Postgres-backed
// TestPiRoutesAdmitANativeDeviceAsABrowserSession in cmd/elitea-main proves it
// on the real validator and resolver for the routes the Pi extension needs.
// This file is the half that needs no database and runs in every CI job:
//
//   - TestANativeBearerOnTheRouteGroups: per route group, one row through the
//     real router. Without the route's permission the answer is 403, with
//     exactly it the request gets past every gate, and the administration
//     route of the person an administrator refuses the device.
//   - TestANativeBearerWithoutPermissionsReachesNoRouteOfTheGroups: every
//     route of these groups, walked, refuses a device that holds no
//     permission. A route added to a group without a gate fails here.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	agentexecutionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentexecution"
	v2artifacts "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/artifacts"
	notificationsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/notifications"
	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// nativeDevicePermissions grants a native device exactly `granted` in the
// default mode (a device holds what the person's role holds) and, in the
// administration mode, the credentials table of ADR-0059 decision 7 for an
// administrator. It records the credential kinds it is asked about.
type nativeDevicePermissions struct {
	granted []string
	admin   credentialKindResolver
	mu      *sync.Mutex
	kinds   *[]auth.CredentialKind
}

func (p nativeDevicePermissions) ResolvePermissions(ctx context.Context, user auth.User, mode, projectID string) (auth.PermissionResolution, error) {
	p.mu.Lock()
	*p.kinds = append(*p.kinds, user.CredentialKind)
	p.mu.Unlock()
	if mode == auth.PermissionModeAdministration {
		return p.admin.ResolvePermissions(ctx, user, mode, projectID)
	}
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: slices.Clone(p.granted)}, nil
}

func (p nativeDevicePermissions) ResolveMembershipPermissions(ctx context.Context, user auth.User, mode string) (auth.PermissionResolution, error) {
	return p.ResolvePermissions(ctx, user, mode, "")
}

func nativeDevice() auth.User {
	return auth.User{
		ID: "00000000-0000-0000-0000-000000000001", UserID: "00000000-0000-0000-0000-000000000001", TokenID: "00000000-0000-0000-0000-000000000005", AuthType: "token", NativeClientID: "desktop",
		CredentialKind: auth.CredentialKindNative,
	}
}

// nativeRouter builds the real router for a device whose person holds granted.
func nativeRouter(t *testing.T, granted []string) (chi.Router, *[]auth.CredentialKind) {
	t.Helper()
	var kinds []auth.CredentialKind
	permissions := nativeDevicePermissions{
		granted: granted,
		admin:   credentialKindResolver{owner: credentialKindAdminSet},
		mu:      &sync.Mutex{},
		kinds:   &kinds,
	}
	group := apimw.AuthConfig{
		Validator:          testTokenValidator{user: nativeDevice()},
		PrincipalValidator: testPrincipalValidator{},
	}
	cfg := fullSurfaceRouterConfig(t)
	cfg.AuthValidator = group.Validator
	cfg.PermissionResolver = permissions
	cfg.ArtifactPermissionResolver = permissions
	cfg.ArtifactHandler = v2artifacts.NewHandler(alwaysSucceedsArtifactRepo{}, alwaysSucceedsArtifactStore{})

	var err error
	cfg.CurrentExecutionInterrupts, err = agentexecutionapi.NewCurrentExecutionInterruptRoute(
		struct {
			agentexecutionapi.ExecutionInterruptUseCase
		}{}, group, permissions)
	if err != nil {
		t.Fatal(err)
	}
	cfg.CurrentNotifications, err = notificationsapi.NewCurrentNotificationAPIRoute(
		struct{ notificationapp.Store }{}, group, permissions)
	if err != nil {
		t.Fatal(err)
	}
	return NewRouter(cfg), &kinds
}

func serveNative(router http.Handler, method, path string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodDelete}, method) {
		request = httptest.NewRequest(method, path, nil)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+testAuthToken)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

const (
	nativeTaskPath = "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-4000-8000-000000000001"
	nativeKey      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

// nativeRouteGroupRows is the table of the pull request: one row per route
// group (two for the groups with a read and a write tier).
var nativeRouteGroupRows = []struct {
	group, method, path, permission string
}{
	{"artifacts", http.MethodGet, "/api/v2/artifacts/buckets/00000000-0000-0000-0000-000000000001", artifactPermissionView},
	{"artifacts", http.MethodPost, "/api/v2/artifacts/buckets/00000000-0000-0000-0000-000000000001", artifactPermissionCreate},
	{"artifacts", http.MethodDelete, "/api/v2/artifacts/buckets/00000000-0000-0000-0000-000000000001/logs", artifactPermissionDelete},
	{"notifications", http.MethodGet, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000001", notificationsapi.CurrentNotificationsListPermission},
	{"notifications", http.MethodPut, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000001/7", notificationsapi.CurrentNotificationUpdatePermission},
	{"skills", http.MethodGet, "/api/v2/elitea_core/skills/prompt_lib/00000000-0000-0000-0000-000000000001", "models.applications.skills.list"},
	{"skills", http.MethodPost, "/api/v2/elitea_core/skills/prompt_lib/00000000-0000-0000-0000-000000000001", "models.applications.skills.create"},
	{"interrupts", http.MethodGet, nativeTaskPath + "/interrupts", "models.applications.task.get"},
	{"interrupts", http.MethodPost, nativeTaskPath + "/interrupts/" + nativeKey + "/decision", "models.chat.messages.create"},
}

// nativeAdministrationRoutes are refused to the device of an administrator.
var nativeAdministrationRoutes = []string{
	"/api/v2/admin/identity_providers/administration",
	"/api/v2/admin/user_project_permissions/administration",
	"/api/v2/admin/gateway/logs",
}

func TestANativeBearerOnTheRouteGroups(t *testing.T) {
	for _, row := range nativeRouteGroupRows {
		t.Run(row.group+" "+row.method+" "+row.path, func(t *testing.T) {
			without, _ := nativeRouter(t, []string{"some.other.permission"})
			if response := serveNative(without, row.method, row.path); response.Code != http.StatusForbidden {
				t.Fatalf("without %s a native device got %d (%s), want 403", row.permission, response.Code, response.Body)
			}

			with, kinds := nativeRouter(t, []string{row.permission})
			response := serveNative(with, row.method, row.path)
			// Past every gate: what answers is the handler (often a 500 here,
			// where its use case is absent), never a refusal of the credential.
			if slices.Contains([]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusUpgradeRequired}, response.Code) {
				t.Fatalf("with %s a native device got %d (%s)", row.permission, response.Code, response.Body)
			}
			if !slices.Contains(*kinds, auth.CredentialKindNative) {
				t.Fatalf("the resolver was asked about %v, never about a native credential", *kinds)
			}
		})
	}

	for _, path := range nativeAdministrationRoutes {
		t.Run("administration "+path, func(t *testing.T) {
			router, _ := nativeRouter(t, nil)
			if response := serveNative(router, http.MethodGet, path); response.Code != http.StatusForbidden {
				t.Fatalf("the device of an administrator got %d (%s) on %s, want 403", response.Code, response.Body, path)
			}
		})
	}
}

// nativeGroupRoute reports whether a route pattern belongs to one of the
// groups the table above covers.
func nativeGroupRoute(pattern string) bool {
	for _, prefix := range []string{
		"/api/v2/artifacts", "/artifacts/s3", "/api/v2/notifications",
		"/api/v2/elitea_core/skill", "/api/v2/elitea_core/public_skill", "/api/v2/elitea_core/publish_skill",
	} {
		if strings.HasPrefix(pattern, prefix) {
			return true
		}
	}
	return strings.Contains(pattern, "/interrupts") || strings.Contains(pattern, "/external-waits")
}

// nativePublicByDesign are routes of these groups that answer every signed-in
// caller, a device included, with no permission: the public catalogue of
// published skills, which any session may read.
var nativePublicByDesign = []string{
	"/api/v2/elitea_core/public_skills/prompt_lib",
	"/api/v2/elitea_core/public_skills/prompt_lib/",
	"/api/v2/elitea_core/public_skill/prompt_lib/{skillID}",
	"/api/v2/elitea_core/public_skill/prompt_lib/{skillID}/{versionName}",
}

func TestANativeBearerWithoutPermissionsReachesNoRouteOfTheGroups(t *testing.T) {
	router, _ := nativeRouter(t, nil)
	checked := 0
	var reached []string
	err := chi.Walk(router, func(method, pattern string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		if !nativeGroupRoute(pattern) || slices.Contains(nativePublicByDesign, pattern) {
			return nil
		}
		if method == http.MethodConnect || method == http.MethodTrace {
			return nil
		}
		checked++
		// 403 is a gate; 404 and 405 are a path or a method the group does not
		// serve. Anything else got past the gates with no permission.
		switch response := serveNative(router, method, concretePath(pattern)); response.Code {
		case http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed:
		default:
			reached = append(reached, method+" "+pattern+" -> "+http.StatusText(response.Code))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// "Nothing found" must not read as "nothing wrong": the groups hold 80 routes
	// when this was written.
	if checked < 40 {
		t.Fatalf("walked %d routes of the groups; the walk reached too little to prove anything", checked)
	}
	if len(reached) > 0 {
		t.Fatalf("a native device with no permission got past the gates on:\n  %s", strings.Join(reached, "\n  "))
	}
}
