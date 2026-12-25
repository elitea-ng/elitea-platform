package admin_test

// Unit A14 acceptance for the admin Users write surface.
//
// The defect class these tests exist for is NOT "the endpoint answers the wrong
// status". The pre-A14 build had NO route for any of these writes, and the
// #130/#180 pattern shows what the easy wrong fix looks like: a handler that
// answers 200 and touches nothing. Asserting on the status code therefore
// proves nothing. EVERY case below performs the write and then RE-READS —
// through the product's own `GET /admin/auth_users/{mode}` handler, and through
// SQL where the read path could conceivably paper over a miss.
//
// Requires a PostgreSQL to create an isolated database in; skipped otherwise,
// like every other *_postgres_integration_test.go in this service.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/admin"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	dbschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/schema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

/* ── harness ───────────────────────────────────────────────────────────── */

type adminUserRow struct {
	ID        int     `json:"id"`
	Name      string  `json:"name"`
	Email     string  `json:"email"`
	LastLogin *string `json:"last_login"`
	Suspended bool    `json:"suspended"`
	IsAdmin   bool    `json:"is_admin"`
	// AdminRoles is every administration role held, sorted by name.
	AdminRoles []string `json:"admin_roles"`
}

type adminUsersListing struct {
	Rows   []adminUserRow `json:"rows"`
	Total  int            `json:"total"`
	Counts struct {
		Platform int `json:"platform"`
		System   int `json:"system"`
	} `json:"counts"`
}

// permissionResolverFunc lets a test state exactly which administration
// permissions the CALLER holds.
type permissionResolverFunc func(context.Context, auth.User, string, string) (auth.PermissionResolution, error)

func (f permissionResolverFunc) ResolvePermissions(
	ctx context.Context, principal auth.User, mode, projectID string,
) (auth.PermissionResolution, error) {
	return f(ctx, principal, mode, projectID)
}

func grantingResolver(permissions ...string) permissionResolverFunc {
	return func(_ context.Context, _ auth.User, _, _ string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: permissions}, nil
	}
}

// superAdminResolver is a caller who holds admin.auth.users.super_admin, and
// so is exempt from the no-escalation rule (issue 2488). Fixtures whose cases
// are not about that rule use it; role_escalation_postgres_integration_test.go
// covers the rule itself.
func superAdminResolver() permissionResolverFunc {
	return grantingResolver("admin.auth.users", "admin.auth.users.super_admin", "modes.users")
}

// adminUsersRouter mounts the three routes exactly as internal/api/router.go
// does, minus the route-level permission middleware (which needs the whole auth
// stack; `TestRequireCentralPermissions*` in internal/api/middleware covers that
// layer, and the handler's OWN super_admin guard is exercised here).
func adminUsersRouter(handler *admin.Handler, principal *auth.User) chi.Router {
	router := chi.NewRouter()
	if principal != nil {
		router.Use(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), *principal)))
			})
		})
	}
	router.Get("/admin/auth_users/{mode}", handler.AuthUsers)
	router.Post("/admin/auth_users/{mode}", handler.AuthUsersAction)
	router.Put("/admin/user_suspend/{mode}/{userID}", handler.UserSuspend)
	return router
}

func adminDo(t *testing.T, router chi.Router, method, target string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var reader *bytes.Reader
	if body == nil {
		reader = bytes.NewReader(nil)
	} else {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(method, target, reader)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

// readUsers re-reads the listing through the SAME GET handler the admin Users
// page calls. This is the assertion an unwired or no-op write cannot pass.
func readUsers(t *testing.T, router chi.Router, query string) adminUsersListing {
	t.Helper()
	target := "/admin/auth_users/administration?limit=100&offset=0"
	if query != "" {
		target += "&" + query
	}
	recorder := adminDo(t, router, http.MethodGet, target, nil)
	if recorder.Code != http.StatusOK {
		t.Fatalf("re-read GET status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	var listing adminUsersListing
	if err := json.Unmarshal(recorder.Body.Bytes(), &listing); err != nil {
		t.Fatalf("decode re-read body %q: %v", recorder.Body.String(), err)
	}
	return listing
}

func userByEmail(t *testing.T, listing adminUsersListing, email string) (adminUserRow, bool) {
	t.Helper()
	for _, row := range listing.Rows {
		if row.Email == email {
			return row, true
		}
	}
	return adminUserRow{}, false
}

func userID(t *testing.T, pool *pgxpool.Pool, email string) objectids.UserID {
	t.Helper()
	var id objectids.UserID
	if err := pool.QueryRow(context.Background(),
		`SELECT id FROM public.auth_core__user WHERE email = $1`, email).Scan(&id); err != nil {
		t.Fatalf("look up %s: %v", email, err)
	}
	return id
}

// adminRoleNamesSQL bypasses the read handler entirely: the single-role rule
// lives in the user_role table, and a listing that reports only the HIGHEST
// role would hide a leftover second assignment.
func adminRoleNamesSQL(t *testing.T, pool *pgxpool.Pool, id objectids.UserID) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT role.name
FROM public.auth_core__user_role assignment
JOIN public.auth_core__role role ON role.id = assignment.role_id
WHERE assignment.user_id = $1 AND role.mode = 'administration'
ORDER BY role.name`, id)
	if err != nil {
		t.Fatalf("read administration roles: %v", err)
	}
	defer rows.Close()
	names := []string{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("scan role: %v", err)
		}
		names = append(names, name)
	}
	return names
}

/* ── delete ────────────────────────────────────────────────────────────── */

func TestAuthUsersDeleteRemovesTheUser(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	const victim = "a14-editor@autotest.local"
	id := userID(t, pool, victim)

	if _, found := userByEmail(t, readUsers(t, router, ""), victim); !found {
		t.Fatalf("fixture does not contain %s", victim)
	}

	recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "delete", "users": []map[string]any{{"id": id}}})
	if recorder.Code != http.StatusOK {
		t.Fatalf("POST delete status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}

	if row, found := userByEmail(t, readUsers(t, router, ""), victim); found {
		t.Fatalf("re-read still lists %s after delete: %+v", victim, row)
	}

	var remaining int
	if err := pool.QueryRow(context.Background(),
		`SELECT COUNT(*) FROM public.auth_core__user WHERE email = $1`, victim).Scan(&remaining); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("auth_core__user still has %d row(s) for %s", remaining, victim)
	}
	// The role assignment must go with it — a dangling grant would resurrect
	// with the id if it were ever reused.
	if names := adminRoleNamesSQL(t, pool, id); len(names) != 0 {
		t.Fatalf("administration role assignments survived the delete: %v", names)
	}
}

// recordingEraser stands for securitysignal.Eraser: it reads, through the
// transaction it is given, whether the accounts are already deleted there
// (the eraser runs inside the account delete's transaction), and fails
// when told to.
type recordingEraser struct {
	calls       int
	ids         []objectids.UserID
	deletedInTx bool
	fail        error
}

func (e *recordingEraser) EraseUsers(ctx context.Context, tx pgx.Tx, userIDs []objectids.UserID) (securitysignal.Erasure, error) {
	e.calls++
	e.ids = append(e.ids, userIDs...)
	var left int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__user WHERE id = ANY($1)`, userIDs).Scan(&left); err != nil {
		return securitysignal.Erasure{}, err
	}
	e.deletedInTx = left == 0
	return securitysignal.Erasure{}, e.fail
}

// The bulk delete erases the deleted people's security signals in its own
// transaction (ADR-0058 E0.7d1): the eraser sees the accounts already gone
// through that transaction, and an eraser failure rolls the delete back.
func TestAuthUsersDeleteErasesSignalsInItsTransaction(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	const victim = "a14-editor@autotest.local"
	id := userID(t, pool, victim)
	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": id}}}

	failing := &recordingEraser{fail: errors.New("erasure failed")}
	router := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(failing)), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("delete with a failing eraser: status %d, want 500 (body %s)", recorder.Code, recorder.Body.String())
	}
	if failing.calls != 1 || !failing.deletedInTx {
		t.Fatalf("the eraser was not called inside the delete's transaction: %+v", failing)
	}
	if _, found := userByEmail(t, readUsers(t, router, ""), victim); !found {
		t.Fatal("the account was deleted although its erasure failed")
	}
	if names := adminRoleNamesSQL(t, pool, id); len(names) == 0 {
		t.Fatal("the rolled-back delete still revoked the account's roles")
	}

	eraser := &recordingEraser{}
	router = adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(eraser)), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if eraser.calls != 1 || !eraser.deletedInTx || len(eraser.ids) != 1 || eraser.ids[0] != id {
		t.Fatalf("eraser %+v, want one call for the deleted account inside the transaction", eraser)
	}
	if _, found := userByEmail(t, readUsers(t, router, ""), victim); found {
		t.Fatal("the account was not deleted")
	}
}

