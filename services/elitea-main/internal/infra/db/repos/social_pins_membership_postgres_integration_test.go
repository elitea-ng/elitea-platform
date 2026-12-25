package repos

// Pin writes decide project membership inside their own statement, with the
// predicate the HTTP gate uses, and a new pin must name an entity that exists
// in the project's tenant schema.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/pkg/apierr"
)

var (
	pinP1     = objectids.ProjectIDFromTestNumber(1)
	pinP2     = objectids.ProjectIDFromTestNumber(2)
	pinP3     = objectids.ProjectIDFromTestNumber(3)
	pinAbsent = objectids.FromTestNumber[objectids.ObjectID](9999).String()
)

// superAdminRole returns the id of the super_admin role of a mode: the
// converted catalog has the administration one; the other modes are added.
func superAdminRole(t *testing.T, pool *pgxpool.Pool, mode string) objectids.RoleID {
	t.Helper()
	var id objectids.RoleID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO public.auth_core__role (name, mode) VALUES ('super_admin', $1)
ON CONFLICT (name, mode) DO UPDATE SET name = EXCLUDED.name RETURNING id`, mode).Scan(&id); err != nil {
		t.Fatalf("super_admin role of mode %s: %v", mode, err)
	}
	return id
}

// ensurePinUser makes sure the account exists (the member tables reference it).
func ensurePinUser(t *testing.T, pool *pgxpool.Pool, user objectids.UserID) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user (id, email, name, suspended)
VALUES ($1::uuid, 'pin-user-' || ($1::uuid)::text || '@example.com', 'Pin user', false) ON CONFLICT (id) DO NOTHING`, user); err != nil {
		t.Fatalf("seed account %s: %v", user, err)
	}
}

// grantPinMembership makes each user a member of the project with the test
// number projectNumber (objectids.ProjectIDFromTestNumber).
func grantPinMembership(t *testing.T, pool *pgxpool.Pool, projectNumber int, users ...objectids.UserID) {
	t.Helper()
	projectID := objectids.ProjectIDFromTestNumber(uint64(projectNumber))
	var role objectids.RoleID
	if err := pool.QueryRow(context.Background(), `
INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'member')
ON CONFLICT (project_id, name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, projectID).Scan(&role); err != nil {
		t.Fatalf("seed project %s role: %v", projectID, err)
	}
	for _, user := range users {
		ensurePinUser(t, pool, user)
		if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, projectID, user, role); err != nil {
			t.Fatalf("grant user %s membership of project %s: %v", user, projectID, err)
		}
	}
}

// seedPinFixtures creates the second project row and one row per backed entity
// type in the converted catalog. It returns the id of the row each type pins (a
// configuration is pinned by its uuid).
func seedPinFixtures(t *testing.T, pool *pgxpool.Pool) map[string]objectids.ObjectID {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO centry.project (id, name, owner_id, create_success, suspended) VALUES ('00000000-0000-0000-0000-000000000002', 'project 2', '00000000-0000-0000-0000-000000000001', TRUE, FALSE) ON CONFLICT DO NOTHING`); err != nil {
		t.Fatalf("seed project 2: %v", err)
	}
	db := dbtest.On(pool)
	ids := map[string]objectids.ObjectID{
		"application":   objectids.ObjectID(db.SeedAgent(t, pinP1, dbtest.AgentSeed{Name: "pin-app"}).ID),
		"toolkit":       objectids.ObjectID(db.SeedToolkit(t, pinP1, dbtest.ToolkitSeed{Name: "pin-toolkit"})),
		"skill":         objectids.ObjectID(db.SeedSkill(t, pinP1, dbtest.SkillSeed{Name: "pin-skill"}).ID),
		"configuration": db.SeedConfiguration(t, pinP1, dbtest.ConfigurationSeed{Title: "pin-config", Type: "openapi"}).ObjectID(),
	}
	// Agents and pipelines are rows of `applications`; MCP servers of `elitea_tools`.
	ids["agent"], ids["pipeline"], ids["mcp"] = ids["application"], ids["application"], ids["toolkit"]
	return ids
}

func pinCount(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(),
		`SELECT count(*) FROM centry.social_pins WHERE project_id = $1`, project).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func requirePinStatus(t *testing.T, err error, want int, what string) {
	t.Helper()
	var apiErr *apierr.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != want {
		t.Fatalf("%s = %v, want HTTP %d", what, err, want)
	}
}

