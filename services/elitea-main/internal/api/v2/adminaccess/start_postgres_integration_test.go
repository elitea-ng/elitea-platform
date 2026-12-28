package adminaccess_test

// The start and the end on PostgreSQL (ADR-0059 R2.2c, issue 2597): the
// handler over the real ledger (shared 0269, 0280), the notice outbox (0277)
// and the security audit outbox.
//
//   - a start writes the row, its `started` event and the activation notice
//     rows in one transaction, with the expiry computed at the start;
//   - with the audit appender failing, the start answers an error and no
//     elevation is active; with the mailer failing, the start succeeded and
//     the notice rows stay, unsent;
//   - a stale approval, another session of the person, and a person who lost
//     the request role since the approval are refused, and nothing is
//     written;
//   - the holder and an approver end an elevation, anyone else is refused,
//     and the next resolution of the session holds no elevated permission.

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	registry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	console "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/platformconfig"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// startRoutes mounts every elevation route on the real ledger with appender,
// gates that let every browser session through, and the clock of l.
func (l *ledgerHarness) startRoutes(t *testing.T, appender securityaudit.Appender) http.Handler {
	t.Helper()
	pass := func(next http.Handler) http.Handler { return next }
	r := chi.NewRouter()
	console.NewElevationsHandler(console.NewPostgresElevations(l.pool, appender),
		func(context.Context) (platformconfig.BreakGlassSettings, error) { return l.settings, nil },
		console.NewPostgresRoles(l.pool)).
		WithClock(func() time.Time { return l.now }).
		WithStarts(console.NewPostgresElevationStarts(l.pool, appender, registry.WriteElevationNotices),
			func() bool { return true }).
		Register(r, console.ElevationGates{Request: pass, Approve: pass, History: pass, End: pass})
	return r
}

func realAppender(t *testing.T) securityaudit.Appender {
	t.Helper()
	appender, err := securityaudit.NewPostgresAppender("elitea-main/elevation-start-test")
	if err != nil {
		t.Fatal(err)
	}
	return appender
}

// freshSession is the person's browser session, signed in a minute before
// now through OIDC, as apimw.Auth puts it on the context.
func freshSession(id objectids.UserID, ref int64, now time.Time) auth.User {
	user := sessionOf(id, ref)
	user.BrowserSessionProvider = browsersession.ProviderOIDC
	user.BrowserSessionAuthenticationProven = true
	user.BrowserSessionAuthenticatedAt = now.Add(-time.Minute)
	return user
}

func send(t *testing.T, h http.Handler, user auth.User, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
	}
	req = req.WithContext(auth.ContextWithAuthenticatedUser(req.Context(), user, auth.AuthenticationSourceSession))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// approvedBy requests an elevation for a new person with the request role
// and has approverID approve it; it answers the person, the session and the
// request id.
func (l *ledgerHarness) approvedBy(t *testing.T, h http.Handler, approverID objectids.UserID, approverRef int64) (objectids.UserID, int64, uuid.UUID) {
	t.Helper()
	person, ref := seedAccount(t, l.pool, registry.RoleEmergencyAccess)
	// The session lives around the harness clock, whichever clock it is.
	if _, err := l.pool.Exec(t.Context(), `
UPDATE elitea_auth.browser_sessions SET created_at = $2, last_seen_at = $2, expires_at = $2::timestamptz + interval '2 days'
WHERE ref = $1`, ref, l.now); err != nil {
		t.Fatal(err)
	}
	rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, "/access/elevations", validRequest)
	if rec.Code != http.StatusCreated {
		t.Fatalf("request: %d %s", rec.Code, rec.Body)
	}
	id := uuid.MustParse(decodeView(t, rec.Body.Bytes()).ID)
	rec = send(t, h, freshSession(approverID, approverRef, l.now), http.MethodPost, approvePath(id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("approve: %d %s", rec.Code, rec.Body)
	}
	return person, ref, id
}

func noticeRows(t *testing.T, pool *pgxpool.Pool, id uuid.UUID, kind string) (rows, unsent int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `
SELECT count(*), count(*) FILTER (WHERE sent_at IS NULL)
FROM elitea_auth.admin_access_notices WHERE elevation_id = $1 AND kind = $2`, id, kind).Scan(&rows, &unsent); err != nil {
		t.Fatal(err)
	}
	return rows, unsent
}

