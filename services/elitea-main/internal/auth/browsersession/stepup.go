package browsersession

// The step-up of a browser session (ADR-0059 decision 5, "Path 1" step 4;
// issue 2597): a limited sign-in (`max_age` on OIDC, ForceAuthn on SAML)
// renews the authentication time of the session that started it, IN PLACE,
// so the session keeps the stable reference that its elevation request is
// bound to. Without it a re-authentication wrote a new session, with a new
// reference, and the start of the elevation was refused as another session.
//
// The rules, each held by a test:
//
//   - Only the session that started the limited sign-in: its reference is
//     bound to the signed login state at the start, and the callback must
//     present the same session (its cookie). Any other case writes a new
//     session, as before. A step-up never happens by accident.
//   - The session must be usable: not revoked, not ended, not expired, not
//     idle. The verified person must be the session's person, on the same
//     plane.
//   - The new authentication time is the provider's proven statement
//     (auth_time, a ForceAuthn AuthnInstant), and the statement itself (not
//     its clock-skew reading) must be NEWER than the session's: an answer
//     that proves no new authentication renews nothing.
//   - The cookie value (the session's secret identifier) is replaced in the
//     same write, so an older copy of the cookie names no session any more,
//     and a value fixed before the sign-in gains nothing.
//   - The absolute expiry, the idle timeout, the person and everything the
//     session holds stay as they are.
//   - The write and its admin.access.changed event (session_reauthenticated)
//     commit together; a failed event fails the step-up.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// StepUp is one renewal of a session's authentication time.
type StepUp struct {
	OldID, NewID         string
	Ref                  int64
	UserID               objectids.UserID
	Provider             string
	ProviderSessionIndex string
	AuthenticatedAt      time.Time
	Now                  time.Time
}

// StepUpStore is the optional store write of a step-up. It answers false,
// with no error, when the row is no longer the one the manager read (signed
// out, rotated, expired meanwhile).
type StepUpStore interface {
	StepUp(ctx context.Context, step StepUp) (bool, error)
}

// StepUpCookie renews the session that cookieValue names, when it is the
// session ref bound to the limited sign-in and request proves a newer
// authentication of the same person on the same plane. It answers the new
// cookie value and the session's REMAINING lifetime (the cookie's MaxAge),
// and ok false when the session does not qualify: the caller then writes a
// new session, as an ordinary sign-in does.
func (m *Manager) StepUpCookie(ctx context.Context, cookieValue string, ref int64, request NewSession) (string, time.Duration, bool, error) {
	if m == nil || ref <= 0 || cookieValue == "" {
		return "", 0, false, nil
	}
	store, ok := m.store.(StepUpStore)
	if !ok {
		return "", 0, false, nil
	}
	if request.AuthenticationTimeUnknown || !request.AuthenticationProven || request.AuthenticatedAt.IsZero() {
		return "", 0, false, nil
	}
	id, err := ParseCookieValue(cookieValue)
	if err != nil {
		return "", 0, false, nil
	}
	session, err := m.store.Get(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	if session.Ref != ref || session.UserID != request.UserID || session.Provider != request.Provider ||
		session.Provider == ProviderSealed {
		return "", 0, false, nil
	}
	bounds, err := m.Bounds(ctx)
	if err != nil {
		return "", 0, false, fmt.Errorf("browsersession: read the session policy: %w", err)
	}
	now := m.now().UTC()
	if session.UsableUnder(now, bounds) != nil {
		return "", 0, false, nil
	}
	at := request.AuthenticatedAt.UTC()
	if at.After(now) {
		at = now
	}
	// The provider's own statement, not the skew-shifted reading of it, is
	// compared: a repeated old auth_time inside the skew is read forward
	// by up to the skew, and it must not pass for a new authentication.
	stated := request.StatedAuthenticatedAt.UTC()
	if request.StatedAuthenticatedAt.IsZero() {
		stated = request.AuthenticatedAt.UTC()
	}
	if !session.AuthenticatedAt.IsZero() && !stated.After(session.AuthenticatedAt) {
		// No newer authentication: the provider answered from an
		// authentication the session already holds.
		return "", 0, false, nil
	}
	newID, err := NewID()
	if err != nil {
		return "", 0, false, err
	}
	stepped, err := store.StepUp(ctx, StepUp{
		OldID: id, NewID: newID, Ref: ref, UserID: session.UserID, Provider: session.Provider,
		ProviderSessionIndex: request.ProviderSessionIndex, AuthenticatedAt: at, Now: now,
	})
	if err != nil || !stepped {
		return "", 0, false, err
	}
	m.logger.InfoContext(ctx, "browser session re-authenticated in place",
		"user_id", session.UserID, "provider", session.Provider, "session_ref", ref)
	return CookieValue(newID), session.ExpiresAt.Sub(now), true, nil
}