var pinBackedEntities = []string{"application", "agent", "pipeline", "toolkit", "mcp", "skill", "configuration"}

func TestSocialPinMemberPinsAndUnpinsEveryBackedEntity(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	pins := NewCurrentSocialPinsRepository(pool)

	for _, entity := range pinBackedEntities {
		t.Run(entity, func(t *testing.T) {
			id := ids[entity].String()
			before := pinCount(t, pool, pinP1)
			if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, id); err != nil {
				t.Fatalf("member Pin: %v", err)
			}
			if got := pinCount(t, pool, pinP1); got != before+1 {
				t.Fatalf("pins = %d after a member pinned %s, want %d", got, entity, before+1)
			}
			// Repeating a pin rewrites the last pinner and adds no row.
			if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, id); err != nil {
				t.Fatalf("repeated Pin: %v", err)
			}
			if got := pinCount(t, pool, pinP1); got != before+1 {
				t.Fatalf("a repeated pin added a row: %d", got)
			}
			if err := pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, id); err != nil {
				t.Fatalf("member Unpin: %v", err)
			}
			if got := pinCount(t, pool, pinP1); got != before {
				t.Fatalf("pins = %d after Unpin, want %d", got, before)
			}
			// Removing an absent pin is a success.
			if err := pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, id); err != nil {
				t.Fatalf("Unpin of an absent pin by a member: %v", err)
			}
		})
	}
}

func TestSocialPinRefusesActorsWhoAreNotMembers(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	// 7 is the member; 5 belongs to project 2 only; 9 belongs to nothing.
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	grantPinMembership(t, pool, 2, objectids.UserIDFromTestNumber(5))
	pins := NewCurrentSocialPinsRepository(pool)
	appID := ids["application"].String()

	// A pin a member made earlier, which the refused actors must not remove.
	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID); err != nil {
		t.Fatal(err)
	}
	baseline := pinCount(t, pool, pinP1)

	for _, actor := range []string{"5", "9"} {
		t.Run("actor "+actor, func(t *testing.T) {
			for _, entity := range pinBackedEntities {
				id := ids[entity].String()
				requirePinStatus(t, pins.Pin(asUser(actor), pinP1.String(), entity, id), http.StatusForbidden, "Pin "+entity)
			}
			requirePinStatus(t, pins.Unpin(asUser(actor), pinP1.String(), "application", appID), http.StatusForbidden, "Unpin")
			if got := pinCount(t, pool, pinP1); got != baseline {
				t.Fatalf("pins = %d after refused writes, want the unchanged %d", got, baseline)
			}
		})
	}
	// The refusal precedes the existence check, so a non-member learns nothing
	// about which entity ids exist.
	requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000009"), pinP1.String(), "application", pinAbsent), http.StatusForbidden, "Pin of an absent id by a non-member")
}

func TestSocialPinRefusesAProjectWithNoTenantSchemaWithoutNamingIt(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	pins := NewCurrentSocialPinsRepository(pool)

	// Project 2 has a row but no p_00000000000000000000000000000002 schema; project 3 has neither. A
	// non-member must get the same 403 for both, not an undefined-schema 500.
	for _, project := range []string{pinP2.String(), pinP3.String()} {
		requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), project, "application", pinAbsent), http.StatusForbidden, "Pin in project "+project)
		requirePinStatus(t, pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), project, "application", pinAbsent), http.StatusForbidden, "Unpin in project "+project)
	}
}

func TestSocialPinNewPinMustNameAnExistingEntity(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	pins := NewCurrentSocialPinsRepository(pool)

	for _, entity := range pinBackedEntities {
		requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, pinAbsent), http.StatusNotFound, "Pin of an absent "+entity)
	}
	if got := pinCount(t, pool, pinP1); got != 0 {
		t.Fatalf("%d pin rows exist for entities that do not", got)
	}
}

