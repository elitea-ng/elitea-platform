package nativeauth

// # The audiences of an `mcp` session (ADR-0064 decision 4 and Amendment 2)
//
// An `mcp`-kind client signs in for ONE protected resource of this deployment
// (RFC 8707). The session records the resource's URI, and only the server of
// that resource accepts its token. This file is the only place that says which
// resources exist and how long a session of each lives, with no new column:
//
//	{origin}/mcp/admin          the administration MCP endpoint
//	{origin}/app/{project}/mcp  the project MCP server of one project
//	{origin}/llm                the model endpoint
//
// A URI that the table does not name is refused at the authorize and token
// endpoints and at every resource server. A deployment with no public origin
// has no resource: an audience must never follow the Host header of a request.
//
// Listing a resource here does not open a route. A token is issued only when
// the composed ResourceAdmission admits the resource (the composition root
// admits the administration endpoint and nothing else today), and only a
// resource server that builds a ResourceValidator for its own resource
// accepts the token.

import (
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/publicorigin"
)

// AdminMCPPath is the path of the administration MCP endpoint.
const AdminMCPPath = "/mcp/admin"

// ModelPath is the path of the model endpoint.
const ModelPath = "/llm"

// ProjectMCPPath is the path of the project MCP server of a project.
func ProjectMCPPath(projectID objectids.ProjectID) string {
	return "/app/" + strconv.FormatInt(projectID.Int64(), 10) + "/mcp"
}

// ResourceKind says which of the three protected resources a Resource is.
type ResourceKind string

// The kinds of resource.
const (
	ResourceAdminMCP   ResourceKind = "admin_mcp"
	ResourceProjectMCP ResourceKind = "project_mcp"
	ResourceModel      ResourceKind = "model"
)

// The window of the recent sign-in that approves a client of the project MCP
// server or the model endpoint (ADR-0064 A2.4): 8 hours unless the deployment
// lowers it, never below the administration endpoint's 15 minutes and never
// above 24 hours.
const (
	DefaultCodingConsentMaxAge = 8 * time.Hour
	MinCodingConsentMaxAge     = 15 * time.Minute
	MaxCodingConsentMaxAge     = 24 * time.Hour
)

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

// The lifetimes of each resource and the ceilings of the ones that can be set.
// They are constants of this binary: a setting can lower them or raise them
// up to the ceiling, never past it.
const (
	AdminAccessTTL  = 10 * time.Minute
	AdminSessionTTL = 8 * time.Hour

	CodingAccessTTL  = 15 * time.Minute
	CodingIdleTTL    = 14 * 24 * time.Hour
	CodingSessionTTL = 30 * 24 * time.Hour

	// MaxCodingIdleTTL and MaxCodingSessionTTL are the ceilings of the idle
	// time and of the absolute cap (ADR-0064 A2.5).
	MaxCodingIdleTTL    = 90 * 24 * time.Hour
	MaxCodingSessionTTL = 90 * 24 * time.Hour
	// The ceiling and the floor of an access token are those of an `app`
	// session (MaxAccessTokenTTL, MinAccessTokenTTL).
)

// lifetimeTable is the lifetimes of each resource. It is a struct, not a map,
// so that a Config holding it stays comparable.
type lifetimeTable struct{ admin, project, model ResourceLifetimes }

// defaultLifetimes is the table of lifetimes of each resource.
var defaultLifetimes = lifetimeTable{
	admin:   ResourceLifetimes{Access: AdminAccessTTL, Idle: AdminSessionTTL, Session: AdminSessionTTL},
	project: ResourceLifetimes{Access: CodingAccessTTL, Idle: CodingIdleTTL, Session: CodingSessionTTL},
	model:   ResourceLifetimes{Access: CodingAccessTTL, Idle: CodingIdleTTL, Session: CodingSessionTTL},
}

// of is the lifetimes of a kind; a kind that is none has none, so a session of
// it would end at once.
func (t lifetimeTable) of(kind ResourceKind) ResourceLifetimes {
	switch kind {
	case ResourceAdminMCP:
		return t.admin
	case ResourceProjectMCP:
		return t.project
	case ResourceModel:
		return t.model
	}
	return ResourceLifetimes{}
}

