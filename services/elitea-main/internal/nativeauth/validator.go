package nativeauth

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// lastSeenTouchInterval bounds how often a request writes last_seen_at, as
// browsersession.TouchInterval does for browser sessions.
const lastSeenTouchInterval = time.Minute

// AccessValidator authenticates an `elnat_` access token in one round trip.
//
// Outcomes:
//   - no row, or the access token expired: auth.ErrCredentialRejected — the
//     client refreshes;
//   - the family is revoked, its anchor is gone, its owner is suspended or
//     deleted, or its absolute cap passed: auth.ErrDeviceRevoked (which wraps
//     ErrCredentialRejected) — the client wipes;
//   - the session has an audience, or its client is not an `app`:
//     auth.ErrMCPTokenNotAccepted — 403;
//   - any other database error: auth.ErrCredentialValidationUnavailable — 503.
//
// On success it returns exactly the principal LocalValidator returns for a
// personal access token (AuthType "token", TokenID = the anchor), so the
// principal re-check, legacy RBAC and the edge kernel accept it unchanged.
type AccessValidator struct {
	pool *pgxpool.Pool
	now  func() time.Time
}

// NewAccessValidator builds the validator.
func NewAccessValidator(pool *pgxpool.Pool) *AccessValidator {
	return &AccessValidator{pool: pool, now: time.Now}
}

// SetClock replaces the validator's clock. Tests only.
func (v *AccessValidator) SetClock(now func() time.Time) { v.now = now }

// accessRow is what one access token names: its session, the owner and the
// DB layer's entry of the client.
type accessRow struct {
	sessionID          string
	clientID           string
	platform           string
	userID             int64
	tokenID            *int64
	revokedAt          *time.Time
	expiresAt          *time.Time
	lastSeenAt         time.Time
	accessExpiresAt    time.Time
	ownerActive        bool
	email              string
	projectID          *objectids.ProjectID
	boundProjectActive *bool
	// defaultProjectID is the default project of a model endpoint session.
	defaultProjectID *objectids.ProjectID
	// resource is the audience, "" for an `app` session.
	resource string
	scopes   []string
	// clientKind and clientEnabled are the DB row's, nil without one: the
	// file layer decides then.
	clientKind    *string
	clientEnabled *bool
}

// readAccess reads the row of an access token. The error is the validator's
// answer: rejected for a malformed or an unknown token, unavailable when the
// store did not answer.
func readAccess(ctx context.Context, pool *pgxpool.Pool, token string) (accessRow, error) {
	var row accessRow
	if pool == nil {
		return row, fmt.Errorf("%w: native token store is not configured", auth.ErrCredentialValidationUnavailable)
	}
	if !WellFormed(token, PrefixAccessToken) {
		return row, fmt.Errorf("%w: malformed native access token", auth.ErrCredentialRejected)
	}
	err := pool.QueryRow(ctx, `
		SELECT s.id::text, s.client_id, s.platform, s.user_id, s.token_id, s.revoked_at, s.expires_at, s.last_seen_at,
		       a.expires_at,
		       (owner.id IS NOT NULL AND owner.suspended = false),
		       COALESCE(owner.email, ''),
		       binding.project_id,
		       (bound_project.suspended IS FALSE AND bound_project.create_success IS TRUE),
		       COALESCE(s.resource, ''), s.scopes, client.kind, client.enabled, s.default_project_id
		FROM elitea_auth.native_access_tokens AS a
		JOIN elitea_auth.native_sessions AS s ON s.id = a.session_id
		LEFT JOIN public.auth_core__user AS owner ON owner.id = s.user_id
		LEFT JOIN elitea_identity.token_project_binding AS binding ON binding.token_id = s.token_id
		LEFT JOIN centry.project AS bound_project ON bound_project.id = binding.project_id
		LEFT JOIN elitea_auth.native_clients AS client ON client.client_id = s.client_id
		WHERE a.token_hash = $1`, HashSecret(token)).Scan(
		&row.sessionID, &row.clientID, &row.platform, &row.userID, &row.tokenID, &row.revokedAt, &row.expiresAt,
		&row.lastSeenAt, &row.accessExpiresAt, &row.ownerActive, &row.email, &row.projectID, &row.boundProjectActive,
		&row.resource, &row.scopes, &row.clientKind, &row.clientEnabled, &row.defaultProjectID)
	if err == nil {
		return row, nil
	}
	if contextErr := ctx.Err(); contextErr != nil {
		return row, contextErr
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return row, fmt.Errorf("%w: native access token not found", auth.ErrCredentialRejected)
	}
	return row, fmt.Errorf("%w: native token lookup failed: %w", auth.ErrCredentialValidationUnavailable, err)
}