func TestSocialPinTypesWithNoTenantTableCannotBePinnedButCanBeCleared(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	pins := NewCurrentSocialPinsRepository(pool)

	for _, entity := range []string{"prompt", "collection", "datasource"} {
		requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, pinAbsent), http.StatusBadRequest, "Pin "+entity)
		// A row left by an earlier release is removable by a member.
		if _, err := pool.Exec(context.Background(), `INSERT INTO centry.social_pins (entity, project_id, entity_id, user_id, created_at, updated_at)
			VALUES ($1, $2, $3, '00000000-0000-0000-0000-000000000007', now() AT TIME ZONE 'UTC', now() AT TIME ZONE 'UTC')`, entity, pinP1, pinAbsent); err != nil {
			t.Fatal(err)
		}
		if err := pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), entity, pinAbsent); err != nil {
			t.Fatalf("Unpin of a stale %s pin: %v", entity, err)
		}
	}
	if got := pinCount(t, pool, pinP1); got != 0 {
		t.Fatalf("%d stale pins left", got)
	}
}

// A central administrator holds no role in the project and is admitted, exactly
// as the HTTP gate admits them; the same role in another mode is not.
func TestSocialPinAdmitsOnlyTheAdministrationModeSuperAdmin(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	pins := NewCurrentSocialPinsRepository(pool)
	appID := ids["application"].String()
	// users 11 (administration), 12 (default), 13 (developer) hold super_admin.
	for user := range map[objectids.UserID]bool{objectids.UserIDFromTestNumber(11): true, objectids.UserIDFromTestNumber(12): true, objectids.UserIDFromTestNumber(13): true} {
		ensurePinUser(t, pool, user)
	}
	for user, role := range map[objectids.UserID]objectids.RoleID{objectids.UserIDFromTestNumber(11): superAdminRole(t, pool, "administration"), objectids.UserIDFromTestNumber(12): superAdminRole(t, pool, "default"), objectids.UserIDFromTestNumber(13): superAdminRole(t, pool, "developer")} {
		if _, err := pool.Exec(context.Background(),
			`INSERT INTO public.auth_core__user_role (user_id, role_id) VALUES ($1, $2)`, user, role); err != nil {
			t.Fatal(err)
		}
	}
	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000011"), pinP1.String(), "application", appID); err != nil {
		t.Fatalf("administration super_admin Pin: %v", err)
	}
	requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000012"), pinP1.String(), "application", appID), http.StatusForbidden, "default-mode super_admin Pin")
	requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000013"), pinP1.String(), "application", appID), http.StatusForbidden, "developer-mode super_admin Pin")
	requirePinStatus(t, pins.Unpin(asUser("00000000-0000-0000-0000-000000000012"), pinP1.String(), "application", appID), http.StatusForbidden, "default-mode super_admin Unpin")
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("pins = %d, want the one the administration super_admin wrote", got)
	}
	// An administrator still cannot pin into a project that does not exist.
	requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000011"), pinP3.String(), "application", pinAbsent), http.StatusNotFound, "Pin in an unknown project")
}

// A membership revoked after the actor last pinned ends their write access.
func TestSocialPinRefusesAfterMembershipIsRevoked(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	pins := NewCurrentSocialPinsRepository(pool)
	appID := ids["application"].String()
	toolkitID := ids["toolkit"].String()

	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(),
		`DELETE FROM public.auth_core__project_user_role WHERE project_id = $1 AND user_id = '00000000-0000-0000-0000-000000000007'`, pinP1); err != nil {
		t.Fatal(err)
	}
	requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "toolkit", toolkitID), http.StatusForbidden, "Pin after revocation")
	requirePinStatus(t, pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID), http.StatusForbidden, "Unpin after revocation")
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("pins = %d, want the one written before the revocation", got)
	}
}

// The write STATEMENT carries the membership predicate on its own. The gate
// statement in front of it can pass and the membership still be gone by the
// time the write runs, so the write is exercised here without the gate: a
// non-member's write inside an open transaction must refuse and write nothing.
func TestSocialPinWriteStatementEnforcesMembershipOnItsOwn(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	ctx := context.Background()
	appID := ids["application"]

	for _, tc := range []struct {
		name  string
		actor objectids.UserID
		want  int
	}{
		{"revoked or foreign actor", objectids.UserIDFromTestNumber(9), http.StatusForbidden},
		{"member", objectids.UserIDFromTestNumber(7), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if err := pinEntity(ctx, tx, "p_00000000000000000000000000000001", "applications", "application", pinP1, appID, tc.actor); err != nil {
					return err
				}
				return unpinEntity(ctx, tx, "application", pinP1, appID, tc.actor)
			})
			if tc.want == 0 {
				if err != nil {
					t.Fatalf("member write: %v", err)
				}
				return
			}
			requirePinStatus(t, err, tc.want, "write by "+tc.name)
			if got := pinCount(t, pool, pinP1); got != 0 {
				t.Fatalf("a refused write left %d pins", got)
			}
		})
	}

	// And a pin written by a member survives a non-member's unpin statement.
	if err := NewCurrentSocialPinsRepository(pool).Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID.String()); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return unpinEntity(ctx, tx, "application", pinP1, appID, objectids.UserIDFromTestNumber(9))
	})
	requirePinStatus(t, err, http.StatusForbidden, "unpin statement by a non-member")
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("a non-member's unpin statement removed the pin: %d left", got)
	}
}

