package nativeauth

// # The audiences of an `mcp` session (ADR-0064 decision 4 and Amendment 2)
//
// An `mcp`-kind client signs in for ONE protected resource of this deployment
// (RFC 8707). The session records the resource's URI, and only the server of
// that resource accepts its token. The table below is the only place that says
// which resources exist and how long a session of each lives. Today it holds
// the administration endpoint. Amendment 2 adds the project MCP endpoints and
// the model gateway here, with their own lifetimes, and with no new column.
//
// A URI that the table does not name is refused at the token endpoint and at
// every resource server. A deployment with no public origin has no resource:
// an audience must never follow the Host header of a request.

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// AdminMCPPath is the path of the administration MCP endpoint.
const AdminMCPPath = "/mcp/admin"

// ResourceLifetimes are the lifetimes of a session of one resource, stamped
// on the session when it is made.
type ResourceLifetimes struct {
	Access time.Duration
	// Idle is how long a session lives with no refresh.
	Idle time.Duration
	// Session is the absolute cap. It is never zero: a session of a resource
	// always ends.
	Session time.Duration
}

// Resource is one protected resource of this deployment.
type Resource struct {
	// URI is the audience: the exact `resource` a client sends.
	URI string
	// Path is the URI below the public origin.
	Path      string
	Lifetimes ResourceLifetimes
}

// resourceTable is every protected resource. An 8-hour cap with an idle time
// of 8 hours is a cap alone.
var resourceTable = []Resource{
	{Path: AdminMCPPath, Lifetimes: ResourceLifetimes{Access: 10 * time.Minute, Idle: 8 * time.Hour, Session: 8 * time.Hour}},
}

// Resources are the protected resources under one public origin. The zero
// value holds none, so it refuses every audience.
type Resources struct{ publicOrigin string }

// NewResources builds the resources of a public origin
// (publicorigin.Normalize). An empty origin has none.
func NewResources(publicOrigin string) Resources { return Resources{publicOrigin: publicOrigin} }

// Lookup finds the resource of a URI, by exact match.
func (r Resources) Lookup(uri string) (Resource, bool) {
	path, ok := strings.CutPrefix(uri, r.publicOrigin)
	if !ok {
		return Resource{}, false
	}
	return r.ByPath(path)
}

// ByPath finds the resource of a path.
func (r Resources) ByPath(path string) (Resource, bool) {
	if r.publicOrigin == "" {
		return Resource{}, false
	}
	for _, resource := range resourceTable {
		if resource.Path == path {
			resource.URI = r.publicOrigin + resource.Path
			return resource, true
		}
	}
	return Resource{}, false
}

// Querier is what an admission reads from: the pool or the transaction that
// issues the tokens.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// ResourcePerson is the person an admission decides on.
type ResourcePerson struct {
	UserID int64
	Email  string
	At     time.Time
}

// ResourceAdmission decides whether a token of the resource may be issued to
// the person now, and whether one may be used. It answers nil, one of the
// three refusals below, or another error when it could not decide (the caller
// refuses as unavailable). The composition root supplies it: the rules belong
// to the server of the resource.
type ResourceAdmission interface {
	AdmitResource(ctx context.Context, q Querier, resource Resource, person ResourcePerson) error
}

// ResourceAdmissionFunc is a function as a ResourceAdmission.
type ResourceAdmissionFunc func(ctx context.Context, q Querier, resource Resource, person ResourcePerson) error

// AdmitResource implements ResourceAdmission.
func (f ResourceAdmissionFunc) AdmitResource(ctx context.Context, q Querier, resource Resource, person ResourcePerson) error {
	return f(ctx, q, resource, person)
}

// The refusals of an audience.
var (
	// ErrInvalidTarget: the audience is missing, unknown, not the one the
	// person approved, or sent by an `app` client (RFC 8707 `invalid_target`).
	ErrInvalidTarget = errors.New("nativeauth: invalid resource")
	// ErrResourceDisabled: the server of the resource is switched off.
	ErrResourceDisabled = errors.New("nativeauth: the resource is switched off")
	// ErrElevationActive: the person holds a break-glass elevation.
	ErrElevationActive = errors.New("nativeauth: the person holds an active elevation")
	// ErrReservedAccount: the person is the reserved break-glass account.
	ErrReservedAccount = errors.New("nativeauth: the reserved break-glass account")
)

