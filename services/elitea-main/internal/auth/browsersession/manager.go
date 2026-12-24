package browsersession

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Store is the persistence this package needs, declared at the consumer.
//
// PostgresStore is the only implementation. The interface exists so the
// middleware and handler tests can drive create/validate/expire/revoke without
// a database, which is what makes the touch throttle testable at all.
type Store interface {
	Insert(ctx context.Context, session Session) error
	Get(ctx context.Context, id string) (Session, error)
	Touch(ctx context.Context, id string, seenAt time.Time) error
	Revoke(ctx context.Context, id string, revokedAt time.Time) error
	RevokeAllForUser(ctx context.Context, userID objectids.UserID, revokedAt time.Time) (int64, error)
}

// EndMarker is the optional store write that stamps a session ended
// (ended_at, end_reason) the first time it is found past a deadline.
// PostgresStore implements it; a store that does not leaves the stamp to
// the sweep.
type EndMarker interface {
	MarkEnded(ctx context.Context, id, reason string, endedAt time.Time) error
}

// BoundsSource answers the administrator's session policy (the
// session_policy Configuration section). An error before any good read
// fails the call that needed it: a bound that cannot be read is not
// treated as "no bound".
type BoundsSource interface {
	SessionBounds(ctx context.Context) (Bounds, error)
}

// BoundsFunc adapts a function to BoundsSource.
type BoundsFunc func(ctx context.Context) (Bounds, error)

// SessionBounds calls f.
func (f BoundsFunc) SessionBounds(ctx context.Context) (Bounds, error) { return f(ctx) }

// TouchInterval is the smallest gap between two writes of last_seen_at.
//
// WITHOUT IT EVERY AUTHENTICATED REQUEST IS A WRITE. The SPA issues tens of
// requests per screen and polls in the background, so a per-request UPDATE
// would put the whole browser traffic of the deployment onto one row per user
// and would make an idle timeout cost more than the feature is worth. A minute
// is far below the shortest idle window an operator would configure, so the
// coarser clock cannot expire a session that is in use.
const TouchInterval = time.Minute

// Manager is the whole lifecycle: mint, validate, touch, revoke.
//
// A nil *Manager is a working "no server sessions" value on every method, so a
// composition that could not build one needs no branch at the call site. That
// matters because the same handlers serve deployments with and without a pool.
type Manager struct {
	store  Store
	policy Policy
	bounds BoundsSource
	now    func() time.Time
	logger *slog.Logger
}

// NewManager builds the manager. A nil store is refused rather than tolerated:
// a manager that cannot persist would mint cookies that authenticate nobody.
func NewManager(store Store, policy Policy, options ...ManagerOption) (*Manager, error) {
	if store == nil {
		return nil, errors.New("browsersession: a store is required")
	}
	if policy.AbsoluteLifetime <= 0 {
		policy.AbsoluteLifetime = DefaultAbsoluteLifetime
	}
	manager := &Manager{store: store, policy: policy, now: time.Now, logger: slog.Default()}
	for _, option := range options {
		option(manager)
	}
	return manager, nil
}

// ManagerOption configures a Manager at construction.
type ManagerOption func(*Manager)

// WithClock replaces the clock. Only a test uses it; expiry and the touch
// throttle are both clock behaviour and cannot be proved against time.Now.
func WithClock(now func() time.Time) ManagerOption {
	return func(m *Manager) {
		if now != nil {
			m.now = now
		}
	}
}

// WithBounds holds every session to the administrator's session policy.
// Without it only the per-row lifetimes apply.
func WithBounds(source BoundsSource) ManagerOption {
	return func(m *Manager) {
		if source != nil {
			m.bounds = source
		}
	}
}

// Bounds reads the administrator's session policy. Nil and an unbounded
// manager answer no bounds.
func (m *Manager) Bounds(ctx context.Context) (Bounds, error) {
	if m == nil || m.bounds == nil {
		return Bounds{}, nil
	}
	return m.bounds.SessionBounds(ctx)
}

// WithLogger replaces the logger.
func WithLogger(logger *slog.Logger) ManagerOption {
	return func(m *Manager) {
		if logger != nil {
			m.logger = logger
		}
	}
}

// Policy reports the lifetimes this manager stamps. Nil answers the zero
// policy, which is what "no server sessions" means.
func (m *Manager) Policy() Policy {
	if m == nil {
		return Policy{}
	}
	return m.policy
}

