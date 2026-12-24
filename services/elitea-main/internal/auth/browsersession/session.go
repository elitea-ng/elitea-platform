// Package browsersession holds the server-side browser session: the row that
// migrations/shared/0117_browser_sessions.sql creates, the opaque identifier
// the `elitea_session` cookie carries, and the two deadlines that decide
// whether the row still authenticates anybody.
//
// WHY IT EXISTS. The OIDC and SAML planes used to answer a login with a
// SELF-CONTAINED signed cookie: `uid`, `email` and a 24-hour `exp`, HMAC'd with
// APPLICATION_SECRET_KEY. Nothing on the server recorded the session, so
// logout could only delete the browser's copy, there was no idle deadline, and
// no plane could ever perform a federated single logout. See the migration
// header for the full statement of the three properties.
//
// WHAT THE COOKIE CARRIES. `s1.` and 32 random bytes in unpadded base64url.
// Nothing else. No claim, no user id, no signature — there is nothing to sign,
// because the value proves only membership of a table this service owns.
//
// WHY THE SAME COOKIE NAME. `elitea_session` is read by apimw.Auth, by the
// SPA's boot probe and by three test suites, and it is written by four
// handlers. A new name would need every one of them changed at once, and a
// deployment mid-rollout would hold both. The VALUE format changed instead,
// and the two formats cannot be confused: a legacy value is
// `<base64url JSON>.<hex>`, and base64url of a JSON object always begins `ey`,
// never `s1.`. LooksServerSide is that discriminator, stated once.
//
// THE LEGACY WINDOW IS CLOSED BY DEFAULT (issue 2962). The signed cookie is
// a stateless credential that anybody with APPLICATION_SECRET_KEY can make,
// so a deployment with a session store refuses it unless the operator sets
// `ELITEA_SESSION_REJECT_LEGACY_COOKIES=false`. That value stays available for
// one release; a person who still holds an old cookie signs in again.
//
// THE ROW HOLDS NO IDENTIFIER (shared 0368). The store finds a session by
// IDHash, the SHA-256 of the identifier. Never log an identifier or a cookie
// value: the session reference (Session.Ref) names a session in logs.
package browsersession

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
)

// CookieName is the one name every plane writes and apimw.Auth reads.
const CookieName = "elitea_session"

// CookieValuePrefix marks a value as a server-side session identifier.
//
// The version digit is part of it on purpose. A later format can be told from
// this one by its prefix alone, which is what lets a reader refuse a shape it
// does not understand instead of guessing.
const CookieValuePrefix = "s1."

// IDRandomBytes is the entropy of one session identifier. The identifier IS
// the credential, so it is sized as one.
const IDRandomBytes = 32

// Provider names the plane that created a session. The migration's check
// constraint (shared 0117, widened by 0272) lists exactly these four.
const (
	ProviderOIDC = "oidc"
	ProviderSAML = "saml"
	ProviderForm = "form"
	// ProviderSealed is a sealed break-glass sign-in (ADR-0059 R2.7a): its
	// row is read from SealedCookieName only, on the administration surface
	// only, and lives as long as its elevation (sealed.go). The ordinary
	// cookie never authenticates it, and Create never writes one.
	ProviderSealed = "sealed"
)

// The reasons a session does not authenticate anybody. They are separate
// values because an operator reading a log needs to tell "this browser has no
// session" from "this browser had one and it aged out" from "somebody signed
// this session out".
var (
	// ErrNotFound — no row carries this identifier. A forged value, a value
	// from another deployment, or a row the sweeper removed.
	ErrNotFound = errors.New("browsersession: no such session")
	// ErrRevoked — logout, or an administrative revocation.
	ErrRevoked = errors.New("browsersession: session is revoked")
	// ErrExpired — the ABSOLUTE deadline passed. Activity does not move it.
	ErrExpired = errors.New("browsersession: session reached its absolute deadline")
	// ErrIdle — the session was not used inside its idle window.
	ErrIdle = errors.New("browsersession: session was idle for too long")
	// ErrMalformedCookie — the value is not a server-side identifier at all.
	ErrMalformedCookie = errors.New("browsersession: cookie value is not a session identifier")
)