// Resource is one protected resource of this deployment.
type Resource struct {
	Kind ResourceKind
	// URI is the audience in its canonical form: what a session stores.
	URI string
	// Path is the URI below the public origin.
	Path string
	// ProjectID is the project of a project MCP resource, 0 for the others.
	ProjectID objectids.ProjectID
	Lifetimes ResourceLifetimes
}

// ErrLifetime is a lifetime that cannot be set. Its message names the
// resource, the value and the limit.
var ErrLifetime = errors.New("nativeauth: lifetime not allowed")

// Resources are the protected resources under one public origin. The zero
// value holds none, so it refuses every audience.
type Resources struct {
	publicOrigin string
	lifetimes    lifetimeTable
}

// NewResources builds the resources of a public origin
// (publicorigin.Normalize), with the lifetimes of the table. An empty origin,
// or one that is not an origin, has none.
func NewResources(publicOrigin string) Resources {
	r := Resources{lifetimes: defaultLifetimes}
	origin, _, err := publicorigin.Normalize(publicOrigin)
	if err != nil {
		slog.Warn("nativeauth: the public origin is not an origin, so no MCP resource is served", "err", err)
		return r
	}
	r.publicOrigin = origin
	return r
}

// NewResourcesWithLifetimes is NewResources with configured lifetimes for the
// project MCP server and the model endpoint. A zero field keeps the default.
// A value past its ceiling, or an idle time longer than the cap, is an error
// and nothing is cut to fit. The administration endpoint has no setting: a
// value for it is an error too.
func NewResourcesWithLifetimes(publicOrigin string, configured map[ResourceKind]ResourceLifetimes) (Resources, error) {
	merged := defaultLifetimes
	for kind, set := range configured {
		var base *ResourceLifetimes
		switch kind {
		case ResourceAdminMCP:
			return Resources{}, fmt.Errorf("%w: the sessions of the administration endpoint last %s and %s, and have no setting",
				ErrLifetime, AdminAccessTTL, AdminSessionTTL)
		case ResourceProjectMCP:
			base = &merged.project
		case ResourceModel:
			base = &merged.model
		default:
			return Resources{}, fmt.Errorf("%w: %q is not a resource", ErrLifetime, kind)
		}
		if set.Access != 0 {
			base.Access = set.Access
		}
		if set.Session != 0 {
			base.Session = set.Session
			// A shorter cap alone also shortens the default idle time, which
			// would otherwise exceed it through no choice of the operator.
			base.Idle = min(base.Idle, set.Session)
		}
		if set.Idle != 0 {
			base.Idle = set.Idle
		}
		if err := validateCodingLifetimes(kind, *base); err != nil {
			return Resources{}, err
		}
	}
	r := NewResources(publicOrigin)
	r.lifetimes = merged
	return r, nil
}

func validateCodingLifetimes(kind ResourceKind, l ResourceLifetimes) error {
	switch {
	case l.Access < MinAccessTokenTTL || l.Access > MaxAccessTokenTTL:
		return fmt.Errorf("%w: the access token of %s must last between %s and %s, not %s",
			ErrLifetime, kind, MinAccessTokenTTL, MaxAccessTokenTTL, l.Access)
	case l.Session <= 0 || l.Session > MaxCodingSessionTTL:
		return fmt.Errorf("%w: the session cap of %s must be above 0 and at most %s, not %s",
			ErrLifetime, kind, MaxCodingSessionTTL, l.Session)
	case l.Idle <= 0 || l.Idle > MaxCodingIdleTTL:
		return fmt.Errorf("%w: the idle timeout of %s must be above 0 and at most %s, not %s",
			ErrLifetime, kind, MaxCodingIdleTTL, l.Idle)
	case l.Idle > l.Session:
		return fmt.Errorf("%w: the idle timeout of %s (%s) must not exceed its session cap (%s)",
			ErrLifetime, kind, l.Idle, l.Session)
	}
	return nil
}

// Lookup finds the resource of a URI. The URI is compared in its canonical
// form (CanonicalResourceURI): scheme and host in lower case, no default port,
// no trailing slash, unreserved characters unescaped. A URI with a dot
// segment, an escaped separator, a query, a fragment or userinfo names no
// resource.
func (r Resources) Lookup(uri string) (Resource, bool) {
	if r.publicOrigin == "" {
		return Resource{}, false
	}
	origin, path, ok := splitResourceURI(uri)
	if !ok || origin != r.publicOrigin {
		return Resource{}, false
	}
	return r.ByPath(path)
}

