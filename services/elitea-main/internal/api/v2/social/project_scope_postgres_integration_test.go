package social_test

// The social routes that carry e-mail addresses or per-project reads must not
// reach past the project the caller belongs to.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Users: 1 and 2 belong to project 7; 3 belongs to project 8 only; 4 belongs to
// nothing. Every user has a social profile, as every account on the platform
// does, so a listing that is not scoped to the project returns all four.
func prepareProjectScopeDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seven, eight := socialProject(7), socialProject(8)
	for _, user := range []struct {
		id          objectids.UserID
		email, name string
	}{
		{objectids.UserIDFromTestNumber(1), "owner@seven.example", "Owner"},
		{objectids.UserIDFromTestNumber(2), "member@seven.example", "Member"},
		{objectids.UserIDFromTestNumber(3), "foreign-canary@eight.example", "Foreign"},
		{objectids.UserIDFromTestNumber(4), "loner-canary@nowhere.example", "Loner"},
		{objectids.UserIDFromTestNumber(5), "system_user_" + socialProject(7).String() + "@centry.user", "Project system"},
	} {
		seedSocialUser(t, pool, user.id, user.email, user.name, false)
	}
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(701), "member")
	seedProjectRole(t, pool, eight, objectids.RoleIDFromTestNumber(801), "member")
	for _, user := range []objectids.UserID{objectids.UserIDFromTestNumber(1), objectids.UserIDFromTestNumber(2), objectids.UserIDFromTestNumber(5)} {
		grantProjectRole(t, pool, seven, user, objectids.RoleIDFromTestNumber(701))
	}
	grantProjectRole(t, pool, eight, objectids.UserIDFromTestNumber(3), objectids.RoleIDFromTestNumber(801))
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.social_users (user_id, avatar) VALUES ('00000000-0000-0000-0000-000000000001', 'a1'), ('00000000-0000-0000-0000-000000000002', 'a2'), ('00000000-0000-0000-0000-000000000003', 'a3'), ('00000000-0000-0000-0000-000000000004', 'a4'), ('00000000-0000-0000-0000-000000000005', 'a5')
ON CONFLICT (user_id) DO UPDATE SET avatar = EXCLUDED.avatar`); err != nil {
		t.Fatal(err)
	}
	// The foreign user out-likes everybody; an unscoped ranking puts them first.
	for _, like := range []struct {
		entity uint64
		user   objectids.UserID
	}{{1, objectids.UserIDFromTestNumber(3)}, {2, objectids.UserIDFromTestNumber(3)}, {3, objectids.UserIDFromTestNumber(3)}, {1, objectids.UserIDFromTestNumber(4)}, {1, objectids.UserIDFromTestNumber(1)}, {2, objectids.UserIDFromTestNumber(2)}} {
		if _, err := pool.Exec(ctx, `INSERT INTO `+tenantOf(seven)+`.social_likes (entity_name, entity_id, user_id, created_at) VALUES ('application', $1, $2, now() AT TIME ZONE 'utc')`,
			objectids.ApplicationIDFromTestNumber(like.entity), like.user); err != nil {
			t.Fatal(err)
		}
	}
}

func projectScopeRouter(pool *pgxpool.Pool) http.Handler {
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := r.Header.Get("X-Test-Actor")
			ctx := auth.ContextWithUser(r.Context(), auth.User{ID: id, UserID: id})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	router.Mount("/api/v2/social", handler.NewHandler(pool).Routes())
	return router
}

func projectScopeGet(router http.Handler, actor, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Test-Actor", actor)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func TestSocialAuthorListingIsLimitedToTheProjectsMembers(t *testing.T) {
	pool := newSocialDatabase(t, 7, 8).Pool
	prepareProjectScopeDatabase(t, pool)
	router := projectScopeRouter(pool)

	recorder := projectScopeGet(router, "00000000-0000-0000-0000-000000000001", "/api/v2/social/authors/00000000-0000-0000-0000-000000000007")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	var authors []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &authors); err != nil {
		t.Fatal(err)
	}
	var emails []string
	for _, author := range authors {
		emails = append(emails, author["email"].(string))
	}
	if got := strings.Join(emails, ","); got != "owner@seven.example,member@seven.example" {
		t.Fatalf("project 7 listed %q, want its two members and nobody else (not the project system user either)", got)
	}
	for _, canary := range []string{"foreign-canary@eight.example", "loner-canary@nowhere.example"} {
		if strings.Contains(recorder.Body.String(), canary) {
			t.Fatalf("the listing leaked %s", canary)
		}
	}

	// A member of another project, and a user with no project, are refused
	// before any row is read.
	for _, actor := range []string{"00000000-0000-0000-0000-000000000003", "00000000-0000-0000-0000-000000000004"} {
		refused := projectScopeGet(router, actor, "/api/v2/social/authors/00000000-0000-0000-0000-000000000007")
		if refused.Code != http.StatusForbidden || strings.Contains(refused.Body.String(), "@") {
			t.Fatalf("actor %s: status %d body %s, want a bare 403", actor, refused.Code, refused.Body)
		}
	}
	// Project 8's own member sees only project 8's people.
	own := projectScopeGet(router, "00000000-0000-0000-0000-000000000003", "/api/v2/social/authors/00000000-0000-0000-0000-000000000008")
	if own.Code != http.StatusOK || !strings.Contains(own.Body.String(), "foreign-canary@eight.example") ||
		strings.Contains(own.Body.String(), "@seven.example") {
		t.Fatalf("project 8 listing: status %d body %s", own.Code, own.Body)
	}
}

func TestSocialTrendingAuthorsRankOnlyTheProjectsMembers(t *testing.T) {
	pool := newSocialDatabase(t, 7, 8).Pool
	prepareProjectScopeDatabase(t, pool)
	router := projectScopeRouter(pool)

	recorder := projectScopeGet(router, "00000000-0000-0000-0000-000000000001", "/api/v2/social/trending_authors/prompt_lib/00000000-0000-0000-0000-000000000007")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	body := recorder.Body.String()
	for _, canary := range []string{"foreign-canary@eight.example", "loner-canary@nowhere.example", "system_user_" + socialProject(7).String() + "@centry.user"} {
		if strings.Contains(body, canary) {
			t.Fatalf("the ranking leaked %s: %s", canary, body)
		}
	}
	if !strings.Contains(body, "owner@seven.example") || !strings.Contains(body, "member@seven.example") {
		t.Fatalf("the ranking lost the project's own members: %s", body)
	}
	if refused := projectScopeGet(router, "00000000-0000-0000-0000-000000000003", "/api/v2/social/trending_authors/prompt_lib/00000000-0000-0000-0000-000000000007"); refused.Code != http.StatusForbidden {
		t.Fatalf("a member of another project got %d", refused.Code)
	}
}

// GET /social/author is the caller's own profile whatever the table holds for
// anybody else.
func TestSocialGetAuthorIsAlwaysTheCallersOwnProfile(t *testing.T) {
	pool := newSocialDatabase(t, 7, 8).Pool
	prepareProjectScopeDatabase(t, pool)
	router := projectScopeRouter(pool)

	for actor, email := range map[string]string{
		"00000000-0000-0000-0000-000000000001": "owner@seven.example",
		"00000000-0000-0000-0000-000000000003": "foreign-canary@eight.example",
	} {
		recorder := projectScopeGet(router, actor, "/api/v2/social/author")
		var body map[string]any
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("actor %s: %v: %s", actor, err, recorder.Body)
		}
		if recorder.Code != http.StatusOK || body["email"] != email {
			t.Fatalf("actor %s: status %d, email %v; want their own %s", actor, recorder.Code, body["email"], email)
		}
		for _, other := range []string{"member@seven.example", "loner-canary@nowhere.example"} {
			if actor != "00000000-0000-0000-0000-000000000002" && strings.Contains(recorder.Body.String(), other) && other != email {
				t.Fatalf("actor %s read somebody else's e-mail %s", actor, other)
			}
		}
	}
}

// TestSocialAuthorListingOfThePublicProjectShowsOnlyTheCallersEmail: sign-up
// enrolment can put every user in the public project, so its listing would be
// the whole platform's e-mail directory. It lists the members, and only the
// caller's own row carries an address.
func TestSocialAuthorListingOfThePublicProjectShowsOnlyTheCallersEmail(t *testing.T) {
	t.Setenv("PUBLIC_PROJECT_ID", socialProject(8).String())
	pool := newSocialDatabase(t, 7, 8).Pool
	prepareProjectScopeDatabase(t, pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id) VALUES ($1, '00000000-0000-0000-0000-000000000002', '00000000-0000-0000-0000-000000000801')`, socialProject(8)); err != nil {
		t.Fatal(err)
	}
	router := projectScopeRouter(pool)

	recorder := projectScopeGet(router, "00000000-0000-0000-0000-000000000003", "/api/v2/social/authors/00000000-0000-0000-0000-000000000008")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", recorder.Code, recorder.Body)
	}
	var authors []map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &authors); err != nil {
		t.Fatal(err)
	}
	if len(authors) != 2 {
		t.Fatalf("listed %d authors, want both members: %s", len(authors), recorder.Body)
	}
	for _, author := range authors {
		email, present := author["email"]
		switch author["id"] {
		case "00000000-0000-0000-0000-000000000003":
			if email != "foreign-canary@eight.example" {
				t.Fatalf("the caller's own row lost its e-mail: %v", author)
			}
		default:
			if present {
				t.Fatalf("another member's e-mail is listed in the public project: %v", author)
			}
		}
	}
}