// Session is one row of elitea_auth.browser_sessions.
type Session struct {
	ID                   string
	UserID               objectids.UserID
	Email                string
	Provider             string
	ProviderSessionIndex string
	// IdentityProvider is the provider key of the sign-in (shared 0314),
	// "" for none. It is written with the row and read only by the
	// lifecycle relay.
	IdentityProvider string
	CreatedAt        time.Time
	// AuthenticatedAt is when the person behind this session last
	// authenticated (shared 0262, ADR-0059 R1.10): the OIDC auth_time when
	// the provider sent one, otherwise the sign-in. A refresh never moves it;
	// only a new sign-in, which writes a new row, does. Zero is UNKNOWN (an
	// id_token without auth_time, or a row a previous-release replica wrote
	// during the upgrade) and never satisfies a recent-authentication check.
	// Rows that existed before 0262 were backfilled from created_at.
	AuthenticatedAt time.Time
	// AuthenticationProven is TRUE when AuthenticatedAt is proof of an
	// authentication (shared 0264, ADR-0059 R1.10b): an OIDC auth_time, or a
	// SAML AuthnInstant under ForceAuthn. A SAML sign-in without ForceAuthn,
	// every row written before 0264, and a row a previous-release replica
	// writes are unproven, and the recent-authentication check refuses them.
	AuthenticationProven bool
	LastSeenAt           time.Time
	ExpiresAt            time.Time
	IdleTimeout          time.Duration
	RevokedAt            *time.Time
	// Ref is the session's NON-SECRET reference (shared 0200): what audit
	// events and the runs a session started name it by. ID is the cookie
	// value and never leaves this package's store.
	Ref int64
	// EndedAt is set once the row is recorded as ended (shared 0200), and
	// EndReason says why (EndIdle, EndAbsolute, EndLogout, EndRevoked). An
	// ended row never authenticates again, whatever the bounds say later.
	EndedAt   *time.Time
	EndReason string
}

// Usable reports whether this row still authenticates its user at `now`, and
// names the reason when it does not.
//
// The order is revocation, then the absolute deadline, then the idle one. It
// is the order of certainty: a revoked session is a decision somebody made,
// and reporting it as "idle" would tell an operator the wrong story about a
// sign-out they performed.
func (s Session) Usable(now time.Time) error {
	return s.UsableUnder(now, Bounds{})
}

// End reasons (browser_sessions.end_reason, shared 0200).
const (
	EndIdle     = "idle"
	EndAbsolute = "absolute"
	EndLogout   = "logout"
	EndRevoked  = "revoked"
)

// Bounds is the administrator's session policy (the session_policy
// Configuration section, ADR-0042 decision 5): a MAXIMUM idle timeout and a
// MAXIMUM absolute lifetime. A zero field sets no maximum.
//
// Bounds only ever SHORTEN a session. A new session is stamped with its
// lifetimes clamped to them (Clamp). An existing session is held to them
// when it is validated (Deadline), because a row stamped before the
// administrator set a maximum may carry a longer lifetime or no idle limit
// at all, and a maximum that waited for those rows to age out would not be
// one. A bound that is raised or removed never lengthens a row: the row's
// own lifetimes stay the upper limit.
type Bounds struct {
	MaxIdleTimeout      time.Duration
	MaxAbsoluteLifetime time.Duration
}

// Clamp applies the bounds to the lifetimes of a new session. An idle
// timeout of 0 (no idle limit) becomes the maximum when one is set.
func (b Bounds) Clamp(idle, lifetime time.Duration) (time.Duration, time.Duration) {
	if b.MaxIdleTimeout > 0 && (idle <= 0 || idle > b.MaxIdleTimeout) {
		idle = b.MaxIdleTimeout
	}
	if b.MaxAbsoluteLifetime > 0 && lifetime > b.MaxAbsoluteLifetime {
		lifetime = b.MaxAbsoluteLifetime
	}
	return idle, lifetime
}

// EffectiveIdleTimeout is the idle timeout the row is held to under b.
func (s Session) EffectiveIdleTimeout(b Bounds) time.Duration {
	idle, _ := b.Clamp(s.IdleTimeout, 0)
	return idle
}

