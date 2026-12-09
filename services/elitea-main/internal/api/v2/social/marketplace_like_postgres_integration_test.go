package social_test

// #3358: a Marketplace like is stored in the public project, and the person
// who likes is, as a rule, not a member of it. These run as an ordinary
// signed-in user with no role in the public project, through the real Social
// router and real PostgreSQL (the E2E journey runs as an administrator, which
// the membership gate always admits).
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

const (
	likeMember    = "11" // a member of the public project
	likeStranger  = "12" // signed in, a member of project 7 only
	likeSuspended = "13" // a stranger whose account is suspended
)

// Project 1 is the public project, 7 an ordinary one. The public project holds
// three listing twins: skill 501 and agent 601 are listed with a live version,
// agent 602 is delisted. Agent 603 is a public-project agent with no listing.
func prepareMarketplaceLikeDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
CREATE SCHEMA centry;
CREATE TABLE centry.project (id integer PRIMARY KEY, create_success boolean NOT NULL DEFAULT true, suspended boolean NOT NULL DEFAULT false);
INSERT INTO centry.project (id) VALUES (1), (7);
CREATE TABLE public.auth_core__user (id integer PRIMARY KEY, email text UNIQUE, name text, last_login timestamp, suspended boolean NOT NULL DEFAULT false);
INSERT INTO public.auth_core__user (id, email, name, suspended) VALUES
    (11, 'member@public.example', 'Member', false),
    (12, 'stranger@seven.example', 'Stranger', false),
    (13, 'suspended@seven.example', 'Suspended', true);
CREATE TABLE public.auth_core__role (id integer PRIMARY KEY, name text NOT NULL, mode text NOT NULL);
CREATE TABLE public.auth_core__user_role (id serial PRIMARY KEY, user_id integer NOT NULL, role_id integer NOT NULL);
CREATE TABLE public.auth_core__project_user_role (
    id serial PRIMARY KEY, project_id integer NOT NULL, user_id integer NOT NULL, role_id integer NOT NULL DEFAULT 1);
INSERT INTO public.auth_core__project_user_role (project_id, user_id) VALUES (1, 11), (7, 12), (7, 13);
CREATE SCHEMA elitea_marketplace;
CREATE TABLE elitea_marketplace.listings (
    id bigint PRIMARY KEY, kind text NOT NULL, entity_id bigint, state text NOT NULL DEFAULT 'listed');
CREATE TABLE elitea_marketplace.listing_versions (
    listing_id bigint NOT NULL, version_id bigint NOT NULL, withdrawn_at timestamptz, state text NOT NULL DEFAULT 'published');
INSERT INTO elitea_marketplace.listings (id, kind, entity_id, state) VALUES
    (1, 'skill', 501, 'listed'), (2, 'agent', 601, 'listed'), (3, 'agent', 602, 'delisted');
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id) VALUES (1, 1), (2, 2), (3, 3);
CREATE SCHEMA p_1;
CREATE TABLE p_1.social_likes (
    id serial PRIMARY KEY, entity_name varchar NOT NULL, entity_id integer NOT NULL, user_id integer NOT NULL,
    created_at timestamp, UNIQUE (entity_name, user_id, entity_id));
CREATE TABLE p_1.applications (id serial PRIMARY KEY, name varchar NOT NULL);
CREATE SCHEMA p_7;
CREATE TABLE p_7.social_likes (
    id serial PRIMARY KEY, entity_name varchar NOT NULL, entity_id integer NOT NULL, user_id integer NOT NULL,
    created_at timestamp, UNIQUE (entity_name, user_id, entity_id));
CREATE TABLE centry.social_pins (
    id serial PRIMARY KEY, entity varchar NOT NULL, project_id integer NOT NULL, entity_id integer NOT NULL,
    user_id integer NOT NULL, created_at timestamp NOT NULL DEFAULT now(), updated_at timestamp NOT NULL DEFAULT now(),
    UNIQUE (entity, project_id, entity_id));`); err != nil {
		t.Fatal(err)
	}
}

func marketplaceLikeDo(router http.Handler, method, actor, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	request.Header.Set("X-Test-Actor", actor)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func likeRows(t *testing.T, pool *pgxpool.Pool, schema, entity string, entityID int, user string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM `+schema+`.social_likes WHERE entity_name = $1 AND entity_id = $2 AND user_id = $3::integer`,
		entity, entityID, user).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMarketplaceLikeAdmitsANonMemberOfThePublicProject(t *testing.T) {
	t.Setenv(publicproject.Canonical, "1")
	pool := newCurrentAuthorsPostgresPool(t)
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)

	for _, tc := range []struct {
		name, path, entity string
		id                 int
	}{
		{"skill", "/api/v2/social/like/prompt_lib/1/skill/501", "skill", 501},
		{"agent", "/api/v2/social/like/prompt_lib/1/application/601", "application", 601},
	} {
		t.Run(tc.name, func(t *testing.T) {
			liked := marketplaceLikeDo(router, http.MethodPost, likeStranger, tc.path)
			if liked.Code != http.StatusOK {
				t.Fatalf("like = %d %s, want 200 for a signed-in non-member", liked.Code, liked.Body)
			}
			if got := likeRows(t, pool, "p_1", tc.entity, tc.id, likeStranger); got != 1 {
				t.Fatalf("like rows = %d, want 1", got)
			}
			unliked := marketplaceLikeDo(router, http.MethodDelete, likeStranger, tc.path)
			if unliked.Code != http.StatusOK {
				t.Fatalf("unlike = %d %s, want 200", unliked.Code, unliked.Body)
			}
			if got := likeRows(t, pool, "p_1", tc.entity, tc.id, likeStranger); got != 0 {
				t.Fatalf("like rows after unlike = %d, want 0", got)
			}
		})
	}
}

