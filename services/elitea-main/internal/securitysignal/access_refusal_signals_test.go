package securitysignal

import (
	"context"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/accesssignal"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

func TestDeriveAuthzDeniedSignal(t *testing.T) {
	in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{
		Kind: accesssignal.KindAuthzDenied, ProjectID: objectids.ProjectIDFromTestNumber(uint64(0)), UserGUID: objectids.UserIDFromTestNumber(42),
		Route: "/api/v2/console/auth_users/{mode}", Mode: "administration",
		Permissions: []string{"admin.auth.users.view"}, Code: "permission_not_held",
		TraceID: "4bf92f3577b34da6a3ce929d0e0e4736", ClientKey: "203.0.113.7",
	})
	if !ok {
		t.Fatal("not derived")
	}
	if in.Type != TypeAuthzDenied || in.Disposition != DispositionRejected || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(0)) ||
		in.Actor != (InputActor{Type: "user", UserID: objectids.UserIDFromTestNumber(42), Role: "subject"}) || in.EventID == "" ||
		in.API != "/api/v2/console/auth_users/{mode}" || in.TraceID != "4bf92f3577b34da6a3ce929d0e0e4736" ||
		in.ClientKey != "203.0.113.7" {
		t.Fatalf("input = %+v", in)
	}
	want := []string{"mode:administration", "reason:permission_not_held", "permission:admin.auth.users.view"}
	if !slices.Equal(in.Labels, want) {
		t.Fatalf("labels = %v, want %v", in.Labels, want)
	}
	if _, drops := sanitize(withoutAPI(in)); len(drops) != 0 {
		t.Fatalf("labels fail their grammar: %v", drops)
	}
	// Two refusals are two events.
	again, _ := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, UserGUID: objectids.UserIDFromTestNumber(42)})
	if again.EventID == in.EventID {
		t.Fatal("two refusals share an event id")
	}
}

func withoutAPI(in Input) Input { in.API = ""; return in }

func TestDeriveEscalationRefusedSignal(t *testing.T) {
	in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{
		Kind: accesssignal.KindEscalationRefused, ProjectID: objectids.ProjectIDFromTestNumber(uint64(7)), UserGUID: objectids.UserIDFromTestNumber(3),
		Code: "role_permission_not_held", Role: "auditor",
		Permissions: []string{"security.signals.reidentify"},
	})
	if !ok || in.Type != TypeEscalationRefused || in.AttributeValue != "role_permission_not_held" || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(7)) {
		t.Fatalf("input = %+v", in)
	}
	want := []string{"code:role_permission_not_held", "role:auditor", "permission:security.signals.reidentify"}
	if !slices.Equal(in.Labels, want) {
		t.Fatalf("labels = %v", in.Labels)
	}
	if _, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindEscalationRefused}); ok {
		t.Fatal("an escalation refusal with no code was derived")
	}
	if _, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: "access.other"}); ok {
		t.Fatal("an unknown kind was derived")
	}
}

// The escalation severity follows the refusal code through the registry
// (ADR-0058 decision 2): high for self escalation, the reserved permission
// and self assignment; medium for every other code.
func TestEscalationSeverityFollowsTheCode(t *testing.T) {
	typ, ok := Builtin().Lookup(TypeEscalationRefused)
	if !ok {
		t.Fatal("type not registered")
	}
	want := map[string]Severity{
		"role_self_escalation": SeverityHigh, "role_permission_reserved": SeverityHigh, "role_self_assignment": SeverityHigh,
		"role_permission_not_held": SeverityMedium, "role_own_set_locked": SeverityMedium,
		"role_super_admin_required": SeverityMedium, "role_caller_unresolved": SeverityMedium, "role_set_locked": SeverityMedium,
	}
	for code, sev := range want {
		got, err := typ.DefaultSeverity(DispositionRejected, code)
		if err != nil || got != sev {
			t.Errorf("%s: severity %q (%v), want %q", code, got, err, sev)
		}
	}
}

