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

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicproject"
)

const (
	likeMember    = "00000000-0000-0000-0000-000000000011" // a member of the public project
	likeStranger  = "00000000-0000-0000-0000-000000000012" // signed in, a member of project 7 only
	likeSuspended = "00000000-0000-0000-0000-000000000013" // a stranger whose account is suspended
)

// Project 1 is the public project, 7 an ordinary one. The public project holds
// three listing twins: skill 501 and agent 601 are listed with a live version,
// agent 602 is delisted. Agent 603 is a public-project agent with no listing.
func prepareMarketplaceLikeDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	public, seven := socialProject(1), socialProject(7)
	seedSocialUser(t, pool, objectids.UserIDFromTestNumber(11), "member@public.example", "Member", false)
	seedSocialUser(t, pool, objectids.UserIDFromTestNumber(12), "stranger@seven.example", "Stranger", false)
	seedSocialUser(t, pool, objectids.UserIDFromTestNumber(13), "suspended@seven.example", "Suspended", true)
	seedProjectRole(t, pool, public, objectids.RoleIDFromTestNumber(101), "member")
	seedProjectRole(t, pool, seven, objectids.RoleIDFromTestNumber(701), "member")
	grantProjectRole(t, pool, public, objectids.UserIDFromTestNumber(11), objectids.RoleIDFromTestNumber(101))
	grantProjectRole(t, pool, seven, objectids.UserIDFromTestNumber(12), objectids.RoleIDFromTestNumber(701))
	grantProjectRole(t, pool, seven, objectids.UserIDFromTestNumber(13), objectids.RoleIDFromTestNumber(701))
	for _, listing := range []struct {
		kind, state string
		twin, home  objectids.ObjectID
	}{
		{"skill", "listed", objectids.ObjectIDFromTestNumber(501), objectids.ObjectIDFromTestNumber(5001)},
		{"agent", "listed", objectids.ObjectIDFromTestNumber(601), objectids.ObjectIDFromTestNumber(6001)},
		{"agent", "delisted", objectids.ObjectIDFromTestNumber(602), objectids.ObjectIDFromTestNumber(6002)},
	} {
		if _, err := pool.Exec(ctx, `
WITH made AS (
    INSERT INTO elitea_marketplace.listings (kind, source_project_id, source_entity_id, entity_id, name, state)
    VALUES ($1, $2, $3, $4, 'twin', $5) RETURNING id)
INSERT INTO elitea_marketplace.listing_versions (listing_id, version_id, name, digest, definition)
SELECT id, $6, 'v1', decode(repeat('00', 32), 'hex'), '{}'::jsonb FROM made`,
			listing.kind, seven, listing.home, listing.twin, listing.state, objectids.ObjectIDFromTestNumber(9000)); err != nil {
			t.Fatal(err)
		}
	}
}

