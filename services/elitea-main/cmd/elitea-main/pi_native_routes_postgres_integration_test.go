package main

// The routes the Pi extension needs, asked with a native device's bearer (#4299).
//
// Each row names one route, the ONE permission that admits it, and how it is
// scoped. The test sends every row through api.NewRouter with the credential
// set the composition root builds, withNativeTokens(apiGroupAuthConfig(...)),
// over real PostgreSQL: the real native token validator, the real principal
// check and the real permission resolver. Per route it proves:
//
//   - no credential, an expired access token and a revoked device: 401, and the
//     revoked device is told so (`device_revoked`);
//   - every OTHER permission of the table, but not this one: 403, so a native
//     bearer brings no permission of its own;
//   - exactly this permission: admitted, with the same status a browser session
//     of the same person gets.
//
// The administration routes at the end are the other half: the device of a
// super administrator is refused where the same person's browser is served.

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	agentexecutionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentexecution"
	deepwikiapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	inventoryapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	notificationsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/notifications"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	notificationapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/notifications"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/providerhost/facade"
)

const (
	piArtifactView   = "configuration.artifacts.artifacts.view"
	piArtifactCreate = "configuration.artifacts.artifacts.create"
	piSkillDetails   = "models.applications.skills.details"
	piSkillCreate    = "models.applications.skills.create"
	piSkillExport    = "models.applications.skills.export"
	piSkillPublish   = "models.applications.skills.publish"
	piTaskGet        = "models.applications.task.get"
	piMessageCreate  = "models.chat.messages.create"
	piAgentRun       = "models.applications.predict.post"
	piConversation   = "models.chat.conversation.details"

	// piMembership marks a route that asks for project membership and names no
	// permission: its refused caller is a person outside the project.
	piMembership = "(project membership)"

	piUUID = "00000000-0000-4000-8000-000000000001"
)

// piNativeRoute is one row. story is the Pi story that needs the route.
type piNativeRoute struct{ story, method, path, permission string }

const (
	piTask  = "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID
	piCore  = "/api/v2/elitea_core"
	piGrant = "/api/v2/artifacts/grants/00000000-0000-0000-0000-000000000001/" + piUUID
	piDeep  = "/api/v2/deepwiki"
	piInv   = "/api/v2/inventory"
	piKey   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
)

