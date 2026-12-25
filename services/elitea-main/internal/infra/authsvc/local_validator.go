package authsvc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/credentialuse"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
)

var (
	// ErrTokenRejected identifies a syntactically invalid, expired, revoked, or
	// otherwise unknown caller credential. It is safe to map to an ordinary
	// authentication denial without exposing the underlying reason.
	ErrTokenRejected = auth.ErrCredentialRejected
	// ErrTokenValidationUnavailable identifies configuration, storage, or data
	// integrity failures. EdgeAuth must fail closed without misreporting an
	// infrastructure outage as an ordinary bad credential.
	ErrTokenValidationUnavailable = auth.ErrCredentialValidationUnavailable
)

type activePATQueries interface {
	GetActivePATPrincipalByUUID(context.Context, string) (sqlcgen.GetActivePATPrincipalByUUIDRow, error)
}

// activePATv2Queries is the v2 reader's one query (pat_v2.go).
type activePATv2Queries interface {
	GetActivePATPrincipalByIDForSecret(context.Context, int32) (sqlcgen.GetActivePATPrincipalByIDForSecretRow, error)
}

type LocalValidator struct {
	queries   activePATQueries
	v2queries activePATv2Queries
	secretKey []byte
	// legacy is what a legacy-format token gets (ELITEA_PAT_LEGACY_FORMAT,
	// legacy_format_policy.go). The zero value rejects it.
	legacy LegacyFormatPolicy
}

// WithLegacyFormatPolicy sets what a legacy-format token gets. It returns v
// so a composition root can chain it on the constructor.
func (v *LocalValidator) WithLegacyFormatPolicy(policy LegacyFormatPolicy) *LocalValidator {
	if v != nil {
		v.legacy = policy.normalized()
	}
	return v
}

func NewLocalValidator(pool *pgxpool.Pool, secretKey string) *LocalValidator {
	return NewLocalValidatorBytes(pool, []byte(secretKey))
}

// NewLocalValidatorBytes snapshots the exact HS512 key bytes without forcing
// production composition to create an additional immutable secret string.
// Existing Python-issued PAT compatibility depends on preserving every byte.
func NewLocalValidatorBytes(pool *pgxpool.Pool, secretKey []byte) *LocalValidator {
	validator := &LocalValidator{secretKey: append([]byte(nil), secretKey...)}
	if pool != nil {
		queries := sqlcgen.New(pool)
		validator.queries = queries
		validator.v2queries = queries
	}
	return validator
}

type tokenClaims struct {
	UUID    string  `json:"uuid"`
	Expires *string `json:"expires"`
	jwt.RegisteredClaims
}

// ValidateToken accepts both personal access token formats. The prefix
// decides which reader runs: a v2 value (elitea_pat_) is never parsed as a
// JWT, and a JWT never reaches the v2 reader. The principal records the
// format it was presented in (auth.User.CredentialFormat).
func (v *LocalValidator) ValidateToken(ctx context.Context, tokenStr string) (auth.User, error) {
	if IsPATv2(tokenStr) {
		user, issuer, err := v.validateV2(ctx, tokenStr)
		recordPATAuthentication(ctx, PATFormatV2, issuer, err)
		return user, err
	}
	user, issuer, err := v.validateLegacy(ctx, tokenStr)
	if err != nil {
		recordPATAuthentication(ctx, PATFormatLegacy, issuer, err)
		return user, err
	}
	// The sunset switch applies to a token that is otherwise valid, so a
	// bad or expired token keeps its ordinary answer.
	switch v.legacy.normalized() {
	case LegacyFormatReject:
		recordPATAuthentication(ctx, PATFormatLegacy, issuer, auth.ErrLegacyPATFormat)
		return auth.User{}, auth.ErrLegacyPATFormat
	case LegacyFormatWarn:
		recordPATAuthenticationResult(ctx, PATFormatLegacy, issuer, patResultWarned)
		user.LegacyFormatWarned = true
		return user, nil
	}
	recordPATAuthentication(ctx, PATFormatLegacy, issuer, nil)
	return user, nil
}