// setPinUserSuspended records the account's suspension flag; the row is created
// on first use because only the flag matters to the membership predicate.
func setPinUserSuspended(t *testing.T, pool *pgxpool.Pool, user int, suspended bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user (id, suspended) VALUES ($1, $2)
ON CONFLICT (id) DO UPDATE SET suspended = EXCLUDED.suspended`, objectids.UserIDFromTestNumber(uint64(user)), suspended); err != nil {
		t.Fatalf("set user %d suspended=%v: %v", user, suspended, err)
	}
}

func setPinProjectSuspended(t *testing.T, pool *pgxpool.Pool, project objectids.ProjectID, suspended bool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`UPDATE centry.project SET suspended = $2 WHERE id = $1`, project, suspended); err != nil {
		t.Fatalf("set project %s suspended=%v: %v", project, suspended, err)
	}
}

// SEC-14: a suspension that lands after the route gate refuses the write
// because suspension is part of the shared membership predicate.
func TestSocialPinRefusesASuspendedMemberAndRestoresOnLift(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	pins := NewCurrentSocialPinsRepository(pool)
	appID := ids["application"].String()
	toolkitID := ids["toolkit"].String()

	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID); err != nil {
		t.Fatal(err)
	}
	setPinUserSuspended(t, pool, 7, true)
	requirePinStatus(t, pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "toolkit", toolkitID), http.StatusForbidden, "Pin by a suspended member")
	requirePinStatus(t, pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID), http.StatusForbidden, "Unpin by a suspended member")
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("pins = %d after refused writes by a suspended member, want the unchanged 1", got)
	}

	setPinUserSuspended(t, pool, 7, false)
	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "toolkit", toolkitID); err != nil {
		t.Fatalf("Pin after the suspension was lifted: %v", err)
	}
	if err := pins.Unpin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID); err != nil {
		t.Fatalf("Unpin after the suspension was lifted: %v", err)
	}
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("pins = %d, want only the toolkit pin", got)
	}
}

// A suspended project grants nothing to anyone: not its members and not the
// administration-mode super_admin.
func TestSocialPinRefusesEveryoneOnASuspendedProject(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	ensurePinUser(t, pool, objectids.UserIDFromTestNumber(11))
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO public.auth_core__user_role (user_id, role_id) SELECT '00000000-0000-0000-0000-000000000011', id FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration'`); err != nil {
		t.Fatal(err)
	}
	pins := NewCurrentSocialPinsRepository(pool)
	appID := ids["application"].String()

	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID); err != nil {
		t.Fatal(err)
	}
	setPinProjectSuspended(t, pool, pinP1, true)
	for _, actor := range []string{"7", "11"} {
		requirePinStatus(t, pins.Pin(asUser(actor), pinP1.String(), "toolkit", ids["toolkit"].String()), http.StatusForbidden, "Pin by "+actor+" on a suspended project")
		requirePinStatus(t, pins.Unpin(asUser(actor), pinP1.String(), "application", appID), http.StatusForbidden, "Unpin by "+actor+" on a suspended project")
	}
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("pins = %d after refused writes on a suspended project, want the unchanged 1", got)
	}

	setPinProjectSuspended(t, pool, pinP1, false)
	if err := pins.Pin(asUser("00000000-0000-0000-0000-000000000011"), pinP1.String(), "toolkit", ids["toolkit"].String()); err != nil {
		t.Fatalf("administrator Pin after the project was reactivated: %v", err)
	}
}

