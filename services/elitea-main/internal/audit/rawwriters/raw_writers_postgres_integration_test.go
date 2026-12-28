// Package rawwriters_test runs each writer that inserts into
// centry.audit_events with SQL of its own (the reviewed list of
// internal/audit's writer guard) against a real PostgreSQL built from the
// ledgered migration corpus, and checks that every row it writes gets a trace
// identity from the trigger of shared 0301 and that the hash chain still
// verifies (ADR-0058 E10.1, issue 2473).
//
// A package of its own, test files only: internal/infra/db/repos and
// internal/auth/browsersession import internal/audit, so internal/audit's own
// tests cannot import them. Runs when ELITEA_TEST_DATABASE_URL is set; skips
// otherwise.
package rawwriters_test

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/runevidence"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
)

const (
	databaseURLEnv  = "ELITEA_TEST_DATABASE_URL"
	bootstrapSchema = "../../infra/db/migrations/001_initial.sql"
)

var (
	traceIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
	spanIDPattern  = regexp.MustCompile(`^[0-9a-f]{16}$`)
)

func newPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv(databaseURLEnv))
	if databaseURL == "" {
		t.Skipf("set %s to run the raw audit writer integration tests", databaseURLEnv)
	}
	ctx, cancel := dbtest.BuildContext(context.Background())
	defer cancel()
	adminPool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		t.Fatalf("open admin pool: %v", err)
	}
	defer adminPool.Close()
	template, err := dbtest.EnsureTemplate(ctx, adminPool, dbtest.ConvertedSpec())
	if err != nil {
		t.Fatalf("build the template: %v", err)
	}
	databaseName := fmt.Sprintf("elitea_rawwriters_%d_%d", os.Getpid(), time.Now().UnixNano())
	if err := dbtest.CreateFromTemplate(ctx, adminPool, template, databaseName); err != nil {
		t.Fatalf("create isolated database: %v", err)
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", databaseURLEnv, err)
	}
	config.ConnConfig.Database = databaseName
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open isolated pool: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer dropCancel()
		dropPool, dropErr := pgxpool.New(dropCtx, databaseURL)
		if dropErr != nil {
			return
		}
		defer dropPool.Close()
		_, _ = dropPool.Exec(dropCtx, "DROP DATABASE IF EXISTS "+pgx.Identifier{databaseName}.Sanitize()+" WITH (FORCE)")
	})
	return pool
}