// ByPath finds the resource of a path. The path must be in canonical form:
// `/llm/` is not a path of a resource, though `{origin}/llm/` is a URI of one.
func (r Resources) ByPath(path string) (Resource, bool) {
	if r.publicOrigin == "" {
		return Resource{}, false
	}
	resource := Resource{Path: path}
	switch path {
	case AdminMCPPath:
		resource.Kind = ResourceAdminMCP
	case ModelPath:
		resource.Kind = ResourceModel
	default:
		project, ok := projectOfPath(path)
		if !ok {
			return Resource{}, false
		}
		resource.Kind, resource.ProjectID = ResourceProjectMCP, objectids.ProjectIDFromInt64(project)
	}
	resource.URI = r.publicOrigin + path
	resource.Lifetimes = r.lifetimes.of(resource.Kind)
	return resource, true
}

// projectOfPath reads `/app/{project}/mcp`. The project is a positive number
// in decimal with no sign and no leading zero, so one project has one path.
func projectOfPath(path string) (int64, bool) {
	rest, ok := strings.CutPrefix(path, "/app/")
	if !ok {
		return 0, false
	}
	digits, ok := strings.CutSuffix(rest, "/mcp")
	if !ok || digits == "" || digits[0] == '0' || len(digits) > 10 {
		return 0, false
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(digits, 10, 32)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}

// maxResourceURILength bounds what is parsed.
const maxResourceURILength = 2048

// splitResourceURI reads a URI into its canonical origin and path. It refuses
// what has no single canonical form instead of guessing: anything outside
// printable ASCII, a query, a fragment, userinfo, an empty or a dot segment, a
// percent-escape of anything but an unreserved character (so `%2F` and `%2e`
// never become a separator or a dot), and an origin alone.
func splitResourceURI(raw string) (origin, path string, ok bool) {
	if raw == "" || len(raw) > maxResourceURILength {
		return "", "", false
	}
	for i := 0; i < len(raw); i++ {
		if c := raw[i]; c <= ' ' || c >= 0x7f || c == '\\' || c == '?' || c == '#' {
			return "", "", false
		}
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.Host == "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", "", false
	}
	// Normalize lower-cases the scheme and the host, drops a default port and
	// refuses any scheme but http and https.
	origin, _, err = publicorigin.Normalize(u.Scheme + "://" + u.Host)
	if err != nil || origin == "" {
		return "", "", false
	}
	path, ok = canonicalPath(u.EscapedPath())
	if !ok {
		return "", "", false
	}
	return origin, path, true
}

// canonicalPath unescapes the unreserved characters, refuses every other
// escape, and drops one trailing slash.
func canonicalPath(escaped string) (string, bool) {
	if !strings.HasPrefix(escaped, "/") {
		return "", false
	}
	escaped = strings.TrimSuffix(escaped, "/")
	var out strings.Builder
	for _, segment := range strings.Split(escaped, "/")[1:] {
		var decoded strings.Builder
		for i := 0; i < len(segment); i++ {
			c := segment[i]
			if c == '%' {
				if i+2 >= len(segment) {
					return "", false
				}
				value, err := strconv.ParseUint(segment[i+1:i+3], 16, 8)
				if err != nil || !unreserved(byte(value)) {
					return "", false
				}
				c = byte(value)
				i += 2
			}
			decoded.WriteByte(c)
		}
		if decoded.Len() == 0 || decoded.String() == "." || decoded.String() == ".." {
			return "", false
		}
		out.WriteByte('/')
		out.WriteString(decoded.String())
	}
	if out.Len() == 0 {
		return "", false
	}
	return out.String(), true
}

func unreserved(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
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

// LifetimeSource answers the configured idle time and cap of the sessions of a
// resource, false for a resource that has none. The access token lifetime is
// not configurable and is never taken from it.
type LifetimeSource interface {
	ResourceLifetimes(ctx context.Context, q Querier, kind ResourceKind) (ResourceLifetimes, bool)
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
	// ErrResourceNotAllowed: the resource names a kind this deployment does not
	// allow a sign-in for at all, whatever its switches say.
	ErrResourceNotAllowed = errors.New("nativeauth: the resource is not allowed")
	// ErrElevationActive: the person holds a break-glass elevation.
	ErrElevationActive = errors.New("nativeauth: the person holds an active elevation")
	// ErrReservedAccount: the person is the reserved break-glass account.
	ErrReservedAccount = errors.New("nativeauth: the reserved break-glass account")
)

// admitResource applies the composed admission, then, for a project MCP
// resource, the person's membership of its project. No admission is a
// refusal, and so is a resource the admission does not know: the table alone
// never admits anyone.
func (c Config) admitResource(ctx context.Context, q Querier, resource Resource, person ResourcePerson) error {
	if c.Admission == nil {
		return ErrResourceDisabled
	}
	err := c.Admission.AdmitResource(ctx, q, resource, person)
	switch {
	case err == nil:
	case errors.Is(err, ErrResourceDisabled), errors.Is(err, ErrResourceNotAllowed), errors.Is(err, ErrElevationActive),
		errors.Is(err, ErrReservedAccount), errors.Is(err, ErrInvalidTarget):
		return err
	default:
		return unavailable("admit the person to the resource", err)
	}
	if resource.Kind == ResourceProjectMCP {
		return admitProjectMember(ctx, q, resource, person)
	}
	return nil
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

// audienceOfKind holds a `resource` column to every path of a kind of resource
// under any origin: the one path of the administration endpoint and of the
// model endpoint, and the path of every project of the project MCP server (the
// form projectOfPath reads: a positive number with no leading zero).
const audienceOfKind = `resource IS NOT NULL AND (
	CASE $1::text
		WHEN 'admin_mcp' THEN regexp_replace(resource, '^https?://[^/]+', '') = '` + AdminMCPPath + `'
		WHEN 'model' THEN regexp_replace(resource, '^https?://[^/]+', '') = '` + ModelPath + `'
		WHEN 'project_mcp' THEN regexp_replace(resource, '^https?://[^/]+', '') ~ '^/app/[1-9][0-9]{0,9}/mcp$'
		ELSE FALSE
	END)`

// RevokeKind revokes every live session of every resource of a kind (all the
// projects of the project MCP server, the model endpoint) with
// ReasonSettingOff, and ends every sign-in request for them that is not
// exchanged. Sessions of the other kinds and `app` sessions are never touched.
func (s *Store) RevokeKind(ctx context.Context, kind ResourceKind) (int64, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, unavailable("begin audience revocation", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	count, err := s.RevokeKindTx(ctx, tx, kind)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, unavailable("commit audience revocation", err)
	}
	return count, nil
}

// RevokeAudienceTx is RevokeAudience inside the caller's transaction. No grant
// of an audience commits until that transaction ends.
func (s *Store) RevokeAudienceTx(ctx context.Context, tx pgx.Tx, path string) (int64, error) {
	if !strings.HasPrefix(path, "/") {
		return 0, ErrInvalidTarget
	}
	return s.revokeWhere(ctx, tx, audienceAtPath, path)
}

// RevokeKindTx is RevokeKind inside the caller's transaction.
func (s *Store) RevokeKindTx(ctx context.Context, tx pgx.Tx, kind ResourceKind) (int64, error) {
	switch kind {
	case ResourceAdminMCP, ResourceProjectMCP, ResourceModel:
		return s.revokeWhere(ctx, tx, audienceOfKind, string(kind))
	}
	return 0, ErrInvalidTarget
}

// revokeWhere revokes the sessions whose resource matches condition, which
// takes the one argument.
func (s *Store) revokeWhere(ctx context.Context, tx pgx.Tx, condition, arg string) (int64, error) {
	if err := lockAudience(ctx, tx, true); err != nil {
		return 0, unavailable("lock audience", err)
	}
	now := s.clock()
	if _, err := tx.Exec(ctx, `
		UPDATE elitea_auth.native_authorizations
		SET expires_at = LEAST(expires_at, $2), code_expires_at = LEAST(code_expires_at, $2)
		WHERE status IN ('pending', 'approved') AND `+condition, arg, now); err != nil {
		return 0, unavailable("end sign-in requests of an audience", err)
	}
	ids, err := collectIDs(ctx, tx, `
		SELECT id::text FROM elitea_auth.native_sessions
		WHERE revoked_at IS NULL AND `+condition+`
		ORDER BY id
		FOR UPDATE`, arg)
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