// validateV2 resolves elitea_pat_<id>_<secret>: one row by id, then a
// constant-time comparison of the stored hash. Unknown id, wrong secret,
// expired token, suspended owner and legacy row all answer the same
// rejection, so a caller learns nothing about which one it was.
func (v *LocalValidator) validateV2(ctx context.Context, tokenStr string) (auth.User, string, error) {
	if v == nil || v.v2queries == nil {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token repository is not configured", ErrTokenValidationUnavailable)
	}
	tokenID, presented, err := parsePATv2(tokenStr)
	if err != nil {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: %v", ErrTokenRejected, err)
	}
	row, err := v.v2queries.GetActivePATPrincipalByIDForSecret(ctx, tokenID)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return auth.User{}, patIssuerUnknown, contextErr
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token not found", ErrTokenRejected)
		}
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: db lookup failed: %w", ErrTokenValidationUnavailable, err)
	}
	if !patV2HashMatches(row.SecretHash, presented) {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token not found", ErrTokenRejected)
	}
	if row.TokenID != tokenID || row.UserID <= 0 {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token principal contains invalid identity data", ErrTokenValidationUnavailable)
	}
	return patPrincipal(sqlcgen.GetActivePATPrincipalByUUIDRow{
		TokenID:            row.TokenID,
		UserID:             row.UserID,
		Email:              row.Email,
		ProjectID:          row.ProjectID,
		BoundProjectActive: row.BoundProjectActive,
		AdminAccess:        row.AdminAccess,
		AdminScopes:        row.AdminScopes,
	}, PATFormatV2), patIssuer(row.Email, row.Purpose), nil
}

// validateLegacy is the HS512 JWT path, unchanged except that the lookup
// refuses a row with a secret hash (GetActivePATPrincipalByUUID).
//
// Without the pat key no legacy token can verify, so one is refused as a bad
// credential rather than reported as an outage: a deployment without
// APPLICATION_SECRET_KEY still validates v2 tokens with this validator, and
// any other bearer it is shown must answer 401, not 503.
func (v *LocalValidator) validateLegacy(ctx context.Context, tokenStr string) (auth.User, string, error) {
	if v == nil {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token validator is not configured", ErrTokenValidationUnavailable)
	}
	if len(v.secretKey) == 0 {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: legacy-format token signing key is not configured", ErrTokenRejected)
	}
	token, err := jwt.ParseWithClaims(tokenStr, &tokenClaims{}, func(t *jwt.Token) (interface{}, error) {
		if t.Method.Alg() != jwt.SigningMethodHS512.Alg() {
			return nil, fmt.Errorf("unexpected signing method: %v", t.Header["alg"])
		}
		return v.secretKey, nil
	})
	if err != nil {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: invalid token: %v", ErrTokenRejected, err)
	}

	claims, ok := token.Claims.(*tokenClaims)
	if !ok || claims.UUID == "" {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: invalid token claims", ErrTokenRejected)
	}
	if v.queries == nil {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token repository is not configured", ErrTokenValidationUnavailable)
	}

	// Expiry and active ownership are validated in one generated query. Roles
	// and permissions remain authoritative in the RBAC resolver and are not
	// cached into the credential identity.
	principal, err := v.queries.GetActivePATPrincipalByUUID(ctx, claims.UUID)
	if err != nil {
		if contextErr := ctx.Err(); contextErr != nil {
			return auth.User{}, patIssuerUnknown, contextErr
		}
		if errors.Is(err, pgx.ErrNoRows) {
			return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token not found", ErrTokenRejected)
		}
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: db lookup failed: %w", ErrTokenValidationUnavailable, err)
	}
	if principal.TokenID <= 0 || principal.UserID <= 0 {
		return auth.User{}, patIssuerUnknown, fmt.Errorf("%w: token principal contains invalid identity data", ErrTokenValidationUnavailable)
	}
	// A legacy row never has a purpose (shared 0375 requires a hash).
	return patPrincipal(principal, PATFormatLegacy), patIssuer(principal.Email, nil), nil
}