var piNativeRoutes = []piNativeRoute{
	{"A1", "POST", "/app/00000000-0000-0000-0000-000000000001/mcp", piMembership},
	{"A1", "GET", "/app/00000000-0000-0000-0000-000000000001/mcp", piMembership},
	{"A1", "GET", piDeep + "/slots/00000000-0000-0000-0000-000000000001", deepwikiapi.ReadPermission},
	{"A1", "POST", piDeep + "/tools/00000000-0000-0000-0000-000000000001/wikis_query/ask/invoke", deepwikiapi.GeneratePermission},
	{"A1", "GET", piDeep + "/invocations/00000000-0000-0000-0000-000000000001/wikis_query/ask/" + piUUID, deepwikiapi.ReadPermission},
	{"A1", "DELETE", piDeep + "/invocations/00000000-0000-0000-0000-000000000001/wikis_query/ask/" + piUUID, deepwikiapi.GeneratePermission},
	{"A1", "GET", piInv + "/slots/00000000-0000-0000-0000-000000000001", inventoryapi.ReadPermission},
	{"A1", "POST", piInv + "/tools/00000000-0000-0000-0000-000000000001/inventory_search/search/invoke", inventoryapi.InvokePermission},
	{"A1", "GET", piInv + "/invocations/00000000-0000-0000-0000-000000000001/inventory_search/search/" + piUUID, inventoryapi.ReadPermission},
	{"A1", "DELETE", piInv + "/invocations/00000000-0000-0000-0000-000000000001/inventory_search/search/" + piUUID, inventoryapi.InvokePermission},

	{"B1", "GET", piTask + "/interrupts", piTaskGet},
	{"B1", "POST", piTask + "/interrupts/" + piKey + "/decision", piMessageCreate},
	{"B1", "GET", piTask + "/external-waits", piTaskGet},
	{"B1", "POST", piTask + "/external-waits/" + piUUID + "/check", piTaskGet},
	{"B1", "POST", piTask + "/external-waits/" + piUUID + "/continue", piMessageCreate},
	{"B1", "POST", piCore + "/mcp_authorization_challenge/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000002", piAgentRun},
	{"B1", "POST", piCore + "/mcp_oauth_proxy/00000000-0000-0000-0000-000000000001", piAgentRun},
	{"B1", "POST", piCore + "/mcp_dcr_proxy/00000000-0000-0000-0000-000000000001", piAgentRun},
	{"B1", "POST", piCore + "/continue_predict/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID, agentexecutionapi.CurrentApplicationStartPermission},

	{"B2", "GET", piCore + "/conversations/prompt_lib/00000000-0000-0000-0000-000000000001", "models.chat.conversations.list"},
	{"B2", "POST", piCore + "/conversations/prompt_lib/00000000-0000-0000-0000-000000000001", "models.chat.conversations.create"},
	{"B2", "GET", piCore + "/conversation/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID, piConversation},
	{"B2", "GET", piCore + "/messages/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID, "models.chat.messages.list"},
	{"B2", "GET", piCore + "/conversation_export/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID, "models.chat.messages.list"},

	{"B3", "POST", piCore + "/messages/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID, agentexecutionapi.CurrentApplicationStartPermission},
	{"B3", "DELETE", piTask, agentexecutionapi.CurrentAgentCancelPermission},
	{"B3", "GET", piCore + "/conversation_runs/prompt_lib/00000000-0000-0000-0000-000000000001/" + piUUID, "runs.evidence.read"},
	{"B3", "GET", "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000001", notificationsapi.CurrentNotificationsListPermission},
	{"B3", "GET", "/api/v2/notifications/events/prompt_lib/00000000-0000-0000-0000-000000000001", notificationsapi.CurrentNotificationEventsPermission},
	{"B3", "PUT", "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000001/7", notificationsapi.CurrentNotificationUpdatePermission},

	{"C1", "GET", "/api/v2/artifacts/buckets/00000000-0000-0000-0000-000000000001", piArtifactView},
	{"C1", "GET", "/api/v2/artifacts/objects/00000000-0000-0000-0000-000000000001/logs", piArtifactView},
	{"C1", "GET", "/api/v2/artifacts/objects/00000000-0000-0000-0000-000000000001/logs/build.log", piArtifactView},
	{"C1", "HEAD", "/api/v2/artifacts/objects/00000000-0000-0000-0000-000000000001/logs/build.log", piArtifactView},
	{"C1", "POST", "/api/v2/artifacts/grants/00000000-0000-0000-0000-000000000001/logs", piArtifactCreate},
	{"C1", "POST", piGrant + "/parts/1", piArtifactCreate},
	{"C1", "POST", piGrant + ":commit", piArtifactCreate},
	{"C1", "POST", piGrant + ":completeMultipart", piArtifactCreate},
	{"C1", "POST", piGrant + ":abortMultipart", piArtifactCreate},

	{"C2", "GET", v2projects.CurrentProjectListPath, v2projects.CurrentProjectListPermission},

	{"C3", "GET", piCore + "/skills/prompt_lib/00000000-0000-0000-0000-000000000001", "models.applications.skills.list"},
	{"C3", "GET", piCore + "/skill/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", piSkillDetails},
	{"C3", "GET", piCore + "/skill/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005/00000000-0000-0000-0000-000000000006", piSkillDetails},
	{"C3", "GET", piCore + "/skill_files/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005/00000000-0000-0000-0000-000000000006", piSkillDetails},
	{"C3", "GET", piCore + "/skill_file/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005/00000000-0000-0000-0000-000000000006/scripts/run.sh", piSkillDetails},
	{"C3", "GET", piCore + "/skill_export/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", piSkillExport},
	{"C3", "GET", piCore + "/skill_export/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005/00000000-0000-0000-0000-000000000006", piSkillExport},
	{"C3", "POST", piCore + "/skill_import/prompt_lib/00000000-0000-0000-0000-000000000001", piSkillCreate},
	{"C3", "GET", piCore + "/skill_trust/prompt_lib/00000000-0000-0000-0000-000000000001/00000000-0000-0000-0000-000000000005", piSkillDetails},
	{"C3", "POST", piCore + "/publish_skill_validate/prompt_lib/00000000-0000-0000-0000-000000000001/5/6", piSkillPublish},
	{"C3", "POST", piCore + "/publish_skill/prompt_lib/00000000-0000-0000-0000-000000000001/5/6", piSkillPublish},
}

// piAdministrationRoutes are refused to a native device whoever holds it.
var piAdministrationRoutes = []string{
	"/api/v2/admin/identity_providers/administration",
	"/api/v2/admin/user_project_permissions/administration",
	"/api/v2/admin/gateway/logs",
}

func TestPiRoutesAdmitANativeDeviceAsABrowserSession(t *testing.T) {
	fixture := newPiNativeFixture(t)

	for _, route := range piNativeRoutes {
		t.Run(route.story+" "+route.method+" "+route.path, func(t *testing.T) {
			fixture.grantEveryPermissionBut(t, "")
			for name, credential := range map[string]piCredential{
				"no credential":  {},
				"expired token":  {bearer: fixture.expired},
				"revoked device": {bearer: fixture.revoked},
			} {
				response := fixture.call(route, credential)
				if response.Code != http.StatusUnauthorized {
					t.Fatalf("%s answered %d (%s), want 401", name, response.Code, response.Body)
				}
				told := strings.Contains(response.Body.String(), "device_revoked")
				if route.method != http.MethodHead && told != (name == "revoked device") {
					t.Errorf("%s answered %s", name, response.Body)
				}
			}

			refused := piCredential{bearer: fixture.device}
			if route.permission == piMembership {
				refused = piCredential{bearer: fixture.outsider}
			} else {
				fixture.grantEveryPermissionBut(t, route.permission)
			}
			if response := fixture.call(route, refused); response.Code != http.StatusForbidden {
				t.Fatalf("without %s a native device got %d (%s), want 403", route.permission, response.Code, response.Body)
			}

			fixture.grant(t, route.permission)
			session := fixture.call(route, piCredential{cookie: fixture.cookie})
			native := fixture.call(route, piCredential{bearer: fixture.device})
			if slices.Contains([]int{http.StatusUnauthorized, http.StatusForbidden, http.StatusUpgradeRequired}, native.Code) {
				t.Fatalf("with %s a native device got %d (%s)", route.permission, native.Code, native.Body)
			}
			if native.Code != session.Code {
				t.Fatalf("a native device got %d (%s), a browser session of the same person %d (%s)",
					native.Code, native.Body, session.Code, session.Body)
			}
			t.Logf("%s -> %d", route.permission, native.Code)
		})
	}

	for _, path := range piAdministrationRoutes {
		t.Run("administration "+path, func(t *testing.T) {
			route := piNativeRoute{method: http.MethodGet, path: path}
			if response := fixture.call(route, piCredential{bearer: fixture.adminDevice}); response.Code != http.StatusForbidden {
				t.Fatalf("the device of a super administrator got %d (%s), want 403", response.Code, response.Body)
			}
			response := fixture.call(route, piCredential{cookie: fixture.adminCookie})
			if response.Code == http.StatusForbidden || response.Code == http.StatusUnauthorized {
				t.Fatalf("the control: the same person's browser got %d (%s)", response.Code, response.Body)
			}
		})
	}
}

// TestThePiStreamAcceptsANativeDevice: the execution event stream decides its
// permission in its own handler, so this asks only for the authentication half
// in front of it (api.NewProductionRuntimeRoutes).
func TestThePiStreamAcceptsANativeDevice(t *testing.T) {
	fixture := newPiNativeFixture(t)
	stream := piNativeRoute{method: http.MethodGet, path: "/api/v2/executions/00000000-0000-0000-0000-000000000001/" + strings.Repeat("a", 32) + "/events"}
	for name, row := range map[string]struct {
		credential piCredential
		want       int
	}{
		"device":  {piCredential{bearer: fixture.device}, http.StatusNoContent},
		"revoked": {piCredential{bearer: fixture.revoked}, http.StatusUnauthorized},
		"expired": {piCredential{bearer: fixture.expired}, http.StatusUnauthorized},
		"nobody":  {piCredential{}, http.StatusUnauthorized},
	} {
		if response := fixture.call(stream, row.credential); response.Code != row.want {
			t.Errorf("%s got %d (%s), want %d", name, response.Code, response.Body, row.want)
		}
	}
}

type piCredential struct{ bearer, cookie string }

type piNativeFixture struct {
	pool   *pgxpool.Pool
	router http.Handler
	// device, expired and revoked are access tokens of a member of project 1;
	// outsider is one of a person in no project.
	device, expired, revoked, outsider, adminDevice string
	cookie, adminCookie                             string
}

func (f *piNativeFixture) call(route piNativeRoute, credential piCredential) *httptest.ResponseRecorder {
	request := httptest.NewRequest(route.method, route.path, strings.NewReader("{}"))
	// An action on a wait takes no body.
	if slices.Contains([]string{http.MethodGet, http.MethodHead, http.MethodDelete}, route.method) || strings.Contains(route.path, "/external-waits/") {
		request = httptest.NewRequest(route.method, route.path, nil)
	}
	request.Header.Set("Content-Type", "application/json")
	if credential.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+credential.bearer)
	}
	if credential.cookie != "" {
		request.AddCookie(&http.Cookie{Name: "elitea_session", Value: credential.cookie})
	}
	response := httptest.NewRecorder()
	f.router.ServeHTTP(response, request)
	return response
}

// grant leaves the member's role with these permissions only.
func (f *piNativeFixture) grant(t *testing.T, permissions ...string) {
	t.Helper()
	f.exec(t, `DELETE FROM public.auth_core__project_role_permission WHERE project_id = $1 AND role_id = '00000000-0000-0000-0000-000000000900'`, dbtest.DefaultProject)
	f.exec(t, `INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
SELECT $2::uuid, '00000000-0000-0000-0000-000000000900', unnest($1::text[])`, permissions, dbtest.DefaultProject)
}

func (f *piNativeFixture) grantEveryPermissionBut(t *testing.T, left string) {
	t.Helper()
	var others []string
	for _, route := range piNativeRoutes {
		if route.permission != left && route.permission != piMembership && !slices.Contains(others, route.permission) {
			others = append(others, route.permission)
		}
	}
	f.grant(t, others...)
}

func (f *piNativeFixture) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// issue registers a device of userID and returns its access token.
func (f *piNativeFixture) issue(t *testing.T, userID objectids.UserID, lifetime time.Duration, revoked bool) string {
	t.Helper()
	opaque, err := nativeauth.NewOpaque()
	if err != nil {
		t.Fatal(err)
	}
	token := nativeauth.PrefixAccessToken + opaque
	var anchor objectids.TokenID
	if err := f.pool.QueryRow(t.Context(),
		`INSERT INTO public.auth_core__token (user_id, name) VALUES ($1, 'device') RETURNING id`, userID).Scan(&anchor); err != nil {
		t.Fatalf("insert the token anchor: %v", err)
	}
	var session string
	if err := f.pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.native_sessions
    (user_id, token_id, client_id, device_name, platform, idle_timeout_seconds, revoked_at, revoke_reason)
VALUES ($1, $2, 'pi-extension', 'Pi', 'macos', 3600,
        CASE WHEN $3 THEN now() END, CASE WHEN $3 THEN 'user' END)
RETURNING id::text`, userID, anchor, revoked).Scan(&session); err != nil {
		t.Fatalf("insert the device: %v", err)
	}
	f.exec(t, `INSERT INTO elitea_auth.native_access_tokens (token_hash, session_id, expires_at) VALUES ($1, $2::uuid, $3)`,
		nativeauth.HashSecret(token), session, time.Now().Add(lifetime))
	return token
}

func newPiNativeFixture(t *testing.T) *piNativeFixture {
	t.Helper()
	pool, _ := newMigrateTestDatabase(t)
	f := &piNativeFixture{pool: pool}
	// The default project of the converted catalog is the project of the test.
	f.exec(t, `UPDATE centry.project SET create_success = true, suspended = false WHERE id = $1`, dbtest.DefaultProject)
	f.exec(t, `INSERT INTO public.auth_core__user (id, email, name) VALUES
    ('00000000-0000-0000-0000-000000000901', 'member@example.test', 'Member'), ('00000000-0000-0000-0000-000000000902', 'outsider@example.test', 'Outsider'), ('00000000-0000-0000-0000-000000000903', 'admin@example.test', 'Admin')`)
	f.exec(t, `INSERT INTO public.auth_core__project_role (id, project_id, name) VALUES ('00000000-0000-0000-0000-000000000900', $1, 'pi_test')`, dbtest.DefaultProject)
	f.exec(t, `INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000901', '00000000-0000-0000-0000-000000000900')`, dbtest.DefaultProject)
	f.exec(t, `INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT '00000000-0000-0000-0000-000000000903', id FROM public.auth_core__role WHERE mode = 'administration' AND name = 'super_admin'`)

	f.device = f.issue(t, objectids.UserIDFromTestNumber(901), time.Hour, false)
	f.expired = f.issue(t, objectids.UserIDFromTestNumber(901), -time.Minute, false)
	f.revoked = f.issue(t, objectids.UserIDFromTestNumber(901), time.Hour, true)
	f.outsider = f.issue(t, objectids.UserIDFromTestNumber(902), time.Hour, false)
	f.adminDevice = f.issue(t, objectids.UserIDFromTestNumber(903), time.Hour, false)
	f.cookie = signedSessionCookie(t, apiGroupTestSecret, "00000000-0000-0000-0000-000000000901", time.Now().Add(time.Hour))
	f.adminCookie = signedSessionCookie(t, apiGroupTestSecret, "00000000-0000-0000-0000-000000000903", time.Now().Add(time.Hour))
	f.router = piRouter(t, pool)
	return f
}

// piRouter composes the router as main.go does for a single sign-on
// deployment. The use cases behind the reviewed routes are absent: a request
// that gets past the gates ends in a 500 there, for every credential alike.
func piRouter(t *testing.T, pool *pgxpool.Pool) http.Handler {
	t.Helper()
	group := withNativeTokens(apiGroupAuthConfig(
		nil, nil, nil, authsvc.NewPrincipalValidator(pool), nil, apiGroupTestSecret, true, nil, false,
	), nativeauth.NewAccessValidator(pool))
	permissions := legacyrbac.NewPostgresResolver(pool)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cfg := api.RouterConfig{
		Pool:               pool,
		AuthValidator:      group.Validator,
		PrincipalValidator: group.PrincipalValidator,
		SessionSecret:      group.SessionSecret,
		AppsRepo:           applicationsRepository(pool),
		ConvsRepo:          conversationsRepository(pool),
		SkillsRepo:         skillsRepository(pool, nil),
		SkillTrustRepo:     skillTrustRepository(pool),
	}
	reached := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	var err error
	cfg.ProductionRuntime, err = api.NewProductionRuntimeRoutes(reached, reached, group.PrincipalValidator, group)
	must(err)
	cfg.CurrentExecutionInterrupts, err = agentexecutionapi.NewCurrentExecutionInterruptRoute(
		struct {
			agentexecutionapi.ExecutionInterruptUseCase
		}{}, group, permissions)
	must(err)
	cfg.CurrentExternalWaits, err = agentexecutionapi.NewCurrentExternalWaitRoute(
		struct {
			agentexecutionapi.ExternalWaitUseCase
		}{}, group, permissions)
	must(err)
	cfg.CurrentAgentStart, err = agentexecutionapi.NewCurrentApplicationStartRoute(
		struct{ agentexecutionapi.StartUseCase }{}, group, permissions)
	must(err)
	cfg.CurrentAgentCancel, err = agentexecutionapi.NewCurrentAgentCancelRoute(
		struct {
			agentexecutionapi.CurrentAgentCanceller
		}{}, group, permissions)
	must(err)
	cfg.CurrentNotifications, err = notificationsapi.NewCurrentNotificationAPIRoute(
		struct{ notificationapp.Store }{}, group, permissions)
	must(err)
	cfg.CurrentNotificationEvents, err = notificationsapi.NewCurrentNotificationEventsRoute(
		struct{ notificationapp.EventReader }{}, group, permissions)
	must(err)
	cfg.CurrentProjectList, err = v2projects.NewCurrentProjectListRoute(
		struct {
			v2projects.CurrentProjectLister
		}{}, group, permissions)
	must(err)
	hop := piFacadeConfig(t)
	cfg.Inventory, err = inventoryapi.NewRoute(hop, group, permissions, nil, nil, quiet)
	must(err)
	cfg.DeepWiki, err = deepwikiapi.NewRoute(deepwikiapi.Config{
		Enabled: true, Target: hop.Target, ClientCertFile: hop.ClientCertFile, ClientKeyFile: hop.ClientKeyFile,
		CAFile: hop.CAFile, IdentitySecret: hop.IdentitySecret, Timeout: hop.Timeout,
	}, group, permissions, &deepwikiapi.CredentialResolver{}, nil, struct{ deepwikiapi.CallbackMinter }{}, quiet)
	must(err)
	return api.NewRouter(cfg)
}

// piFacadeConfig is mutual TLS material a provider facade accepts, for a
// provider that is not there: a forwarded request fails on the hop.
func piFacadeConfig(t *testing.T) facade.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "pi.internal"}, DNSNames: []string{"pi.internal"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}
	certificate, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	private, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	write := func(name, kind string, der []byte) string {
		path := filepath.Join(directory, name)
		if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der}), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	ca := write("ca.pem", "CERTIFICATE", certificate)
	return facade.Config{
		Enabled: true, Target: "127.0.0.1:1", ClientCertFile: ca, CAFile: ca,
		ClientKeyFile:  write("key.pem", "EC PRIVATE KEY", private),
		IdentitySecret: strings.Repeat("s", 32), Timeout: time.Second,
	}
}
