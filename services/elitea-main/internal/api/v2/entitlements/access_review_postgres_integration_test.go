package entitlements

// The access review export (ADR-0059 R4.3, issue 2549) against a FRESH
// INSTALL: 001_initial.sql through migrate.Bootstrap, then the whole shared
// history, so the grant history, the token columns, the elevation ledger and
// the built-in security_auditor role are the real ones. The caller is
// resolved by the REAL legacyrbac resolver behind the route's real gate.
//
// Requires a PostgreSQL service (ELITEA_TEST_DATABASE_URL).

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	domain "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/entitlements"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The fixture's free text: none of it may leave in an export.
const (
	reviewSecretReason = "reason-text-must-not-leave"
	reviewSecretNote   = "note-text-must-not-leave"
	reviewSecretGrant  = "grant-reason-must-not-leave"
	reviewTokenUUID    = "7f3a9c1e-0000-4000-8000-00000000c0de"
)

func newAccessReviewPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	adminConfig, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		t.Fatalf("parse %s: %v", environment, err)
	}
	adminConfig.MaxConns = 2
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open PostgreSQL admin pool: %v", err)
	}
	databaseName := fmt.Sprintf("elitea_access_review_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quoted); err != nil {
		adminPool.Close()
		t.Fatalf("create the integration database: %v", err)
	}
	config := adminConfig.Copy()
	config.ConnConfig.Database = databaseName
	config.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		adminPool.Close()
		t.Fatalf("open the integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the integration database: %v", err)
		}
		adminPool.Close()
	})
	applied, err := migrate.Bootstrap(ctx, pool, bootstrapschema.Initial)
	if err != nil || !applied {
		t.Fatalf("bootstrap: applied=%v err=%v", applied, err)
	}
	if err := migrate.New(pool, platformmigrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply shared: %v", err)
	}
	return pool
}

