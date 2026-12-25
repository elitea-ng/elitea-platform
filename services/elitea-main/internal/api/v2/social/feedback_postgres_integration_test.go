package social_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestCurrentFeedbackCreateHTTPPostgresParityAndNegativeSecurity(t *testing.T) {
	pool := newSocialDatabase(t, 7, 8, 9).Pool
	prepareCurrentFeedbackDatabase(t, pool)

	repository, err := dbrepos.NewCurrentSocialFeedbacksRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	route, err := handler.NewCurrentFeedbackCreateRoute(
		repository,
		apimw.AuthConfig{
			PrincipalValidator: authsvc.NewPrincipalValidator(pool),
			FormSessions:       authtest.FormSessions{},
			Validator:          authtest.Tokens{},
		},
		legacyrbac.NewPostgresResolver(pool),
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name       string
		target     string
		authType   string
		authID     string
		userID     string
		body       string
		referrer   string
		userAgent  string
		wantStatus int
	}{
		{
			name:     "canonical default alias and PAT owner authority",
			target:   "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			authType: "token",
			authID:   "00000000-0000-0000-0000-000000000091",
			userID:   "00000000-0000-0000-0000-000000000041",
			body: `{"description":"admin feedback","rating":5,"location":"/app/chat",` +
				`"user_id":"00000000-0000-0000-0000-000000000999","referrer":"https://attacker.invalid/body",` +
				`"user_agent":"forged"}`,
			referrer:   "https://elitea.example/app/chat",
			userAgent:  "EliteaUI/current",
			wantStatus: http.StatusCreated,
		},
		{
			name:       "implicit default alias and editor role",
			target:     "/api/v2/social/feedbacks/00000000-0000-0000-0000-000000000007",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000042",
			userID:     "00000000-0000-0000-0000-000000000042",
			body:       `{"description":"editor feedback","rating":4,"referrer":"https://attacker.invalid/body"}`,
			wantStatus: http.StatusCreated,
		},
		{
			name:       "viewer role and baseline empty description",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000043",
			userID:     "00000000-0000-0000-0000-000000000043",
			body:       `{"description":"","rating":0}`,
			wantStatus: http.StatusCreated,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			route.ServeHTTP(response, currentFeedbackIntegrationRequest(
				test.target,
				test.authType,
				test.authID,
				test.userID,
				test.body,
				"10.0.0.8:43120",
				test.referrer,
				test.userAgent,
			))
			if response.Code != test.wantStatus || !createdFeedbackBody(response.Body.String()) ||
				response.Header().Get("Content-Type") != "application/json" {
				t.Fatalf(
					"status=%d content_type=%q body=%q",
					response.Code,
					response.Header().Get("Content-Type"),
					response.Body.String(),
				)
			}
		})
	}

	assertCurrentFeedbackRows(t, pool)
	assertCurrentFeedbackSharedTableShape(t, pool)

	for _, test := range []struct {
		name       string
		target     string
		authType   string
		authID     string
		userID     string
		remote     string
		forged     bool
		wantStatus int
	}{
		{
			name:       "authentication required",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusUnauthorized,
		},
		{
			// #1359: no header projects an identity any more. A forged
			// X-Auth-*/X-Elitea-* identity naming a project member, with no
			// credential, is an unauthenticated request.
			name:       "forged X-Auth identity without a session",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			remote:     "192.0.2.9:443",
			forged:     true,
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "wrong permission",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000044",
			userID:     "00000000-0000-0000-0000-000000000044",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended principal",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000045",
			userID:     "00000000-0000-0000-0000-000000000045",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusUnauthorized,
		},
		{
			name:       "cross-project membership",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000008",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000041",
			userID:     "00000000-0000-0000-0000-000000000041",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "suspended project",
			target:     "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000009",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000049",
			userID:     "00000000-0000-0000-0000-000000000049",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
		{
			name:       "non-canonical project identifier",
			target:     "/api/v2/social/feedbacks/default/007",
			authType:   "user",
			authID:     "00000000-0000-0000-0000-000000000041",
			userID:     "00000000-0000-0000-0000-000000000041",
			remote:     "10.0.0.8:43120",
			wantStatus: http.StatusForbidden,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			body := &currentFeedbackTrackingBody{
				Reader: strings.NewReader(`{"description":"private body canary","rating":5}`),
			}
			request := currentFeedbackIntegrationRequest(
				test.target,
				test.authType,
				test.authID,
				test.userID,
				"",
				test.remote,
				"",
				"",
			)
			request.Body = body
			if test.forged {
				authtest.ForgeXAuth(request, "00000000-0000-0000-0000-000000000041")
			}
			response := httptest.NewRecorder()
			route.ServeHTTP(response, request)
			if response.Code != test.wantStatus {
				t.Fatalf(
					"status=%d want=%d body=%q",
					response.Code,
					test.wantStatus,
					response.Body.String(),
				)
			}
			if body.read {
				t.Fatal("denied request body was read")
			}
			for _, private := range []string{
				handler.CurrentFeedbackCreatePermission,
				"private body canary",
				"database",
			} {
				if strings.Contains(response.Body.String(), private) {
					t.Fatalf("denial leaked %q in %q", private, response.Body.String())
				}
			}
		})
	}

	t.Run("statement transaction failure is safe and has no partial row", func(t *testing.T) {
		var before int
		if err := pool.QueryRow(
			context.Background(),
			`SELECT COUNT(*)::integer FROM centry.social_feedbacks`,
		).Scan(&before); err != nil {
			t.Fatal(err)
		}

		response := httptest.NewRecorder()
		route.ServeHTTP(response, currentFeedbackIntegrationRequest(
			"/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
			"user",
			"00000000-0000-0000-0000-000000000041",
			"00000000-0000-0000-0000-000000000041",
			`{"description":"reject-current-feedback","rating":5}`,
			"10.0.0.8:43120",
			"",
			"",
		))
		if response.Code != http.StatusInternalServerError ||
			response.Body.String() != "{\"error\":\"internal server error\"}\n" ||
			strings.Contains(response.Body.String(), "feedback_rejected_for_test") {
			t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
		}

		var after int
		if err := pool.QueryRow(
			context.Background(),
			`SELECT COUNT(*)::integer FROM centry.social_feedbacks`,
		).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != before {
			t.Fatalf("feedback count changed across failed insert: before=%d after=%d", before, after)
		}
	})
}