// NewSession is what a login plane knows at the moment it signs somebody in.
type NewSession struct {
	UserID               objectids.UserID
	Email                string
	Provider             string
	ProviderSessionIndex string
	// IdentityProvider is the provider_key of the configured identity
	// provider row (elitea_auth.identity_providers) an OIDC or SAML sign-in
	// went through, named on the lifecycle audit rows as idp=<key> (shared
	// 0314, ADR-0058 E10.3). Empty for a Form sign-in and for a provider
	// configured by environment variables. A value that is not in the key
	// form is not stored.
	IdentityProvider string
	// AuthenticatedAt is when the identity provider last authenticated the
	// person (the OIDC auth_time). Zero means "now": the sign-in itself is the
	// authentication. A value after the manager's clock is taken as now, so a
	// provider clock ahead of this one cannot stamp a session fresh for
	// longer than it is.
	AuthenticatedAt time.Time
	// AuthenticationTimeUnknown records NO authentication time (NULL): the
	// plane cannot say when the person last authenticated (an OIDC id_token
	// without auth_time). Such a session never satisfies the
	// recent-authentication check. AuthenticatedAt is then ignored.
	AuthenticationTimeUnknown bool
	// AuthenticationProven says the recorded time is PROOF of an
	// authentication, not merely the moment of the sign-in (shared 0264,
	// ADR-0059 R1.10b): an OIDC id_token's auth_time, or a SAML
	// AuthnInstant answering a request that carried ForceAuthn. Only a
	// proven row satisfies the recent-authentication check. It is ignored
	// when AuthenticationTimeUnknown is set.
	AuthenticationProven bool
	// StatedAuthenticatedAt is the authentication time AS THE PROVIDER
	// STATED IT, before any clock-skew reading moved it (AuthenticatedAt can
	// be shifted forward by the skew; see checkAuthenticationInstant in
	// internal/api/v2/auth). A step-up compares this value with the
	// session's stored time, so a repeated old statement admitted by the
	// skew alone proves no new authentication. Zero means AuthenticatedAt.
	StatedAuthenticatedAt time.Time
}

// Create writes one session row and returns the COOKIE VALUE for it.
//
// It returns the cookie value rather than the identifier so that no caller has
// to remember the prefix. Four handlers set this cookie; four spellings of the
// same concatenation is how one of them would end up writing a value the
// reader refuses.
func (m *Manager) Create(ctx context.Context, request NewSession) (string, error) {
	value, _, err := m.CreateCookie(ctx, request)
	return value, err
}

// CreateCookie is Create that also answers the absolute lifetime the row
// was stamped with, which is the cookie's MaxAge. The lifetimes are the
// deployment's policy clamped to the administrator's session policy
// (Bounds.Clamp): a maximum set there shortens a new session, and an idle
// timeout of 0 becomes the maximum idle timeout.
func (m *Manager) CreateCookie(ctx context.Context, request NewSession) (string, time.Duration, error) {
	if m == nil {
		return "", 0, errors.New("browsersession: no manager is configured")
	}
	if !request.UserID.Valid() {
		return "", 0, errors.New("browsersession: the user id is invalid")
	}
	switch request.Provider {
	case ProviderOIDC, ProviderSAML, ProviderForm:
	default:
		return "", 0, fmt.Errorf("browsersession: provider %q is not one this store accepts", request.Provider)
	}
	bounds, err := m.Bounds(ctx)
	if err != nil {
		return "", 0, fmt.Errorf("browsersession: read the session policy: %w", err)
	}
	idle, lifetime := bounds.Clamp(m.policy.IdleTimeout, m.policy.AbsoluteLifetime)

	id, err := NewID()
	if err != nil {
		return "", 0, err
	}
	now := m.now().UTC()
	authenticatedAt := now
	switch {
	case request.AuthenticationTimeUnknown:
		authenticatedAt = time.Time{}
	case !request.AuthenticatedAt.IsZero() && request.AuthenticatedAt.Before(now):
		authenticatedAt = request.AuthenticatedAt.UTC()
	}
	identityProvider := IdentityProviderKey(request.IdentityProvider)
	if identityProvider == "" && request.IdentityProvider != "" {
		// A stored provider key from before keys were normalised, or longer
		// than the column admits: the session and its audit rows name the
		// plane only. Said once per sign-in so an operator can find why one
		// provider's rows carry no idp=; the key itself is not logged.
		m.logger.WarnContext(ctx, "browser session records no identity provider: the provider key is not in the key form",
			"provider", request.Provider, "key_length", len(request.IdentityProvider))
	}
	session := Session{
		ID:                   id,
		UserID:               request.UserID,
		Email:                request.Email,
		Provider:             request.Provider,
		ProviderSessionIndex: request.ProviderSessionIndex,
		IdentityProvider:     identityProvider,
		CreatedAt:            now,
		AuthenticatedAt:      authenticatedAt,
		AuthenticationProven: request.AuthenticationProven && !authenticatedAt.IsZero(),
		LastSeenAt:           now,
		ExpiresAt:            now.Add(lifetime),
		IdleTimeout:          idle,
	}
	if err := m.store.Insert(ctx, session); err != nil {
		return "", 0, err
	}
	m.logger.InfoContext(ctx, "browser session created",
		"user_id", request.UserID, "provider", request.Provider,
		"expires_at", session.ExpiresAt, "idle_timeout", idle)
	return CookieValue(id), lifetime, nil
}