func TestIngestKeepsOnlyARouteOfTheRoutersTable(t *testing.T) {
	router := chi.NewRouter()
	router.Get("/api/v2/console/auth_users/{mode}", func(http.ResponseWriter, *http.Request) {})
	table, err := NewRouteTable(router)
	if err != nil {
		t.Fatal(err)
	}
	ing := NewIngester(IngesterConfig{})
	if route, drops := ing.routeOf("/api/v2/console/auth_users/{mode}"); route != "" || len(drops) != 1 {
		t.Fatalf("before the table is set: %q %v, want a drop", route, drops)
	}
	ing.SetRoutes(table)
	if route, drops := ing.routeOf("/api/v2/console/auth_users/{mode}"); route != "/api/v2/console/auth_users/{mode}" || len(drops) != 0 {
		t.Fatalf("a template of the table: %q %v", route, drops)
	}
	for _, raw := range []string{"/api/v2/console/auth_users/console", "/api/v2/unknown/{id}"} {
		if route, drops := ing.routeOf(raw); route != "" || len(drops) != 1 || drops[0].Field != FieldAPI {
			t.Fatalf("%q: %q %v, want a drop of api", raw, route, drops)
		}
	}
	// An operation name is not a route: sanitize decides it.
	if route, drops := ing.routeOf("mcp.endpoint"); route != "" || drops != nil {
		t.Fatalf("operation: %q %v", route, drops)
	}
	if !RouteShaped("/api/v2/console/auth_users/{mode}") || RouteShaped("/a b") || RouteShaped("api") {
		t.Fatal("RouteShaped")
	}
}

// A refused request never waits for the buffer: with an ingester that
// never returns, 1 000 refusals of the real gate each return inside the
// handler deadline, and the overflow is counted on the authenticated budget.
func TestAuthzRefusalsNeverWaitForAStuckIngester(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(ing.block)
	b, reader := newTestBuffer(t, ing, BufferConfig{AuthenticatedBudget: MinBufferBudget, Batch: 16})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)

	var offered atomic.Int64
	sink := countingSink{inner: AccessRefusalSignals{Buffer: b}, n: &offered}
	resolver := resolverFunc(func(context.Context, auth.User, string, string) (auth.PermissionResolution, error) {
		return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(42)}, nil
	})
	router := chi.NewRouter()
	router.Use(accesssignal.Middleware(sink, nil))
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000042", UserID: "00000000-0000-0000-0000-000000000042"})))
		})
	})
	router.With(middleware.RequireCentralPermissions(resolver, auth.PermissionModeAdministration, "admin.auth.users.view")).
		Get("/api/v2/console/x", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(http.TimeoutHandler(router, 200*time.Millisecond, "deadline"))
	defer srv.Close()

	const requests = 1000
	for n := range requests {
		started := time.Now()
		resp, err := srv.Client().Get(srv.URL + "/api/v2/console/x")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("request %d: status %d (the handler deadline passed)", n, resp.StatusCode)
		}
		if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
			t.Fatalf("request %d took %v", n, elapsed)
		}
	}
	if offered.Load() != requests {
		t.Fatalf("offered %d signals, want one per refusal (%d)", offered.Load(), requests)
	}
	if got := droppedCounts(t, reader); got[DropBufferFullAuthed] == 0 || got[DropBufferFullPreAuth] != 0 {
		t.Fatalf("dropped %v: the overflow belongs to the authenticated budget", got)
	}
}

type countingSink struct {
	inner accesssignal.Sink
	n     *atomic.Int64
}

func (s countingSink) AccessRefused(r accesssignal.Refusal) {
	s.n.Add(1)
	s.inner.AccessRefused(r)
}

type resolverFunc func(context.Context, auth.User, string, string) (auth.PermissionResolution, error)

func (f resolverFunc) ResolvePermissions(ctx context.Context, u auth.User, mode, project string) (auth.PermissionResolution, error) {
	return f(ctx, u, mode, project)
}

// standingRow answers the project access query: not a member, the project
// exists.
type standingRow struct{}

func (standingRow) Scan(dest ...any) error {
	*(dest[0].(*bool)), *(dest[1].(*bool)) = false, true
	return nil
}

type standingQuerier struct{}

func (standingQuerier) QueryRow(context.Context, string, ...any) pgx.Row { return standingRow{} }