func TestMarketplaceLikeOpensNothingElse(t *testing.T) {
	t.Setenv(publicproject.Canonical, "1")
	pool := newCurrentAuthorsPostgresPool(t)
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)

	refusals := []struct {
		name, actor, method, path string
		want                      int
		schema, entity            string
		id                        int
	}{
		{"a public-project agent with no listing", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/1/application/603", http.StatusForbidden, "p_1", "application", 603},
		{"a delisted listing", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/1/application/602", http.StatusForbidden, "p_1", "application", 602},
		{"a listing twin named as the wrong kind", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/1/application/501", http.StatusForbidden, "p_1", "application", 501},
		{"another entity type", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/1/prompt/501", http.StatusForbidden, "p_1", "prompt", 501},
		{"a suspended account", likeSuspended, http.MethodPost, "/api/v2/social/like/prompt_lib/1/skill/501", http.StatusForbidden, "p_1", "skill", 501},
		{"no signed-in user", "", http.MethodPost, "/api/v2/social/like/prompt_lib/1/skill/501", http.StatusUnauthorized, "p_1", "skill", 501},
		{"an unlike of a public-project agent with no listing", likeStranger, http.MethodDelete, "/api/v2/social/like/prompt_lib/1/application/603", http.StatusForbidden, "p_1", "application", 603},
		{"a non-member like in another project", likeMember, http.MethodPost, "/api/v2/social/like/prompt_lib/7/skill/501", http.StatusForbidden, "p_7", "skill", 501},
	}
	for _, tc := range refusals {
		t.Run(tc.name, func(t *testing.T) {
			recorder := marketplaceLikeDo(router, tc.method, tc.actor, tc.path)
			if recorder.Code != tc.want {
				t.Fatalf("%s %s as %q = %d %s, want %d", tc.method, tc.path, tc.actor, recorder.Code, recorder.Body, tc.want)
			}
			if tc.actor != "" {
				if got := likeRows(t, pool, tc.schema, tc.entity, tc.id, tc.actor); got != 0 {
					t.Fatalf("a refused like wrote %d rows", got)
				}
			}
		})
	}

	// Every other social route of the public project keeps the gate.
	for _, path := range []string{"/api/v2/social/authors/1", "/api/v2/social/trending_authors/prompt_lib/1"} {
		if got := marketplaceLikeDo(router, http.MethodGet, likeStranger, path).Code; got != http.StatusForbidden {
			t.Errorf("GET %s as a non-member = %d, want 403", path, got)
		}
	}
	if got := marketplaceLikeDo(router, http.MethodPost, likeStranger, "/api/v2/social/pin/prompt_lib/1/skill/501").Code; got != http.StatusForbidden {
		t.Errorf("pin of a listing twin as a non-member = %d, want 403", got)
	}

	// A member of the public project still likes through the membership gate.
	if got := marketplaceLikeDo(router, http.MethodPost, likeMember, "/api/v2/social/like/prompt_lib/1/application/603").Code; got != http.StatusOK {
		t.Errorf("a public-project member's like = %d, want 200", got)
	}
}

// A like made while a listing was shown can be taken back after it is
// delisted: the unlike needs only the listing twin, not a visible listing.
func TestMarketplaceUnlikeOfADelistedListing(t *testing.T) {
	t.Setenv(publicproject.Canonical, "1")
	pool := newCurrentAuthorsPostgresPool(t)
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO p_1.social_likes (entity_name, entity_id, user_id) VALUES ('application', 602, 12)`); err != nil {
		t.Fatal(err)
	}
	recorder := marketplaceLikeDo(router, http.MethodDelete, likeStranger, "/api/v2/social/like/prompt_lib/1/application/602")
	if recorder.Code != http.StatusOK {
		t.Fatalf("unlike of a delisted listing = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := likeRows(t, pool, "p_1", "application", 602, likeStranger); got != 0 {
		t.Fatalf("like rows after unlike = %d, want 0", got)
	}
	if got := marketplaceLikeDo(router, http.MethodDelete, likeSuspended, "/api/v2/social/like/prompt_lib/1/application/602").Code; got != http.StatusForbidden {
		t.Fatalf("unlike by a suspended account = %d, want 403", got)
	}
}