// seedDeadLetter writes one export dead letter whose stored envelope is
// event (shared 0310 derives its stream and project).
func seedDeadLetter(t *testing.T, pool *pgxpool.Pool, ref string, event map[string]any) {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.audit_export_dead_letters (source_ref, event_id, sink, reason, attempts, event)
VALUES ($1, gen_random_uuid()::text, 'webhook', 'permanent rejection: 422', 5, $2::jsonb)`, ref, string(raw)); err != nil {
		t.Fatalf("seed dead letter %s: %v", ref, err)
	}
}

func deadLetterRefs(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT source_ref FROM elitea_runtime.audit_export_dead_letters ORDER BY source_ref`)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return refs
}

// The account delete removes, in its own transaction, every export dead
// letter that names the deleted person: as the actor, as a user target, by
// principal reference, or by e-mail anywhere in the stored envelope (ADR-0058
// decision 7, issue 2483). A failed delete keeps them; a legal hold naming
// the person does not defer them (the evidence is the source row the hold
// keeps, not its refused copy). Other people's dead letters stay.
func TestAuthUsersDeleteRemovesTheDeadLettersThatNameTheUser(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	// The dead-letter table and its 0310 columns, and the legal holds: the
	// real migrations.
	for _, migration := range []string{"0195_retention_policy.sql", "0196_audit_export.sql", "0310_audit_export_dead_letter_retention.sql"} {
		file := filepath.Join("..", "..", "..", "..", "migrations", "shared", migration)
		sql, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if _, err := pool.Exec(context.Background(), string(sql)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	const victim = "a14-editor@autotest.local"
	id := userID(t, pool, victim)
	uid := id.String()
	other := objectids.UserIDFromTestNumber(100000).String()

	seedDeadLetter(t, pool, "admin_audit:1", map[string]any{"source": "admin_audit",
		"actor": map[string]any{"type": "user", "id": uid}, "tenant": map[string]any{"project_id": personalProjectID}})
	seedDeadLetter(t, pool, "admin_audit:2", map[string]any{"source": "admin_audit",
		"actor": map[string]any{"type": "user", "id": other}, "target": map[string]any{"type": "user", "id": uid}})
	seedDeadLetter(t, pool, "security_audit:3", map[string]any{"source": "security_audit",
		"actor": map[string]any{"type": "principal", "id": "user:" + uid}})
	seedDeadLetter(t, pool, "security_audit:4", map[string]any{"source": "security_audit",
		"actor":   map[string]any{"type": "unknown", "id": "unknown"},
		"details": map[string]any{"undecodable": true, "stored_event": map[string]any{"mail": "Owner " + strings.ToUpper(victim)}}})
	// Kept: another person, and an id that only contains the victim's id.
	seedDeadLetter(t, pool, "admin_audit:5", map[string]any{"source": "admin_audit",
		"actor": map[string]any{"type": "user", "id": other, "email": "someone@example.com"}})
	seedDeadLetter(t, pool, "run_step:6", map[string]any{"source": "run_step",
		"actor": map[string]any{"type": "agent", "id": uid}, "target": map[string]any{"type": "tool_call", "id": uid}})
	kept := []string{"admin_audit:5", "run_step:6"}

	// An active legal hold on the person does not keep the dead letters.
	if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', $1, 'case 1', '00000000-0000-0000-0000-000000000001')`, id); err != nil {
		t.Fatalf("place the hold: %v", err)
	}

	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": id}}}
	failing := &recordingEraser{fail: errors.New("erasure failed")}
	router := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(failing)), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("failing delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := deadLetterRefs(t, pool); len(got) != 6 {
		t.Fatalf("a rolled-back delete removed dead letters: %v", got)
	}

	router = adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(&recordingEraser{})), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := deadLetterRefs(t, pool); !slices.Equal(got, kept) {
		t.Fatalf("dead letters after the delete = %v, want only %v", got, kept)
	}
	var naming int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM elitea_runtime.audit_export_dead_letters
 WHERE (event #>> '{actor,id}' = $1 AND event #>> '{actor,type}' = 'user')
    OR (event #>> '{target,type}' = 'user' AND event #>> '{target,id}' = $1)
    OR strpos(lower(event::text), lower($2)) > 0`, uid, victim).Scan(&naming); err != nil || naming != 0 {
		t.Fatalf("%d dead letter(s) still name the deleted user (%v)", naming, err)
	}
}

func TestAuthUsersDeleteRejectsAnEmptySelection(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	before := readUsers(t, router, "")
	recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "delete", "users": []map[string]any{}})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("POST delete with no users status = %d, want 400", recorder.Code)
	}
	if after := readUsers(t, router, ""); after.Total != before.Total {
		t.Fatalf("user count changed from %d to %d on a rejected delete", before.Total, after.Total)
	}
}

/* ── set_admin_role ────────────────────────────────────────────────────── */

func TestSetAdminRoleAssignsReplacesAndClears(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool, admin.WithPermissionResolver(superAdminResolver())), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	const target = "a14-plain@autotest.local"
	id := userID(t, pool, target)

	setRole := func(t *testing.T, role any) {
		t.Helper()
		recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
			map[string]any{"action": "set_admin_role", "user_id": id, "role_name": role})
		if recorder.Code != http.StatusOK {
			t.Fatalf("set_admin_role(%v) status = %d, want 200 (body %s)", role, recorder.Code, recorder.Body.String())
		}
	}

	t.Run("assigns a role that was absent", func(t *testing.T) {
		before, _ := userByEmail(t, readUsers(t, router, ""), target)
		if len(before.AdminRoles) != 0 {
			t.Fatalf("fixture user already has roles %v", before.AdminRoles)
		}
		setRole(t, "editor")
		after, found := userByEmail(t, readUsers(t, router, ""), target)
		if !found {
			t.Fatalf("%s vanished from the listing", target)
		}
		if !slices.Equal(after.AdminRoles, []string{"editor"}) {
			t.Fatalf("admin_roles after assign = %v, want [editor]", after.AdminRoles)
		}
		if !after.IsAdmin {
			t.Fatalf("is_admin = false after assigning editor")
		}
	})

	t.Run("replaces rather than accumulates", func(t *testing.T) {
		setRole(t, "admin")
		after, _ := userByEmail(t, readUsers(t, router, ""), target)
		if !slices.Equal(after.AdminRoles, []string{"admin"}) {
			t.Fatalf("admin_roles after replace = %v, want [admin]", after.AdminRoles)
		}
		// SQL agrees with the listing.
		if names := adminRoleNamesSQL(t, pool, id); len(names) != 1 || names[0] != "admin" {
			t.Fatalf("administration role rows = %v, want exactly [admin]", names)
		}
	})

	t.Run("a null role_name clears every administration role", func(t *testing.T) {
		setRole(t, nil)
		after, _ := userByEmail(t, readUsers(t, router, ""), target)
		if len(after.AdminRoles) != 0 {
			t.Fatalf("admin_roles after clear = %v, want none", after.AdminRoles)
		}
		if after.IsAdmin {
			t.Fatalf("is_admin = true after clearing every role")
		}
		if names := adminRoleNamesSQL(t, pool, id); len(names) != 0 {
			t.Fatalf("administration role rows after clear = %v, want none", names)
		}
	})
}

func TestSetAdminRoleRejectsAnUnknownRoleWithoutClearingTheCurrentOne(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	const target = "a14-editor@autotest.local"
	id := userID(t, pool, target)

	recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "set_admin_role", "user_id": id, "role_name": "root"})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("set_admin_role(root) status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
	}
	// The validation must reject BEFORE the delete-then-insert runs; otherwise a
	// typo silently strips the user's real role.
	if names := adminRoleNamesSQL(t, pool, id); len(names) != 1 || names[0] != "editor" {
		t.Fatalf("administration role rows = %v, want [editor] untouched", names)
	}
}

func TestSetAdminRoleRollsBackWhenTheRoleIsNotDefinedInThisDeployment(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	// `viewer` is a valid role NAME but this fixture never creates the row, so
	// the INSERT ... SELECT matches nothing. Reporting success there would clear
	// the user's real role and grant nothing.
	if _, err := pool.Exec(context.Background(),
		`DELETE FROM public.auth_core__role WHERE name = 'viewer' AND mode = 'administration'`); err != nil {
		t.Fatalf("drop viewer role: %v", err)
	}
	router := adminUsersRouter(admin.NewHandler(pool, admin.WithPermissionResolver(superAdminResolver())), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	const target = "a14-editor@autotest.local"
	id := userID(t, pool, target)

	recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "set_admin_role", "user_id": id, "role_name": "viewer"})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
	}
	if names := adminRoleNamesSQL(t, pool, id); len(names) != 1 || names[0] != "editor" {
		t.Fatalf("administration role rows = %v, want [editor] (transaction must roll back)", names)
	}
}

func TestSetAdminRoleGuardsSuperAdminEscalation(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)

	const target = "a14-plain@autotest.local"
	id := userID(t, pool, target)

	t.Run("granting super_admin is refused without the super_admin permission", func(t *testing.T) {
		router := adminUsersRouter(
			admin.NewHandler(pool, admin.WithPermissionResolver(grantingResolver("admin.auth.users"))),
			&auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()},
		)
		recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
			map[string]any{"action": "set_admin_role", "user_id": id, "role_name": "super_admin"})
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body %s)", recorder.Code, recorder.Body.String())
		}
		if names := adminRoleNamesSQL(t, pool, id); len(names) != 0 {
			t.Fatalf("roles = %v after a refused escalation, want none", names)
		}
	})

	t.Run("granting super_admin is refused when no resolver is configured", func(t *testing.T) {
		// Fail closed: an unconfigured resolver must not read as "allowed".
		router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
		recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
			map[string]any{"action": "set_admin_role", "user_id": id, "role_name": "super_admin"})
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body %s)", recorder.Code, recorder.Body.String())
		}
		if names := adminRoleNamesSQL(t, pool, id); len(names) != 0 {
			t.Fatalf("roles = %v after a refused escalation, want none", names)
		}
	})

	t.Run("granting super_admin succeeds with the permission", func(t *testing.T) {
		router := adminUsersRouter(
			admin.NewHandler(pool, admin.WithPermissionResolver(
				grantingResolver("admin.auth.users", "admin.auth.users.super_admin"))),
			&auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()},
		)
		recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
			map[string]any{"action": "set_admin_role", "user_id": id, "role_name": "super_admin"})
		if recorder.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
		}
		row, _ := userByEmail(t, readUsers(t, router, ""), target)
		if !slices.Contains(row.AdminRoles, "super_admin") {
			t.Fatalf("admin_roles = %v, want super_admin among them", row.AdminRoles)
		}
	})

	t.Run("revoking super_admin is refused without the super_admin permission", func(t *testing.T) {
		// Runs after the grant above: the target now holds super_admin.
		router := adminUsersRouter(
			admin.NewHandler(pool, admin.WithPermissionResolver(grantingResolver("admin.auth.users"))),
			&auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()},
		)
		recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
			map[string]any{"action": "set_admin_role", "user_id": id, "role_name": "viewer"})
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("status = %d, want 403 (body %s)", recorder.Code, recorder.Body.String())
		}
		if names := adminRoleNamesSQL(t, pool, id); len(names) != 1 || names[0] != "super_admin" {
			t.Fatalf("roles = %v after a refused revoke, want [super_admin]", names)
		}
	})
}

/* ── suspend ───────────────────────────────────────────────────────────── */

func TestUserSuspendTogglesAndIsVisibleOnReRead(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	const target = "a14-plain@autotest.local"
	id := userID(t, pool, target)

	before, _ := userByEmail(t, readUsers(t, router, ""), target)
	if before.Suspended {
		t.Fatalf("fixture user is already suspended")
	}

	recorder := adminDo(t, router, http.MethodPut,
		fmt.Sprintf("/admin/user_suspend/administration/%s", id), map[string]any{"suspended": true})
	if recorder.Code != http.StatusOK {
		t.Fatalf("PUT suspend status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	after, _ := userByEmail(t, readUsers(t, router, ""), target)
	if !after.Suspended {
		t.Fatalf("suspended = false on re-read after suspending")
	}

	recorder = adminDo(t, router, http.MethodPut,
		fmt.Sprintf("/admin/user_suspend/administration/%s", id), map[string]any{"suspended": false})
	if recorder.Code != http.StatusOK {
		t.Fatalf("PUT unsuspend status = %d, want 200 (body %s)", recorder.Code, recorder.Body.String())
	}
	restored, _ := userByEmail(t, readUsers(t, router, ""), target)
	if restored.Suspended {
		t.Fatalf("suspended = true on re-read after unsuspending")
	}
}

// ADR-0025 WP3: an admin suspension revokes the account's native devices
// (reason user_deactivated, revoked_by the operator) and its browser sessions
// in the SAME transaction; unsuspending resurrects neither.
func TestUserSuspendRevokesDevicesAndBrowserSessions(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	id := userID(t, pool, "a14-plain@autotest.local")
	ctx := context.Background()

	var device string
	if err := pool.QueryRow(ctx, `
		INSERT INTO elitea_auth.native_sessions (user_id, client_id, device_name, platform, idle_timeout_seconds)
		VALUES ($1, 'dev.elitea.test', 'Phone', 'ios', 2592000) RETURNING id::text`, id).Scan(&device); err != nil {
		t.Fatal(err)
	}
	browser := "browser-session-for-the-admin-suspension-hook-test"
	if _, err := pool.Exec(ctx, `
		INSERT INTO elitea_auth.browser_sessions
		    (id, user_id, email, provider, provider_session_index, created_at, last_seen_at, expires_at, idle_timeout_seconds)
		VALUES ($1, $2, 'x@autotest.local', 'oidc', '', now(), now(), now() + interval '1 hour', 3600)`, browser, id); err != nil {
		t.Fatal(err)
	}

	if recorder := adminDo(t, router, http.MethodPut,
		fmt.Sprintf("/admin/user_suspend/administration/%s", id), map[string]any{"suspended": true}); recorder.Code != http.StatusOK {
		t.Fatalf("suspend = %d %s", recorder.Code, recorder.Body.String())
	}
	var reason *string
	var revokedBy *objectids.UserID
	var browserRevoked bool
	if err := pool.QueryRow(ctx, `SELECT revoke_reason, revoked_by FROM elitea_auth.native_sessions WHERE id = $1`,
		device).Scan(&reason, &revokedBy); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM elitea_auth.browser_sessions WHERE id_hash = sha256(convert_to($1, 'UTF8'))`,
		browser).Scan(&browserRevoked); err != nil {
		t.Fatal(err)
	}
	if reason == nil || *reason != "user_deactivated" || revokedBy == nil || *revokedBy != objectids.UserIDFromTestNumber(1) || !browserRevoked {
		t.Fatalf("after suspend: reason=%v revoked_by=%v browser revoked=%v", reason, revokedBy, browserRevoked)
	}

	if recorder := adminDo(t, router, http.MethodPut,
		fmt.Sprintf("/admin/user_suspend/administration/%s", id), map[string]any{"suspended": false}); recorder.Code != http.StatusOK {
		t.Fatalf("unsuspend = %d", recorder.Code)
	}
	var stillRevoked bool
	_ = pool.QueryRow(ctx, `SELECT revoked_at IS NOT NULL FROM elitea_auth.native_sessions WHERE id = $1`, device).Scan(&stillRevoked)
	if !stillRevoked {
		t.Fatal("unsuspending must not resurrect a revoked device")
	}
}