func elevatedPermissions(t *testing.T, pool *pgxpool.Pool, userID objectids.UserID, ref int64) []string {
	t.Helper()
	principal := sessionOf(userID, ref)
	resolution, err := legacyrbac.NewPostgresResolver(pool).ResolvePermissions(t.Context(), principal,
		auth.PermissionModeAdministration, "")
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	return resolution.ElevatedPermissions
}

// liveNow moves every seeded browser session to live around the wall clock
// and answers it: the resolver of R2.1b evaluates an elevation at the wall
// clock, so this test runs on it.
func liveNow(t *testing.T, pool *pgxpool.Pool) time.Time {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(t.Context(), `
UPDATE elitea_auth.browser_sessions SET last_seen_at = $1, expires_at = $1::timestamptz + interval '2 days'`, now); err != nil {
		t.Fatal(err)
	}
	return now
}

func TestTheStartAndTheEndOnPostgreSQL(t *testing.T) {
	pool := newRequestDatabase(t)
	l := &ledgerHarness{pool: pool, settings: platformconfig.DefaultBreakGlassSettings()}
	h := l.startRoutes(t, realAppender(t))
	admin, adminRef := seedAccount(t, pool, registry.RoleAdmin)
	superAdmin, superRef := seedAccount(t, pool, registry.RoleSuperAdmin)
	seedAccount(t, pool, registry.RoleSecurityAuditor)

	// The level is the approver's, and reaches the resolution of the
	// session: admin.auth.users.super_admin only at the super_admin level.
	for approverID, want := range map[objectids.UserID]struct {
		ref   int64
		level string
		super bool
	}{admin: {adminRef, registry.ElevationLevelAdmin, false}, superAdmin: {superRef, registry.ElevationLevelSuperAdmin, true}} {
		l.now = liveNow(t, pool)
		person, ref, id := l.approvedBy(t, h, approverID, want.ref)
		l.now = liveNow(t, pool)
		rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("start: %d %s", rec.Code, rec.Body)
		}
		view := decodeView(t, rec.Body.Bytes())
		if view.State != registry.ElevationStateActive || view.Level != want.level {
			t.Fatalf("started %+v, want active at %s", view, want.level)
		}
		stored, err := registry.ReadElevation(t.Context(), pool, id)
		if err != nil {
			t.Fatal(err)
		}
		if !stored.StartedAt.Equal(l.now) || !stored.ExpiresAt.Equal(l.now.Add(stored.Duration)) {
			t.Fatalf("started %s, expires %s; want the expiry computed at the start %s + %s",
				stored.StartedAt, stored.ExpiresAt, l.now, stored.Duration)
		}
		if events := routeEvents(t, pool, id.String()); len(events) != 3 || !containsAll(events[2], `"started"`) {
			t.Fatalf("events = %v, want requested, approved, started", events)
		}
		if rows, _ := noticeRows(t, pool, id, string(registry.NoticeActivation)); rows == 0 {
			t.Fatal("no activation notice row was written with the start")
		}
		elevated := elevatedPermissions(t, pool, person, ref)
		if got := slices.Contains(elevated, registry.SuperAdminPermission); got != want.super {
			t.Fatalf("level %s: super_admin in the elevated set = %v, want %v", want.level, got, want.super)
		}
		// A second start of the same request is refused.
		if rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), ""); rec.Code != http.StatusConflict {
			t.Fatalf("a second start: %d %s, want 409", rec.Code, rec.Body)
		}

		// Anyone but the holder and an approver is refused the end.
		other, otherRef := seedAccount(t, pool, registry.RoleEmergencyAccess)
		liveNow(t, pool)
		if rec := send(t, h, freshSession(other, otherRef, l.now), http.MethodPost, endPath(id), ""); rec.Code != http.StatusForbidden {
			t.Fatalf("end by another requester: %d %s, want 403", rec.Code, rec.Body)
		}
		ender, enderRef, reason := person, ref, registry.ElevationEndHolder
		if want.super {
			ender, enderRef, reason = admin, adminRef, registry.ElevationEndApprover
		}
		l.now = liveNow(t, pool)
		rec = send(t, h, freshSession(ender, enderRef, l.now), http.MethodPost, endPath(id), "")
		if rec.Code != http.StatusOK {
			t.Fatalf("end: %d %s", rec.Code, rec.Body)
		}
		ended, err := registry.ReadElevation(t.Context(), pool, id)
		if err != nil {
			t.Fatal(err)
		}
		if ended.EndReason != reason || ended.ReviewState != registry.ElevationReviewPending {
			t.Fatalf("ended with %q, review %q; want %q, review_pending", ended.EndReason, ended.ReviewState, reason)
		}
		if events := routeEvents(t, pool, id.String()); len(events) != 4 || !containsAll(events[3], `"ended"`) {
			t.Fatalf("events = %v, want an ended event last", events)
		}
		if elevated := elevatedPermissions(t, pool, person, ref); len(elevated) != 0 {
			t.Fatalf("after the end the session still resolves %v", elevated)
		}
		if rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, endPath(id), ""); rec.Code != http.StatusConflict {
			t.Fatalf("a second end: %d %s, want 409", rec.Code, rec.Body)
		}
	}
}

