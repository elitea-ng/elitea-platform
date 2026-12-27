package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	identity "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsvc"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/dbtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func TestPostgresTokenRepositoryLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// A private converted (GUID) database: the catalog of a fresh install, with
	// the token, project binding and lifecycle migrations applied.
	pool := dbtest.New(t).Pool
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (id, email, suspended)
VALUES ('00000000-0000-0000-0000-000000000007', 'owner@example.test', false), ('00000000-0000-0000-0000-000000000042', 'collision@example.test', false);`); err != nil {
		t.Fatal(err)
	}

	repository := newPostgresTokenRepository(pool)
	expires := time.Now().UTC().Add(24 * time.Hour).Truncate(time.Microsecond)
	created, err := repository.Create(ctx, tokenCreateInput{
		OwnerID: objectids.UserIDFromTestNumber(7),
		Name:    stringAddress("ci-token"),
		Expires: &expires,
	})
	if err != nil {
		t.Fatal(err)
	}
	if created.UserID != objectids.UserIDFromTestNumber(7) || !created.ID.Valid() || created.UUID == nil || !validTokenUUID(created.ID.String()) || created.Name == nil || *created.Name != "ci-token" {
		t.Fatalf("created = %+v", created)
	}
	if created.ProjectID != nil {
		t.Fatalf("created project = %s, want unbound", *created.ProjectID)
	}
	// The issue stamp is written inside the create transaction, so a committed
	// token always has one — it is what tells a key that has lived a month from
	// one whose whole life is twelve hours when the expiry notice is decided.
	var issuedAt *time.Time
	if err := pool.QueryRow(ctx,
		`SELECT issued_at FROM elitea_identity.token_lifecycle WHERE token_id = $1`,
		created.ID,
	).Scan(&issuedAt); err != nil {
		t.Fatalf("read issue stamp for token %s: %v", created.ID, err)
	}
	if issuedAt == nil {
		t.Fatalf("token %s committed with no issue stamp", created.ID)
	}
	const signingKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	encoded, err := authsvc.SignBaselinePAT([]byte(signingKey), created.UUID, created.Expires)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := legacyAcceptingValidator(pool, signingKey).ValidateToken(ctx, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if principal.TokenID != created.ID.String() || principal.UserID != objectids.UserIDFromTestNumber(7).String() || principal.ID != objectids.UserIDFromTestNumber(7).String() {
		t.Fatalf("validated principal = %+v", principal)
	}
	currentUser, err := authsvc.NewCurrentUserResolver(pool).Resolve(ctx, principal)
	if err != nil {
		t.Fatal(err)
	}
	if currentUser.ID != objectids.UserIDFromTestNumber(7) || currentUser.Email == nil || *currentUser.Email != "owner@example.test" {
		t.Fatalf("current user = %+v", currentUser)
	}
	if currentUser.Name != nil || currentUser.LastLogin != nil || currentUser.Suspended {
		t.Fatalf("current user nullable/state fields = %+v", currentUser)
	}
	principalValidator := authsvc.NewPrincipalValidator(pool)
	forwarded, err := principalValidator.ValidatePrincipal(ctx, identity.User{
		ID:       created.ID.String(),
		TokenID:  created.ID.String(),
		UserID:   "00000000-0000-0000-0000-000000000007",
		Email:    "-",
		AuthType: "token",
	})
	if err != nil {
		t.Fatal(err)
	}
	if forwarded.ID != "00000000-0000-0000-0000-000000000007" || forwarded.UserID != objectids.UserIDFromTestNumber(7).String() || forwarded.TokenID != created.ID.String() || forwarded.Email != "owner@example.test" {
		t.Fatalf("forwarded principal = %+v", forwarded)
	}
	session, err := principalValidator.ValidatePrincipal(ctx, identity.User{
		ID:       "00000000-0000-0000-0000-000000000042",
		UserID:   "00000000-0000-0000-0000-000000000007",
		Email:    "untrusted@example.test",
		AuthType: "session",
	})
	if err != nil {
		t.Fatal(err)
	}
	if session.ID != "00000000-0000-0000-0000-000000000007" || session.UserID != objectids.UserIDFromTestNumber(7).String() || session.Email != "owner@example.test" {
		t.Fatalf("session principal = %+v", session)
	}

	listed, err := repository.List(ctx, objectids.UserIDFromTestNumber(7))
	if err != nil {
		t.Fatal(err)
	}
	if len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("listed = %+v", listed)
	}
	// A PAT whose name is NULL is listed, with the NULL kept rather than
	// coerced to "".
	var nullableMetadataID objectids.TokenID
	if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__token (uuid, user_id, name)
VALUES (gen_random_uuid()::text, '00000000-0000-0000-0000-000000000007', NULL)
RETURNING id`).Scan(&nullableMetadataID); err != nil {
		t.Fatal(err)
	}
	// A row with uuid NULL is not a personal access token: no PAT JWT can
	// name it, and native device sessions (ADR-0025, shared 0141) anchor on
	// exactly such rows. ListOwnedPATs filters it, so a signed-in phone never
	// appears in Settings > Tokens; the device registry lists it instead.
	var deviceAnchorID objectids.TokenID
	if err := pool.QueryRow(ctx, `
INSERT INTO public.auth_core__token (uuid, user_id, name)
VALUES (NULL, '00000000-0000-0000-0000-000000000007', 'native:test-client')
RETURNING id`).Scan(&deviceAnchorID); err != nil {
		t.Fatal(err)
	}
	listed, err = repository.List(ctx, objectids.UserIDFromTestNumber(7))
	if err != nil {
		t.Fatal(err)
	}
	var nullableMetadataFound bool
	for _, record := range listed {
		if record.ID == deviceAnchorID {
			t.Fatalf("uuid-NULL device anchor %s was listed as a PAT: %+v", deviceAnchorID, listed)
		}
		if record.ID == nullableMetadataID {
			nullableMetadataFound = true
			if record.UUID == nil || record.Name != nil {
				t.Fatalf("nullable PAT metadata was coerced: %+v", record)
			}
		}
	}
	if !nullableMetadataFound {
		t.Fatalf("nullable PAT %s is missing from list: %+v", nullableMetadataID, listed)
	}
	got, err := repository.GetOwned(ctx, objectids.UserIDFromTestNumber(7), created.ID)
	if err != nil || got.ID != created.ID {
		t.Fatalf("get = %+v, err=%v", got, err)
	}
	if _, err := repository.GetOwned(ctx, objectids.UserIDFromTestNumber(42), created.ID); !errors.Is(err, errTokenNotFound) {
		t.Fatalf("cross-owner get error = %v, want errTokenNotFound", err)
	}
	if err := repository.DeleteOwned(ctx, objectids.UserIDFromTestNumber(42), created.ID); !errors.Is(err, errTokenForbidden) {
		t.Fatalf("cross-owner delete error = %v, want errTokenForbidden", err)
	}
	if err := repository.DeleteOwned(ctx, objectids.UserIDFromTestNumber(7), created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyAcceptingValidator(pool, signingKey).ValidateToken(ctx, encoded); err == nil {
		t.Fatal("deleted PAT remained valid")
	}
	if _, err := repository.GetOwned(ctx, objectids.UserIDFromTestNumber(7), created.ID); !errors.Is(err, errTokenNotFound) {
		t.Fatalf("deleted token get error = %v, want errTokenNotFound", err)
	}

	if _, err := pool.Exec(ctx, `UPDATE public.auth_core__user SET suspended = true WHERE id = '00000000-0000-0000-0000-000000000007'`); err != nil {
		t.Fatal(err)
	}
	if _, err := repository.Create(ctx, tokenCreateInput{OwnerID: objectids.UserIDFromTestNumber(7), Name: stringAddress("blocked-token")}); !errors.Is(err, errTokenForbidden) {
		t.Fatalf("suspended-owner create error = %v, want errTokenForbidden", err)
	}
}