// The cross-tenant refusal of the project access gate (E2.6b) never waits
// either: the same stuck ingester, 1 000 refusals of a stranger.
func TestCrossTenantRefusalsNeverWaitForAStuckIngester(t *testing.T) {
	ing := &fakeBatchIngester{block: make(chan struct{}), entered: make(chan struct{}, 1)}
	defer close(ing.block)
	b, reader := newTestBuffer(t, ing, BufferConfig{AuthenticatedBudget: MinBufferBudget, Batch: 16})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)

	var offered atomic.Int64
	sink := countingSink{inner: AccessRefusalSignals{Buffer: b}, n: &offered}
	router := chi.NewRouter()
	router.Use(accesssignal.Middleware(sink, nil))
	router.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(auth.ContextWithUser(r.Context(), auth.User{ID: "00000000-0000-0000-0000-000000000042", UserID: "00000000-0000-0000-0000-000000000042"})))
		})
	})
	router.With(middleware.RequireProjectAccessWith(standingQuerier{})).
		Get("/api/v2/projects/{projectID}/x", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	srv := httptest.NewServer(http.TimeoutHandler(router, 200*time.Millisecond, "deadline"))
	defer srv.Close()

	const requests = 1000
	for n := range requests {
		started := time.Now()
		resp, err := srv.Client().Get(srv.URL + "/api/v2/projects/" + objectids.V4FromTestNumber[objectids.ProjectID](77).String() + "/x")
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("request %d: status %d (the handler deadline passed)", n, resp.StatusCode)
		}
		if elapsed := time.Since(started); elapsed > 200*time.Millisecond {
			t.Fatalf("request %d took %v", n, elapsed)
		}
	}
	if offered.Load() != requests {
		t.Fatalf("offered %d signals, want one per refusal (%d)", offered.Load(), requests)
	}
	if got := droppedCounts(t, reader); got[DropBufferFullAuthed] == 0 {
		t.Fatalf("dropped %v: the overflow belongs to the authenticated budget", got)
	}
}

func TestDeriveCrossTenant(t *testing.T) {
	conv := "0193a1b2-c3d4-7e5f-8a9b-000000000001"
	in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(5)),
		Check: accesssignal.CheckEntityOwner, Reason: "foreign_entity", EntityKind: accesssignal.EntityConversation,
		EntityID: conv, ClientKey: "203.0.113.7"})
	if !ok || in.Type != TypeCrossTenant || in.crossTenant == nil || in.crossTenant.key != conv ||
		in.ClientKey != "203.0.113.7" || in.Disposition != DispositionRejected {
		t.Fatalf("input %+v", in)
	}
	if !slices.Contains(in.Labels, LabelEntity+"conversation:"+conv) || !slices.Contains(in.Labels, LabelReason+"foreign_entity") {
		t.Fatalf("labels %v", in.Labels)
	}
	// CheckNone needs no check: its partition is final.
	in, ok = DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(9)), Reason: "non_member"})
	if !ok || in.crossTenant != nil || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(9)) {
		t.Fatalf("input %+v", in)
	}
	for name, r := range map[string]accesssignal.Refusal{
		"no user":         {Kind: accesssignal.KindCrossTenant, ProjectID: objectids.ProjectIDFromTestNumber(uint64(9))},
		"no project":      {Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7)},
		"entity not uuid": {Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(9)), Check: accesssignal.CheckEntityOwner, EntityKind: accesssignal.EntityConversation, EntityID: "42"},
		"unknown kind":    {Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(9)), Check: accesssignal.CheckEntityOwner, EntityKind: "attachment", EntityID: conv},
	} {
		if _, ok := DeriveAccessRefusalSignal(r); ok {
			t.Errorf("%s: derived a signal", name)
		}
	}
}

// project_inactive from a token with no resolvable user still raises its
// access.authz_denied, with an unknown actor.
func TestAnAuthzDenialWithNoUserIsStillASignal(t *testing.T) {
	in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindAuthzDenied, ProjectID: objectids.ProjectIDFromTestNumber(uint64(4)), Code: "project_inactive"})
	if !ok || in.Actor.Type != "unknown" || in.ProjectID != objectids.ProjectIDFromTestNumber(uint64(4)) || !slices.Contains(in.Labels, LabelReason+"project_inactive") {
		t.Fatalf("input %+v %v", in, ok)
	}
}