func TestEveryRawWriterRowGetsATraceIdentityAndTheChainVerifies(t *testing.T) {
	pool := newPool(t)
	ctx := context.Background()

	// 1. The cloud executor storage attestation (admin_task).
	if recorded, err := repos.RecordCloudExecutorEncryptionAttestation(ctx, pool, []string{"bucket-a"}); err != nil || !recorded {
		t.Fatalf("attestation: recorded %v, %v", recorded, err)
	}
	// 2. The entitlement export, 3. the access review export (api).
	entitlements := repos.NewEntitlements(pool)
	if err := entitlements.RecordExport(ctx, repos.EntitlementExportAudit{
		UserID: objectids.UserIDFromTestNumber(1), Actor: "admin@example.com", Format: "csv", Rows: 3, Route: "/api/v2/console/entitlements/export",
	}); err != nil {
		t.Fatalf("entitlement export: %v", err)
	}
	// A SCIM client's export: no user id, its label lands in actor_label.
	if err := entitlements.RecordExport(ctx, repos.EntitlementExportAudit{
		Actor: "scim:Entra ID", Format: "scim", Rows: 1, Route: "/api/v2/scim/v2/entitlements/Users",
	}); err != nil {
		t.Fatalf("SCIM entitlement export: %v", err)
	}
	if err := entitlements.RecordAccessReview(ctx, repos.AccessReviewAudit{
		UserID: objectids.UserIDFromTestNumber(1), Actor: "admin@example.com", Format: "json", Sets: []string{"holders"},
		Counts: map[string]int{"holders": 2}, Route: "/api/v2/console/access_review/export",
	}); err != nil {
		t.Fatalf("access review export: %v", err)
	}
	// 4. The evidence content read (api).
	runSteps, err := repos.ComposeRunSteps(pool)
	if err != nil {
		t.Fatal(err)
	}
	if err := runSteps.RecordContentRead(ctx, objectids.UserIDFromTestNumber(1), objectids.ProjectIDFromTestNumber(1), "run-1", "step-1", runevidence.SideInputs,
		"/api/v2/run_evidence/{projectID}/content"); err != nil {
		t.Fatalf("evidence content read: %v", err)
	}
	// 5. The browser session relay (session): a started and ended session
	// owes two events, written by one INSERT ... SELECT.
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_auth.browser_sessions
    (id, user_id, email, provider, created_at, last_seen_at, expires_at, idle_timeout_seconds, ended_at, end_reason)
VALUES ($1, '00000000-0000-0000-0000-000000000001', 'person@example.com', 'oidc', now() - interval '1 hour', now() - interval '1 hour', now() + interval '1 day', 3600,
        now() - interval '1 minute', 'logout')`, "rawwriters-session-0123456789abcdef0123456789abcd"); err != nil {
		t.Fatalf("seed a browser session: %v", err)
	}
	lifecycle, err := browsersession.NewLifecycle(pool, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lifecycle.Pass(ctx); err != nil {
		t.Fatalf("lifecycle pass: %v", err)
	}

	rows, err := pool.Query(ctx, `SELECT event_type, action, trace_id, span_id FROM centry.audit_events
 WHERE entity_type IS DISTINCT FROM 'audit_chain' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	types := map[string]int{}
	traces := map[string]bool{}
	for rows.Next() {
		var eventType, action string
		var traceID, spanID *string
		if err := rows.Scan(&eventType, &action, &traceID, &spanID); err != nil {
			t.Fatal(err)
		}
		if traceID == nil || !traceIDPattern.MatchString(*traceID) || spanID == nil || !spanIDPattern.MatchString(*spanID) {
			t.Errorf("%s %q stored without a trace identity: %v/%v", eventType, action, traceID, spanID)
			continue
		}
		if traces[*traceID] {
			t.Errorf("%s %q shares trace %s with another row", eventType, action, *traceID)
		}
		traces[*traceID] = true
		types[eventType]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if types[audit.EventTypeAdminTask] != 1 || types[audit.EventTypeAPI] != 4 || types[audit.EventTypeSession] != 2 {
		t.Fatalf("rows by type = %v, want admin_task 1, api 4, session 2", types)
	}

	// ADR-0058 E11.1b (issue 2709): no raw writer stores an email; the SCIM
	// client's label is in actor_label, and a person's row has none.
	var emails int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events WHERE user_email IS NOT NULL`).Scan(&emails); err != nil {
		t.Fatal(err)
	}
	if emails != 0 {
		t.Fatalf("%d rows store user_email, want 0", emails)
	}
	var labels []string
	if err := pool.QueryRow(ctx, `
SELECT coalesce(array_agg(actor_label ORDER BY id), '{}') FROM centry.audit_events WHERE actor_label IS NOT NULL`).Scan(&labels); err != nil {
		t.Fatal(err)
	}
	if len(labels) != 1 || labels[0] != "scim:Entra ID" {
		t.Fatalf("actor labels = %q, want only the SCIM client's", labels)
	}

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// The database is converted: the old chain holds the closing event of the
	// switch, and the chain it was closed to holds the opening event and the
	// seven rows of the writers above.
	series, err := audit.VerifyChainSeries(ctx, tx, 0, nil)
	if err != nil {
		t.Fatalf("VerifyChainSeries: %v", err)
	}
	if series.Break != nil || !series.Linked || len(series.Reports) != 2 {
		t.Fatalf("chain series %+v, break %+v; want the two chains linked", series, series.Break)
	}
	if old, next := series.Reports[0], series.Reports[1]; old.Checked != 1 || next.Checked != 8 || next.Unchained != 0 || old.Unchained != 0 {
		t.Fatalf("old chain %+v, new chain %+v; want the closing event, then the opening event and 7 rows", old, next)
	}
}
