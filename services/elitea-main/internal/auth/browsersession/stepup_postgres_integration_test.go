package browsersession

// The step-up of a session (issue 2597) on the real table and the security
// audit outbox. See stepup.go for the rules.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

type refusingStepUpAppender struct{}

func (refusingStepUpAppender) Append(context.Context, pgx.Tx, securityaudit.SecurityEvent) error {
	return errors.New("the security audit outbox is unavailable")
}

type stepUpFixture struct {
	manager *Manager
	store   *PostgresStore
	dial    *clock
	cookie  string
	session Session
}

func newStepUpFixture(t *testing.T) stepUpFixture {
	t.Helper()
	dial := &clock{now: time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)}
	store, err := NewPostgresStore(newBrowserSessionPool(t))
	if err != nil {
		t.Fatal(err)
	}
	manager, err := NewManager(store, Policy{IdleTimeout: time.Hour, AbsoluteLifetime: 8 * time.Hour}, WithClock(dial.Now))
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := manager.Create(t.Context(), NewSession{
		UserID: objectids.UserIDFromTestNumber(42), Email: "owner@example.test", Provider: ProviderOIDC,
		AuthenticatedAt: dial.now.Add(-time.Minute), AuthenticationProven: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := manager.Validate(t.Context(), cookie)
	if err != nil {
		t.Fatal(err)
	}
	return stepUpFixture{manager: manager, store: store, dial: dial, cookie: cookie, session: session}
}

func (f stepUpFixture) fresh(at time.Time) NewSession {
	return NewSession{UserID: objectids.UserIDFromTestNumber(42), Email: "owner@example.test", Provider: ProviderOIDC,
		AuthenticatedAt: at, AuthenticationProven: true}
}

func stepUpEvents(t *testing.T, store *PostgresStore) int {
	t.Helper()
	var n int
	if err := store.pool.QueryRow(t.Context(), `
SELECT count(*) FROM elitea_runtime.security_audit_outbox
WHERE event_type = $1 AND event -> 'data' ->> 'action' = 'admin.access.session_reauthenticated'`,
		string(securityaudit.TypeAdminAccessChanged)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestAStepUpRenewsTheSessionInPlace(t *testing.T) {
	f := newStepUpFixture(t)
	ctx := t.Context()
	f.dial.now = f.dial.now.Add(30 * time.Minute)
	at := f.dial.now.Add(-10 * time.Second)

	value, lifetime, ok, err := f.manager.StepUpCookie(ctx, f.cookie, f.session.Ref, f.fresh(at))
	if err != nil || !ok {
		t.Fatalf("step-up: ok %v, err %v", ok, err)
	}
	if value == f.cookie {
		t.Fatal("the cookie value was not replaced")
	}
	if want := f.session.ExpiresAt.Sub(f.dial.now); lifetime != want {
		t.Fatalf("lifetime %s, want the remaining %s: the absolute expiry must not move", lifetime, want)
	}
	if _, err := f.manager.Validate(ctx, f.cookie); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the old cookie still names a session: %v", err)
	}
	renewed, err := f.manager.Validate(ctx, value)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.Ref != f.session.Ref || renewed.UserID != objectids.UserIDFromTestNumber(42) || !renewed.ExpiresAt.Equal(f.session.ExpiresAt) ||
		renewed.IdleTimeout != f.session.IdleTimeout || !renewed.CreatedAt.Equal(f.session.CreatedAt) {
		t.Fatalf("renewed %+v, want the same session as %+v", renewed, f.session)
	}
	if !renewed.AuthenticatedAt.Equal(at) || !renewed.AuthenticationProven {
		t.Fatalf("authenticated at %s (proven %v), want %s", renewed.AuthenticatedAt, renewed.AuthenticationProven, at)
	}
	if n := stepUpEvents(t, f.store); n != 1 {
		t.Fatalf("%d session_reauthenticated events, want 1", n)
	}
	// The same proof again renews nothing: it is no newer authentication.
	if _, _, ok, err := f.manager.StepUpCookie(ctx, value, f.session.Ref, f.fresh(at)); ok || err != nil {
		t.Fatalf("a repeated proof: ok %v, err %v", ok, err)
	}
}

func TestOnlyTheBoundLiveSessionOfThePersonIsSteppedUp(t *testing.T) {
	f := newStepUpFixture(t)
	ctx := t.Context()
	f.dial.now = f.dial.now.Add(5 * time.Minute)
	at := f.dial.now.Add(-time.Second)
	other := f.fresh(at)
	other.UserID = objectids.UserIDFromTestNumber(43)
	saml := f.fresh(at)
	saml.Provider = ProviderSAML
	unproven := f.fresh(at)
	unproven.AuthenticationProven = false
	unknown := f.fresh(at)
	unknown.AuthenticationTimeUnknown = true
	older := f.fresh(f.session.AuthenticatedAt.Add(-time.Minute))
	// The provider repeats the session's own auth_time, and the callback's
	// clock-skew reading moved it forward: the statement, not the reading,
	// is compared, so this proves no new authentication.
	skewed := f.fresh(f.session.AuthenticatedAt.Add(30 * time.Second))
	skewed.StatedAuthenticatedAt = f.session.AuthenticatedAt
	for name, c := range map[string]struct {
		cookie  string
		ref     int64
		request NewSession
	}{
		"another reference":         {f.cookie, f.session.Ref + 1, f.fresh(at)},
		"no reference":              {f.cookie, 0, f.fresh(at)},
		"no cookie":                 {"", f.session.Ref, f.fresh(at)},
		"an unknown cookie":         {CookieValue("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"), f.session.Ref, f.fresh(at)},
		"another person":            {f.cookie, f.session.Ref, other},
		"another plane":             {f.cookie, f.session.Ref, saml},
		"an unproven time":          {f.cookie, f.session.Ref, unproven},
		"an unknown time":           {f.cookie, f.session.Ref, unknown},
		"no newer authentication":   {f.cookie, f.session.Ref, older},
		"a repeat read by the skew": {f.cookie, f.session.Ref, skewed},
	} {
		if _, _, ok, err := f.manager.StepUpCookie(ctx, c.cookie, c.ref, c.request); ok || err != nil {
			t.Errorf("%s: ok %v, err %v; want no step-up", name, ok, err)
		}
	}
	if _, err := f.manager.Validate(ctx, f.cookie); err != nil {
		t.Fatalf("a refused step-up touched the session: %v", err)
	}

	// An expired session is not renewed.
	f.dial.now = f.session.ExpiresAt.Add(time.Second)
	if _, _, ok, err := f.manager.StepUpCookie(ctx, f.cookie, f.session.Ref, f.fresh(f.dial.now.Add(-time.Second))); ok || err != nil {
		t.Fatalf("an expired session: ok %v, err %v", ok, err)
	}
	// A revoked session is not renewed.
	g := newStepUpFixture(t)
	if err := g.manager.Revoke(ctx, g.cookie); err != nil {
		t.Fatal(err)
	}
	g.dial.now = g.dial.now.Add(time.Minute)
	if _, _, ok, err := g.manager.StepUpCookie(ctx, g.cookie, g.session.Ref, g.fresh(g.dial.now)); ok || err != nil {
		t.Fatalf("a revoked session: ok %v, err %v", ok, err)
	}
	if n := stepUpEvents(t, f.store) + stepUpEvents(t, g.store); n != 0 {
		t.Fatalf("%d events of refused step-ups", n)
	}
}

func TestAStepUpWhoseEventFailsChangesNothing(t *testing.T) {
	f := newStepUpFixture(t)
	f.store.stepUpAppender = refusingStepUpAppender{}
	f.dial.now = f.dial.now.Add(time.Minute)
	if _, _, ok, err := f.manager.StepUpCookie(t.Context(), f.cookie, f.session.Ref, f.fresh(f.dial.now)); ok || err == nil {
		t.Fatalf("with the event failing: ok %v, err %v; want an error", ok, err)
	}
	session, err := f.manager.Validate(t.Context(), f.cookie)
	if err != nil {
		t.Fatalf("the old cookie stopped working: %v", err)
	}
	if !session.AuthenticatedAt.Equal(f.session.AuthenticatedAt) {
		t.Fatal("the authentication time moved without its event")
	}
}