// The refusals of a start write nothing: a stale approval (on the test
// clock), another session of the person, and a person who lost the request
// role after the approval.
func TestARefusedStartWritesNothing(t *testing.T) {
	pool := newRequestDatabase(t)
	l := &ledgerHarness{pool: pool, now: ledgerClock.Add(time.Minute), settings: platformconfig.DefaultBreakGlassSettings()}
	h := l.startRoutes(t, realAppender(t))
	admin, adminRef := seedAccount(t, pool, registry.RoleAdmin)

	unstarted := func(id uuid.UUID, events int) {
		t.Helper()
		stored, err := registry.ReadElevation(t.Context(), pool, id)
		if err != nil {
			t.Fatal(err)
		}
		if !stored.StartedAt.IsZero() {
			t.Fatal("a refused start started the elevation")
		}
		if got := routeEvents(t, pool, id.String()); len(got) != events {
			t.Fatalf("events = %v, want %d", got, events)
		}
		if rows, _ := noticeRows(t, pool, id, string(registry.NoticeActivation)); rows != 0 {
			t.Fatal("a refused start wrote activation notices")
		}
	}

	// A stale approval: the request lifetime after the decision has passed.
	person, ref, id := l.approvedBy(t, h, admin, adminRef)
	l.now = l.now.Add(l.settings.RequestLifetime)
	rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), "")
	if rec.Code != http.StatusGone || refusalCode(t, rec) != console.CodeElevationApprovalExpired {
		t.Fatalf("a stale approval: %d %s, want 410 %s", rec.Code, rec.Body, console.CodeElevationApprovalExpired)
	}
	unstarted(id, 2)

	// Another session of the same person.
	person, _, id = l.approvedBy(t, h, admin, adminRef)
	var otherRef int64
	if err := pool.QueryRow(t.Context(), `
INSERT INTO elitea_auth.browser_sessions (id, user_id, provider, created_at, last_seen_at, expires_at, idle_timeout_seconds)
VALUES ($1, $2, 'oidc', $3::timestamptz, $3::timestamptz, $3::timestamptz + interval '2 days', 0)
RETURNING ref`, uuid.New().String(), person, l.now).Scan(&otherRef); err != nil {
		t.Fatal(err)
	}
	rec = send(t, h, freshSession(person, otherRef, l.now), http.MethodPost, startPath(id), "")
	if rec.Code != http.StatusForbidden || refusalCode(t, rec) != console.CodeElevationOtherSession {
		t.Fatalf("another session: %d %s, want 403 %s", rec.Code, rec.Body, console.CodeElevationOtherSession)
	}
	unstarted(id, 2)

	// The request role taken away after the approval.
	person, ref, id = l.approvedBy(t, h, admin, adminRef)
	if _, err := pool.Exec(t.Context(), `DELETE FROM public.auth_core__user_role WHERE user_id = $1`, person); err != nil {
		t.Fatal(err)
	}
	rec = send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), "")
	if rec.Code != http.StatusForbidden || refusalCode(t, rec) != console.CodeElevationRequesterNotEligible {
		t.Fatalf("the request role removed: %d %s, want 403 %s", rec.Code, rec.Body, console.CodeElevationRequesterNotEligible)
	}
	unstarted(id, 2)

	// A self-approved request (approval off at its request time) and
	// approval switched back on before the start: no one approved it, so it
	// cannot start. With approval still off, the same kind of request starts.
	l.settings.ApprovalRequested = false
	l.settings.ApprovalOffEffectiveFrom = l.now.Add(-time.Hour)
	selfApproved := func() (objectids.UserID, int64, uuid.UUID) {
		t.Helper()
		person, ref := seedAccount(t, pool, registry.RoleEmergencyAccess)
		if _, err := pool.Exec(t.Context(), `
UPDATE elitea_auth.browser_sessions SET created_at = $2, last_seen_at = $2, expires_at = $2::timestamptz + interval '2 days'
WHERE ref = $1`, ref, l.now); err != nil {
			t.Fatal(err)
		}
		rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, "/access/elevations", validRequest)
		if rec.Code != http.StatusCreated {
			t.Fatalf("self request: %d %s", rec.Code, rec.Body)
		}
		return person, ref, uuid.MustParse(decodeView(t, rec.Body.Bytes()).ID)
	}
	person, ref, id = selfApproved()
	events := len(routeEvents(t, pool, id.String()))
	l.settings.ApprovalRequested = true
	rec = send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), "")
	if rec.Code != http.StatusConflict || refusalCode(t, rec) != console.CodeElevationNotApproved {
		t.Fatalf("a self-approved request after approval came back on: %d %s, want 409 %s",
			rec.Code, rec.Body, console.CodeElevationNotApproved)
	}
	unstarted(id, events)

	l.settings.ApprovalRequested = false
	person, ref, id = selfApproved()
	rec = send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), "")
	if rec.Code != http.StatusOK {
		t.Fatalf("a self-approved request with approval still off: %d %s, want 200", rec.Code, rec.Body)
	}
}