func TestUserSuspendRejectsMissingFieldAndUnknownUser(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	id := userID(t, pool, "a14-plain@autotest.local")

	// An absent `suspended` must not be read as `false`: that would silently
	// UNSUSPEND on a malformed request.
	recorder := adminDo(t, router, http.MethodPut,
		fmt.Sprintf("/admin/user_suspend/administration/%s", id), map[string]any{})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("PUT without `suspended` status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
	}

	recorder = adminDo(t, router, http.MethodPut,
		"/admin/user_suspend/administration/99999999", map[string]any{"suspended": true})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("PUT for an unknown user status = %d, want 404 (body %s)", recorder.Code, recorder.Body.String())
	}
}

/* ── listing ───────────────────────────────────────────────────────────── */

func TestAuthUsersListingSearchSortCountsAndRowUniqueness(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	t.Run("counts split platform from system users", func(t *testing.T) {
		listing := readUsers(t, router, "")
		if listing.Counts.System != 1 {
			t.Fatalf("counts.system = %d, want 1", listing.Counts.System)
		}
		if listing.Counts.Platform != 3 {
			t.Fatalf("counts.platform = %d, want 3", listing.Counts.Platform)
		}
	})

	t.Run("user_type filters the rows and total", func(t *testing.T) {
		listing := readUsers(t, router, "user_type=platform")
		if listing.Total != 3 {
			t.Fatalf("platform total = %d, want 3", listing.Total)
		}
		for _, row := range listing.Rows {
			if row.Email == "system@centry.user" {
				t.Fatalf("system user leaked into the platform tab")
			}
		}
		system := readUsers(t, router, "user_type=system")
		if system.Total != 1 {
			t.Fatalf("system total = %d, want 1", system.Total)
		}
	})

	t.Run("search matches name and email, case-insensitively", func(t *testing.T) {
		listing := readUsers(t, router, "search=EDITOR")
		if listing.Total != 1 {
			t.Fatalf("search total = %d, want 1 (rows %+v)", listing.Total, listing.Rows)
		}
		if listing.Rows[0].Email != "a14-editor@autotest.local" {
			t.Fatalf("search returned %s", listing.Rows[0].Email)
		}
		// `counts` labels the tabs and must NOT shrink with the search.
		if listing.Counts.Platform != 3 {
			t.Fatalf("counts.platform = %d under search, want 3 (counts are unfiltered)", listing.Counts.Platform)
		}
	})

	t.Run("sort_order reverses the listing", func(t *testing.T) {
		ascending := readUsers(t, router, "user_type=platform&sort_by=email&sort_order=asc")
		descending := readUsers(t, router, "user_type=platform&sort_by=email&sort_order=desc")
		if len(ascending.Rows) != 3 || len(descending.Rows) != 3 {
			t.Fatalf("expected 3 rows each, got %d and %d", len(ascending.Rows), len(descending.Rows))
		}
		if ascending.Rows[0].Email != descending.Rows[2].Email {
			t.Fatalf("desc is not the reverse of asc: %s vs %s",
				ascending.Rows[0].Email, descending.Rows[2].Email)
		}
		if ascending.Rows[0].Email >= ascending.Rows[2].Email {
			t.Fatalf("asc is not ascending: %v", ascending.Rows)
		}
	})

	t.Run("an unknown sort_by falls back instead of failing", func(t *testing.T) {
		// The column name is interpolated into SQL; the allow-list is what keeps
		// that safe, so a rejected value must not reach the query.
		listing := readUsers(t, router, "sort_by="+url.QueryEscape("email; DROP TABLE public.auth_core__user"))
		if listing.Total != 4 {
			t.Fatalf("total = %d, want 4", listing.Total)
		}
	})

	t.Run("a user holding two administration roles appears exactly once", func(t *testing.T) {
		// The pre-A14 listing LEFT JOINed the role table, so this user was
		// emitted twice while `total` (a separate COUNT) still said 4.
		id := userID(t, pool, "a14-editor@autotest.local")
		if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user_role (user_id, role_id)
SELECT $1, id FROM public.auth_core__role WHERE name = 'viewer' AND mode = 'administration'`, id); err != nil {
			t.Fatalf("add second role: %v", err)
		}

		listing := readUsers(t, router, "")
		occurrences := 0
		var row adminUserRow
		for _, candidate := range listing.Rows {
			if candidate.Email == "a14-editor@autotest.local" {
				occurrences++
				row = candidate
			}
		}
		if occurrences != 1 {
			t.Fatalf("user appears %d times in the listing, want 1", occurrences)
		}
		if len(listing.Rows) != listing.Total {
			t.Fatalf("len(rows) = %d but total = %d", len(listing.Rows), listing.Total)
		}
		// Both roles, sorted by name (ADR-0059 R0.13).
		if !slices.Equal(row.AdminRoles, []string{"editor", "viewer"}) {
			t.Fatalf("admin_roles = %v, want [editor viewer]", row.AdminRoles)
		}
	})
}

/* ── mode gating (no database needed) ──────────────────────────────────── */

func TestAdminUserWritesAreAdministrationModeOnly(t *testing.T) {
	// Mirrors the legacy `mode_handlers = {'administration': AdminAPI}`: no
	// other mode has a handler at all. Checked before the pool is touched, so
	// this case needs no database.
	router := adminUsersRouter(admin.NewHandler(nil), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/default",
		map[string]any{"action": "delete", "users": []map[string]any{{"id": 1}}})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("POST in default mode status = %d, want 404", recorder.Code)
	}

	recorder = adminDo(t, router, http.MethodPut, "/admin/user_suspend/default/1",
		map[string]any{"suspended": true})
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("PUT in default mode status = %d, want 404", recorder.Code)
	}
}

func TestAuthUsersActionRejectsUnknownActions(t *testing.T) {
	pool := newAdminUsersPool(t)
	prepareAdminUsersFixture(t, pool)
	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})

	id := userID(t, pool, "a14-plain@autotest.local")

	// The legacy runtime answers {"ok": true} to `toggle_admin` while doing
	// nothing — the exact "green toast that lies" shape. This port refuses it
	// instead.
	recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "toggle_admin", "user_id": id, "is_admin": true})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("toggle_admin status = %d, want 400 (body %s)", recorder.Code, recorder.Body.String())
	}
	if names := adminRoleNamesSQL(t, pool, id); len(names) != 0 {
		t.Fatalf("roles = %v after a rejected action, want none", names)
	}

	recorder = adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"users": []map[string]any{{"id": id}}})
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("missing action status = %d, want 400", recorder.Code)
	}
}

/* ── fixture + pool ────────────────────────────────────────────────────── */

func prepareAdminUsersFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	statements := []string{
		`INSERT INTO public.auth_core__role (name, mode) VALUES
			('super_admin', 'administration'),
			('admin', 'administration'),
			('editor', 'administration'),
			('viewer', 'administration'),
			('admin', 'default')`,
		`INSERT INTO public.auth_core__user (email, name, last_login) VALUES
			('a14-admin@autotest.local',  'A14 Admin',  '2026-08-01 10:00:00'),
			('a14-editor@autotest.local', 'A14 Editor', NULL),
			('a14-plain@autotest.local',  'A14 Plain',  '2026-08-02 11:30:00'),
			('system@centry.user',        'System',     NULL)`,
		`INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT u.id, r.id
			FROM public.auth_core__user u, public.auth_core__role r
			WHERE u.email = 'a14-admin@autotest.local'
			  AND r.name = 'admin' AND r.mode = 'administration'`,
		`INSERT INTO public.auth_core__user_role (user_id, role_id)
			SELECT u.id, r.id
			FROM public.auth_core__user u, public.auth_core__role r
			WHERE u.email = 'a14-editor@autotest.local'
			  AND r.name = 'editor' AND r.mode = 'administration'`,
	}
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatalf("seed %q: %v", statement, err)
		}
	}
}

func newAdminUsersPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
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
	if err := adminPool.Ping(ctx); err != nil {
		adminPool.Close()
		t.Fatalf("ping PostgreSQL: %v", err)
	}

	databaseName := fmt.Sprintf("elitea_admin_users_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated PostgreSQL integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		if _, dropErr := adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); dropErr != nil {
			t.Errorf("drop database after pool open failure: %v", dropErr)
		}
		adminPool.Close()
		t.Fatalf("open isolated PostgreSQL integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		// 120 s, not the old 20 s to 30 s. This DROP queues behind the
		// CREATE DATABASE calls of every package that `go test ./...` runs at
		// the same time, so the wait is server load and not a hang. Two full
		// runs failed here with "drop isolated ... database: timeout" (#409).
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated PostgreSQL integration database: %v", err)
		}
		adminPool.Close()
	})

	if _, err := pool.Exec(ctx, dbschema.AuthCoreBaselineSQLCProjection); err != nil {
		t.Fatalf("apply auth_core baseline projection: %v", err)
	}
	// A suspension revokes the account's browser sessions and native device
	// sessions in the same transaction (ADR-0025 WP3): the real migrations,
	// not a copy of them.
	for _, migration := range []string{"0117_browser_sessions.sql", "0200_browser_session_lifecycle.sql",
		"0368_browser_session_id_hash.sql", "0141_native_auth.sql",
		"0333_native_device_assembler_keys.sql",
		// ... and the person's Form sessions (ADR-0058 E10.3b).
		"0153_form_auth_state.sql", "0266_form_session_ref.sql", "0340_form_session_lifecycle.sql"} {
		file := filepath.Join("..", "..", "..", "..", "migrations", "shared", migration)
		sql, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("apply %s: %v", file, err)
		}
	}
	applySecurityAuditOutbox(t, ctx, pool)
	return pool
}

// Deleting an account removes the person from the approval ledger in the
// same transaction (issue 2484, shared 0315): every row they decided reads
// actor_kind 'erased' with no user id, the row itself stays, another
// person's rows are untouched, and a delete that rolls back erases nothing.
func TestAuthUsersDeleteErasesTheUserFromTheApprovalLedger(t *testing.T) {
	// The whole migration history: the ledger's guard (0211, 0315) is the
	// thing under test, and a hand-made table would not have it.
	pool := newPATExpiryCorpusPool(t)
	if _, err := pool.Exec(context.Background(), `
INSERT INTO public.auth_core__user (email, name) VALUES ('a14-editor@autotest.local', 'A14 Editor')`); err != nil {
		t.Fatal(err)
	}
	id := userID(t, pool, "a14-editor@autotest.local")
	other := objectids.UserIDFromTestNumber(100000)
	for i, actor := range []objectids.UserID{id, id, other} {
		if _, err := pool.Exec(context.Background(), `
INSERT INTO elitea_runtime.approval_ledger (project_id, execution_id, interrupt_id, path, phase, outcome, actor_kind, actor_user_id, audit_event_id)
VALUES ($3, 'exec-erase', $1, 'root', 'decision', 'rejected', 'user', $2, gen_random_uuid())`, "i-"+strconv.Itoa(i), actor, projectOf(3)); err != nil {
			t.Fatalf("seed ledger row: %v", err)
		}
	}
	count := func(where string, args ...any) int {
		var n int
		if err := pool.QueryRow(context.Background(),
			`SELECT count(*) FROM elitea_runtime.approval_ledger WHERE `+where, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	body := map[string]any{"action": "delete", "users": []map[string]any{{"id": id}}}
	failing := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(&recordingEraser{fail: errors.New("erasure failed")})), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, failing, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusInternalServerError {
		t.Fatalf("failing delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := count(`actor_user_id = $1`, id); got != 2 {
		t.Fatalf("a rolled-back delete erased ledger rows: %d left, want 2", got)
	}

	router := adminUsersRouter(admin.NewHandler(pool, admin.WithSignalEraser(&recordingEraser{})), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration", body); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := count(`actor_user_id = $1`, id); got != 0 {
		t.Fatalf("%d ledger row(s) still hold the deleted user's id", got)
	}
	if got := count(`actor_kind = 'erased' AND actor_user_id IS NULL AND outcome = 'rejected'`); got != 2 {
		t.Fatalf("erased rows = %d, want the 2 the person decided, kept", got)
	}
	if got := count(`actor_kind = 'user' AND actor_user_id = $1`, other); got != 1 {
		t.Fatalf("another person's ledger row changed")
	}
}

/* ── audit email erasure (ADR-0058 E11.1c, issue 2710) ───────────────────── */

// newLegacyHistoryPool is an isolated database built the way a deployment
// before the switch was: the bootstrap schema and the whole shared migration
// history, with number-keyed tables and no conversion. The tests of the chain
// forms v1 to v3 of the audit trail replay the single migrations that made them
// (0206, 0276, 0336, 0345) and so need that history; a converted database has
// them applied already and its chain is the v5 form (guide: tests of history
// stay legacy).
func newLegacyHistoryPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	const environment = "ELITEA_TEST_DATABASE_URL"
	databaseURL := testpg.DSN(os.Getenv(environment))
	if databaseURL == "" {
		t.Skipf("set %s to run the PostgreSQL service-integration test", environment)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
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

	databaseName := fmt.Sprintf("elitea_admin_history_it_%d_%d", os.Getpid(), time.Now().UnixNano())
	quotedDatabase := pgx.Identifier{databaseName}.Sanitize()
	if _, err := adminPool.Exec(ctx, "CREATE DATABASE "+quotedDatabase); err != nil {
		adminPool.Close()
		t.Fatalf("create isolated integration database: %v", err)
	}

	testConfig := adminConfig.Copy()
	testConfig.ConnConfig.Database = databaseName
	testConfig.MaxConns = 4
	pool, err := pgxpool.NewWithConfig(ctx, testConfig)
	if err != nil {
		if _, dropErr := adminPool.Exec(context.Background(), "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); dropErr != nil {
			t.Errorf("drop database after pool open failure: %v", dropErr)
		}
		adminPool.Close()
		t.Fatalf("open isolated integration database: %v", err)
	}
	t.Cleanup(func() {
		pool.Close()
		dropCtx, dropCancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer dropCancel()
		if _, err := adminPool.Exec(dropCtx, "DROP DATABASE "+quotedDatabase+" WITH (FORCE)"); err != nil {
			t.Errorf("drop isolated integration database: %v", err)
		}
		adminPool.Close()
	})

	if err := db.RunMigrations(ctx, pool); err != nil {
		t.Fatalf("apply the bootstrap schema: %v", err)
	}
	if err := migrate.New(pool, migrations.Files).ApplyShared(ctx); err != nil {
		t.Fatalf("apply shared migrations: %v", err)
	}
	return pool
}

// applyCorpusFile runs one embedded shared migration file again.
func applyCorpusFile(t *testing.T, pool *pgxpool.Pool, file string) {
	t.Helper()
	body, err := migrations.Files.ReadFile("shared/" + file)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), string(body)); err != nil {
		t.Fatalf("apply %s: %v", file, err)
	}
}

// seedAuditFormsRows writes audit rows hashed in chain form v1 (the chain
// rebuilt as it was before 0276, as internal/audit's chain tests do), then
// re-applies 0276, 0336 and 0345 and writes rows hashed in v3. Every row
// but one names the person `email` (id `person`) somewhere: as the actor,
// as the target, or inside an entity name. One row names another person
// only. Seven rows: six name the person.
func seedAuditFormsRows(t *testing.T, pool *pgxpool.Pool, person objectids.UserID, other objectids.UserID, email, otherEmail string) {
	t.Helper()
	ctx := context.Background()
	insert := func(action string, userID objectids.UserID, userEmail, entityType string, entityID objectids.UserID, entityName string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error, user_id, user_email,
                                 entity_type, entity_id, entity_name)
VALUES (now(), 'api', $1, false, $2, nullif($3, ''), nullif($4, ''), nullif($5::bigint, 0), nullif($6, ''))`,
			action, userID, userEmail, entityType, entityID, entityName); err != nil {
			t.Fatalf("insert %s: %v", action, err)
		}
	}
	applyCorpusFile(t, pool, "0206_audit_events_chain.sql")
	if _, err := pool.Exec(ctx, `DROP TABLE elitea_runtime.audit_events_chain_forms`); err != nil {
		t.Fatal(err)
	}
	insert("v1 own", person, strings.ToUpper(email[:1])+email[1:], "", objectids.UserID{}, "")
	insert("v1 target", other, otherEmail, "user", person, email)
	insert("v1 invite", other, otherEmail, "invitation", objectids.UserIDFromTestNumber(99), "invited "+email)
	insert("v1 other", other, otherEmail, "", objectids.UserID{}, "")
	for _, file := range []string{
		"0276_audit_events_chain_form_v2.sql",
		"0336_audit_events_chain_form_v3.sql",
		"0345_audit_events_erasure_and_indexes.sql",
	} {
		applyCorpusFile(t, pool, file)
	}
	insert("v2 own", person, email, "", objectids.UserID{}, "")
	insert("v3 own", person, email, "", objectids.UserID{}, "")
	insert("v3 target", other, "", "user", person, email)
}