// EffectiveExpiresAt is the absolute deadline the row is held to under b.
func (s Session) EffectiveExpiresAt(b Bounds) time.Time {
	if b.MaxAbsoluteLifetime > 0 {
		if bounded := s.CreatedAt.Add(b.MaxAbsoluteLifetime); bounded.Before(s.ExpiresAt) {
			return bounded
		}
	}
	return s.ExpiresAt
}

// Deadline is the moment the session stops authenticating under b, if
// nobody uses it again, and which deadline that is (EndIdle or
// EndAbsolute): the earlier of the two.
func (s Session) Deadline(b Bounds) (time.Time, string) {
	absolute := s.EffectiveExpiresAt(b)
	if idle := s.EffectiveIdleTimeout(b); idle > 0 {
		if idleAt := s.LastSeenAt.Add(idle); idleAt.Before(absolute) {
			return idleAt, EndIdle
		}
	}
	return absolute, EndAbsolute
}

// UsableUnder is Usable with the administrator's bounds applied.
func (s Session) UsableUnder(now time.Time, b Bounds) error {
	if s.RevokedAt != nil {
		return ErrRevoked
	}
	// An ended row is final. The sweep (or a refused validation) recorded it
	// as ended under the bounds of that moment and audited the end; an
	// administrator who raises or removes a bound afterwards must not bring
	// it back, or one session would be audited as expired and keep working.
	if s.EndedAt != nil {
		switch s.EndReason {
		case EndIdle:
			return ErrIdle
		case EndLogout, EndRevoked:
			return ErrRevoked
		default:
			return ErrExpired
		}
	}
	if !now.Before(s.EffectiveExpiresAt(b)) {
		return ErrExpired
	}
	if idle := s.EffectiveIdleTimeout(b); idle > 0 && now.Sub(s.LastSeenAt) >= idle {
		return ErrIdle
	}
	return nil
}

// Policy is the pair of lifetimes a new session is stamped with.
//
// It is copied ONTO the row rather than read at validation time. A deployment
// that shortens its idle window must not retroactively shorten sessions issued
// under the old one, and a deployment that lengthens it must not silently
// extend them. The row states the rule it was issued under.
type Policy struct {
	// IdleTimeout is measured from last_seen_at. Zero means no idle limit.
	IdleTimeout time.Duration
	// AbsoluteLifetime is measured from creation and never moves.
	AbsoluteLifetime time.Duration
	// RejectLegacyCookies makes apimw.Auth refuse the pre-0117 signed cookie.
	// TRUE by default (issue 2962); see the package header.
	RejectLegacyCookies bool
	// ReauthenticationMaxAge is how long ago a person may have last
	// authenticated for a route that asks for a RECENT authentication
	// (ADR-0059 R1.10: administration scopes on tokens, starting an
	// elevation, critical actions). Unlike the two lifetimes it is read at
	// the check, not stamped on the row: it bounds a request, not a session.
	ReauthenticationMaxAge time.Duration
}

// The defaults. Eight hours of inactivity signs a browser out; a session lives
// at most a week whatever the user does. Both are the values the Helm chart and
// deploy/docker-compose.yml document.
const (
	DefaultIdleTimeout      = 8 * time.Hour
	DefaultAbsoluteLifetime = 7 * 24 * time.Hour
	// DefaultReauthenticationMaxAge is the ADR-0059 limit: the person signed
	// in within the last 15 minutes.
	DefaultReauthenticationMaxAge = 15 * time.Minute
)

// maxReauthenticationMaxAge caps the setting. A recent authentication that
// may be a day old is not recent, and a value this large is a mistyped unit.
const maxReauthenticationMaxAge = 24 * time.Hour

// minAbsoluteLifetime keeps a mistyped value from issuing sessions that are
// already expired. A minute is short enough for a test to use deliberately and
// long enough that no real deployment reaches it by accident.
const minAbsoluteLifetime = time.Minute