func TestRepeatedCandidatesAreOfferedOncePerWindow(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	r := newCandidateRepeats()
	r.now = func() time.Time { return now }
	candidate := func(project int64) Input {
		in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{Kind: accesssignal.KindCrossTenant, UserGUID: objectids.UserIDFromTestNumber(7), ProjectID: objectids.ProjectIDFromTestNumber(uint64(project)),
			Check: accesssignal.CheckProjectNonMember, Reason: "selector_not_entitled"})
		if !ok {
			t.Fatal("not derived")
		}
		return in
	}
	if !r.admit(candidate(9)) {
		t.Fatal("the first candidate was suppressed")
	}
	if r.admit(candidate(9)) {
		t.Fatal("a repeat inside the window was offered")
	}
	if !r.admit(candidate(10)) {
		t.Fatal("another project was suppressed")
	}
	plain := Input{Type: TypeAuthzDenied}
	if !r.admit(plain) {
		t.Fatal("a signal that is not a candidate was suppressed")
	}
	if !r.admit(plain) {
		t.Fatal("a repeated signal that is not a candidate was suppressed")
	}
	now = now.Add(crossTenantRepeatWindow)
	if !r.admit(candidate(9)) {
		t.Fatal("a candidate after the window was suppressed")
	}
	for n := range maxCandidateRepeats + 10 {
		r.admit(candidate(int64(100 + n)))
	}
	if len(r.seen) > maxCandidateRepeats {
		t.Fatalf("remembered %d candidates, bound %d", len(r.seen), maxCandidateRepeats)
	}
}

func TestDeriveAgentAdminRefused(t *testing.T) {
	refusal := accesssignal.Refusal{Kind: accesssignal.KindAgentAdminRefused, UserGUID: objectids.UserIDFromTestNumber(7), Reason: "elevation_active",
		EntityKind: accesssignal.EntityMCPClient, EntityID: "test.agent", Route: "/mcp/console"}
	in, ok := DeriveAccessRefusalSignal(refusal)
	if !ok || in.Type != TypeAgentAdminRefused || in.Disposition != DispositionBlocked || in.AttributeValue != "elevation_active" ||
		in.Actor.UserID != objectids.UserIDFromTestNumber(7) || in.Target == nil || in.Target.Type != TargetTypeMCPClient || in.Target.ID != "test.agent" ||
		in.API != "/mcp/console" || !slices.Contains(in.Labels, LabelReason+"elevation_active") {
		t.Fatalf("input %+v", in)
	}
	if BudgetOfRefusal(refusal) != BudgetAuthenticated {
		t.Fatal("the refusal of an authenticated person took the pre-authentication budget")
	}
	refusal.Reason = ""
	if _, ok := DeriveAccessRefusalSignal(refusal); ok {
		t.Fatal("a refusal without a reason became a signal")
	}
}

// The read limit of an admin MCP client is resource.rate_limited, a throttled
// signal that names the client as its target (ADR-0064 decision 5).
func TestDeriveResourceRateLimited(t *testing.T) {
	in, ok := DeriveAccessRefusalSignal(accesssignal.Refusal{
		Kind: accesssignal.KindResourceRateLimited, UserGUID: objectids.UserIDFromTestNumber(7), Reason: "rate_limited",
		EntityKind: accesssignal.EntityMCPClient, EntityID: "test.agent",
	})
	if !ok || in.Type != TypeResourceRateLimited || in.Disposition != DispositionThrottled ||
		in.Target == nil || in.Target.ID != "test.agent" || in.Target.Type != TargetTypeMCPClient ||
		!slices.Contains(in.Labels, LabelReason+"rate_limited") || in.Actor.UserID != objectids.UserIDFromTestNumber(7) {
		t.Fatalf("input = %+v", in)
	}
	if BudgetOfRefusal(accesssignal.Refusal{Kind: accesssignal.KindResourceRateLimited}) != BudgetAuthenticated {
		t.Fatal("a refusal of an authenticated person takes the authenticated budget")
	}
}

func TestDeriveAgentAdminClientAuthorized(t *testing.T) {
	authorized := accesssignal.Refusal{Kind: accesssignal.KindAgentAdminClientAuthorized, UserGUID: objectids.UserIDFromTestNumber(7), Reason: ScopeClassWrite,
		Scopes: []string{"admin:security:read", "admin:security:write"}, EntityKind: accesssignal.EntityMCPClient, EntityID: "test.agent"}
	in, ok := DeriveAccessRefusalSignal(authorized)
	if !ok || in.Type != TypeAgentAdminClientAuthorized || in.Disposition != DispositionObserved || in.AttributeValue != ScopeClassWrite ||
		in.Target == nil || in.Target.ID != "test.agent" || !slices.Contains(in.Labels, LabelScope+"admin:security:write") {
		t.Fatalf("input %+v", in)
	}
	if BudgetOfRefusal(authorized) != BudgetAuthenticated {
		t.Fatal("an approval took the pre-authentication budget")
	}
	authorized.Reason = ""
	if _, ok := DeriveAccessRefusalSignal(authorized); ok {
		t.Fatal("an approval without a class became a signal")
	}
}