// auditRowsNaming counts the audit rows that hold s in any text column.
func auditRowsNaming(t *testing.T, pool *pgxpool.Pool, s string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `
SELECT count(*) FROM centry.audit_events e WHERE strpos(lower(row_to_json(e)::text), lower($1)) > 0`, s).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func verifyAuditChainSQL(t *testing.T, pool *pgxpool.Pool) audit.ChainReport {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	report, err := audit.VerifyChain(ctx, tx, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

// Deleting a user leaves no audit row that holds the user's email, in rows
// of every chain form, including the rows where the user is the target, and
// the chain still verifies with the erased rows counted apart.
func TestAuthUsersDeleteErasesTheEmailFromTheAuditTrail(t *testing.T) {
	pool := newLegacyHistoryPool(t)
	ctx := context.Background()
	const (
		keep   = "a14-admin@autotest.local"
		victim = "a14-editor@autotest.local"
	)
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'A14 Admin'), ($2, 'A14 Editor')`, keep, victim); err != nil {
		t.Fatal(err)
	}
	other, person := userID(t, pool, keep), userID(t, pool, victim)
	seedAuditFormsRows(t, pool, person, other, victim, keep)
	if got := auditRowsNaming(t, pool, victim); got != 6 {
		t.Fatalf("seed: %d rows name the person, want 6", got)
	}

	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "delete", "users": []map[string]any{{"id": person}}}); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	if got := auditRowsNaming(t, pool, victim); got != 0 {
		t.Fatalf("%d audit row(s) still hold the deleted user's email", got)
	}
	// The other person's email stays on their own rows.
	if got := auditRowsNaming(t, pool, keep); got != 3 {
		t.Fatalf("the other person's email is on %d rows, want their 3 v1 rows", got)
	}
	// The rows themselves stay: the evidence is kept, the address is not.
	var rows int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM centry.audit_events`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 7 {
		t.Fatalf("%d audit rows after the delete, want all 7", rows)
	}
	// v1 own, v1 target, v1 invite, v2 own and v3 target changed what their
	// form hashes; v3 own's email was outside its hash.
	report := verifyAuditChainSQL(t, pool)
	if report.Break != nil || report.Erased != 5 || report.Checked != 2 {
		t.Fatalf("chain after the delete: %+v (break %+v), want 2 checked and 5 erased", report, report.Break)
	}
}

// An active `user` hold wins over the erasure: the account goes, the audit
// rows keep the email; releasing the last hold that names the person
// performs the erasure.
func TestAuthUsersDeleteUnderAUserHoldErasesOnRelease(t *testing.T) {
	pool := newLegacyHistoryPool(t)
	ctx := context.Background()
	const (
		keep   = "a14-admin@autotest.local"
		victim = "a14-editor@autotest.local"
	)
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'A14 Admin'), ($2, 'A14 Editor')`, keep, victim); err != nil {
		t.Fatal(err)
	}
	other, person := userID(t, pool, keep), userID(t, pool, victim)
	seedAuditFormsRows(t, pool, person, other, victim, keep)
	holds := make([]objectids.ObjectID, 2)
	for i := range holds {
		if err := pool.QueryRow(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', $1, 'litigation', $2)
RETURNING id`, person, other).Scan(&holds[i]); err != nil {
			t.Fatal(err)
		}
	}

	router := adminUsersRouter(admin.NewHandler(pool), &auth.User{ID: objectids.UserIDFromTestNumber(1).String(), UserID: objectids.UserIDFromTestNumber(1).String()})
	if recorder := adminDo(t, router, http.MethodPost, "/admin/auth_users/administration",
		map[string]any{"action": "delete", "users": []map[string]any{{"id": person}}}); recorder.Code != http.StatusOK {
		t.Fatalf("delete: status %d (body %s)", recorder.Code, recorder.Body.String())
	}
	var accounts int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.auth_core__user WHERE id = $1`, person).Scan(&accounts); err != nil {
		t.Fatal(err)
	}
	if accounts != 0 {
		t.Fatal("the held user's account was not deleted")
	}
	if got := auditRowsNaming(t, pool, victim); got != 6 {
		t.Fatalf("a hold must keep the email: %d rows name the person, want 6", got)
	}

	store := repos.NewRetentionPolicyRepo(pool)
	if _, err := store.ReleaseHold(ctx, holds[0], other, "first matter closed"); err != nil {
		t.Fatal(err)
	}
	if got := auditRowsNaming(t, pool, victim); got != 6 {
		t.Fatalf("another hold still names the person: %d rows name them, want 6", got)
	}
	if _, err := store.ReleaseHold(ctx, holds[1], other, "second matter closed"); err != nil {
		t.Fatal(err)
	}
	if got := auditRowsNaming(t, pool, victim); got != 0 {
		t.Fatalf("after the last release %d audit row(s) still hold the email", got)
	}
	var pending int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM elitea_runtime.audit_events_erasure_pending`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("%d pending erasure row(s) left after the release", pending)
	}
	if report := verifyAuditChainSQL(t, pool); report.Break != nil || report.Erased != 5 {
		t.Fatalf("chain after the deferred erasure: %+v (break %+v)", report, report.Break)
	}
}