// live refuses a session that ended and an access token that expired.
func (row accessRow) live(now time.Time) error {
	if row.revokedAt != nil || row.tokenID == nil || !row.ownerActive ||
		(row.expiresAt != nil && !now.Before(*row.expiresAt)) {
		return auth.ErrDeviceRevoked
	}
	if !now.Before(row.accessExpiresAt) {
		return fmt.Errorf("%w: native access token expired", auth.ErrCredentialRejected)
	}
	if *row.tokenID <= 0 || row.userID <= 0 {
		return fmt.Errorf("%w: native principal has invalid identity data", auth.ErrCredentialValidationUnavailable)
	}
	return nil
}

func (row accessRow) touch(ctx context.Context, pool *pgxpool.Pool, now time.Time) {
	if now.Sub(row.lastSeenAt) <= lastSeenTouchInterval {
		return
	}
	// Non-fatal, like browsersession's touch: a failed write costs a
	// stale "last seen" in the device list, never a refused request.
	_, _ = pool.Exec(ctx, `
		UPDATE elitea_auth.native_sessions SET last_seen_at = $2
		WHERE id = $1 AND last_seen_at < $2`, row.sessionID, now.UTC())
}

// ValidateToken implements the middleware's TokenValidator. It is the general
// API's validator, so it refuses every session with an audience, and every
// session of a client that is not an `app`, before it looks at anything else
// (auth.ErrMCPTokenNotAccepted).
func (v *AccessValidator) ValidateToken(ctx context.Context, token string) (auth.User, error) {
	if v == nil {
		return auth.User{}, fmt.Errorf("%w: native token store is not configured", auth.ErrCredentialValidationUnavailable)
	}
	row, err := readAccess(ctx, v.pool, token)
	if err != nil {
		return auth.User{}, err
	}
	if row.resource != "" || (row.clientKind != nil && *row.clientKind != KindApp) {
		return auth.User{}, auth.ErrMCPTokenNotAccepted
	}
	now := v.now()
	if err := row.live(now); err != nil {
		return auth.User{}, err
	}
	row.touch(ctx, v.pool, now)

	user := auth.User{
		ID:       formatID(row.userID),
		UserID:   formatID(row.userID),
		TokenID:  formatID(*row.tokenID),
		Email:    row.email,
		AuthType: "token",
		// Read from the session row, here and in ResourceValidator only.
		NativeClientID: row.clientID,
		// The client telemetry kind follows the session row, never a claim.
		NativePlatform: row.platform,
		CredentialKind: auth.CredentialKindNative,
	}
	if row.projectID != nil && *row.projectID > 0 {
		bound := objectids.ProjectIDFromInt64(int64(*row.projectID))
		user.TokenProjectID = &bound
		active := row.boundProjectActive != nil && *row.boundProjectActive
		user.TokenProjectActive = &active
	}
	return user, nil
}

// ErrWrongAudience is a token that was not issued for the resource it was
// sent to: another credential altogether, an `app` token, or a token of
// another resource. It wraps auth.ErrCredentialRejected.
var ErrWrongAudience = fmt.Errorf("%w: the token was not issued for this resource", auth.ErrCredentialRejected)

// ErrNoAudience is a token with no audience: the access token of an `app`
// session, which a route that also serves resource tokens leaves to the
// general validator. It wraps ErrWrongAudience, so a server of ONE resource,
// which has no other validator, refuses it as before.
var ErrNoAudience = fmt.Errorf("%w: the token has no audience", ErrWrongAudience)