// admitResource applies the composed admission. No admission is a refusal.
func (c Config) admitResource(ctx context.Context, q Querier, resource Resource, person ResourcePerson) error {
	if c.Admission == nil {
		return ErrResourceDisabled
	}
	err := c.Admission.AdmitResource(ctx, q, resource, person)
	switch {
	case err == nil, errors.Is(err, ErrResourceDisabled), errors.Is(err, ErrElevationActive), errors.Is(err, ErrReservedAccount):
		return err
	}
	return unavailable("admit the person to the resource", err)
}

// AdmitResource asks the composed admission about a person at the consent page.
// The token endpoint asks it again inside the transaction that issues.
func (s *Store) AdmitResource(ctx context.Context, resource Resource, person ResourcePerson) error {
	person.At = s.clock()
	return s.cfg.admitResource(ctx, s.pool, resource, person)
}

// audienceLockClass is the first key of the advisory lock between the grants
// that name an audience (shared) and the revocation of an audience (exclusive).
// Without it, a grant that read the setting just before it went off could
// commit its session just after the revocation, and the session would work
// again when the setting is turned on. It is taken before any row lock.
const audienceLockClass = 250026

func lockAudience(ctx context.Context, tx pgx.Tx, exclusive bool) error {
	query := `SELECT pg_advisory_xact_lock_shared($1, 0)`
	if exclusive {
		query = `SELECT pg_advisory_xact_lock($1, 0)`
	}
	_, err := tx.Exec(ctx, query, audienceLockClass)
	return err
}

// RevokeAudience revokes every live session of the resource at path with
// ReasonSettingOff, and ends every sign-in request for it that is not
// exchanged. It matches the path under ANY origin, so a session from before a
// change of the public origin is revoked too. It answers the number of
// sessions revoked. `app` sessions have no audience and are never touched.
func (s *Store) RevokeAudience(ctx context.Context, path string) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, unavailable("begin audience revocation", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	count, err := s.RevokeAudienceTx(ctx, tx, path)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, unavailable("commit audience revocation", err)
	}
	return count, nil
}

// audienceAtPath holds a `resource` column to a path under any origin. The
// whole path is compared: `/app/1/mcp/admin` is not `/mcp/admin`.
const audienceAtPath = `resource IS NOT NULL AND regexp_replace(resource, '^https?://[^/]+', '') = $1`

// RevokeAudienceTx is RevokeAudience inside the caller's transaction. No grant
// of an audience commits until that transaction ends.
func (s *Store) RevokeAudienceTx(ctx context.Context, tx pgx.Tx, path string) (int64, error) {
	if !strings.HasPrefix(path, "/") {
		return 0, ErrInvalidTarget
	}
	if err := lockAudience(ctx, tx, true); err != nil {
		return 0, unavailable("lock audience", err)
	}
	now := s.clock()
	if _, err := tx.Exec(ctx, `
		UPDATE elitea_auth.native_authorizations
		SET expires_at = LEAST(expires_at, $2), code_expires_at = LEAST(code_expires_at, $2)
		WHERE status IN ('pending', 'approved') AND `+audienceAtPath, path, now); err != nil {
		return 0, unavailable("end sign-in requests of an audience", err)
	}
	ids, err := collectIDs(ctx, tx, `
		SELECT id::text FROM elitea_auth.native_sessions
		WHERE revoked_at IS NULL AND `+audienceAtPath+`
		ORDER BY id
		FOR UPDATE`, path)
	if err != nil {
		return 0, unavailable("list sessions of an audience", err)
	}
	var count int64
	for _, id := range ids {
		revoked, err := revokeFamily(ctx, tx, id, ReasonSettingOff, nil)
		if err != nil {
			return 0, unavailable("revoke a session of an audience", err)
		}
		if revoked {
			count++
		}
	}
	return count, nil
}