// An account deleted the old way (by a replica on the previous release, or
// before 0345 ran) left its email on the audit rows with no pending record.
// The catch-up elitea-scheduler runs every pass erases it through the same
// path, so the chain records the erasure; a person an active `user` hold
// names is skipped; a second run finds nothing.
func TestTheErasureCatchUpErasesAnAccountDeletedTheOldWay(t *testing.T) {
	pool := newLegacyHistoryPool(t)
	ctx := context.Background()
	const (
		keep   = "a14-admin@autotest.local"
		victim = "a14-editor@autotest.local"
		held   = "a14-held@autotest.local"
	)
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'A14 Admin'), ($2, 'A14 Editor'), ($3, 'A14 Held')`,
		keep, victim, held); err != nil {
		t.Fatal(err)
	}
	other, person, heldPerson := userID(t, pool, keep), userID(t, pool, victim), userID(t, pool, held)
	seedAuditFormsRows(t, pool, person, other, victim, keep)
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error, user_id, user_email)
VALUES (now(), 'api', 'held own', false, $1, $2)`, heldPerson, held); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
INSERT INTO elitea_runtime.legal_holds (scope, user_id, reason, created_by) VALUES ('user', $1, 'litigation', $2)`,
		heldPerson, other); err != nil {
		t.Fatal(err)
	}
	// The old way: the account row goes, nothing touches the audit rows.
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = ANY($1)`, []objectids.UserID{person, heldPerson}); err != nil {
		t.Fatal(err)
	}
	if got := auditRowsNaming(t, pool, victim); got != 6 {
		t.Fatalf("seed: %d rows name the person, want 6", got)
	}

	catchUp := func(limit int) (locked bool, people int32, erased int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `SELECT locked, people, erased FROM centry.audit_events_erase_orphans($1)`, limit).
			Scan(&locked, &people, &erased); err != nil {
			t.Fatal(err)
		}
		return locked, people, erased
	}
	if locked, people, erased := catchUp(10); !locked || people != 1 || erased != 6 {
		t.Fatalf("catch-up: locked %v, people %d, erased %d; want true, 1, 6", locked, people, erased)
	}
	if got := auditRowsNaming(t, pool, victim); got != 0 {
		t.Fatalf("%d audit row(s) still hold the deleted user's email after the catch-up", got)
	}
	if got := auditRowsNaming(t, pool, keep); got != 3 {
		t.Fatalf("the other person's email is on %d rows, want their 3 v1 rows", got)
	}
	if got := auditRowsNaming(t, pool, held); got != 1 {
		t.Fatalf("a hold must keep the email: %d rows name the held person, want 1", got)
	}
	// Idempotent: nothing left to erase.
	if locked, people, erased := catchUp(10); !locked || people != 0 || erased != 0 {
		t.Fatalf("second catch-up: locked %v, people %d, erased %d; want true, 0, 0", locked, people, erased)
	}
	// The chain records the erasure the same way the account delete does.
	report := verifyAuditChainSQL(t, pool)
	if report.Break != nil || report.Erased != 5 {
		t.Fatalf("chain after the catch-up: %+v (break %+v), want 5 erased", report, report.Break)
	}

	// Another replica's pass inside the same moment does nothing.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('elitea.audit_events_erase_orphans', 0))`); err != nil {
		t.Fatal(err)
	}
	if locked, people, _ := catchUp(10); locked || people != 0 {
		t.Fatalf("contended catch-up: locked %v, people %d; want false, 0", locked, people)
	}
}