// PolicyFromEnv reads the deployment's lifetimes.
//
// Keep the four names as LITERALS inside these os.Getenv calls.
// services/elitea-llm-gateway/scripts/env-drift-check.sh greps for a quoted
// name in an os.Getenv call; a named constant hides the read and the gate then
// reports a false green.
//
// An unparseable or non-positive value is REFUSED rather than defaulted. A
// deployment that meant to set a lifetime and mistyped it must not run for a
// week believing it did.
func PolicyFromEnv() (Policy, error) {
	policy := Policy{
		IdleTimeout:            DefaultIdleTimeout,
		AbsoluteLifetime:       DefaultAbsoluteLifetime,
		ReauthenticationMaxAge: DefaultReauthenticationMaxAge,
		RejectLegacyCookies:    true,
	}
	if raw := strings.TrimSpace(os.Getenv("ELITEA_SESSION_IDLE_TIMEOUT")); raw != "" {
		value, err := time.ParseDuration(raw)
		if err != nil || value < 0 {
			return Policy{}, fmt.Errorf(
				"ELITEA_SESSION_IDLE_TIMEOUT must be a non-negative Go duration, for example 8h: %q", raw)
		}
		policy.IdleTimeout = value
	}
	if raw := strings.TrimSpace(os.Getenv("ELITEA_SESSION_ABSOLUTE_LIFETIME")); raw != "" {
		value, err := time.ParseDuration(raw)
		if err != nil || value < minAbsoluteLifetime {
			return Policy{}, fmt.Errorf(
				"ELITEA_SESSION_ABSOLUTE_LIFETIME must be a Go duration of at least 1m, for example 168h: %q", raw)
		}
		policy.AbsoluteLifetime = value
	}
	if raw := strings.TrimSpace(os.Getenv("ELITEA_SESSION_REAUTHENTICATION_MAX_AGE")); raw != "" {
		value, err := time.ParseDuration(raw)
		if err != nil || value < minAbsoluteLifetime || value > maxReauthenticationMaxAge {
			return Policy{}, fmt.Errorf(
				"ELITEA_SESSION_REAUTHENTICATION_MAX_AGE must be a Go duration between 1m and 24h, for example 15m: %q", raw)
		}
		policy.ReauthenticationMaxAge = value
	}
	// Unset or `true` refuses the legacy signed cookie; `false` accepts it
	// for one more release. Any other value stops the boot: a mistyped
	// `flase` must not silently pick either answer.
	switch raw := strings.ToLower(strings.TrimSpace(os.Getenv("ELITEA_SESSION_REJECT_LEGACY_COOKIES"))); raw {
	case "", "true":
		policy.RejectLegacyCookies = true
	case "false":
		policy.RejectLegacyCookies = false
	default:
		return Policy{}, fmt.Errorf("ELITEA_SESSION_REJECT_LEGACY_COOKIES must be true or false: %q", raw)
	}
	if policy.IdleTimeout > policy.AbsoluteLifetime {
		// An idle window longer than the absolute lifetime cannot ever fire.
		// Saying so is better than silently having one deadline.
		return Policy{}, fmt.Errorf(
			"ELITEA_SESSION_IDLE_TIMEOUT (%s) exceeds ELITEA_SESSION_ABSOLUTE_LIFETIME (%s)",
			policy.IdleTimeout, policy.AbsoluteLifetime)
	}
	return policy, nil
}

// NewID mints one session identifier from crypto/rand.
func NewID() (string, error) {
	raw := make([]byte, IDRandomBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("browsersession: generate identifier: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// CookieValue is what the browser is given for a session identifier.
func CookieValue(id string) string { return CookieValuePrefix + id }

// LooksServerSide is the ONE discriminator between the two cookie formats.
//
// It is deliberately a prefix test and not a parse. A caller that has to decide
// WHICH reader to use cannot afford to run both, and the legacy format cannot
// produce this prefix: its first segment is base64url of a JSON object, which
// always begins `ey`.
func LooksServerSide(value string) bool {
	return strings.HasPrefix(value, CookieValuePrefix)
}

// ParseCookieValue returns the identifier a cookie carries.
func ParseCookieValue(value string) (string, error) {
	if !LooksServerSide(value) {
		return "", ErrMalformedCookie
	}
	id := strings.TrimPrefix(value, CookieValuePrefix)
	decoded, err := base64.RawURLEncoding.DecodeString(id)
	if err != nil || len(decoded) != IDRandomBytes ||
		base64.RawURLEncoding.EncodeToString(decoded) != id {
		return "", ErrMalformedCookie
	}
	return id, nil
}
