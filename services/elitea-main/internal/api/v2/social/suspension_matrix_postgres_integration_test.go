package social_test

// SEC-14: suspension is part of the shared project-membership predicate. This
// is the authorization matrix for it, through the real Social router and real
// PostgreSQL: one gate-only read, the pin write and the feedback create and
// list routes, for every kind of actor, with the project active and
// suspended. A refused write must change no rows and a refusal must carry no
// e-mail address.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"

	handler "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
)

const (
	suspensionOwner         = "00000000-0000-0000-0000-000000000061"
	suspensionMember        = "00000000-0000-0000-0000-000000000062"
	suspensionSuspendedUser = "00000000-0000-0000-0000-000000000063"
	suspensionForeign       = "00000000-0000-0000-0000-000000000064"
	suspensionNoProject     = "00000000-0000-0000-0000-000000000065"
	suspensionAdmin         = "00000000-0000-0000-0000-000000000066"
	suspensionNullFlag      = "00000000-0000-0000-0000-000000000067"
)

// Users sit on top of prepareCurrentFeedbackDatabase (projects 7 and 8 active,
// 9 suspended; centry.social_feedbacks). 61 and 62 are members of project 7, 63
// a member of project 7 whose account is suspended, 64 a member of project 8
// only, 65 belongs to nothing, 66 is the administration-mode super_admin with
// no project role, 67 a member of project 7 whose suspended flag is NULL.
func prepareSuspensionMatrixDatabase(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	prepareCurrentFeedbackDatabase(t, pool)
	seven, eight := socialProject(7), socialProject(8)
	for _, user := range []struct {
		id          objectids.UserID
		email, name string
		suspended   bool
	}{
		{objectids.UserIDFromTestNumber(61), "owner@seven.example", "Owner", false},
		{objectids.UserIDFromTestNumber(62), "member@seven.example", "Member", false},
		{objectids.UserIDFromTestNumber(63), "suspended-member@seven.example", "Suspended Member", true},
		{objectids.UserIDFromTestNumber(64), "foreign@eight.example", "Foreign", false},
		{objectids.UserIDFromTestNumber(65), "loner@nowhere.example", "Loner", false},
		{objectids.UserIDFromTestNumber(66), "platform-admin@elitea.example", "Platform Admin", false},
		{objectids.UserIDFromTestNumber(67), "null-flag@seven.example", "Null Flag", false},
	} {
		seedSocialUser(t, pool, user.id, user.email, user.name, user.suspended)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__role (name, mode)
SELECT 'super_admin', 'administration'
WHERE NOT EXISTS (SELECT 1 FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration');
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT '00000000-0000-0000-0000-000000000066', id FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration'`); err != nil {
		t.Fatalf("prepare suspension matrix database: %v", err)
	}
	for _, grant := range []struct {
		project objectids.ProjectID
		user    objectids.UserID
		role    objectids.RoleID
	}{
		{seven, objectids.UserIDFromTestNumber(61), objectids.RoleIDFromTestNumber(101)}, {seven, objectids.UserIDFromTestNumber(62), objectids.RoleIDFromTestNumber(103)}, {seven, objectids.UserIDFromTestNumber(63), objectids.RoleIDFromTestNumber(103)}, {seven, objectids.UserIDFromTestNumber(67), objectids.RoleIDFromTestNumber(103)}, {eight, objectids.UserIDFromTestNumber(64), objectids.RoleIDFromTestNumber(201)},
	} {
		grantProjectRole(t, pool, grant.project, grant.user, grant.role)
	}
	dbtest.On(pool).SeedAgent(t, seven, dbtest.AgentSeed{
		ID: suspensionPinTarget, VersionID: objectids.ApplicationVersionIDFromTestNumber(1), Name: "pin-target",
	})
}

// suspensionPinTarget is the agent of project 7 that the pin route names.
var suspensionPinTarget = objectids.ApplicationIDFromTestNumber(1)

type suspensionRoute struct {
	name   string
	method string
	target string
	body   string
	// rows names the table whose row count a refused request must not move.
	rows string
	ok   int
}

var suspensionRoutes = []suspensionRoute{
	{"authors (gate only)", http.MethodGet, "/api/v2/social/authors/00000000-0000-0000-0000-000000000007", "", "", http.StatusOK},
	{"pin", http.MethodPost, "/api/v2/social/pin/prompt_lib/00000000-0000-0000-0000-000000000007/application/00000000-0000-0000-0000-000000000001", "", "centry.social_pins", http.StatusOK},
	{"feedback create", http.MethodPost, "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007",
		`{"description":"matrix","rating":4}`, "centry.social_feedbacks", http.StatusCreated},
	{"feedback list", http.MethodGet, "/api/v2/social/feedbacks/default/00000000-0000-0000-0000-000000000007", "", "", http.StatusOK},
}

func suspensionRowCount(t *testing.T, pool *pgxpool.Pool, table string) int {
	t.Helper()
	if table == "" {
		return 0
	}
	var n int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSocialRoutesRefuseASuspendedMemberAndASuspendedProject(t *testing.T) {
	pool := newSocialDatabase(t, 7, 8, 9).Pool
	prepareSuspensionMatrixDatabase(t, pool)
	router := feedbackRouter(pool, handler.WithPermissionResolver(feedbackGrantAll{}))
	exec := func(statement string) {
		t.Helper()
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	run := func(t *testing.T, state string, want map[string]int) {
		t.Helper()
		for _, actor := range []string{
			suspensionOwner, suspensionMember, suspensionSuspendedUser, suspensionForeign,
			suspensionNoProject, suspensionAdmin, suspensionNullFlag, "",
		} {
			wantStatus, ok := want[actor]
			if !ok {
				t.Fatalf("no expectation for actor %q", actor)
			}
			for _, route := range suspensionRoutes {
				before := suspensionRowCount(t, pool, route.rows)
				recorder := feedbackDo(router, route.method, actor, route.target, route.body)
				expected := wantStatus
				if wantStatus == http.StatusOK {
					expected = route.ok
				}
				if recorder.Code != expected {
					t.Errorf("%s: actor %q %s = %d (%s), want %d", state, actor, route.name, recorder.Code, recorder.Body, expected)
					continue
				}
				if expected >= 400 {
					if strings.Contains(recorder.Body.String(), "@") {
						t.Errorf("%s: actor %q %s refusal leaked an address: %s", state, actor, route.name, recorder.Body)
					}
					if after := suspensionRowCount(t, pool, route.rows); after != before {
						t.Errorf("%s: actor %q %s refused but %s went from %d to %d rows", state, actor, route.name, route.rows, before, after)
					}
				}
			}
		}
	}

	allowed := http.StatusOK // stands for each route's own success status
	t.Run("active project", func(t *testing.T) {
		exec(`ALTER TABLE public.auth_core__user ALTER COLUMN suspended DROP NOT NULL;
UPDATE public.auth_core__user SET suspended = NULL WHERE id = '00000000-0000-0000-0000-000000000067'`)
		run(t, "active", map[string]int{
			suspensionOwner:         allowed,
			suspensionMember:        allowed,
			suspensionSuspendedUser: http.StatusForbidden,
			suspensionForeign:       http.StatusForbidden,
			suspensionNoProject:     http.StatusForbidden,
			suspensionAdmin:         allowed,
			suspensionNullFlag:      http.StatusForbidden, // a NULL flag fails closed
			"":                      http.StatusUnauthorized,
		})
	})

	t.Run("suspended project refuses everyone including the administrator", func(t *testing.T) {
		exec(`UPDATE centry.project SET suspended = TRUE WHERE id = '` + socialProject(7).String() + `'`)
		refused := http.StatusForbidden
		run(t, "suspended project", map[string]int{
			suspensionOwner:         refused,
			suspensionMember:        refused,
			suspensionSuspendedUser: refused,
			suspensionForeign:       refused,
			suspensionNoProject:     refused,
			suspensionAdmin:         refused,
			suspensionNullFlag:      refused,
			"":                      http.StatusUnauthorized,
		})
	})

	t.Run("a NULL project flag fails closed", func(t *testing.T) {
		exec(`ALTER TABLE centry.project ALTER COLUMN suspended DROP NOT NULL;
UPDATE centry.project SET suspended = NULL WHERE id = '` + socialProject(7).String() + `'`)
		for _, actor := range []string{suspensionOwner, suspensionAdmin} {
			if got := feedbackDo(router, http.MethodGet, actor, "/api/v2/social/authors/00000000-0000-0000-0000-000000000007", "").Code; got != http.StatusForbidden {
				t.Errorf("actor %s on a project with a NULL flag = %d, want 403", actor, got)
			}
		}
	})

	t.Run("lifting the suspension restores access", func(t *testing.T) {
		exec(`UPDATE centry.project SET suspended = FALSE WHERE id = '` + socialProject(7).String() + `'`)
		run(t, "restored", map[string]int{
			suspensionOwner:         allowed,
			suspensionMember:        allowed,
			suspensionSuspendedUser: http.StatusForbidden,
			suspensionForeign:       http.StatusForbidden,
			suspensionNoProject:     http.StatusForbidden,
			suspensionAdmin:         allowed,
			suspensionNullFlag:      http.StatusForbidden,
			"":                      http.StatusUnauthorized,
		})
		// The suspended account is admitted again once the flag is cleared.
		exec(`UPDATE public.auth_core__user SET suspended = FALSE WHERE id IN ('00000000-0000-0000-0000-000000000063', '00000000-0000-0000-0000-000000000067')`)
		for _, actor := range []string{suspensionSuspendedUser, suspensionNullFlag} {
			if got := feedbackDo(router, http.MethodGet, actor, "/api/v2/social/authors/00000000-0000-0000-0000-000000000007", "").Code; got != http.StatusOK {
				t.Errorf("actor %s after the flag was cleared = %d, want 200", actor, got)
			}
		}
	})

	t.Run("an unknown project is 404 for the administrator and 403 for everyone else", func(t *testing.T) {
		if got := feedbackDo(router, http.MethodGet, suspensionAdmin, "/api/v2/social/authors/00000000-0000-0000-0000-000000000099", "").Code; got != http.StatusNotFound {
			t.Errorf("administrator on an unknown project = %d, want 404", got)
		}
		if got := feedbackDo(router, http.MethodGet, suspensionOwner, "/api/v2/social/authors/00000000-0000-0000-0000-000000000099", "").Code; got != http.StatusForbidden {
			t.Errorf("member of another project on an unknown project = %d, want 403", got)
		}
	})
}