// An address re-registered after an old-way delete belongs to the new
// account: the catch-up erases the deleted person's own rows and target
// rows by id, and matches the address by value nowhere, so the new
// account's trail keeps it.
func TestTheErasureCatchUpLeavesAReRegisteredAddressAlone(t *testing.T) {
	pool := newLegacyHistoryPool(t)
	ctx := context.Background()
	const (
		keep   = "a14-admin@autotest.local"
		victim = "a14-editor@autotest.local"
	)
	if _, err := pool.Exec(ctx, `
INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'A14 Admin'), ($2, 'A14 Editor')`, keep, victim); err != nil {
		t.Fatal(err)
	}
	other, person := userID(t, pool, keep), userID(t, pool, victim)
	seedAuditFormsRows(t, pool, person, other, victim, keep)
	if _, err := pool.Exec(ctx, `DELETE FROM public.auth_core__user WHERE id = $1`, person); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO public.auth_core__user (email, name) VALUES ($1, 'A14 Newcomer')`, victim); err != nil {
		t.Fatal(err)
	}
	newcomer := userID(t, pool, victim)
	if _, err := pool.Exec(ctx, `
INSERT INTO centry.audit_events (timestamp, event_type, action, is_error, user_id, user_email)
VALUES (now(), 'api', 'newcomer own', false, $1, $2)`, newcomer, victim); err != nil {
		t.Fatal(err)
	}

	var (
		locked bool
		people int32
		erased int64
	)
	if err := pool.QueryRow(ctx, `SELECT locked, people, erased FROM centry.audit_events_erase_orphans(10)`).
		Scan(&locked, &people, &erased); err != nil {
		t.Fatal(err)
	}
	// v1 own, v2 own, v3 own by user id; v1 target and v3 target by target id.
	if !locked || people != 1 || erased != 5 {
		t.Fatalf("catch-up: locked %v, people %d, erased %d; want true, 1, 5", locked, people, erased)
	}
	// Left: the newcomer's own row and the invitation row naming the address.
	if got := auditRowsNaming(t, pool, victim); got != 2 {
		t.Fatalf("%d rows name the re-registered address, want the newcomer's row and the invitation", got)
	}
	var email *string
	if err := pool.QueryRow(ctx, `SELECT user_email FROM centry.audit_events WHERE action = 'newcomer own'`).Scan(&email); err != nil {
		t.Fatal(err)
	}
	if email == nil {
		t.Fatal("the newcomer's own row lost its address to the old account's catch-up")
	}
	if report := verifyAuditChainSQL(t, pool); report.Break != nil {
		t.Fatalf("chain after the catch-up: %+v (break %+v)", report, report.Break)
	}
}