// patPrincipal is the principal of a validated token row, in either format.
func patPrincipal(principal sqlcgen.GetActivePATPrincipalByUUIDRow, format string) auth.User {
	// The credential inventory's last use (ADR-0044 decision 5): an
	// in-memory coalescer, flushed in batches off the request; no statement
	// on this path (internal/credentialuse).
	var boundProject objectids.ProjectID
	if bound := objectids.FromPGOpt[objectids.ProjectID](principal.ProjectID); bound != nil {
		boundProject = *bound
	}
	credentialuse.Default().TouchID(credentialuse.KindPAT, int64(principal.TokenID), boundProject)

	return auth.User{
		ID:             strconv.FormatInt(int64(principal.UserID), 10),
		UserID:         strconv.FormatInt(int64(principal.UserID), 10),
		TokenID:        strconv.FormatInt(int64(principal.TokenID), 10),
		Email:          principal.Email,
		AuthType:       "token",
		CredentialKind: patCredentialKind(principal.Email),
		TokenProjectID: tokenProjectID(principal.ProjectID),
		TokenProjectActive: tokenProjectActive(
			principal.ProjectID,
			principal.BoundProjectActive,
		),
		CredentialFormat: format,
	}
}

// projectSystemEmail is the address of a project's system identity, exactly
// as shared 0265 and GetActiveProjectSystemPAT match it. centry.user is a
// reserved domain (internal/infra/identityrepo), so no person can hold it.
var projectSystemEmail = regexp.MustCompile(`^system_user_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}@centry[.]user$`)

// patIssuer is the counter's issuer label of a validated token: platform
// for a token the platform minted (a purpose, shared 0375, which only the
// platform's minters write) and for any token of a project's system
// identity; user for every other one. It never reads the token name: the
// name is caller text (TestPrincipalNameIsNotDerivedFromTokenName).
//
// The platform mints only v2 tokens now (issue 2961). An old legacy actor
// or callback row has no purpose and counts as user; nothing in the
// platform presents one any more, so the legacy count it adds is a person
// or an integration that copied it.
func patIssuer(ownerEmail string, purpose *string) string {
	if (purpose != nil && *purpose != "") || projectSystemEmail.MatchString(ownerEmail) {
		return patIssuerPlatform
	}
	return patIssuerUser
}

// patCredentialKind is the credential kind of a personal access token row
// (ADR-0059 decision 7): `system` for a token of a project's system identity,
// which is not a person and holds no administration rights, `token` for
// every other one. The email is the owner row's, read by the same query.
func patCredentialKind(ownerEmail string) auth.CredentialKind {
	if projectSystemEmail.MatchString(ownerEmail) {
		return auth.CredentialKindSystem
	}
	return auth.CredentialKindToken
}

// tokenProjectActive carries the bound project's lifecycle state, which the
// same row already answers, so it costs no additional round trip.
//
// It returns nil for an unbound token: there is no project to report on, and
// nil means "not determined" to the edge.
//
// DEFECT this closes: an operator suspends a project with one UPDATE on
// centry.project, and no binding is revoked. A token bound to that project
// kept resolving to it at the /llm edge. The gateway then kept decrypting the
// project's provider credentials and charging its budget. An UNBOUND caller
// naming the same project was already refused, because that path runs
// IsCurrentUserProjectMember, which requires suspended IS FALSE.
func tokenProjectActive(stored pgtype.UUID, active bool) *bool {
	if objectids.FromPGOpt[objectids.ProjectID](stored) == nil {
		return nil
	}
	value := active
	return &value
}

// tokenProjectID converts the stored binding into the identity field. The
// binding comes from elitea_identity.token_project_binding, which the same
// GetActivePATPrincipalByUUID row already carries, so it costs no additional
// round trip (spec-llm-project-scope §3.2). Storage is the only source: no
// header, no token name and no principal name may reach this value.
//
// NULL and the nil GUID cannot name a project, so they read as unbound rather
// than as the zero project. That fails closed: the caller falls back to the
// personal project instead of binding to an identifier that names nothing.
func tokenProjectID(stored pgtype.UUID) *objectids.ProjectID {
	return objectids.FromPGOpt[objectids.ProjectID](stored)
}