func marketplaceLikeDo(router http.Handler, method, actor, target string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, target, nil)
	request.Header.Set("X-Test-Actor", actor)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func likeRows(t *testing.T, pool *pgxpool.Pool, schema, entity string, entityID uint64, user string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM `+schema+`.social_likes WHERE entity_name = $1 AND entity_id = $2 AND user_id = $3::uuid`,
		entity, objectids.ObjectIDFromTestNumber(entityID), user).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestMarketplaceLikeAdmitsANonMemberOfThePublicProject(t *testing.T) {
	t.Setenv(publicproject.Canonical, socialProject(1).String())
	pool := newSocialDatabase(t, 7).Pool
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)

	for _, tc := range []struct {
		name, path, entity string
		id                 uint64
	}{
		{"skill", "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/skill/00000000-0000-0000-0000-000000000501", "skill", 501},
		{"agent", "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000601", "application", 601},
	} {
		t.Run(tc.name, func(t *testing.T) {
			liked := marketplaceLikeDo(router, http.MethodPost, likeStranger, tc.path)
			if liked.Code != http.StatusOK {
				t.Fatalf("like = %d %s, want 200 for a signed-in non-member", liked.Code, liked.Body)
			}
			if got := likeRows(t, pool, tenantOf(socialProject(1)), tc.entity, tc.id, likeStranger); got != 1 {
				t.Fatalf("like rows = %d, want 1", got)
			}
			unliked := marketplaceLikeDo(router, http.MethodDelete, likeStranger, tc.path)
			if unliked.Code != http.StatusOK {
				t.Fatalf("unlike = %d %s, want 200", unliked.Code, unliked.Body)
			}
			if got := likeRows(t, pool, tenantOf(socialProject(1)), tc.entity, tc.id, likeStranger); got != 0 {
				t.Fatalf("like rows after unlike = %d, want 0", got)
			}
		})
	}
}

func TestMarketplaceLikeOpensNothingElse(t *testing.T) {
	t.Setenv(publicproject.Canonical, socialProject(1).String())
	pool := newSocialDatabase(t, 7).Pool
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)

	refusals := []struct {
		name, actor, method, path string
		want                      int
		schema, entity            string
		id                        uint64
	}{
		{"a public-project agent with no listing", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000603", http.StatusForbidden, tenantOf(socialProject(1)), "application", 603},
		{"a delisted listing", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000602", http.StatusForbidden, tenantOf(socialProject(1)), "application", 602},
		{"a listing twin named as the wrong kind", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000501", http.StatusForbidden, tenantOf(socialProject(1)), "application", 501},
		{"another entity type", likeStranger, http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/prompt/00000000-0000-0000-0000-000000000501", http.StatusForbidden, tenantOf(socialProject(1)), "prompt", 501},
		{"a suspended account", likeSuspended, http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/skill/00000000-0000-0000-0000-000000000501", http.StatusForbidden, tenantOf(socialProject(1)), "skill", 501},
		{"no signed-in user", "", http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/skill/00000000-0000-0000-0000-000000000501", http.StatusUnauthorized, tenantOf(socialProject(1)), "skill", 501},
		{"an unlike of a public-project agent with no listing", likeStranger, http.MethodDelete, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000603", http.StatusForbidden, tenantOf(socialProject(1)), "application", 603},
		{"a non-member like in another project", likeMember, http.MethodPost, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000007/skill/00000000-0000-0000-0000-000000000501", http.StatusForbidden, tenantOf(socialProject(7)), "skill", 501},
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
	for _, path := range []string{"/api/v2/social/authors/00000000-0000-0000-0000-000000000001", "/api/v2/social/trending_authors/prompt_lib/00000000-0000-0000-0000-000000000001"} {
		if got := marketplaceLikeDo(router, http.MethodGet, likeStranger, path).Code; got != http.StatusForbidden {
			t.Errorf("GET %s as a non-member = %d, want 403", path, got)
		}
	}
	if got := marketplaceLikeDo(router, http.MethodPost, likeStranger, "/api/v2/social/pin/prompt_lib/00000000-0000-0000-0000-000000000001/skill/00000000-0000-0000-0000-000000000501").Code; got != http.StatusForbidden {
		t.Errorf("pin of a listing twin as a non-member = %d, want 403", got)
	}

	// A member of the public project still likes through the membership gate.
	if got := marketplaceLikeDo(router, http.MethodPost, likeMember, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000603").Code; got != http.StatusOK {
		t.Errorf("a public-project member's like = %d, want 200", got)
	}
}

// A number or any other text that is no GUID names no entity: like and unlike
// answer 404, as for an unknown GUID, and write or remove nothing (ADR-0068).
func TestLikeAndUnlikeOfAnEntityThatIsNoGUIDAnswer404(t *testing.T) {
	t.Setenv(publicproject.Canonical, socialProject(1).String())
	pool := newSocialDatabase(t, 7).Pool
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)

	for _, id := range []string{"603", "0", "-1", "not-an-id", "00000000-0000-0000-0000-000000000000"} {
		for _, method := range []string{http.MethodPost, http.MethodDelete} {
			path := "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/" + id
			if got := marketplaceLikeDo(router, method, likeMember, path); got.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d %s, want 404", method, path, got.Code, got.Body)
			}
		}
	}
	var rows int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM `+tenantOf(socialProject(1))+`.social_likes`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("a refused like wrote %d rows", rows)
	}
}

// A like made while a listing was shown can be taken back after it is
// delisted: the unlike needs only the listing twin, not a visible listing.
func TestMarketplaceUnlikeOfADelistedListing(t *testing.T) {
	t.Setenv(publicproject.Canonical, socialProject(1).String())
	pool := newSocialDatabase(t, 7).Pool
	prepareMarketplaceLikeDatabase(t, pool)
	router := projectScopeRouter(pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO `+tenantOf(socialProject(1))+`.social_likes (entity_name, entity_id, user_id, created_at) VALUES ('application', $1, '00000000-0000-0000-0000-000000000012', now() AT TIME ZONE 'utc')`,
		objectids.ObjectIDFromTestNumber(602)); err != nil {
		t.Fatal(err)
	}
	recorder := marketplaceLikeDo(router, http.MethodDelete, likeStranger, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000602")
	if recorder.Code != http.StatusOK {
		t.Fatalf("unlike of a delisted listing = %d %s, want 200", recorder.Code, recorder.Body)
	}
	if got := likeRows(t, pool, tenantOf(socialProject(1)), "application", 602, likeStranger); got != 0 {
		t.Fatalf("like rows after unlike = %d, want 0", got)
	}
	if got := marketplaceLikeDo(router, http.MethodDelete, likeSuspended, "/api/v2/social/like/prompt_lib/00000000-0000-0000-0000-000000000001/application/00000000-0000-0000-0000-000000000602").Code; got != http.StatusForbidden {
		t.Fatalf("unlike by a suspended account = %d, want 403", got)
	}
}
