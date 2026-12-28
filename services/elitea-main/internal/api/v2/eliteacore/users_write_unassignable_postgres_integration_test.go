package eliteacore_test

// #4408: a role save keeps the roles that cannot be assigned. #4379: the
// member list searches the whole project. #4380: a batch invite that mixes an
// existing member with a new address commits the new one.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/eliteacore"
)

func unassignableRouter(t *testing.T) (*pgxpool.Pool, chi.Router) {
	t.Helper()
	pool := newUsersWritePostgresPool(t)
	prepareUsersWriteFixture(t, pool)
	exec := func(sql string, args ...any) {
		if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatalf("seed %q: %v", sql, err)
		}
	}
	exec(`INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'system')`, usersWriteProjectID)
	exec(`INSERT INTO public.auth_core__user (email, name) VALUES ('e2e-second@autotest.local', 'E2E Second')`)
	// The member holds editor and system; the second holds viewer and system.
	exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		SELECT $1, u.id, r.id FROM public.auth_core__user u, public.auth_core__project_role r
		WHERE u.email = 'e2e-member@autotest.local' AND r.project_id = $1 AND r.name = 'system'`, usersWriteProjectID)
	exec(`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		SELECT $1, u.id, r.id FROM public.auth_core__user u, public.auth_core__project_role r
		WHERE u.email = 'e2e-second@autotest.local' AND r.project_id = $1 AND r.name IN ('viewer', 'system')`, usersWriteProjectID)
	router := usersWriteRouter(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(superAdminCaller{})))
	return pool, router
}

func putRoles(t *testing.T, router chi.Router, ids string, roles []string) int {
	t.Helper()
	recorder := usersWriteDo(t, router, http.MethodPut,
		fmt.Sprintf("/console/users/default/%s", usersWriteProjectID),
		map[string]any{"userId": ids, "roles": roles})
	return recorder.Code
}

func TestUsersUpdateKeepsTheRolesNoClientCanAssign(t *testing.T) {
	_, router := unassignableRouter(t)
	const member = "e2e-member@autotest.local"
	const second = "e2e-second@autotest.local"

	t.Run("a request without system keeps it and still removes an assignable role", func(t *testing.T) {
		id := memberUserID(t, readMembers(t, router), member)
		if code := putRoles(t, router, id, []string{"viewer"}); code != http.StatusOK {
			t.Fatalf("PUT status = %d, want 200", code)
		}
		roles, _ := memberRoles(readMembers(t, router), member)
		// editor is gone (assignable roles are replaced), system stays.
		if len(roles) != 2 || roles[0] != "system" || roles[1] != "viewer" {
			t.Fatalf("roles = %v, want [system viewer]", roles)
		}
	})

	t.Run("a request that names system for a member who does not hold it does not grant it", func(t *testing.T) {
		// e2e-admin holds only admin.
		id := memberUserID(t, readMembers(t, router), "e2e-admin@autotest.local")
		if code := putRoles(t, router, id, []string{"system", "editor"}); code != http.StatusOK {
			t.Fatalf("PUT status = %d, want 200", code)
		}
		roles, _ := memberRoles(readMembers(t, router), "e2e-admin@autotest.local")
		if len(roles) != 1 || roles[0] != "editor" {
			t.Fatalf("roles = %v, want [editor]", roles)
		}
	})

	t.Run("a batch keeps system for each member that holds it", func(t *testing.T) {
		listing := readMembers(t, router)
		ids := memberUserID(t, listing, member) + "," + memberUserID(t, listing, second)
		if code := putRoles(t, router, ids, []string{"admin"}); code != http.StatusOK {
			t.Fatalf("batch PUT status = %d, want 200", code)
		}
		after := readMembers(t, router)
		for _, email := range []string{member, second} {
			roles, _ := memberRoles(after, email)
			if len(roles) != 2 || roles[0] != "admin" || roles[1] != "system" {
				t.Fatalf("%s roles = %v, want [admin system]", email, roles)
			}
		}
	})

	t.Run("naming only system is refused and changes nothing", func(t *testing.T) {
		before := readMembers(t, router)
		id := memberUserID(t, before, "e2e-admin@autotest.local")
		if code := putRoles(t, router, id, []string{"system"}); code != http.StatusBadRequest {
			t.Fatalf("PUT status = %d, want 400", code)
		}
		// Also for a member who holds system and another role.
		held := memberUserID(t, before, "e2e-member@autotest.local")
		if code := putRoles(t, router, held, []string{"system"}); code != http.StatusBadRequest {
			t.Fatalf("PUT status for a holder = %d, want 400", code)
		}
		roles, _ := memberRoles(readMembers(t, router), "e2e-admin@autotest.local")
		if len(roles) != 1 || roles[0] != "editor" {
			t.Fatalf("roles = %v, want [editor] unchanged", roles)
		}
	})
}

func TestUsersListSearchesTheWholeProject(t *testing.T) {
	pool := newUsersWritePostgresPool(t)
	prepareUsersWriteFixture(t, pool)
	for i := 0; i < 30; i++ {
		if _, err := pool.Exec(context.Background(),
			`INSERT INTO public.auth_core__user (email, name) VALUES ($1, $2)`,
			fmt.Sprintf("bulk-%02d@autotest.local", i), fmt.Sprintf("Bulk Person %02d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO public.auth_core__user (email, name) VALUES ('zed_100%@autotest.local', 'Zed Last')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `
		INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
		SELECT $1, u.id, r.id FROM public.auth_core__user u, public.auth_core__project_role r
		WHERE r.project_id = $1 AND r.name = 'viewer' AND (u.email LIKE 'bulk-%' OR u.email LIKE 'zed%')`,
		usersWriteProjectID); err != nil {
		t.Fatal(err)
	}
	router := usersWriteRouter(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(superAdminCaller{})))
	list := func(query string) usersListBody {
		recorder := usersWriteDo(t, router, http.MethodGet,
			fmt.Sprintf("/console/users/default/%s?%s", usersWriteProjectID, query), nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", query, recorder.Code)
		}
		var body usersListBody
		if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	if all := list("limit=5&offset=0"); all.Total != 33 || len(all.Rows) != 5 {
		t.Fatalf("unfiltered: total %d rows %d, want 33 and 5", all.Total, len(all.Rows))
	}
	// The member sorts last by name, far beyond the first page of 5.
	byName := list("limit=5&offset=0&search=" + url.QueryEscape("zed last"))
	if byName.Total != 1 || len(byName.Rows) != 1 || byName.Rows[0].Email != "zed_100%@autotest.local" {
		t.Fatalf("search by name: %+v", byName)
	}
	if byEmail := list("search=BULK-07"); byEmail.Total != 1 || len(byEmail.Rows) != 1 {
		t.Fatalf("search by email: %+v", byEmail)
	}
	// Total and paging follow the filter.
	if paged := list("limit=10&offset=20&search=bulk"); paged.Total != 30 || len(paged.Rows) != 10 {
		t.Fatalf("paged search: total %d rows %d, want 30 and 10", paged.Total, len(paged.Rows))
	}
	// LIKE wildcards in the term match themselves.
	if wild := list("search=" + url.QueryEscape("%")); wild.Total != 1 || wild.Rows[0].Email != "zed_100%@autotest.local" {
		t.Fatalf("a bare %% must match only the address that contains one: %+v", wild)
	}
	if wild := list("search=" + url.QueryEscape("b_lk")); wild.Total != 0 {
		t.Fatalf("an underscore must not match any character: %+v", wild)
	}
	if none := list("search=nobody-here"); none.Total != 0 || len(none.Rows) != 0 {
		t.Fatalf("no match: %+v", none)
	}
}

func TestUsersBatchInviteWithAnExistingMemberCommitsTheNewAddress(t *testing.T) {
	pool := newUsersWritePostgresPool(t)
	prepareUsersWriteFixture(t, pool)
	router := usersWriteRouter(eliteacore.NewHandler(pool, eliteacore.WithPermissionResolver(superAdminCaller{})))
	const existing = "e2e-member@autotest.local"
	const fresh = "e2e-fresh@autotest.local"
	target := fmt.Sprintf("/console/users/default/%s", usersWriteProjectID)

	recorder := usersWriteDo(t, router, http.MethodPost, target,
		map[string]any{"emails": []string{existing, fresh}, "roles": []string{"viewer"}})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("mixed batch status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
	}
	listing := readMembers(t, router)
	roles, found := memberRoles(listing, fresh)
	if !found || len(roles) != 1 || roles[0] != "viewer" {
		t.Fatalf("the new address is not a viewer member after the batch: found=%v roles=%v", found, roles)
	}

	// Adding it again alone says it is a member, which the list now agrees with.
	again := usersWriteDo(t, router, http.MethodPost, target,
		map[string]any{"emails": []string{fresh}, "roles": []string{"viewer"}})
	if again.Code != http.StatusBadRequest {
		t.Fatalf("re-invite status = %d, want 400", again.Code)
	}
}