// ResourceValidator authenticates the access tokens of ONE resource. It is the
// opposite of AccessValidator: it admits only a session whose audience is
// exactly the resource, of a client that is an enabled `mcp` client now.
//
// Outcomes: ErrWrongAudience, and AccessValidator's own.
type ResourceValidator struct {
	pool     *pgxpool.Pool
	registry *Registry
	resource Resource
	now      func() time.Time
}

// NewResourceValidator builds the validator of resource. A zero resource
// admits nothing.
func NewResourceValidator(pool *pgxpool.Pool, registry *Registry, resource Resource) *ResourceValidator {
	return &ResourceValidator{pool: pool, registry: registry, resource: resource, now: time.Now}
}

// SetClock replaces the validator's clock. Tests only.
func (v *ResourceValidator) SetClock(now func() time.Time) { v.now = now }

// Authenticate resolves the person, the client and the granted scopes of
// token.
func (v *ResourceValidator) Authenticate(ctx context.Context, token string) (auth.User, error) {
	if v == nil || v.pool == nil || v.registry == nil || v.resource.URI == "" {
		return auth.User{}, fmt.Errorf("%w: no resource is configured", auth.ErrCredentialValidationUnavailable)
	}
	if !strings.HasPrefix(token, PrefixAccessToken) {
		return auth.User{}, ErrWrongAudience
	}
	row, err := readAccess(ctx, v.pool, token)
	if err != nil {
		return auth.User{}, err
	}
	if row.resource == "" {
		return auth.User{}, ErrNoAudience
	}
	if row.resource != v.resource.URI {
		return auth.User{}, ErrWrongAudience
	}
	// The DB row decides when there is one, the file entry otherwise.
	var client Client
	var registered bool
	if row.clientKind != nil && row.clientEnabled != nil {
		client, registered = Client{Kind: *row.clientKind, Enabled: *row.clientEnabled}, true
	} else {
		client, registered = v.registry.FileClient(row.clientID)
	}
	if registered && client.EffectiveKind() != KindMCP {
		return auth.User{}, ErrWrongAudience
	}
	if !registered || !client.Enabled {
		return auth.User{}, auth.ErrDeviceRevoked
	}
	now := v.now()
	if err := row.live(now); err != nil {
		return auth.User{}, err
	}
	user := auth.User{
		ID:               formatID(row.userID),
		UserID:           formatID(row.userID),
		TokenID:          formatID(*row.tokenID),
		Email:            row.email,
		AuthType:         "token",
		NativeClientID:   row.clientID,
		NativePlatform:   row.platform,
		CredentialKind:   auth.CredentialKindMCP,
		CredentialScopes: row.scopes,
	}
	if v.resource.Kind == ResourceModel && row.defaultProjectID != nil {
		// What the person chose at consent. The edge decides, on this call,
		// whether it may still be billed (apimw.Project).
		user.DefaultProjectID = objectids.ProjectIDFromInt64(int64(*row.defaultProjectID))
	}
	if v.resource.Kind == ResourceProjectMCP {
		// The project is the one in the audience, and the roles are read now,
		// on every call: a role removed an instant ago does not work.
		if user.ProjectID, user.Roles, err = projectCall(ctx, v.pool, v.resource, row.userID); err != nil {
			return auth.User{}, err
		}
	}
	row.touch(ctx, v.pool, now)
	return user, nil
}

// ClientID resolves the registered client of an `elnat_` access token without
// authenticating it: no revocation, expiry or owner check and no last-seen
// write. It exists for one caller, the minimum-version gate
// (apimw.ClientVersion), on a request whose principal was established by the
// edge's forwarded identity rather than by this validator, so the principal
// carries no NativeClientID although the bearer is a native token. ok is
// false for an unknown or malformed token.
func (v *AccessValidator) ClientID(ctx context.Context, token string) (string, bool, error) {
	if v == nil || v.pool == nil || !WellFormed(token, PrefixAccessToken) {
		return "", false, nil
	}
	var clientID string
	err := v.pool.QueryRow(ctx, `
		SELECT s.client_id
		FROM elitea_auth.native_access_tokens AS a
		JOIN elitea_auth.native_sessions AS s ON s.id = a.session_id
		WHERE a.token_hash = $1`, HashSecret(token)).Scan(&clientID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("nativeauth: resolve access token client: %w", err)
	}
	return clientID, true, nil
}