const tokenProjectBindingMigration = "shared/0071_token_project_binding.sql"

// TestPostgresTokenProjectBindingLifecycle is the §4 half of ADR-0018 measured
// against a real database: the membership predicate, the refusal, the fact that
// a refusal writes no token row, and the cascade that removes a binding with
// its token.
func TestPostgresTokenProjectBindingLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pool := dbtest.New(t).Pool

	// Project 5 has the owner as a member. Project 6 does not. Project 8 has an
	// assignment but is suspended, so the predicate must refuse it as well.
	member := objectids.ProjectIDFromTestNumber(5)
	other := objectids.ProjectIDFromTestNumber(6)
	suspendedProject := objectids.ProjectIDFromTestNumber(8)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO public.auth_core__user (id, email, suspended) VALUES ('00000000-0000-0000-0000-000000000007', 'owner@example.test', false)`, nil},
		{`INSERT INTO centry.project (id, name, owner_id, keycloak_groups, create_success, suspended) VALUES
    ($1, 'member-project', '00000000-0000-0000-0000-000000000007', '{}'::json, true, false),
    ($2, 'other-project', '00000000-0000-0000-0000-000000000007', '{}'::json, true, false),
    ($3, 'suspended-project', '00000000-0000-0000-0000-000000000007', '{}'::json, true, true)`, []any{member, other, suspendedProject}},
		{`INSERT INTO public.auth_core__project_role (project_id, name) VALUES ($1, 'admin'), ($2, 'admin')`,
			[]any{member, suspendedProject}},
		{`INSERT INTO public.auth_core__project_user_role (project_id, user_id, role_id)