// Validate answers the session a cookie value names, and touches it.
//
// THE TOUCH IS BEST EFFORT. It moves last_seen_at, which is the idle clock, and
// a write that fails must not refuse a caller whose session is valid: the row
// was READ successfully, so the answer about the caller is already known. The
// failure is logged and the request proceeds; the worst case is that a session
// in continuous use expires on its idle window, which is a sign-out, not an
// unsafe admission.
//
// It returns ErrNotFound for a value that is not a server-side identifier at
// all, so a caller that already chose this reader cannot be told "malformed"
// for a cookie it decided to bring here.
func (m *Manager) Validate(ctx context.Context, cookieValue string) (Session, error) {
	if m == nil {
		return Session{}, ErrNotFound
	}
	id, err := ParseCookieValue(cookieValue)
	if err != nil {
		return Session{}, err
	}
	session, err := m.store.Get(ctx, id)
	if err != nil {
		return Session{}, err
	}
	if session.Provider == ProviderSealed {
		// A sealed session authenticates through its own cookie only
		// (ValidateSealed). Its identifier in the ordinary cookie is no
		// credential at all, so it reads as a session that does not exist.
		return Session{}, ErrNotFound
	}
	return m.usable(ctx, id, session)
}

// usable holds a session that was read to its deadlines, and touches it.
func (m *Manager) usable(ctx context.Context, id string, session Session) (Session, error) {
	bounds, err := m.Bounds(ctx)
	if err != nil {
		return Session{}, fmt.Errorf("browsersession: read the session policy: %w", err)
	}
	now := m.now().UTC()
	if err := session.UsableUnder(now, bounds); err != nil {
		if errors.Is(err, ErrExpired) || errors.Is(err, ErrIdle) {
			m.markEnded(ctx, session, bounds)
		}
		return Session{}, err
	}
	if now.Sub(session.LastSeenAt) >= TouchInterval {
		if touchErr := m.store.Touch(ctx, id, now); touchErr != nil {
			m.logger.WarnContext(ctx, "browser session last_seen_at was not updated",
				"user_id", session.UserID, "err", touchErr)
		} else {
			session.LastSeenAt = now
		}
	}
	return session, nil
}

// markEnded stamps the session ended at its deadline, once. It is best
// effort for the reason the touch is: the caller is refused either way, and
// the sweep stamps a row this write missed.
func (m *Manager) markEnded(ctx context.Context, session Session, bounds Bounds) {
	if session.EndedAt != nil {
		return
	}
	marker, ok := m.store.(EndMarker)
	if !ok {
		return
	}
	endedAt, reason := session.Deadline(bounds)
	if err := marker.MarkEnded(ctx, session.ID, reason, endedAt); err != nil {
		m.logger.WarnContext(ctx, "browser session end was not recorded",
			"user_id", session.UserID, "session_ref", session.Ref, "err", err)
	}
}

// User is the principal a validated session names.
//
// It carries no permission and no token id. apimw.Auth hands it to the
// PrincipalValidator, which is what decides whether the account behind it is
// still active — the session row says the session is alive, not that the user
// is.
func (s Session) User() auth.User {
	id := s.UserID.String()
	kind := auth.CredentialKindSession
	if s.Provider == ProviderSealed {
		// The credentials table of ADR-0059 decision 7: a sealed session's
		// administration set is its elevation only.
		kind = auth.CredentialKindSealed
	}
	return auth.User{
		ID:                id,
		UserID:            id,
		Email:             s.Email,
		AuthType:          "session",
		BrowserSessionRef: s.Ref,
		CredentialKind:    kind,
	}
}

// Revoke ends the session a cookie value names. It is idempotent: revoking an
// unknown or already-revoked session is not an error, because logout must
// never fail on the state it is trying to reach.
func (m *Manager) Revoke(ctx context.Context, cookieValue string) error {
	if m == nil {
		return nil
	}
	id, err := ParseCookieValue(cookieValue)
	if err != nil {
		return nil
	}
	return m.store.Revoke(ctx, id, m.now().UTC())
}

// RevokeUser ends every session of one account and reports how many it ended.
// It is what an operator's "sign this person out everywhere" needs, and what a
// suspension should call.
func (m *Manager) RevokeUser(ctx context.Context, userID objectids.UserID) (int64, error) {
	if m == nil {
		return 0, nil
	}
	return m.store.RevokeAllForUser(ctx, userID, m.now().UTC())
}

// ClearCookie writes the expiry of the session cookie.
//
// The attributes must match the ones Create's caller set, or the browser keeps
// the original cookie beside the expired one. Both spellings live here so they
// cannot drift.
func ClearCookie(w http.ResponseWriter, secure bool) {
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// SetCookie writes a freshly created session's cookie.
//
// MaxAge is the ABSOLUTE lifetime, not the idle one. A browser that discards
// the cookie at the idle deadline would sign a user out who was about to come
// back inside their idle window, and the server decides idle expiry anyway.
func SetCookie(w http.ResponseWriter, value string, secure bool, lifetime time.Duration) {
	if lifetime <= 0 {
		lifetime = DefaultAbsoluteLifetime
	}
	http.SetCookie(w, &http.Cookie{
		Name:     CookieName,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   int(lifetime / time.Second),
	})
}
