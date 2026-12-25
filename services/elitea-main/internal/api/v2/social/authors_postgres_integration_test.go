package social_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	platformapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	socialapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/social"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentAuthorsProductionHTTPPostgresParityAndNegativeSecurity(t *testing.T) {
	pool := newSocialDatabase(t, 7, 8, 9).Pool
	prepareCurrentAuthorsDatabase(t, pool)

	repository, err := dbrepos.NewCurrentSocialAuthorsRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	service, err := socialapp.NewCurrentAuthorsService(repository)
	if err != nil {
		t.Fatal(err)
	}
	route, err := handler.NewCurrentAuthorsRoute(
		service,
		apimw.AuthConfig{
			PrincipalValidator: authsvc.NewPrincipalValidator(pool),
			FormSessions:       authtest.FormSessions{},
		},
		legacyrbac.NewPostgresResolver(pool),
	)
	if err != nil {
		t.Fatal(err)
	}
	router := platformapi.NewRouter(platformapi.RouterConfig{
		CurrentSocialAuthors: route,
	})

	const wantProjectSeven = `[{"id":"00000000-0000-0000-0000-000000000011","email":"admin@elitea.example","name":"Admin","last_login":"Mon, 27 Jul 2026 11:12:13 GMT","suspended":false,"avatar":"avatar-admin"},{"id":"00000000-0000-0000-0000-000000000012","email":"editor@elitea.example","name":"Editor","last_login":null,"suspended":false,"avatar":null},{"id":"00000000-0000-0000-0000-000000000013","email":"viewer@elitea.example","name":"Viewer","last_login":null,"suspended":false,"avatar":"avatar-viewer"},{"id":"00000000-0000-0000-0000-000000000014","email":"wrong-permission@elitea.example","name":"Wrong Permission","last_login":null,"suspended":false,"avatar":null},{"id":"00000000-0000-0000-0000-000000000015","email":"suspended@elitea.example","name":"Suspended Member","last_login":null,"suspended":true,"avatar":null},{"id":"00000000-0000-0000-0000-000000000017","email":null,"name":null,"last_login":null,"suspended":false,"avatar":null}]` + "\n"
	for _, caller := range []struct {
		role   string
		userID string
	}{
		{role: "admin", userID: "00000000-0000-0000-0000-000000000011"},
		{role: "editor", userID: "00000000-0000-0000-0000-000000000012"},
		{role: "viewer", userID: "00000000-0000-0000-0000-000000000013"},
	} {
		t.Run(caller.role+" role receives exact current array", func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, currentAuthorsIntegrationRequest(
				"/api/v2/social/authors/default/00000000-0000-0000-0000-000000000007?limit=5&sort_by=name",
				caller.userID,
				"10.0.0.8:43120",
			))
			if response.Code != http.StatusOK || response.Body.String() != wantProjectSeven {
				t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
			}
		})
	}

	t.Run("direct alias and tenant isolation", func(t *testing.T) {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, currentAuthorsIntegrationRequest(
			"/api/v2/social/authors/00000000-0000-0000-0000-000000000008",
			"00000000-0000-0000-0000-000000000018",
			"10.0.0.8:43120",
		))
		const want = `[{"id":"00000000-0000-0000-0000-000000000018","email":"tenant-eight-canary@elitea.example","name":"Tenant Eight","last_login":null,"suspended":false,"avatar":"tenant-eight-avatar"}]` + "\n"
		if response.Code != http.StatusOK || response.Body.String() != want ||
			strings.Contains(response.Body.String(), "admin@elitea.example") {
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}
	})

	for _, test := range []struct {
		name          string
		target        string
		userID        string
		remote        string
		withoutHeader bool
		forged        bool
		wantStatus    int
	}{
		{
			name:          "authentication required",
			target:        "/api/v2/social/authors/00000000-0000-0000-0000-000000000007",
			remote:        "10.0.0.8:43120",
			withoutHeader: true,
			wantStatus:    http.StatusUnauthorized,
		},
		{
			// #1359: no header projects an identity any more. A forged
			// X-Auth-*/X-Elitea-* identity naming the project's admin, with
			// no credential, is an unauthenticated request.
			name:       "forged X-Auth identity without a session",
			target:     "/api/v2/social/authors/00000000-0000-0000-0000-000000000007",
			remote:     "192.0.2.9:443",
			forged:     true,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "wrong permission",
			target:     "/api/v2/social/authors/00000000-0000-0000-0000-000000000007",
			userID:     "00000000-0000-0000-0000-000000000014",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended principal",
			target:     "/api/v2/social/authors/00000000-0000-0000-0000-000000000007",
			userID:     "00000000-0000-0000-0000-000000000015",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "cross-project membership",
			target:     "/api/v2/social/authors/00000000-0000-0000-0000-000000000008",
			userID:     "00000000-0000-0000-0000-000000000011",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended project",
			target:     "/api/v2/social/authors/00000000-0000-0000-0000-000000000009",
			userID:     "00000000-0000-0000-0000-000000000019",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := currentAuthorsIntegrationRequest(test.target, test.userID, test.remote)
			if test.withoutHeader {
				request.Header.Del("Cookie")
			}
			if test.forged {
				authtest.ForgeXAuth(request, "00000000-0000-0000-0000-000000000011")
			}
			response := httptest.NewRecorder()
			router.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf(
					"status=%d want=%d body=%q",
					response.Code,
					test.wantStatus,
					response.Body.String(),
				)
			}
			for _, private := range []string{
				handler.CurrentAuthorsPermission,
				"tenant-eight-canary",
				"suspended-project-canary",
			} {
				if strings.Contains(response.Body.String(), private) {
					t.Fatalf("denial leaked %q in %q", private, response.Body.String())
				}
			}
		})
	}

	t.Run("authorization completes before social query", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := pool.Exec(
			ctx,
			`ALTER TABLE centry.social_users RENAME TO social_users_unavailable`,
		); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := pool.Exec(
				context.Background(),
				`ALTER TABLE centry.social_users_unavailable RENAME TO social_users`,
			); err != nil {
				t.Errorf("restore social users table: %v", err)
			}
		}()

		response := httptest.NewRecorder()
		router.ServeHTTP(response, currentAuthorsIntegrationRequest(
			"/api/v2/social/authors/00000000-0000-0000-0000-000000000007",
			"00000000-0000-0000-0000-000000000014",
			"10.0.0.8:43120",
		))
		if response.Code != http.StatusForbidden {
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}
	})
}

