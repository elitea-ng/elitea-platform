package legacyrbac_test

// What one request reads, counted (#4849). The permission gates of a project
// route each resolved the caller's permissions: the user row, the project row
// and the project's grants, three reads every time. With a request scope in
// the context the first answer is kept for the rest of the request.
//
// The reads are counted through the store the resolver reads from, against a
// real PostgreSQL.

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/reqscope"
)

const scopeProject = "00000000-0000-0000-0000-000000000001"

type countedStore struct {
	pool  *pgxpool.Pool
	reads atomic.Int64
}

func (s *countedStore) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	s.reads.Add(1)
	return s.pool.Query(ctx, sql, args...)
}

func (s *countedStore) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	s.reads.Add(1)
	return s.pool.QueryRow(ctx, sql, args...)
}

func memberOf(n uint64) auth.User {
	id := objectids.UserIDFromTestNumber(n).String()
	return auth.User{ID: id, UserID: id}
}

func resolveThrice(t *testing.T, ctx context.Context, resolver *legacyrbac.PostgresResolver, user auth.User) {
	t.Helper()
	for range 3 {
		resolution, err := resolver.ResolvePermissions(ctx, user, auth.PermissionModeDefault, scopeProject)
		if err != nil {
			t.Fatal(err)
		}
		if len(resolution.Permissions) != 1 || resolution.Permissions[0] != "models.project_context.view" {
			t.Fatalf("permissions = %v", resolution.Permissions)
		}
	}
}

func TestRequestScopeReadsTheProjectPermissionsOncePerRequest(t *testing.T) {
	pool := newGrantPool(t)
	seedFreshDatabaseShape(t, pool)
	applyGrant(t, pool)

	// Before: no scope in the context, three gates, nine reads (user row,
	// project row, grants, each time).
	unscoped := &countedStore{pool: pool}
	resolveThrice(t, context.Background(), legacyrbac.NewRequestScopedResolverForTest(unscoped, true), memberOf(1))
	if got := unscoped.reads.Load(); got != 9 {
		t.Fatalf("without a scope: %d reads for three gates, want 9", got)
	}

	// After: one request, three gates, three reads.
	scoped := &countedStore{pool: pool}
	ctx := reqscope.With(context.Background(), http.MethodGet)
	resolveThrice(t, ctx, legacyrbac.NewRequestScopedResolverForTest(scoped, true), memberOf(1))
	if got := scoped.reads.Load(); got != 3 {
		t.Fatalf("with a request scope: %d reads for three gates, want 3", got)
	}

	// The user row the principal validator read a moment ago is not read
	// again: two reads for the first gate (project row, grants).
	validated := &countedStore{pool: pool}
	ctx = reqscope.With(context.Background(), http.MethodGet)
	reqscope.MarkUserActive(ctx, memberOf(1).UserID)
	resolveThrice(t, ctx, legacyrbac.NewRequestScopedResolverForTest(validated, true), memberOf(1))
	if got := validated.reads.Load(); got != 2 {
		t.Fatalf("with the user already validated: %d reads, want 2", got)
	}
}

// A new request starts empty, a write never reuses a read, and a resolver that
// is not the pool-backed one never does either.
func TestRequestScopeIsPerRequestAndNeverForWrites(t *testing.T) {
	pool := newGrantPool(t)
	seedFreshDatabaseShape(t, pool)
	applyGrant(t, pool)

	store := &countedStore{pool: pool}
	resolver := legacyrbac.NewRequestScopedResolverForTest(store, true)
	for range 2 { // two requests: nothing carries over
		resolveThrice(t, reqscope.With(context.Background(), http.MethodGet), resolver, memberOf(1))
	}
	if got := store.reads.Load(); got != 6 {
		t.Fatalf("two requests: %d reads, want 6 (3 each)", got)
	}

	store.reads.Store(0)
	resolveThrice(t, reqscope.With(context.Background(), http.MethodPost), resolver, memberOf(1))
	if got := store.reads.Load(); got != 9 {
		t.Fatalf("a POST request: %d reads, want 9 (a write never reuses)", got)
	}

	store.reads.Store(0)
	notScoped := legacyrbac.NewRequestScopedResolverForTest(store, false)
	resolveThrice(t, reqscope.With(context.Background(), http.MethodGet), notScoped, memberOf(1))
	if got := store.reads.Load(); got != 9 {
		t.Fatalf("a resolver that is not request-scoped: %d reads, want 9", got)
	}
}

// Another caller, another project or another mode never share an answer, and
// a refusal is never kept.
func TestRequestScopeNeverSharesAnAnswerAcrossCallersProjectsOrRefusals(t *testing.T) {
	pool := newGrantPool(t)
	seedFreshDatabaseShape(t, pool)
	applyGrant(t, pool)
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO public.auth_core__user (id, email, name) VALUES ('00000000-0000-0000-0000-000000000002', 'out@example.com', 'Out')`); err != nil {
		t.Fatal(err)
	}
	resolver := legacyrbac.NewRequestScopedResolverForTest(&countedStore{pool: pool}, true)
	ctx := reqscope.With(context.Background(), http.MethodGet)

	member, err := resolver.ResolvePermissions(ctx, memberOf(1), auth.PermissionModeDefault, scopeProject)
	if err != nil || len(member.Permissions) != 1 {
		t.Fatalf("member: %v %v", member.Permissions, err)
	}
	outsider, err := resolver.ResolvePermissions(ctx, memberOf(2), auth.PermissionModeDefault, scopeProject)
	if err != nil || len(outsider.Permissions) != 0 {
		t.Fatalf("a second caller in the same request got the first caller's permissions: %v %v", outsider.Permissions, err)
	}
	// A project that does not exist is refused, and stays refused on the
	// second ask (a refusal is not stored).
	for range 2 {
		if _, err := resolver.ResolvePermissions(ctx, memberOf(1), auth.PermissionModeDefault, "00000000-0000-0000-0000-0000000000ff"); err == nil {
			t.Fatal("an unknown project resolved")
		}
	}
	// A mutated answer is nobody else's.
	first, _ := resolver.ResolvePermissions(ctx, memberOf(1), auth.PermissionModeDefault, scopeProject)
	first.Permissions[0] = "changed.by.a.gate"
	second, _ := resolver.ResolvePermissions(ctx, memberOf(1), auth.PermissionModeDefault, scopeProject)
	if second.Permissions[0] != "models.project_context.view" {
		t.Fatalf("a gate's change to its answer reached the next gate: %v", second.Permissions)
	}
}
