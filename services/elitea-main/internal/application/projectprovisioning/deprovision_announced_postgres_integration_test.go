package projectprovisioning_test

// A project delete made under an elevation is announced in its deciding
// transaction (ADR-0059 R2.8b, issue 3087): the change hook of the request
// runs after the delete of the rows and before the commit, so the
// `critical_change` event and its notice rows commit with the delete, and a
// failed announcement leaves the project in place.

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/projectprovisioning"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const projectDeleteAction = "DELETE /api/v2/projects/project/{mode}/{projectID}"

type refusingAppender struct{}

func (refusingAppender) Append(context.Context, pgx.Tx, securityaudit.SecurityEvent) error {
	return errors.New("the security audit outbox is unavailable")
}

func seedAdministrator(t *testing.T, pool *pgxpool.Pool, roles ...string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(t.Context(), `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'Elevation test') RETURNING id`,
		"elevation-"+uuid.NewString()+"@autotest.local").Scan(&id); err != nil {
		t.Fatal(err)
	}
	for _, role := range roles {
		if _, err := pool.Exec(t.Context(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = $2 AND mode = 'administration'`, id, role); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

// activeElevation starts an approved admin-level elevation of a new person
// and answers the caller the restriction middleware builds for it.
func activeElevation(t *testing.T, pool *pgxpool.Pool, appender securityaudit.Appender) (adminaccess.ElevationRecord, adminaccess.ElevationCaller) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	seedAdministrator(t, pool, adminaccess.RoleSuperAdmin)
	person := seedAdministrator(t, pool)
	approver := seedAdministrator(t, pool, adminaccess.RoleAdmin)
	var ref int64
	if err := pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, created_at, last_seen_at, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', $3::timestamptz, $3::timestamptz, $3::timestamptz + interval '1 day', 0)
RETURNING ref`, strings.ReplaceAll(uuid.NewString()+uuid.NewString(), "-", ""), person, now).Scan(&ref); err != nil {
		t.Fatal(err)
	}
	ledger, err := securityaudit.NewPostgresAppender("elitea-main/project-delete-test")
	if err != nil {
		t.Fatal(err)
	}
	var elevation adminaccess.ElevationRecord
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		elevation, err = adminaccess.StartElevation(t.Context(), tx, ledger, adminaccess.ElevationStart{
			UserID: person, BrowserSessionRef: ref, Level: adminaccess.ElevationLevelAdmin,
			Path: adminaccess.ElevationPathApproved, ReasonCode: adminaccess.ElevationReasonIncident,
			Reason: "a project must go now", ApproverUserID: approver, At: now, Duration: time.Hour,
		})
		return err
	}); err != nil {
		t.Fatalf("start an elevation: %v", err)
	}
	return elevation, adminaccess.ElevationCaller{
		Elevated: true, UserID: person, SessionRef: ref, ElevationIDs: []string{elevation.ID.String()},
		Announcer: &adminaccess.CriticalAnnouncer{Appender: appender, Now: time.Now},
	}
}

// deleteUnderElevation deletes the project with the announcement armed as the
// restriction middleware arms it.
func deleteUnderElevation(t *testing.T, provisioner *projectprovisioning.Provisioner, caller adminaccess.ElevationCaller, projectID objectids.ProjectID) error {
	t.Helper()
	entry, ok := adminaccess.ActionFor("DELETE", "/api/v2/projects/project/{mode}/{projectID}", "")
	if !ok {
		t.Fatal("no action entry for the project delete")
	}
	ctx := securityaudit.ContextWithTransactionHooks(t.Context())
	if refusal := adminaccess.ArmCriticalChange(ctx, entry, caller); refusal != nil {
		t.Fatalf("the project delete was refused under an elevation: %v", refusal)
	}
	_, err := provisioner.Deprovision(ctx, projectID, projectprovisioning.WithCleanupBudget(30*time.Second))
	if err == nil && securityaudit.TransactionHooksPending(ctx) {
		t.Fatal("the delete committed and its announcement never ran")
	}
	return err
}

func announcements(t *testing.T, pool *pgxpool.Pool, elevation adminaccess.ElevationRecord) (events, notices int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event -> 'data' -> 'elevation' ->> 'elevation_id' = $1
  AND event -> 'data' -> 'elevation' ->> 'action' = $2`,
		elevation.ID.String(), string(securityaudit.ElevationCriticalChange)).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_auth.admin_access_notices
WHERE elevation_id = $1 AND kind = 'critical_change' AND detail ->> 'action' = $2`,
		elevation.ID, projectDeleteAction).Scan(&notices); err != nil {
		t.Fatal(err)
	}
	return events, notices
}

func projectExists(t *testing.T, pool *pgxpool.Pool, projectID objectids.ProjectID) bool {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `SELECT count(*) FROM centry.project WHERE id = $1`, projectID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n == 1
}

func TestAProjectDeleteUnderAnElevationIsAnnouncedInItsTransaction(t *testing.T) {
	pool := newProvisioningPool(t)
	provisioner := newTestProvisioner(t, pool, migrate.New(pool, platformmigrations.Files))
	created, err := provisioner.Provision(t.Context(), projectprovisioning.Request{
		Name: "Announced", OwnerID: objectids.UserIDFromTestNumber(1), Limits: projectprovisioning.DefaultLimits(),
	})
	if err != nil {
		t.Fatalf("provision: %v", err)
	}

	// With the appender failing, the delete is refused and the project stays.
	failed, failing := activeElevation(t, pool, refusingAppender{})
	if err := deleteUnderElevation(t, provisioner, failing, created.ProjectID); !errors.Is(err, projectprovisioning.ErrProjectNotRemoved) {
		t.Fatalf("a delete whose announcement fails: %v, want ErrProjectNotRemoved", err)
	}
	if !projectExists(t, pool, created.ProjectID) {
		t.Fatal("the project was deleted with no announcement")
	}
	if events, notices := announcements(t, pool, failed); events != 0 || notices != 0 {
		t.Fatalf("a rolled-back delete left %d events and %d notices", events, notices)
	}

	elevation, caller := activeElevation(t, pool, mustAppender(t))
	if err := deleteUnderElevation(t, provisioner, caller, created.ProjectID); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if projectExists(t, pool, created.ProjectID) {
		t.Fatal("the project is still there")
	}
	events, notices := announcements(t, pool, elevation)
	if events != 1 {
		t.Fatalf("%d critical_change events, want 1", events)
	}
	// The super_admins seeded and the approver (admin) are told.
	if notices == 0 {
		t.Fatal("the delete wrote no notice rows")
	}
}

func mustAppender(t *testing.T) securityaudit.Appender {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/project-delete-test")
	if err != nil {
		t.Fatal(err)
	}
	return appender
}