func currentFeedbackIntegrationRequest(
	target string,
	authType string,
	authID string,
	userID string,
	body string,
	remote string,
	referrer string,
	userAgent string,
) *http.Request {
	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	request.RemoteAddr = remote
	request.Header.Set("Content-Type", "application/json")
	if authID != "" {
		if authType == "token" {
			authtest.BearerToken(request, authID, userID)
		} else {
			authtest.SignIn(request, authID)
		}
	}
	if referrer != "" {
		request.Header.Set("Referer", referrer)
	}
	if userAgent != "" {
		request.Header.Set("User-Agent", userAgent)
	}
	return request
}

func assertCurrentFeedbackRows(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT user_id, referrer, description, rating, user_agent, project_id
FROM centry.social_feedbacks
ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	type feedbackRow struct {
		userID      objectids.UserID
		referrer    *string
		description string
		rating      int
		userAgent   *string
		projectID   *objectids.ProjectID
	}
	got := make([]feedbackRow, 0, 3)
	for rows.Next() {
		var row feedbackRow
		if err := rows.Scan(
			&row.userID,
			&row.referrer,
			&row.description,
			&row.rating,
			&row.userAgent,
			&row.projectID,
		); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("feedback rows=%#v", got)
	}
	for _, row := range got {
		if row.projectID == nil || *row.projectID != socialProject(7) {
			t.Fatalf("feedback row not stamped with its project: %#v", row)
		}
	}
	if got[0].userID != objectids.UserIDFromTestNumber(41) ||
		got[0].referrer == nil ||
		*got[0].referrer != "https://elitea.example/app/chat" ||
		got[0].description != "admin feedback" ||
		got[0].rating != 5 ||
		got[0].userAgent == nil ||
		*got[0].userAgent != "EliteaUI/current" {
		t.Fatalf("admin feedback=%#v", got[0])
	}
	if got[1].userID != objectids.UserIDFromTestNumber(42) ||
		got[1].referrer != nil ||
		got[1].description != "editor feedback" ||
		got[1].rating != 4 ||
		got[1].userAgent == nil ||
		*got[1].userAgent != "" {
		t.Fatalf("editor feedback=%#v", got[1])
	}
	if got[2].userID != objectids.UserIDFromTestNumber(43) ||
		got[2].referrer != nil ||
		got[2].description != "" ||
		got[2].rating != 0 ||
		got[2].userAgent == nil ||
		*got[2].userAgent != "" {
		t.Fatalf("viewer feedback=%#v", got[2])
	}
}