SELECT role.project_id, '00000000-0000-0000-0000-000000000007', role.id FROM public.auth_core__project_role AS role
WHERE role.project_id IN ($1, $2) AND role.name = 'admin'`, []any{member, suspendedProject}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}

	repository := newPostgresTokenRepository(pool)
	bound, err := repository.Create(ctx, tokenCreateInput{
		OwnerID:   objectids.UserIDFromTestNumber(7),
		Name:      stringAddress("bound-token"),
		ProjectID: new(objectids.ProjectIDFromTestNumber(5)),
	})
	if err != nil {
		t.Fatal(err)
	}
	if bound.ProjectID == nil || *bound.ProjectID != objectids.ProjectIDFromTestNumber(5) {
		t.Fatalf("created binding = %v, want 5", bound.ProjectID)
	}

	// The binding must be readable through the list and get paths, which is the
	// only way a user can see what a key bills.
	got, err := repository.GetOwned(ctx, objectids.UserIDFromTestNumber(7), bound.ID)
	if err != nil || got.ProjectID == nil || *got.ProjectID != objectids.ProjectIDFromTestNumber(5) {
		t.Fatalf("get binding = %v, err = %v", got.ProjectID, err)
	}
	listed, err := repository.List(ctx, objectids.UserIDFromTestNumber(7))
	if err != nil || len(listed) != 1 || listed[0].ProjectID == nil || *listed[0].ProjectID != objectids.ProjectIDFromTestNumber(5) {
		t.Fatalf("listed = %+v, err = %v", listed, err)
	}

	// The signed bearer string is unchanged by the binding, and the validator
	// reports the binding from storage on the row it already reads.
	const signingKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	encoded, err := authsvc.SignBaselinePAT([]byte(signingKey), bound.UUID, bound.Expires)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := legacyAcceptingValidator(pool, signingKey).ValidateToken(ctx, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if principal.TokenProjectID == nil || *principal.TokenProjectID != objectids.ProjectIDFromTestNumber(5) {
		t.Fatalf("validated principal binding = %v, want 5", principal.TokenProjectID)
	}
	if principal.TokenProjectActive == nil || !*principal.TokenProjectActive {
		t.Fatalf("bound project active = %v, want true for an active project", principal.TokenProjectActive)
	}
	if principal.BoundProjectRefused() {
		t.Fatal("an active bound project was refused")
	}

	// DEFECT: suspending a project revokes no binding. ProjectSuspend runs one
	// UPDATE on centry.project. A token bound to that project therefore kept
	// resolving to it at the /llm edge. It also kept spending its budget and
	// its provider credentials. An UNBOUND caller naming the same project was
	// already refused by IsCurrentUserProjectMember, which requires
	// `suspended IS FALSE`. The validator now reports the state on the row it
	// already reads, and the edge refuses the request.
	if _, err := pool.Exec(ctx, `UPDATE centry.project SET suspended = true WHERE id = $1`, member); err != nil {
		t.Fatal(err)
	}
	suspended, err := legacyAcceptingValidator(pool, signingKey).ValidateToken(ctx, encoded)
	if err != nil {
		t.Fatalf("a bound token must still authenticate after its project is suspended: %v", err)
	}
	if suspended.TokenProjectID == nil || *suspended.TokenProjectID != objectids.ProjectIDFromTestNumber(5) {
		t.Fatalf("binding after suspension = %v, want 5", suspended.TokenProjectID)
	}
	if suspended.TokenProjectActive == nil || *suspended.TokenProjectActive {
		t.Fatalf("bound project active = %v, want false after suspension", suspended.TokenProjectActive)
	}
	if !suspended.BoundProjectRefused() {
		t.Fatal("a token bound to a suspended project was not refused")
	}

	// Suspension is reversible, so the refusal must lift with it. A fix that
	// deleted the binding could never restore this.
	if _, err := pool.Exec(ctx, `UPDATE centry.project SET suspended = false WHERE id = $1`, member); err != nil {
		t.Fatal(err)
	}
	restored, err := legacyAcceptingValidator(pool, signingKey).ValidateToken(ctx, encoded)
	if err != nil {
		t.Fatal(err)
	}
	if restored.BoundProjectRefused() {
		t.Fatal("the binding stayed refused after the project was unsuspended")
	}

	// REGRESSION GUARD for the query change. Most tokens carry no binding. The
	// second join must stay a LEFT JOIN: an inner join on centry.project drops
	// every unbound row, which breaks authentication for the majority of
	// callers with "token not found".
	unbound, err := repository.Create(ctx, tokenCreateInput{
		OwnerID: objectids.UserIDFromTestNumber(7),
		Name:    stringAddress("unbound-token"),
	})
	if err != nil {
		t.Fatal(err)
	}
	unboundEncoded, err := authsvc.SignBaselinePAT([]byte(signingKey), unbound.UUID, unbound.Expires)
	if err != nil {
		t.Fatal(err)
	}
	unboundPrincipal, err := legacyAcceptingValidator(pool, signingKey).ValidateToken(ctx, unboundEncoded)
	if err != nil {
		t.Fatalf("an unbound token must still authenticate: %v", err)
	}
	if unboundPrincipal.TokenProjectID != nil {
		t.Fatalf("unbound principal binding = %v, want nil", unboundPrincipal.TokenProjectID)
	}
	if unboundPrincipal.TokenProjectActive != nil {
		t.Fatalf("unbound principal project state = %v, want nil (nothing to report on)", unboundPrincipal.TokenProjectActive)
	}
	if unboundPrincipal.BoundProjectRefused() {
		t.Fatal("an unbound token was refused")
	}
	if err := repository.DeleteOwned(ctx, objectids.UserIDFromTestNumber(7), unbound.ID); err != nil {
		t.Fatal(err)
	}

	for name, projectID := range map[string]objectids.ProjectID{
		"non-member project": objectids.ProjectIDFromTestNumber(6),
		"suspended project":  objectids.ProjectIDFromTestNumber(8),
		"unknown project":    objectids.ProjectIDFromTestNumber(999),
	} {
		t.Run(name, func(t *testing.T) {
			before := countTokens(ctx, t, pool)
			if _, err := repository.Create(ctx, tokenCreateInput{
				OwnerID:   objectids.UserIDFromTestNumber(7),
				Name:      stringAddress("refused-token"),
				ProjectID: new(projectID),
			}); !errors.Is(err, errTokenProjectForbidden) {
				t.Fatalf("create error = %v, want errTokenProjectForbidden", err)
			}
			if after := countTokens(ctx, t, pool); after != before {
				t.Fatalf("token rows = %d, want %d; a refused project must create no token", after, before)
			}
		})
	}

	// Deleting a token removes its binding. Two independent mechanisms do this:
	// DeleteOwned deletes the binding in the same transaction, and the foreign
	// key cascades. This first case runs with both in place.
	if err := repository.DeleteOwned(ctx, objectids.UserIDFromTestNumber(7), bound.ID); err != nil {
		t.Fatal(err)
	}
	if got := countBindings(ctx, t, pool, bound.ID); got != 0 {
		t.Fatalf("bindings after token delete = %d, want 0", got)
	}

	// The case that discriminates. The assertion above passes on the cascade
	// alone, so it cannot see whether the application deletes anything. Migration
	// 0071 guards its foreign key with to_regclass, and a guard that skips is
	// never revisited, so a database that ran the migration before auth_core
	// existed has the table and no constraint for its whole life
	// (spec-llm-project-scope §3.1). Drop the constraint and the application
	// delete is the only mechanism left.
	if _, err := pool.Exec(ctx,
		`ALTER TABLE elitea_identity.token_project_binding
             DROP CONSTRAINT token_project_binding_token_id_fkey`,
	); err != nil {
		t.Fatalf("drop the binding foreign key: %v", err)
	}
	uncascaded, err := repository.Create(ctx, tokenCreateInput{
		OwnerID:   objectids.UserIDFromTestNumber(7),
		Name:      stringAddress("uncascaded-token"),
		ProjectID: new(objectids.ProjectIDFromTestNumber(5)),
	})
	if err != nil {
		t.Fatalf("create a second bound token: %v", err)
	}
	if got := countBindings(ctx, t, pool, uncascaded.ID); got != 1 {
		t.Fatalf("the second binding was not written: got %d rows, want 1", got)
	}
	if err := repository.DeleteOwned(ctx, objectids.UserIDFromTestNumber(7), uncascaded.ID); err != nil {
		t.Fatal(err)
	}
	if got := countBindings(ctx, t, pool, uncascaded.ID); got != 0 {
		t.Fatalf("bindings after token delete without the cascade = %d, want 0 — "+
			"the application must delete the binding itself, because a database "+
			"whose to_regclass guard skipped has no constraint to fall back on", got)
	}
}

func countBindings(ctx context.Context, t *testing.T, pool *pgxpool.Pool, tokenID objectids.TokenID) int {
	t.Helper()
	var bindings int
	if err := pool.QueryRow(ctx,
		`SELECT count(*) FROM elitea_identity.token_project_binding WHERE token_id = $1`,
		tokenID,
	).Scan(&bindings); err != nil {
		t.Fatal(err)
	}
	return bindings
}

// TestTokenProjectBindingMigrationAppliesWithoutAuthCore proves the
// to_regclass guard. elitea-migrate can run before 001_initial.sql creates
// auth_core, and an unguarded REFERENCES clause would make 0070 a hard failure
// on exactly those databases.
func TestTokenProjectBindingMigrationAppliesWithoutAuthCore(t *testing.T) {
	adminURL := testpg.DSN(os.Getenv("ELITEA_AUTH_TEST_DATABASE_URL"))
	if adminURL == "" {
		t.Skip("set ELITEA_AUTH_TEST_DATABASE_URL to an isolated PostgreSQL admin database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	adminConfig, err := pgxpool.ParseConfig(adminURL)
	if err != nil {
		t.Fatal(err)
	}
	adminPool, err := pgxpool.NewWithConfig(ctx, adminConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer adminPool.Close()

	databaseName := fmt.Sprintf("elitea_auth_noauthcore_test_%d", time.Now().UnixNano())
	identifier := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+identifier); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = adminPool.Exec(context.Background(),
			`SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE datname = $1 AND pid <> pg_backend_pid()`,
			databaseName,
		)
		_, _ = adminPool.Exec(context.Background(), "DROP DATABASE IF EXISTS "+identifier)
	}()

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()

	bindingMigration, err := platformmigrations.Files.ReadFile(tokenProjectBindingMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, string(bindingMigration)); err != nil {
		t.Fatalf("apply %s without auth_core: %v", tokenProjectBindingMigration, err)
	}
	// The table must still exist. The credential read path LEFT JOINs it on
	// every request, and a missing relation is 42P01 for every caller.
	var present *string
	if err := pool.QueryRow(ctx,
		`SELECT to_regclass('elitea_identity.token_project_binding')::text`,
	).Scan(&present); err != nil {
		t.Fatal(err)
	}
	if present == nil {
		t.Fatal("token_project_binding was not created without auth_core")
	}
	var constraints int
	if err := pool.QueryRow(ctx, `
