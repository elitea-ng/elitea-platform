package migrations_test

// Shared 0327 (ADR-0058 decision 8, story E5.1, issue 2403): the six security
// signal permissions, the Security auditor's three grants and the seed rows
// of elitea_auth.admin_role_seeds, beside 0263 (ADR-0059 R0.7), in either
// order. The grant-parity test of 0263 (builtin_admin_roles_*) runs both
// orders against the registry; this file pins the sets of decision 8 on
// their own, the custom-role case, the project back-fill and the seed table
// definition.

import (
	"context"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The sets of decision 8.
var (
	administratorSecuritySet = []string{
		adminaccess.SecurityExportManage, adminaccess.SecuritySignalsManage,
		adminaccess.SecuritySignalsProjectView, adminaccess.SecuritySignalsReview,
		adminaccess.SecuritySignalsView,
	}
	auditorSecuritySet = []string{
		adminaccess.RunsEvidenceRead, adminaccess.SecuritySignalsProjectView, adminaccess.SecuritySignalsView,
	}
	administratorOnly = []string{
		adminaccess.SecuritySignalsReview, adminaccess.SecuritySignalsManage, adminaccess.SecurityExportManage,
	}
)

// securityPart is the part of a set that 0327 governs: the security.* names
// and runs.evidence.read.
func securityPart(set []string) []string {
	out := []string{}
	for _, name := range set {
		if strings.HasPrefix(name, "security.") || name == adminaccess.RunsEvidenceRead {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

func TestSecurityPermissionsAreHeldByExactlyTheRolesOfDecision8(t *testing.T) {
	pool := newMigratedPool(t)
	sets := builtInRoleSets(t, pool)

	for _, role := range []string{adminaccess.RoleSuperAdmin, adminaccess.RoleAdmin} {
		got := slices.DeleteFunc(securityPart(sets[role]), func(name string) bool {
			return name == adminaccess.RunsEvidenceRead
		})
		if !slices.Equal(got, administratorSecuritySet) {
			t.Errorf("%s holds %v of the security names, want %v", role, got, administratorSecuritySet)
		}
	}
	if got := securityPart(sets[adminaccess.RoleSecurityAuditor]); !slices.Equal(got, auditorSecuritySet) {
		t.Errorf("security_auditor holds %v of the security names, want %v", got, auditorSecuritySet)
	}

	// Over every row of the grant table, every mode: nobody holds
	// reidentify, and only the two administrator roles hold the write names.
	for _, grant := range allRoleGrants(t, pool) {
		if grant.permission == adminaccess.SecuritySignalsReidentify {
			t.Errorf("%s holds %s", grant, adminaccess.SecuritySignalsReidentify)
		}
		if slices.Contains(administratorOnly, grant.permission) {
			administrator := grant.mode == "administration" &&
				(grant.role == adminaccess.RoleSuperAdmin || grant.role == adminaccess.RoleAdmin)
			if !administrator {
				t.Errorf("%s holds %s", grant, grant.permission)
			}
		}
		if grant.mode == "developer" && strings.HasPrefix(grant.permission, "security.") {
			t.Errorf("%s: 0327 seeds nothing to the developer mode", grant)
		}
	}
	var projectRows int
	queryRow(t, pool, `SELECT count(*) FROM public.auth_core__project_role_permission
WHERE permission = 'security.signals.reidentify'`, &projectRows)
	if projectRows != 0 {
		t.Errorf("%d project roles hold security.signals.reidentify", projectRows)
	}

	if holders := defaultModeGrantHolders(t, pool, adminaccess.SecuritySignalsProjectView); !slices.Equal(holders, []string{"admin"}) {
		t.Errorf("default-mode holders of %s = %v, want [admin]", adminaccess.SecuritySignalsProjectView, holders)
	}
}

// A project with saved overrides no longer inherits the central default
// role, so its own admin role gets the project permission; other project
// roles do not.
func TestSecurityProjectViewReachesProjectsWithSavedOverrides(t *testing.T) {
	// The file runs before the switch, on numbers. shared/0111 gives project 1 its
	// roles.
	pool := newMigratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var adminRole, viewerRole int
	queryRow(t, pool, `SELECT id FROM public.auth_core__project_role WHERE project_id = 1 AND name = 'admin'`, &adminRole)
	queryRow(t, pool, `SELECT id FROM public.auth_core__project_role WHERE project_id = 1 AND name = 'viewer'`, &viewerRole)
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__project_role_permission (project_id, role_id, permission)
VALUES (1, $1, 'models.chat.messages.create'), (1, $2, 'models.chat.messages.create')
ON CONFLICT DO NOTHING`, adminRole, viewerRole); err != nil {
		t.Fatal(err)
	}
	for range 2 { // idempotent
		execMigrationFile(t, pool, securityPermissionsMigration)
	}
	count := func(roleID int) int {
		var n int
		if err := pool.QueryRow(ctx, `
SELECT count(*) FROM public.auth_core__project_role_permission
WHERE project_id = 1 AND role_id = $1 AND permission = 'security.signals.project.view'`, roleID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if got := count(adminRole); got != 1 {
		t.Errorf("the project admin role holds %d rows of security.signals.project.view, want 1", got)
	}
	if got := count(viewerRole); got != 0 {
		t.Errorf("the project viewer role holds %d rows of security.signals.project.view, want 0", got)
	}
}

// A custom security_auditor that predates the upgrade is left alone: no grant
// changes, no seed row; the five administrator grants are still written.
func TestSecurityPermissionsLeaveACustomAuditorAlone(t *testing.T) {
	pool := newPoolBefore0263(t)
	execSQL(t, pool, `
INSERT INTO public.auth_core__role (name, mode) VALUES ('security_auditor', 'administration');
INSERT INTO public.auth_core__role_permission (role_id, permission)
SELECT id, 'llm.usage.view' FROM public.auth_core__role WHERE mode = 'administration' AND name = 'security_auditor';
CREATE SCHEMA IF NOT EXISTS elitea_auth;`)
	before := roleSet(t, pool, adminaccess.RoleSecurityAuditor)

	notices := applyFileCollectingNotices(t, pool, securityPermissionsMigration)

	if after := roleSet(t, pool, adminaccess.RoleSecurityAuditor); !slices.Equal(after, before) {
		t.Errorf("the custom security_auditor changed from %v to %v", before, after)
	}
	if _, seeded := seedRows(t, pool)[adminaccess.RoleSecurityAuditor]; seeded {
		t.Error("the custom security_auditor got a seed row")
	}
	if !slices.ContainsFunc(notices, func(n string) bool { return strings.Contains(n, "security_auditor") }) {
		t.Errorf("no notice names security_auditor; notices: %v", notices)
	}
	sets := builtInRoleSets(t, pool)
	for _, role := range []string{adminaccess.RoleSuperAdmin, adminaccess.RoleAdmin} {
		got := slices.DeleteFunc(securityPart(sets[role]), func(name string) bool {
			return name == adminaccess.RunsEvidenceRead
		})
		if !slices.Equal(got, administratorSecuritySet) {
			t.Errorf("%s holds %v, want %v", role, got, administratorSecuritySet)
		}
	}

	// 0263 after it leaves the role alone too.
	applyCorpusWithout(t, pool, securityPermissionsFile)
	if after := roleSet(t, pool, adminaccess.RoleSecurityAuditor); !slices.Equal(after, before) {
		t.Errorf("0263 after 0327 changed the custom security_auditor to %v", after)
	}
}

// In either order the seeded security_auditor exists once, with one seed row
// and no duplicate grant.
func TestSecurityAuditorExistsOnceInEitherOrder(t *testing.T) {
	for name, apply := range map[string]func(*testing.T, *pgxpool.Pool){
		"0327 first": func(t *testing.T, pool *pgxpool.Pool) {
			execMigrationFile(t, pool, securityPermissionsMigration)
			applyCorpusWithout(t, pool, securityPermissionsFile)
		},
		"0263 first": func(t *testing.T, pool *pgxpool.Pool) {
			applyCorpusWithout(t, pool, securityPermissionsFile)
			execMigrationFile(t, pool, securityPermissionsMigration)
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool := newPoolBefore0263(t)
			apply(t, pool)
			var roles, seeds, grants, distinct int
			queryRow(t, pool, `SELECT count(*) FROM public.auth_core__role
WHERE mode = 'administration' AND name = 'security_auditor'`, &roles)
			queryRow(t, pool, `SELECT count(*) FROM elitea_auth.admin_role_seeds WHERE name = 'security_auditor'`, &seeds)
			queryRow(t, pool, `SELECT count(*), count(DISTINCT grant_row.permission)
FROM public.auth_core__role_permission AS grant_row
JOIN public.auth_core__role AS role ON role.id = grant_row.role_id
WHERE role.mode = 'administration' AND role.name = 'security_auditor'`, &grants, &distinct)
			if roles != 1 || seeds != 1 {
				t.Errorf("security_auditor: %d roles and %d seed rows, want 1 and 1", roles, seeds)
			}
			if grants != distinct || grants != 6 {
				t.Errorf("security_auditor: %d grant rows (%d distinct), want 6", grants, distinct)
			}
			if got := securityPart(roleSet(t, pool, adminaccess.RoleSecurityAuditor)); !slices.Equal(got, auditorSecuritySet) {
				t.Errorf("security_auditor holds %v of the security names, want %v", got, auditorSecuritySet)
			}
		})
	}
}

// Applying the file a second time on a migrated database writes nothing.
func TestSecurityPermissionsReapplyWritesNothing(t *testing.T) {
	pool := newMigratedPool(t)
	count := func() string {
		var grants, roles, seeds, project int
		queryRow(t, pool, `SELECT count(*) FROM public.auth_core__role_permission`, &grants)
		queryRow(t, pool, `SELECT count(*) FROM public.auth_core__role`, &roles)
		queryRow(t, pool, `SELECT count(*) FROM elitea_auth.admin_role_seeds`, &seeds)
		queryRow(t, pool, `SELECT count(*) FROM public.auth_core__project_role_permission`, &project)
		return fmt.Sprintf("%d grants, %d roles, %d seeds, %d project grants", grants, roles, seeds, project)
	}
	before := count()
	execMigrationFile(t, pool, securityPermissionsMigration)
	if after := count(); after != before {
		t.Fatalf("re-applying 0327 changed %s to %s", before, after)
	}
}

/* ── the seed table definition ────────────────────────────────────────── */

// The two files create elitea_auth.admin_role_seeds with the same statement,
// character for character.
func TestSeedTableStatementIsTheSameInBothFiles(t *testing.T) {
	body, err := fs.ReadFile(migrations.Files, securityPermissionsMigration)
	if err != nil {
		t.Fatalf("read %s: %v", securityPermissionsMigration, err)
	}
	ours := seedTableDDLPattern.FindString(string(body))
	if ours == "" {
		t.Fatalf("%s has no seed-table DDL", securityPermissionsMigration)
	}
	if theirs := seedTableDDL(t) + ";"; ours != theirs {
		t.Fatalf("the seed table of 0327 differs from 0263's:\n0327:\n%s\n0263:\n%s", ours, theirs)
	}
}

// The table 0327 creates on its own has the columns, constraints and defaults
// of the one 0263 creates.
func TestSeedTableCreatedBy0327EqualsThe0263Table(t *testing.T) {
	alone := newPoolBefore0263(t)
	execMigrationFile(t, alone, securityPermissionsMigration)
	first := newPoolBefore0263(t)
	applyCorpusWithout(t, first, securityPermissionsFile)

	if a, b := seedTableShape(t, alone), seedTableShape(t, first); !slices.Equal(a, b) {
		t.Fatalf("the seed table differs:\n  0327 alone: %v\n  0263:       %v", a, b)
	}
}

func seedTableShape(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rows, err := pool.Query(ctx, `
SELECT 'column ' || column_name || ' ' || data_type || ' ' || COALESCE(character_maximum_length::text, '') ||
       ' ' || is_nullable || ' ' || COALESCE(column_default, '')
FROM information_schema.columns
WHERE table_schema = 'elitea_auth' AND table_name = 'admin_role_seeds'
UNION ALL
SELECT 'constraint ' || contype::text || ' ' || pg_get_constraintdef(oid)
FROM pg_constraint
WHERE conrelid = 'elitea_auth.admin_role_seeds'::regclass
ORDER BY 1`)
	if err != nil {
		t.Fatalf("read the seed table: %v", err)
	}
	defer rows.Close()
	var shape []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("scan: %v", err)
		}
		shape = append(shape, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate: %v", err)
	}
	if len(shape) == 0 {
		t.Fatal("the seed table does not exist")
	}
	return shape
}

// On a database without the auth_core tables the file is a no-op.
func TestSecurityPermissionsIsANoOpWithoutAuthCore(t *testing.T) {
	pool := newEmptyDatabase(t)
	execMigrationFile(t, pool, securityPermissionsMigration)
	var present bool
	queryRow(t, pool, `SELECT to_regclass('elitea_auth.admin_role_seeds') IS NOT NULL`, &present)
	if present {
		t.Fatal("0327 created the seed table on a database without auth_core")
	}
}

// Shared 0404 (ADR-0039 Amendment 2): the two credential governance mode
// permissions go to super_admin and admin in the administration mode and to
// no other role or mode.
func TestCredentialGovernanceModePermissionsAreHeldByTheTwoAdministratorRoles(t *testing.T) {
	pool := newMigratedPool(t)
	names := []string{adminaccess.CredentialGovernanceModeManage, adminaccess.CredentialGovernanceModeApprove}
	sets := builtInRoleSets(t, pool)
	for _, role := range []string{adminaccess.RoleSuperAdmin, adminaccess.RoleAdmin} {
		for _, name := range names {
			if !slices.Contains(sets[role], name) {
				t.Errorf("%s does not hold %s", role, name)
			}
		}
	}
	for _, grant := range allRoleGrants(t, pool) {
		if !slices.Contains(names, grant.permission) {
			continue
		}
		administrator := grant.mode == "administration" &&
			(grant.role == adminaccess.RoleSuperAdmin || grant.role == adminaccess.RoleAdmin)
		if !administrator {
			t.Errorf("%s holds %s", grant, grant.permission)
		}
	}
}