func currentAuthorsIntegrationRequest(
	target string,
	userID string,
	remote string,
) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.RemoteAddr = remote
	if userID != "" {
		authtest.SignIn(request, userID)
	}
	return request
}

func prepareCurrentAuthorsDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seven, eight, nine := socialProject(7), socialProject(8), socialProject(9)
	suspendProject(t, pool, nine)
	for _, user := range []struct {
		id        objectids.UserID
		email     any
		name      any
		suspended bool
	}{
		{objectids.UserIDFromTestNumber(11), "admin@elitea.example", "Admin", false},
		{objectids.UserIDFromTestNumber(12), "editor@elitea.example", "Editor", false},
		{objectids.UserIDFromTestNumber(13), "viewer@elitea.example", "Viewer", false},
		{objectids.UserIDFromTestNumber(14), "wrong-permission@elitea.example", "Wrong Permission", false},
		{objectids.UserIDFromTestNumber(15), "suspended@elitea.example", "Suspended Member", true},
		{objectids.UserIDFromTestNumber(16), "system_user_" + seven.String() + "@centry.user", "Project System", false},
		{objectids.UserIDFromTestNumber(17), nil, nil, false},
		{objectids.UserIDFromTestNumber(18), "tenant-eight-canary@elitea.example", "Tenant Eight", false},
		{objectids.UserIDFromTestNumber(19), "suspended-project-canary@elitea.example", "Suspended Project", false},
	} {
		seedSocialUser(t, pool, user.id, user.email, user.name, user.suspended)
	}
	if _, err := pool.Exec(ctx, `UPDATE public.auth_core__user SET last_login = TIMESTAMP '2026-07-27 11:12:13' WHERE id = '00000000-0000-0000-0000-000000000011'`); err != nil {
		t.Fatalf("seed last login: %v", err)
	}
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(101), "admin", "models.social.authors.get")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(102), "editor", "models.social.authors.get")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(103), "viewer", "models.social.authors.get")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(104), "without-author-permission", "models.social.feedbacks.create")
	seedProjectRole(t, pool, eight, objectids.RoleIDFromTestNumber(201), "admin", "models.social.authors.get")
	seedProjectRole(t, pool, nine, objectids.RoleIDFromTestNumber(301), "admin", "models.social.authors.get")
	for _, grant := range []struct {
		project objectids.ProjectID
		user    objectids.UserID
		role    objectids.RoleID
	}{
		{seven, objectids.UserIDFromTestNumber(11), objectids.RoleIDFromTestNumber(101)}, {seven, objectids.UserIDFromTestNumber(11), objectids.RoleIDFromTestNumber(102)}, {seven, objectids.UserIDFromTestNumber(12), objectids.RoleIDFromTestNumber(102)}, {seven, objectids.UserIDFromTestNumber(13), objectids.RoleIDFromTestNumber(103)}, {seven, objectids.UserIDFromTestNumber(14), objectids.RoleIDFromTestNumber(104)},
		{seven, objectids.UserIDFromTestNumber(15), objectids.RoleIDFromTestNumber(103)}, {seven, objectids.UserIDFromTestNumber(16), objectids.RoleIDFromTestNumber(103)}, {seven, objectids.UserIDFromTestNumber(17), objectids.RoleIDFromTestNumber(103)}, {eight, objectids.UserIDFromTestNumber(18), objectids.RoleIDFromTestNumber(201)}, {nine, objectids.UserIDFromTestNumber(19), objectids.RoleIDFromTestNumber(301)},
	} {
		grantProjectRole(t, pool, grant.project, grant.user, grant.role)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.social_users (user_id, avatar) VALUES
    ('00000000-0000-0000-0000-000000000011', 'avatar-admin'),
    ('00000000-0000-0000-0000-000000000013', 'avatar-viewer'),
    ('00000000-0000-0000-0000-000000000016', 'system-avatar'),
    ('00000000-0000-0000-0000-000000000018', 'tenant-eight-avatar'),
    ('00000000-0000-0000-0000-000000000099', 'social-only-canary')
ON CONFLICT (user_id) DO UPDATE SET avatar = EXCLUDED.avatar`); err != nil {
		t.Fatalf("prepare current Social authors database: %v", err)
	}
}
