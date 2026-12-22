package migrations_test

// Shared 0397 (issue 2553, ADR-0059 R4.7): runtime.plugins and
// configuration.governance are replaced by the full narrow set in every
// administration-mode role and deleted from every role. The test runs on both
// database shapes of the 0261 test: fresh (001_initial.sql and the corpus
// before 0397) and legacy (the central roles of
// testdata/postgres/legacy-rbac-matrix.json).

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	legacyRemovalFile      = "0397_legacy_permission_names_removal.sql"
	legacyRemovalMigration = "shared/" + legacyRemovalFile
)

// The two names, written out: the registry no longer has them as constants.
var retiredLegacyNames = []string{"configuration.governance", "runtime.plugins"}

func newPoolBefore0397(t *testing.T, legacy bool) *pgxpool.Pool {
	t.Helper()
	pool := newEmptyDatabase(t)
	applyBootstrapSchema(t, pool)
	if legacy {
		loadLegacyRBACMatrix(t, pool)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := migrate.New(pool, withoutFile{FS: migrations.Files, hidden: legacyRemovalFile}).ApplyShared(ctx); err != nil {
		t.Fatalf("apply the shared corpus before 0397: %v", err)
	}
	return pool
}

// fixtureRoles adds the roles of the scenario: custom administration roles
// that hold one or both names, a role that holds none, and a project-mode role
// that holds one (inert before and after).
func fixtureRoles(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	roles := map[string]struct {
		mode        string
		permissions []string
	}{
		"plugin_ops":     {"administration", []string{"runtime.plugins", "platform.config.view", "access.roles.view"}},
		"governance_ops": {"administration", []string{"configuration.governance"}},
		"both_ops":       {"administration", []string{"runtime.plugins", "configuration.governance"}},
		"unrelated":      {"administration", []string{"projects.projects.projects.view"}},
		"project_legacy": {"default", []string{"runtime.plugins", "models.alpha.view"}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for name, role := range roles {
		var id int
		if err := pool.QueryRow(ctx,
			`INSERT INTO public.auth_core__role (name, mode) VALUES ($1, $2) RETURNING id`, name, role.mode).Scan(&id); err != nil {
			t.Fatalf("insert role %s: %v", name, err)
		}
		if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__role_permission (role_id, permission) SELECT $1, unnest($2::text[])`,
			id, role.permissions); err != nil {
			t.Fatalf("grant %s: %v", name, err)
		}
	}
}

func grantsOf(grants []roleGrant) map[string][]string {
	out := map[string][]string{}
	for _, g := range grants {
		key := g.mode + "/" + g.role
		out[key] = append(out[key], g.permission)
	}
	for key := range out {
		slices.Sort(out[key])
	}
	return out
}

func TestLegacyNamesRemovalReplacesEveryGrantAndLosesNoRoute(t *testing.T) {
	for name, legacy := range map[string]bool{"fresh": false, "legacy": true} {
		t.Run(name, func(t *testing.T) {
			pool := newPoolBefore0397(t, legacy)
			fixtureRoles(t, pool)
			before := grantsOf(allRoleGrants(t, pool))
			held := 0
			for _, perms := range before {
				for _, p := range perms {
					if slices.Contains(retiredLegacyNames, p) {
						held++
					}
				}
			}
			if held == 0 {
				t.Fatal("no role holds a legacy name before 0397; the fixture was not built")
			}

			execMigrationFile(t, pool, legacyRemovalMigration)
			after := grantsOf(allRoleGrants(t, pool))

			for key, perms := range after {
				for _, legacyName := range retiredLegacyNames {
					if slices.Contains(perms, legacyName) {
						t.Errorf("%s still holds %s", key, legacyName)
					}
				}
			}
			for key, was := range before {
				want := map[string]bool{}
				adminMode := strings.HasPrefix(key, "administration/")
				for _, p := range was {
					if slices.Contains(retiredLegacyNames, p) {
						if adminMode {
							for _, narrow := range adminaccess.LegacyReplacement(p) {
								want[narrow] = true
							}
						}
						continue
					}
					want[p] = true
				}
				var wantList []string
				for p := range want {
					wantList = append(wantList, p)
				}
				slices.Sort(wantList)
				if !slices.Equal(after[key], wantList) {
					t.Errorf("%s: after = %v, want %v", key, after[key], wantList)
				}
			}
			// The golden route table: every action of the table that a legacy
			// gate admitted (its permission is in the replacement) is admitted
			// by every role that held the legacy name before.
			for key, was := range before {
				if !strings.HasPrefix(key, "administration/") {
					continue
				}
				for _, legacyName := range retiredLegacyNames {
					if !slices.Contains(was, legacyName) {
						continue
					}
					for _, entry := range adminaccess.ActionTable().Entries() {
						if slices.Contains(adminaccess.LegacyReplacement(legacyName), entry.Permission) &&
							!slices.Contains(after[key], entry.Permission) {
							t.Errorf("%s lost %s %s (needs %s)", key, entry.Method, entry.Pattern, entry.Permission)
						}
					}
				}
			}
			// The seeded administrator roles hold both full sets.
			for _, role := range []string{"super_admin", "admin"} {
				for _, legacyName := range retiredLegacyNames {
					for _, narrow := range adminaccess.LegacyReplacement(legacyName) {
						if !slices.Contains(after["administration/"+role], narrow) {
							t.Errorf("%s does not hold %s after 0397", role, narrow)
						}
					}
				}
			}
		})
	}
}

// Applying the file again writes nothing.
func TestLegacyNamesRemovalReapplyWritesNothing(t *testing.T) {
	pool := newPoolBefore0397(t, false)
	fixtureRoles(t, pool)
	execMigrationFile(t, pool, legacyRemovalMigration)
	before := allRoleGrants(t, pool)
	execMigrationFile(t, pool, legacyRemovalMigration)
	after := allRoleGrants(t, pool)
	if diff := append(grantDifference(before, after), grantDifference(after, before)...); len(diff) > 0 {
		t.Fatalf("re-applying 0397 changed grants: %v", diff)
	}
}

// On a database without the auth_core tables the file is a no-op, twice.
func TestLegacyNamesRemovalIsANoOpWithoutAuthCore(t *testing.T) {
	pool := newEmptyDatabase(t)
	for range 2 {
		execMigrationFile(t, pool, legacyRemovalMigration)
	}
}