// seedAccessReview writes:
//
//	701 auditor  holds security_auditor, nothing else
//	702 holder   holds admin; granted by 703 in January (in the period) and
//	             once in 2025 (before it); one scoped token, one `none`
//	             token and one native device anchor; one elevation in
//	             January, approved by 703, ended, reviewed by 701; one
//	             elevation in February that expired and was never ended
//	703 granter
func seedAccessReview(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO auth_core__user (id, email, name, suspended) VALUES
			('00000000-0000-0000-0000-000000000701', 'auditor@example.com', 'Auditor', false),
			('00000000-0000-0000-0000-000000000702', 'holder@example.com', '=Holder', false),
			('00000000-0000-0000-0000-000000000703', 'granter@example.com', 'Granter', false)`,
		`INSERT INTO auth_core__user_role (user_id, role_id)
			SELECT '00000000-0000-0000-0000-000000000701', id FROM auth_core__role WHERE mode = 'administration' AND name = 'security_auditor'
			UNION ALL
			SELECT '00000000-0000-0000-0000-000000000702', id FROM auth_core__role WHERE mode = 'administration' AND name = 'admin'`,
		`INSERT INTO elitea_auth.admin_role_grants
			(user_id, role_name, role_mode, action, actor_user_id, occurred_at, reason, source) VALUES
			('00000000-0000-0000-0000-000000000702', 'admin', 'administration', 'granted', '00000000-0000-0000-0000-000000000703', '2025-06-01T00:00:00Z', NULL, 'console'),
			('00000000-0000-0000-0000-000000000702', 'admin', 'administration', 'revoked', '00000000-0000-0000-0000-000000000703', '2025-07-01T00:00:00Z', NULL, 'console'),
			('00000000-0000-0000-0000-000000000702', 'admin', 'administration', 'granted', '00000000-0000-0000-0000-000000000703', '2026-01-10T00:00:00Z', '` + reviewSecretGrant + `', 'console')`,
		`INSERT INTO auth_core__token (uuid, user_id, name, admin_access, admin_scopes) VALUES
			('` + reviewTokenUUID + `', '00000000-0000-0000-0000-000000000702', 'audit-reader', 'scoped', '{access.roles.view}'),
			('00000000-0000-4000-8000-000000000002', '00000000-0000-0000-0000-000000000702', 'plain', 'none', '{}'),
			(NULL, '00000000-0000-0000-0000-000000000702', 'device', 'none', '{}')`,
		`INSERT INTO elitea_auth.admin_elevations
			(id, user_id, browser_session_ref, level, path, reason_code, reason, ticket,
			 requester_user_id, approver_user_id, requested_at, decision, decided_at,
			 started_at, expires_at, ended_at, end_reason, review_state)
			VALUES ('11111111-2222-4333-8444-555555555555', '00000000-0000-0000-0000-000000000702', 9, 'admin', 'approved', 'incident',
			 '` + reviewSecretReason + `', 'INC-42', '00000000-0000-0000-0000-000000000702', '00000000-0000-0000-0000-000000000703',
			 '2026-01-15T10:00:00Z', 'approved', '2026-01-15T10:05:00Z',
			 '2026-01-15T10:06:00Z', '2026-01-15T12:06:00Z', '2026-01-15T11:00:00Z', 'holder', 'review_pending')`,
		`UPDATE elitea_auth.admin_elevations SET review_state = 'reviewed'
			WHERE id = '11111111-2222-4333-8444-555555555555'`,
		// Started in February and expired the same day; nothing set ended_at.
		`INSERT INTO elitea_auth.admin_elevations
			(id, user_id, browser_session_ref, level, path, reason_code, reason, ticket,
			 requester_user_id, approver_user_id, requested_at, decision, decided_at,
			 started_at, expires_at)
			VALUES ('22222222-2222-4333-8444-555555555555', '00000000-0000-0000-0000-000000000702', 10, 'admin', 'approved', 'incident',
			 'expired without an end', 'INC-43', '00000000-0000-0000-0000-000000000702', '00000000-0000-0000-0000-000000000703',
			 '2026-02-10T10:00:00Z', 'approved', '2026-02-10T10:05:00Z',
			 '2026-02-10T10:06:00Z', '2026-02-10T12:06:00Z')`,
		`INSERT INTO elitea_auth.admin_elevation_items (elevation_id, kind, user_id, outcome, note, created_at)
			VALUES ('11111111-2222-4333-8444-555555555555', 'review', '00000000-0000-0000-0000-000000000701', 'justified',
			 '` + reviewSecretNote + `', '2026-01-16T09:00:00Z')`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
}

// sourceCounts are the row counts of every table the export reads.
func sourceCounts(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for _, table := range []string{
		"elitea_auth.admin_role_grants", "public.auth_core__user_role", "public.auth_core__role_permission",
		"public.auth_core__token", "elitea_auth.admin_elevations", "elitea_auth.admin_elevation_items",
	} {
		var count int
		if err := pool.QueryRow(context.Background(), "SELECT count(*) FROM "+table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		counts[table] = count
	}
	return counts
}

// reviewRouter mounts the route behind its production gate for one caller,
// with the audit slot the audit middleware would give the request.
func reviewRouter(pool *pgxpool.Pool, userID objectids.UserID) chi.Router {
	id := fmt.Sprint(userID)
	principal := auth.User{ID: id, UserID: id, Email: "auditor@example.com", CredentialKind: auth.CredentialKindSession}
	router := chi.NewRouter()
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, _ := audit.ContextWithAnnotationSlot(auth.ContextWithUser(r.Context(), principal))
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	})
	gate := apimw.RequireCentralPermissions(legacyrbac.NewPostgresResolver(pool),
		auth.PermissionModeAdministration, accessReviewGate...)
	router.With(gate).Get(AccessReviewPath, NewAccessReviewHandler(repos.NewEntitlements(pool)).Export)
	return router
}

// accessReviewGate is the route's gate in internal/api/router.go: the
// Access reads' names and the entitlement export's.
var accessReviewGate = []string{
	adminaccess.AccessRolesView, adminaccess.AdminAuthUsers, adminaccess.ModesUsers, domain.ExportPermission,
}

func getReview(router chi.Router, target string) *httptest.ResponseRecorder {
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	return recorder
}

func TestASecurityAuditorExportsTheAccessReviewAndNothingChanges(t *testing.T) {
	pool := newAccessReviewPool(t)
	seedAccessReview(t, pool)
	router := reviewRouter(pool, objectids.UserIDFromTestNumber(701))
	before := sourceCounts(t, pool)
	var auditsBefore int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.audit_events`).Scan(&auditsBefore); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}

	recorder := getReview(router, AccessReviewPath+"?from=2026-01-01&to=2026-02-01")
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", recorder.Code, recorder.Body.String())
	}
	var body struct {
		Counts      map[string]int      `json:"counts"`
		RoleHolders []domain.RoleHolder `json:"role_holders"`
		RoleHistory []domain.RoleChange `json:"role_history"`
		Tokens      []domain.AdminToken `json:"tokens"`
		Elevations  []domain.Elevation  `json:"elevations"`
		Period      map[string]*string  `json:"period"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", recorder.Body.String(), err)
	}
	holder := findHolder(body.RoleHolders, objectids.UserIDFromTestNumber(702), "admin")
	if holder == nil || holder.Since == nil || !holder.Since.Equal(time.Date(2026, 1, 10, 0, 0, 0, 0, time.UTC)) ||
		holder.GrantedByID == nil || *holder.GrantedByID != objectids.UserIDFromTestNumber(703) {
		t.Fatalf("holder 702 = %+v, want admin since 2026-01-10 granted by 703 (holders %+v)", holder, body.RoleHolders)
	}
	if findHolder(body.RoleHolders, objectids.UserIDFromTestNumber(701), "security_auditor") == nil {
		t.Fatalf("the auditor's own role is not listed: %+v", body.RoleHolders)
	}
	if len(body.RoleHistory) != 1 || body.RoleHistory[0].Action != "granted" || body.RoleHistory[0].UserID != objectids.UserIDFromTestNumber(702) {
		t.Fatalf("history of January = %+v, want the one grant", body.RoleHistory)
	}
	if len(body.Tokens) != 1 || body.Tokens[0].Name == nil || *body.Tokens[0].Name != "audit-reader" ||
		body.Tokens[0].AdminAccess != "scoped" || len(body.Tokens[0].AdminScopes) != 1 {
		t.Fatalf("tokens = %+v, want only the scoped one", body.Tokens)
	}
	if len(body.Elevations) != 1 || body.Elevations[0].ReasonCode != "incident" ||
		body.Elevations[0].ReviewOutcome == nil || *body.Elevations[0].ReviewOutcome != "justified" ||
		body.Elevations[0].ReviewedByUserID == nil || *body.Elevations[0].ReviewedByUserID != objectids.UserIDFromTestNumber(701) {
		t.Fatalf("elevations = %+v", body.Elevations)
	}
	if body.Counts[domain.SetRoleHistory] != 1 || body.Counts[domain.SetTokens] != 1 || body.Counts[domain.SetElevations] != 1 {
		t.Fatalf("counts = %v", body.Counts)
	}
	for _, secret := range []string{reviewSecretReason, reviewSecretNote, reviewSecretGrant, reviewTokenUUID} {
		if strings.Contains(recorder.Body.String(), secret) {
			t.Fatalf("the export carries %q", secret)
		}
	}

	// A period before the elevation and the grant has neither.
	csvRecorder := getReview(router, AccessReviewPath+"?format=csv&sets=elevations&to=2026-01-01")
	if csvRecorder.Code != http.StatusOK || csvRecorder.Header().Get(AccessReviewRowsHeader) != "0" {
		t.Fatalf("csv status = %d rows = %q body %s", csvRecorder.Code,
			csvRecorder.Header().Get(AccessReviewRowsHeader), csvRecorder.Body.String())
	}
	// An elevation that expired without an end belongs to its own period only.
	for target, want := range map[string]string{
		"?format=csv&sets=elevations&from=2026-02-01&to=2026-02-28": "1",
		"?format=csv&sets=elevations&from=2026-03-01&to=2026-03-31": "0",
	} {
		got := getReview(router, AccessReviewPath+target)
		if got.Code != http.StatusOK || got.Header().Get(AccessReviewRowsHeader) != want {
			t.Fatalf("%s: status = %d rows = %q, want %s (body %s)", target, got.Code,
				got.Header().Get(AccessReviewRowsHeader), want, got.Body.String())
		}
	}
	tokensCSV := getReview(router, AccessReviewPath+"?format=csv&sets=tokens")
	records, err := csv.NewReader(strings.NewReader(tokensCSV.Body.String())).ReadAll()
	if err != nil || len(records) != 2 {
		t.Fatalf("tokens csv = %q (%v)", tokensCSV.Body.String(), err)
	}

	// Nothing the export reads moved; only its five audit rows were added.
	if after := sourceCounts(t, pool); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("source counts moved: %v, was %v", after, before)
	}
	rows, err := pool.Query(context.Background(), `
SELECT user_guid, entity_type, action, acting_roles, credential_kind FROM centry.audit_events
ORDER BY id DESC LIMIT 5`)
	if err != nil {
		t.Fatalf("read audit rows: %v", err)
	}
	defer rows.Close()
	var audits int
	for rows.Next() {
		var userID objectids.UserID
		var entity, action string
		var roles []string
		var kind *string
		if err := rows.Scan(&userID, &entity, &action, &roles, &kind); err != nil {
			t.Fatalf("scan audit row: %v", err)
		}
		if userID != objectids.UserIDFromTestNumber(701) || entity != "access_review" || !strings.HasPrefix(action, "export access review ") ||
			fmt.Sprint(roles) != "[security_auditor]" || kind == nil || *kind != "session" {
			t.Fatalf("audit row = %s %s %q %v %v", userID, entity, action, roles, kind)
		}
		audits++
	}
	if audits != 5 {
		t.Fatalf("audit rows = %d, want 5", audits)
	}
	var auditsAfter int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM centry.audit_events`).Scan(&auditsAfter); err != nil {
		t.Fatalf("count audit rows: %v", err)
	}
	if auditsAfter != auditsBefore+5 {
		t.Fatalf("audit rows %d -> %d, want 5 more", auditsBefore, auditsAfter)
	}
}

func TestACallerWithoutTheAccessReadsIsRefusedTheAccessReview(t *testing.T) {
	pool := newAccessReviewPool(t)
	seedAccessReview(t, pool)
	// 703 holds no administration role.
	if recorder := getReview(reviewRouter(pool, objectids.UserIDFromTestNumber(703)), AccessReviewPath); recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403 (body %s)", recorder.Code, recorder.Body.String())
	}
}

func findHolder(holders []domain.RoleHolder, userID objectids.UserID, role string) *domain.RoleHolder {
	for i := range holders {
		if holders[i].UserID == userID && holders[i].RoleName == role {
			return &holders[i]
		}
	}
	return nil
}
