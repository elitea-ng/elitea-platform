package projectaccess_test

// An elevation gives permissions, not a role name (ADR-0059 decision 5,
// "Permissions, not a name"; story R2.1b, issue 2595). A person under an
// ACTIVE super_admin-level elevation, who is not a member of a project,
// resolves admin.auth.users.super_admin through the real resolver (the
// premise: the union is in place), and still does not pass the project access
// check: Membership tests the STANDING role row named super_admin, which an
// elevation never writes. The standing super_admin passes (the control).
//
// It runs on the real schema: 001_initial.sql and the shared corpus.

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/projectaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

var elevationProject = objectids.ProjectIDFromTestNumber(4343)

func TestASuperAdminLevelElevationDoesNotPassTheProjectAccessCheck(t *testing.T) {
	pool := newMembershipDatabase(t)
	ctx := t.Context()
	if _, err := pool.Exec(ctx,
		`INSERT INTO centry.project (id, name, owner_id) VALUES ($1, 'r21b project', '00000000-0000-0000-0000-000000000001')`, elevationProject); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	holder := seedMembershipPerson(t, pool, adminaccess.RoleAdmin)
	super := seedMembershipPerson(t, pool, adminaccess.RoleSuperAdmin)
	var session int64
	if err := pool.QueryRow(ctx, `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', now() + interval '1 day', 0) RETURNING ref`,
		strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", ""), holder).Scan(&session); err != nil {
		t.Fatalf("open a browser session of the holder: %v", err)
	}
	appender, err := securityaudit.NewPostgresAppender("elitea-main/r21b-projectaccess-test")
	if err != nil {
		t.Fatalf("appender: %v", err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := adminaccess.StartElevation(ctx, tx, appender, adminaccess.ElevationStart{
			UserID:            holder,
			BrowserSessionRef: session,
			Level:             adminaccess.ElevationLevelSuperAdmin,
			Path:              adminaccess.ElevationPathApproved,
			ReasonCode:        adminaccess.ElevationReasonIncident,
			Reason:            "R2.1b: an elevation does not open project content",
			ApproverUserID:    super,
			At:                time.Now().Add(-time.Minute),
			Duration:          time.Hour,
		})
		return err
	}); err != nil {
		t.Fatalf("start the elevation: %v", err)
	}

	id := holder.String()
	resolution, err := legacyrbac.NewPostgresResolver(pool).ResolvePermissions(ctx,
		auth.User{ID: id, UserID: id, CredentialKind: auth.CredentialKindSession, BrowserSessionRef: session},
		auth.PermissionModeAdministration, "")
	if err != nil || !slices.Contains(resolution.ElevatedPermissions, adminaccess.SuperAdminPermission) {
		t.Fatalf("premise: the elevated session resolves %+v (%v), want %s from the elevation",
			resolution, err, adminaccess.SuperAdminPermission)
	}

	if member(t, pool, holder) {
		t.Fatal("a super_admin-level elevation passed the project access check of a project its holder is not a member of")
	}
	if !member(t, pool, super) {
		t.Fatal("the control: the standing super_admin does not pass the project access check")
	}
}

func member(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID) bool {
	t.Helper()
	var passes bool
	if err := pool.QueryRow(t.Context(), `SELECT `+projectaccess.Membership(1, 2),
		elevationProject, userID).Scan(&passes); err != nil {
		t.Fatalf("evaluate the project access check: %v", err)
	}
	return passes
}

func seedMembershipPerson(t *testing.T, pool *pgxpool.Pool, role string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(t.Context(), `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'R2.1b') RETURNING id`,
		"r21b-"+uuid.NewString()+"@autotest.local").Scan(&id); err != nil {
		t.Fatalf("seed a person: %v", err)
	}
	tag, err := pool.Exec(t.Context(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, id, role)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("give %s: %v", role, err)
	}
	return id
}

// newMembershipDatabase is an isolated database of the converted (GUID) catalog:
// the project access check reads project ids as GUIDs.
func newMembershipDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return dbtest.New(t).Pool
}