SELECT count(*) FROM pg_constraint
WHERE conname = 'token_project_binding_token_id_fkey'`).Scan(&constraints); err != nil {
		t.Fatal(err)
	}
	if constraints != 0 {
		t.Fatalf("foreign keys = %d, want 0 without auth_core", constraints)
	}
}

func countTokens(ctx context.Context, t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var total int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__token`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	return total
}

// newTokenScopesDatabase is a private converted (GUID) database: auth_core with
// admin_access and admin_scopes (shared 0265), the token migrations and the
// security audit outbox, and the owner of the tokens.
func newTokenScopesDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.New(t).Pool
	if _, err := pool.Exec(t.Context(),
		`INSERT INTO public.auth_core__user (id, email, suspended) VALUES ('00000000-0000-0000-0000-000000000007', 'owner@example.test', false)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

// tokenScopeEvent is one admin.access.changed event of the outbox.
type tokenScopeEvent struct {
	subject, action, principal string
	before, after, fields      []string
}

func tokenScopeEvents(t *testing.T, pool *pgxpool.Pool) []tokenScopeEvent {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
SELECT event->>'subject', event->'data'->>'action', COALESCE(event->'data'->>'principal_ref', ''),
       COALESCE(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'access'->'before')), '{}'),
       COALESCE(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'access'->'after')), '{}'),
       COALESCE(ARRAY(SELECT jsonb_array_elements_text(event->'data'->'access'->'fields')), '{}')
FROM elitea_runtime.security_audit_outbox
WHERE event_type = 'ai.elitea.security.v1.admin.access.changed' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	events, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (tokenScopeEvent, error) {
		var e tokenScopeEvent
		err := row.Scan(&e.subject, &e.action, &e.principal, &e.before, &e.after, &e.fields)
		return e, err
	})
	if err != nil {
		t.Fatal(err)
	}
	return events
}

func storedTokenAccess(t *testing.T, pool *pgxpool.Pool, id objectids.TokenID) (string, []string) {
	t.Helper()
	var access string
	var scopes []string
	if err := pool.QueryRow(t.Context(),
		`SELECT admin_access, admin_scopes FROM public.auth_core__token WHERE id = $1`, id).Scan(&access, &scopes); err != nil {
		t.Fatal(err)
	}
	return access, scopes
}

// Acceptance (DB integration): a created scoped token stores exactly the
// scopes asked for, and the scope-change route replaces them under the same
// rules; one admin.access.changed event is appended per change.
func TestPostgresScopedTokenStoresItsScopesAndAppendsOneEventPerChange(t *testing.T) {
	pool := newTokenScopesDatabase(t)
	handler := NewHandler(pool,
		WithPermissionResolver(scopeResolver{set: adminCallerSet}),
		WithRecentAuthentication(apimw.RecentAuthentication{MaxAge: 15 * time.Minute, Now: func() time.Time { return scopeClock }}),
	)
	do := func(caller scopeCaller, method, target, body string) (int, Token) {
		t.Helper()
		req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
		req = req.WithContext(identity.ContextWithAuthenticatedUser(req.Context(), caller.user, caller.source))
		rec := httptest.NewRecorder()
		handler.Routes().ServeHTTP(rec, req)
		var token Token
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &token); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, token
	}

	status, created := do(freshSession, http.MethodPost, "/token/",
		`{"name":"ci","admin_access":"scoped","admin_scopes":["admin.auth.users","access.roles.view"]}`)
	if status != http.StatusOK {
		t.Fatalf("create: status %d", status)
	}
	access, scopes := storedTokenAccess(t, pool, created.ID)
	if access != "scoped" || strings.Join(scopes, ",") != "access.roles.view,admin.auth.users" {
		t.Fatalf("stored %s %v, want exactly the scopes asked for", access, scopes)
	}
	tokenSubject := fmt.Sprintf("token/%s", created.ID)
	events := tokenScopeEvents(t, pool)
	if len(events) != 1 || events[0].subject != tokenSubject || events[0].action != "admin.access.token_scopes" ||
		events[0].principal != "user:00000000-0000-0000-0000-000000000007" || len(events[0].before) != 0 ||
		strings.Join(events[0].after, ",") != "access.roles.view,admin.auth.users" ||
		strings.Join(events[0].fields, ",") != "created" {
		t.Fatalf("events after the create = %+v", events)
	}

	// A refused change writes nothing and appends nothing.
	target := "/token/" + created.ID.String() + "/admin_scopes"
	if status, _ := do(freshSession, http.MethodPut, target,
		`{"admin_access":"scoped","admin_scopes":["identity.sso.trust.manage"]}`); status != http.StatusForbidden {
		t.Fatalf("a token: never scope: status %d, want 403", status)
	}
	if status, _ := do(staleSession, http.MethodPut, target,
		`{"admin_access":"scoped","admin_scopes":["admin.auth.users"]}`); status != http.StatusUnauthorized {
		t.Fatalf("a stale sign-in: status %d, want 401", status)
	}

	// The scope change replaces them; the same scopes again is no change.
	for range 2 {
		status, changed := do(freshSession, http.MethodPut, target,
			`{"admin_access":"scoped","admin_scopes":["admin.auth.users"]}`)
		if status != http.StatusOK || strings.Join(changed.AdminScopes, ",") != "admin.auth.users" {
			t.Fatalf("change: status %d %+v", status, changed)
		}
	}
	if _, scopes := storedTokenAccess(t, pool, created.ID); strings.Join(scopes, ",") != "admin.auth.users" {
		t.Fatalf("stored %v after the change", scopes)
	}
	// Dropping every scope, from any browser sign-in.
	if status, dropped := do(staleSession, http.MethodPut, target, `{"admin_access":"none"}`); status != http.StatusOK ||
		dropped.AdminAccess != "none" {
		t.Fatalf("drop: status %d %+v", status, dropped)
	}
	if access, scopes := storedTokenAccess(t, pool, created.ID); access != "none" || len(scopes) != 0 {
		t.Fatalf("stored %s %v after the drop", access, scopes)
	}
	events = tokenScopeEvents(t, pool)
	if len(events) != 3 {
		t.Fatalf("events = %+v, want one for the create and one per change", events)
	}
	if strings.Join(events[1].before, ",") != "access.roles.view,admin.auth.users" ||
		strings.Join(events[1].after, ",") != "admin.auth.users" || len(events[1].fields) != 0 {
		t.Fatalf("the narrowing event = %+v", events[1])
	}
	if strings.Join(events[2].after, ",") != "" || strings.Join(events[2].fields, ",") != "admin_access" {
		t.Fatalf("the drop event = %+v", events[2])
	}

	// The list and the read state the access.
	status, listed := do(freshSession, http.MethodGet, "/token/"+created.ID.String(), "")
	if status != http.StatusOK || listed.AdminAccess != "none" || listed.AdminScopes == nil {
		t.Fatalf("read: status %d %+v", status, listed)
	}

	// Another user's token is not found, and nothing changes.
	other := freshSession
	other.user.ID, other.user.UserID = objectids.UserIDFromTestNumber(8).String(), objectids.UserIDFromTestNumber(8).String()
	if _, err := pool.Exec(t.Context(), `INSERT INTO public.auth_core__user (id, email, suspended) VALUES ('00000000-0000-0000-0000-000000000008', 'other@example.test', false)`); err != nil {
		t.Fatal(err)
	}
	if status, _ := do(other, http.MethodPut, target, `{"admin_access":"scoped","admin_scopes":["admin.auth.users"]}`); status != http.StatusBadRequest {
		t.Fatalf("another user's token: status %d, want 400", status)
	}
	if got := len(tokenScopeEvents(t, pool)); got != 3 {
		t.Fatalf("events = %d after a refused change, want 3", got)
	}
}

// A failed event append rolls the scoped token back: it never exists without
// its evidence.
func TestPostgresScopedTokenRollsBackWithoutItsEvent(t *testing.T) {
	pool := newTokenScopesDatabase(t)
	handler := NewHandler(pool,
		WithPermissionResolver(scopeResolver{set: adminCallerSet}),
		WithRecentAuthentication(apimw.RecentAuthentication{MaxAge: 15 * time.Minute, Now: func() time.Time { return scopeClock }}),
		WithAccessAuditAppender(securityaudit.FailingAppender{Err: errors.New("injected append failure")}),
	)
	req := httptest.NewRequest(http.MethodPost, "/token/",
		bytes.NewBufferString(`{"name":"ci","admin_access":"scoped","admin_scopes":["admin.auth.users"]}`))
	req = req.WithContext(identity.ContextWithAuthenticatedUser(req.Context(), freshSession.user, freshSession.source))
	rec := httptest.NewRecorder()
	handler.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status %d, want 500", rec.Code)
	}
	if total := countTokens(t.Context(), t, pool); total != 0 {
		t.Fatalf("tokens = %d, want the create rolled back", total)
	}
}

// TestPostgresV2TokenIsStoredAsAHash is issue 2960 against a real database:
// the stored row has secret_hash and no recoverable secret; the bearer
// authenticates; a JWT rebuilt from the row alone (id, uuid and the signing
// key) does not; an expired v2 token is refused; and a legacy row created
// before the upgrade keeps working.
func TestPostgresV2TokenIsStoredAsAHash(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	pool := newV2TokenDatabase(ctx, t)
	const signingKey = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	validator := legacyAcceptingValidator(pool, signingKey)

	// A legacy row, written as the previous release wrote it.
	legacy, err := newPostgresTokenRepository(pool).Create(ctx, tokenCreateInput{OwnerID: objectids.UserIDFromTestNumber(7), Name: stringAddress("legacy")})
	if err != nil {
		t.Fatal(err)
	}
	if legacy.Hashed {
		t.Fatal("a create without V2 wrote a hashed row")
	}
	legacyBearer, err := authsvc.SignBaselinePAT([]byte(signingKey), legacy.UUID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if user, err := validator.ValidateToken(ctx, legacyBearer); err != nil || user.CredentialFormat != authsvc.PATFormatLegacy {
		t.Fatalf("legacy token = %+v, %v; want it accepted in the legacy format", user, err)
	}

	created, err := newPostgresTokenRepository(pool).Create(ctx, tokenCreateInput{
		OwnerID: objectids.UserIDFromTestNumber(7), Name: stringAddress("v2"), V2: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// The digits are the internal look-up number of the row, never its id.
	var lookup int64
	if err := pool.QueryRow(ctx, `SELECT lookup_no FROM public.auth_core__token WHERE id = $1`, created.ID).Scan(&lookup); err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("elitea_pat_%d_", lookup)
	if !created.Hashed || !strings.HasPrefix(created.Bearer, prefix) {
		t.Fatalf("created = hashed %v, bearer prefix %q", created.Hashed, created.Bearer[:min(len(created.Bearer), 16)])
	}
	secretPart := strings.TrimPrefix(created.Bearer, prefix)

	// The row: a 32-byte hash, and no column that holds the secret or the bearer.
	var stored []byte
	var rowText string
	if err := pool.QueryRow(ctx, `
		SELECT token.secret_hash, row_to_json(token)::text
		FROM public.auth_core__token AS token WHERE token.id = $1`, created.ID).Scan(&stored, &rowText); err != nil {
		t.Fatal(err)
	}
	if len(stored) != 32 {
		t.Fatalf("secret_hash is %d bytes, want 32", len(stored))
	}
	if strings.Contains(rowText, secretPart) || strings.Contains(rowText, created.Bearer) {
		t.Fatal("the stored row contains the secret")
	}

	user, err := validator.ValidateToken(ctx, created.Bearer)
	if err != nil {
		t.Fatalf("v2 bearer: %v", err)
	}
	if user.TokenID != created.ID.String() || user.UserID != objectids.UserIDFromTestNumber(7).String() || user.CredentialFormat != authsvc.PATFormatV2 {
		t.Fatalf("v2 principal = %+v", user)
	}

	// Everything the row gives, plus the signing key, is no credential.
	rebuilt, err := authsvc.SignBaselinePAT([]byte(signingKey), created.UUID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validator.ValidateToken(ctx, rebuilt); !errors.Is(err, authsvc.ErrTokenRejected) {
		t.Fatalf("a JWT rebuilt from the v2 row = %v, want ErrTokenRejected", err)
	}
	// The list reports each token's format, and hides the platform's own
	// purpose tokens (shared 0375, issue 2961): a callback token is a v2 row
	// that nobody holds.
	callback, err := newPostgresTokenRepository(pool).Create(ctx, tokenCreateInput{
		OwnerID: objectids.UserIDFromTestNumber(7), Name: stringAddress("callback"), V2: true,
		Expires: timeAddress(time.Now().UTC().Add(time.Hour)), Purpose: authsvc.PurposeCallback,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validator.ValidateToken(ctx, callback.Bearer); err != nil {
		t.Fatalf("the callback token does not validate: %v", err)
	}
	listed, err := newPostgresTokenRepository(pool).List(ctx, objectids.UserIDFromTestNumber(7))
	if err != nil {
		t.Fatal(err)
	}
	formats := map[objectids.TokenID]bool{}
	for _, record := range listed {
		formats[record.ID] = record.Hashed
	}
	if len(listed) != 2 || formats[legacy.ID] || !formats[created.ID] {
		t.Fatalf("listed = %+v, want the legacy and the v2 token and no callback token", listed)
	}
	if _, err := newPostgresTokenRepository(pool).GetOwned(ctx, objectids.UserIDFromTestNumber(7), callback.ID); !errors.Is(err, errTokenNotFound) {
		t.Fatalf("a callback token is readable through the token route: %v", err)
	}
	// Revocation of a callback token still deletes its row.
	if err := (&CallbackTokenMinter{tokens: newPostgresTokenRepository(pool)}).Revoke(ctx, objectids.UserIDFromTestNumber(7), *callback.UUID); err != nil {
		t.Fatalf("revoke the callback token: %v", err)
	}
	if _, err := validator.ValidateToken(ctx, callback.Bearer); !errors.Is(err, authsvc.ErrTokenRejected) {
		t.Fatalf("a revoked callback token = %v, want ErrTokenRejected", err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__token WHERE id = $1`, callback.ID).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatalf("callback row after revoke = %d, %v", remaining, err)
	}
	mustDeleteToken(ctx, t, pool, legacy.ID)

	// The same id with another secret, and a lapsed v2 token, are refused.
	other, err := authsvc.NewPATv2Secret()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := validator.ValidateToken(ctx, other.Bearer(created.LookupNo)); !errors.Is(err, authsvc.ErrTokenRejected) {
		t.Fatalf("wrong secret = %v, want ErrTokenRejected", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE public.auth_core__token
		SET expires = (clock_timestamp() AT TIME ZONE 'UTC') - interval '1 minute' WHERE id = $1`, created.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := validator.ValidateToken(ctx, created.Bearer); !errors.Is(err, authsvc.ErrTokenRejected) {
		t.Fatalf("expired v2 token = %v, want ErrTokenRejected", err)
	}

	// The list shows the v2 token by id only.
	listed, err = newPostgresTokenRepository(pool).List(ctx, objectids.UserIDFromTestNumber(7))
	if err != nil || len(listed) != 1 || !listed[0].Hashed || listed[0].Bearer != "" {
		t.Fatalf("listed = %+v, %v", listed, err)
	}
}

func mustDeleteToken(ctx context.Context, t *testing.T, pool *pgxpool.Pool, id objectids.TokenID) {
	t.Helper()
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__token WHERE id = $1`, id); err != nil {
		t.Fatal(err)
	}
}

func newV2TokenDatabase(ctx context.Context, t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := dbtest.New(t).Pool
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (id, email, suspended) VALUES ('00000000-0000-0000-0000-000000000007', 'owner@example.test', false)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func timeAddress(value time.Time) *time.Time { return &value }

// legacyAcceptingValidator validates the legacy signed tokens these tests
// mint on purpose. The default policy refuses that format since #3523, so the
// tests that exercise the legacy row lifecycle opt in to it explicitly.
func legacyAcceptingValidator(pool *pgxpool.Pool, signingKey string) *authsvc.LocalValidator {
	return authsvc.NewLocalValidator(pool, signingKey).WithLegacyFormatPolicy(authsvc.LegacyFormatAccept)
}