// With the audit appender failing, the start answers an error and no
// elevation is active. With the mailer failing, the start succeeded and the
// notice rows stay, unsent, for the next pass.
func TestTheStartFailsClosedOnAuditAndNotOnTheMailer(t *testing.T) {
	pool := newRequestDatabase(t)
	l := &ledgerHarness{pool: pool, now: ledgerClock.Add(time.Minute), settings: platformconfig.DefaultBreakGlassSettings()}
	h := l.startRoutes(t, realAppender(t))
	admin, adminRef := seedAccount(t, pool, registry.RoleAdmin)

	person, ref, id := l.approvedBy(t, h, admin, adminRef)
	failing := l.startRoutes(t, securityaudit.FailingAppender{Err: errors.New("the audit store is down")})
	if rec := send(t, failing, freshSession(person, ref, l.now), http.MethodPost, startPath(id), ""); rec.Code/100 != 5 {
		t.Fatalf("with the appender failing: %d %s, want a server error", rec.Code, rec.Body)
	}
	stored, err := registry.ReadElevation(t.Context(), pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.StartedAt.IsZero() || stored.ActiveAt(l.now) {
		t.Fatal("the start committed without its event")
	}
	if rows, _ := noticeRows(t, pool, id, string(registry.NoticeActivation)); rows != 0 {
		t.Fatal("the start wrote notice rows without its event")
	}

	// The same request starts once the appender works.
	if rec := send(t, h, freshSession(person, ref, l.now), http.MethodPost, startPath(id), ""); rec.Code != http.StatusOK {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	sender, err := registry.NewNoticeSender(pool, failingMailer{}, "https://elitea.example", func() time.Time { return l.now })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sender.Pass(t.Context()); err != nil {
		t.Fatalf("a pass with the mailer failing: %v", err)
	}
	stored, err = registry.ReadElevation(t.Context(), pool, id)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.ActiveAt(l.now) {
		t.Fatal("the mailer failure touched the elevation")
	}
	rows, unsent := noticeRows(t, pool, id, string(registry.NoticeActivation))
	if rows == 0 || unsent != rows {
		t.Fatalf("activation notices %d, unsent %d; want every row kept unsent", rows, unsent)
	}
}

type failingMailer struct{}

func (failingMailer) Configured(context.Context) bool { return true }
func (failingMailer) SendAccessNotice(context.Context, registry.Notice) error {
	return errors.New("the mailer is down")
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