// The write STATEMENTS carry the suspension terms on their own: the gate
// statement can pass and the suspension land before the write runs, so the
// writes are exercised here without the gate.
func TestSocialPinWriteStatementRefusesSuspensionOnItsOwn(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	ids := seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	ensurePinUser(t, pool, objectids.UserIDFromTestNumber(11))
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO public.auth_core__user_role (user_id, role_id) SELECT '00000000-0000-0000-0000-000000000011', id FROM public.auth_core__role WHERE name = 'super_admin' AND mode = 'administration'`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	appID := ids["application"]

	write := func(actor objectids.UserID) error {
		return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if err := pinEntity(ctx, tx, "p_00000000000000000000000000000001", "applications", "application", pinP1, appID, actor); err != nil {
				return err
			}
			return unpinEntity(ctx, tx, "application", pinP1, appID, actor)
		})
	}

	// A pin written earlier must survive every refused statement below.
	if err := NewCurrentSocialPinsRepository(pool).Pin(asUser("00000000-0000-0000-0000-000000000007"), pinP1.String(), "application", appID.String()); err != nil {
		t.Fatal(err)
	}

	setPinUserSuspended(t, pool, 7, true)
	requirePinStatus(t, write(objectids.UserIDFromTestNumber(7)), http.StatusForbidden, "statements for a suspended member")
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return unpinEntity(ctx, tx, "application", pinP1, appID, objectids.UserIDFromTestNumber(7))
	})
	requirePinStatus(t, err, http.StatusForbidden, "unpin statement for a suspended member")
	setPinUserSuspended(t, pool, 7, false)

	setPinProjectSuspended(t, pool, pinP1, true)
	requirePinStatus(t, write(objectids.UserIDFromTestNumber(7)), http.StatusForbidden, "statements for a member of a suspended project")
	requirePinStatus(t, write(objectids.UserIDFromTestNumber(11)), http.StatusForbidden, "statements for the administrator on a suspended project")
	if got := pinCount(t, pool, pinP1); got != 1 {
		t.Fatalf("pins = %d after refused statements, want the unchanged 1", got)
	}

	setPinProjectSuspended(t, pool, pinP1, false)
	if err := write(objectids.UserIDFromTestNumber(7)); err != nil {
		t.Fatalf("statements after the suspension was lifted: %v", err)
	}
	if got := pinCount(t, pool, pinP1); got != 0 {
		t.Fatalf("pins = %d, want the pin removed by the member's own unpin", got)
	}
}

// The feedback insert carries the same predicate in its own statement.
func TestSocialFeedbackCreateStatementRefusesSuspensionOnItsOwn(t *testing.T) {
	pool := newMigratedPostgresIntegrationPool(t)
	seedPinFixtures(t, pool)
	grantPinMembership(t, pool, 1, objectids.UserIDFromTestNumber(7))
	if _, err := pool.Exec(context.Background(), `
CREATE TABLE IF NOT EXISTS centry.social_feedbacks (
    id serial PRIMARY KEY,
    user_id uuid NOT NULL,
    referrer varchar,
    description text NOT NULL,
    rating integer NOT NULL,
    user_agent varchar,
    created_at timestamp NOT NULL DEFAULT now(),
    project_id integer NULL
);`); err != nil {
		t.Fatal(err)
	}
	feedback, err := NewCurrentSocialFeedbacksRepository(pool)
	if err != nil {
		t.Fatal(err)
	}
	count := func() int {
		var n int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.social_feedbacks`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	create := func() error {
		_, err := feedback.CreateCurrentFeedback(context.Background(), objectids.UserIDFromTestNumber(7), objectids.ProjectIDFromTestNumber(1), "text", 4, nil, "agent")
		return err
	}

	if err := create(); err != nil {
		t.Fatalf("member feedback: %v", err)
	}
	setPinUserSuspended(t, pool, 7, true)
	if err := create(); !errors.Is(err, ErrSocialFeedbackForbidden) {
		t.Fatalf("feedback by a suspended member = %v, want ErrSocialFeedbackForbidden", err)
	}
	setPinUserSuspended(t, pool, 7, false)
	setPinProjectSuspended(t, pool, pinP1, true)
	if err := create(); !errors.Is(err, ErrSocialFeedbackForbidden) {
		t.Fatalf("feedback in a suspended project = %v, want ErrSocialFeedbackForbidden", err)
	}
	if got := count(); got != 1 {
		t.Fatalf("%d feedback rows after refused inserts, want the one written before", got)
	}
	setPinProjectSuspended(t, pool, pinP1, false)
	if err := create(); err != nil {
		t.Fatalf("feedback after the suspension was lifted: %v", err)
	}
	if got := count(); got != 2 {
		t.Fatalf("%d feedback rows, want 2", got)
	}
}