func assertCurrentFeedbackSharedTableShape(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	var dataType, nullable string
	if err := pool.QueryRow(context.Background(), `
SELECT data_type, is_nullable
FROM information_schema.columns
WHERE table_schema = 'centry'
  AND table_name = 'social_feedbacks'
  AND column_name = 'project_id'`).Scan(&dataType, &nullable); err != nil {
		t.Fatalf("shared feedback table has no project_id column: %v", err)
	}
	// A project id is a GUID since ADR-0068: the column is a nullable uuid.
	if dataType != "uuid" || nullable != "YES" {
		t.Fatalf("project_id is %s nullable=%s, want nullable uuid", dataType, nullable)
	}
}

func prepareCurrentFeedbackDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	seven, eight, nine := socialProject(7), socialProject(8), socialProject(9)
	suspendProject(t, pool, nine)
	for _, user := range []struct {
		id          objectids.UserID
		email, name string
		suspended   bool
	}{
		{objectids.UserIDFromTestNumber(41), "admin@elitea.example", "Admin", false},
		{objectids.UserIDFromTestNumber(42), "editor@elitea.example", "Editor", false},
		{objectids.UserIDFromTestNumber(43), "viewer@elitea.example", "Viewer", false},
		{objectids.UserIDFromTestNumber(44), "wrong-permission@elitea.example", "Wrong Permission", false},
		{objectids.UserIDFromTestNumber(45), "suspended@elitea.example", "Suspended", true},
		{objectids.UserIDFromTestNumber(48), "tenant-eight@elitea.example", "Tenant Eight", false},
		{objectids.UserIDFromTestNumber(49), "suspended-project@elitea.example", "Suspended Project", false},
	} {
		seedSocialUser(t, pool, user.id, user.email, user.name, user.suspended)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__token (id, uuid, expires, user_id, name)
VALUES ('00000000-0000-0000-0000-000000000091', 'feedback-token-91', NULL, '00000000-0000-0000-0000-000000000041', 'feedback-integration')`); err != nil {
		t.Fatalf("seed the token: %v", err)
	}
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(101), "admin", "models.social.feedbacks.create")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(102), "editor", "models.social.feedbacks.create")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(103), "viewer", "models.social.feedbacks.create")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(104), "without-feedback-permission", "models.social.authors.get")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(105), "suspended-member", "models.social.feedbacks.create")
	seedProjectRole(t, pool, eight, objectids.RoleIDFromTestNumber(201), "admin", "models.social.feedbacks.create")
	seedProjectRole(t, pool, nine, objectids.RoleIDFromTestNumber(301), "admin", "models.social.feedbacks.create")
	for _, grant := range []struct {
		project objectids.ProjectID
		user    objectids.UserID
		role    objectids.RoleID
	}{
		{seven, objectids.UserIDFromTestNumber(41), objectids.RoleIDFromTestNumber(101)}, {seven, objectids.UserIDFromTestNumber(42), objectids.RoleIDFromTestNumber(102)}, {seven, objectids.UserIDFromTestNumber(43), objectids.RoleIDFromTestNumber(103)}, {seven, objectids.UserIDFromTestNumber(44), objectids.RoleIDFromTestNumber(104)}, {seven, objectids.UserIDFromTestNumber(45), objectids.RoleIDFromTestNumber(105)},
		{eight, objectids.UserIDFromTestNumber(48), objectids.RoleIDFromTestNumber(201)}, {nine, objectids.UserIDFromTestNumber(49), objectids.RoleIDFromTestNumber(301)},
	} {
		grantProjectRole(t, pool, grant.project, grant.user, grant.role)
	}
	// The rejected description is how the test makes the insert fail.
	if _, err := pool.Exec(ctx, `
ALTER TABLE centry.social_feedbacks
    ADD CONSTRAINT social_feedbacks_test_reject CHECK (description <> 'reject-current-feedback')`); err != nil {
		t.Fatalf("prepare current Social feedback database: %v", err)
	}
}

// createdFeedbackBody reports an answer that holds the GUID of the new row and
// nothing else.
func createdFeedbackBody(body string) bool {
	id, ok := strings.CutPrefix(body, `{"id":"`)
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, "\"}\n")
	_, valid := objectids.Param[objectids.ObjectID](id)
	return ok && valid
}
