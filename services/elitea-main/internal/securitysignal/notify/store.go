package notify

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// DB is a pool, a connection or a transaction.
type DB interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// ErrRouteNotFound reports a route id the table does not hold.
var ErrRouteNotFound = errors.New("security signal notification route not found")

// ErrDefaultRoute refuses deleting the default route, or making a second
// one: the floor types' route cannot be removed (decision 8).
var ErrDefaultRoute = errors.New("the default security signal notification route cannot be removed or duplicated")

// ErrStore wraps every database failure of the store.
var ErrStore = errors.New("security signal notification route store failed")

// Store is the route store. Each method runs on the DB it was built with; a
// caller that needs a transaction builds a Store over it.
type Store struct{ db DB }

// NewStore builds the store over db.
func NewStore(db DB) *Store { return &Store{db: db} }

const routeColumns = `
id, name, enabled, min_severity, min_confidence, categories, project_ids,
include_floor_types, include_derived, recipient_kind, coalesce(recipient_permission, ''),
recipient_roles, recipient_user_ids, channels, rate_cap_per_hour, digest_hour_utc, is_default,
created_at, updated_at`

const routesTable = `elitea_runtime.security_signal_notification_routes`

// digestHourDefault is DefaultDigestHourUTC as SQL: the column default of
// shared 0372, for a route written with no hour.
const digestHourDefault = `8`

func scanRoute(row pgx.Row) (Route, error) {
	var (
		r                    Route
		digestHour           int
		severity, confidence string
		kind                 string
		channels             []string
	)
	err := row.Scan(&r.ID, &r.Name, &r.Enabled, &severity, &confidence, &r.Categories, &r.ProjectIDs,
		&r.IncludeFloorTypes, &r.IncludeDerived, &kind, &r.Recipients.Permission,
		&r.Recipients.Roles, &r.Recipients.UserIDs, &channels, &r.RateCapPerHour, &digestHour, &r.IsDefault,
		&r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return Route{}, err
	}
	r.DigestHourUTC = &digestHour
	r.MinSeverity = securitysignal.Severity(severity)
	r.MinConfidence = securitysignal.Confidence(confidence)
	r.Recipients.Kind = RecipientKind(kind)
	r.Channels = make([]Channel, len(channels))
	for i, c := range channels {
		r.Channels[i] = Channel(c)
	}
	return r, nil
}

func channelStrings(cs []Channel) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = string(c)
	}
	return out
}

func orEmpty[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ListRoutes returns every route, the default first, then the oldest first.
func (s *Store) ListRoutes(ctx context.Context) ([]Route, error) {
	rows, err := s.db.Query(ctx, `SELECT `+routeColumns+` FROM `+routesTable+` ORDER BY is_default DESC, created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("%w: list: %w", ErrStore, err)
	}
	defer rows.Close()
	var out []Route
	for rows.Next() {
		r, err := scanRoute(rows)
		if err != nil {
			return nil, fmt.Errorf("%w: scan: %w", ErrStore, err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%w: list: %w", ErrStore, err)
	}
	return out, nil
}

// GetRoute returns one route.
func (s *Store) GetRoute(ctx context.Context, id objectids.ObjectID) (Route, error) {
	r, err := scanRoute(s.db.QueryRow(ctx, `SELECT `+routeColumns+` FROM `+routesTable+` WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Route{}, ErrRouteNotFound
	}
	if err != nil {
		return Route{}, fmt.Errorf("%w: get: %w", ErrStore, err)
	}
	return r, nil
}

// DefaultRoute returns the default route (shared 0338 seeds it).
func (s *Store) DefaultRoute(ctx context.Context) (Route, error) {
	r, err := scanRoute(s.db.QueryRow(ctx, `SELECT `+routeColumns+` FROM `+routesTable+` WHERE is_default`))
	if errors.Is(err, pgx.ErrNoRows) {
		return Route{}, ErrRouteNotFound
	}
	if err != nil {
		return Route{}, fmt.Errorf("%w: default: %w", ErrStore, err)
	}
	return r, nil
}

// CreateRoute writes a new route, never a default one, and returns it.
func (s *Store) CreateRoute(ctx context.Context, r Route) (Route, error) {
	if r.IsDefault {
		return Route{}, ErrDefaultRoute
	}
	if err := r.Validate(); err != nil {
		return Route{}, err
	}
	created, err := scanRoute(s.db.QueryRow(ctx, `
INSERT INTO `+routesTable+` (
    name, enabled, min_severity, min_confidence, categories, project_ids,
    include_floor_types, include_derived, recipient_kind, recipient_permission,
    recipient_roles, recipient_user_ids, channels, rate_cap_per_hour, digest_hour_utc, is_default)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, NULLIF($10, ''), $11, $12, $13, $14,
        coalesce($15::smallint, `+digestHourDefault+`), false)
RETURNING `+routeColumns,
		r.Name, r.Enabled, string(r.MinSeverity), string(r.MinConfidence), orEmpty(r.Categories), orEmpty(r.ProjectIDs),
		r.IncludeFloorTypes, r.IncludeDerived, string(r.Recipients.Kind), r.Recipients.Permission,
		orEmpty(r.Recipients.Roles), orEmpty(r.Recipients.UserIDs), channelStrings(r.Channels), r.RateCapPerHour,
		r.DigestHourUTC))
	if err != nil {
		return Route{}, fmt.Errorf("%w: create: %w", ErrStore, err)
	}
	return created, nil
}

// UpdateRoute replaces every field of route r.ID but is_default, and returns
// the stored route. The default route stays the default, and stays the route
// of the floor types: an update of it that disables it, or drops the floor
// types or the derived signals, is refused with ErrDefaultRoute (decision 8:
// those signals always reach someone).
func (s *Store) UpdateRoute(ctx context.Context, r Route) (Route, error) {
	if err := r.Validate(); err != nil {
		return Route{}, err
	}
	keepsDefault := r.Enabled && r.IncludeFloorTypes && r.IncludeDerived
	updated, err := scanRoute(s.db.QueryRow(ctx, `
UPDATE `+routesTable+` SET
    name = $2, enabled = $3, min_severity = $4, min_confidence = $5, categories = $6,
    project_ids = $7, include_floor_types = $8, include_derived = $9, recipient_kind = $10,
    recipient_permission = NULLIF($11, ''), recipient_roles = $12, recipient_user_ids = $13,
    channels = $14, rate_cap_per_hour = $15, digest_hour_utc = coalesce($17::smallint, digest_hour_utc), updated_at = clock_timestamp()
WHERE id = $1 AND (NOT is_default OR $16::boolean)
RETURNING `+routeColumns,
		r.ID, r.Name, r.Enabled, string(r.MinSeverity), string(r.MinConfidence), orEmpty(r.Categories),
		orEmpty(r.ProjectIDs), r.IncludeFloorTypes, r.IncludeDerived, string(r.Recipients.Kind),
		r.Recipients.Permission, orEmpty(r.Recipients.Roles), orEmpty(r.Recipients.UserIDs),
		channelStrings(r.Channels), r.RateCapPerHour, keepsDefault, r.DigestHourUTC))
	if errors.Is(err, pgx.ErrNoRows) {
		if keepsDefault {
			return Route{}, ErrRouteNotFound
		}
		// Nothing updated: no such route, or the default route refused.
		if _, getErr := s.GetRoute(ctx, r.ID); getErr != nil {
			return Route{}, getErr
		}
		return Route{}, ErrDefaultRoute
	}
	if err != nil {
		return Route{}, fmt.Errorf("%w: update: %w", ErrStore, err)
	}
	return updated, nil
}

// DeleteRoute deletes a route that is not the default; its deliveries and
// counters go with it.
func (s *Store) DeleteRoute(ctx context.Context, id objectids.ObjectID) error {
	var isDefault bool
	err := s.db.QueryRow(ctx, `SELECT is_default FROM `+routesTable+` WHERE id = $1`, id).Scan(&isDefault)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrRouteNotFound
	}
	if err != nil {
		return fmt.Errorf("%w: delete: %w", ErrStore, err)
	}
	if isDefault {
		return ErrDefaultRoute
	}
	tag, err := s.db.Exec(ctx, `DELETE FROM `+routesTable+` WHERE id = $1 AND NOT is_default`, id)
	if err != nil {
		return fmt.Errorf("%w: delete: %w", ErrStore, err)
	}
	if tag.RowsAffected() == 0 {
		return ErrRouteNotFound
	}
	return nil
}

// MatchingRoutes returns the routes a committed signal matches.
func (s *Store) MatchingRoutes(ctx context.Context, signal SignalView) ([]Route, error) {
	routes, err := s.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	return Match(routes, signal), nil
}

// Resolved is one matching route and the users it reaches.
type Resolved struct {
	Route   Route
	UserIDs []objectids.UserID
}

// Resolve returns the matching routes of a committed signal with their
// resolved recipients. A route that resolves to nobody is still returned,
// with no user.
func (s *Store) Resolve(ctx context.Context, signal SignalView) ([]Resolved, error) {
	routes, err := s.MatchingRoutes(ctx, signal)
	if err != nil {
		return nil, err
	}
	out := make([]Resolved, 0, len(routes))
	for _, route := range routes {
		users, err := s.Recipients(ctx, route.Recipients)
		if err != nil {
			return nil, err
		}
		out = append(out, Resolved{Route: route, UserIDs: users})
	}
	return out, nil
}

// The recipient queries. A holder is a user with an administration-mode
// role that grants the permission (central grants: auth_core__user_role to
// auth_core__role to auth_core__role_permission); a suspended user is never
// a recipient. A deployment with no Security auditor therefore resolves the
// super_admin and admin holders, who hold security.signals.view by rule 2
// of decision 8 (shared 0327). A role the built-in record marks
// unassignable (the administration `system` role of a legacy-backed
// database) is never a way in: its holders are platform principals, not
// people to tell (the same rule as adminaccess's notice holders).
const (
	permissionHoldersSQL = `
SELECT DISTINCT u.id
  FROM public.auth_core__user AS u
  JOIN public.auth_core__user_role AS ur ON ur.user_id = u.id
  JOIN public.auth_core__role AS r ON r.id = ur.role_id AND r.mode = 'administration'
  JOIN public.auth_core__role_permission AS rp ON rp.role_id = r.id AND rp.permission = $1
 WHERE NOT u.suspended
   AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_role_seeds AS seed
                    WHERE seed.role_id = r.id AND seed.marker = 'unassignable')
 ORDER BY 1`
	roleHoldersSQL = `
SELECT DISTINCT u.id
  FROM public.auth_core__user AS u
  JOIN public.auth_core__user_role AS ur ON ur.user_id = u.id
  JOIN public.auth_core__role AS r ON r.id = ur.role_id AND r.mode = 'administration'
 WHERE r.name = ANY($1::text[]) AND NOT u.suspended
   AND NOT EXISTS (SELECT 1 FROM elitea_auth.admin_role_seeds AS seed
                    WHERE seed.role_id = r.id AND seed.marker = 'unassignable')
 ORDER BY 1`
	namedUsersSQL = `
SELECT u.id
  FROM public.auth_core__user AS u
 WHERE u.id = ANY($1::uuid[]) AND NOT u.suspended
 ORDER BY 1`
)

// Recipients resolves a route's recipients to user ids, ascending.
func (s *Store) Recipients(ctx context.Context, rc Recipients) ([]objectids.UserID, error) {
	var (
		query string
		arg   any
	)
	switch rc.Kind {
	case RecipientPermission:
		query, arg = permissionHoldersSQL, rc.Permission
	case RecipientRoles:
		if len(rc.Roles) == 0 {
			return nil, nil
		}
		query, arg = roleHoldersSQL, rc.Roles
	case RecipientUsers:
		if len(rc.UserIDs) == 0 {
			return nil, nil
		}
		query, arg = namedUsersSQL, rc.UserIDs
	default:
		return nil, fmt.Errorf("%w: recipients", ErrInvalidRoute)
	}
	rows, err := s.db.Query(ctx, query, arg)
	if err != nil {
		return nil, fmt.Errorf("%w: recipients: %w", ErrStore, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[objectids.UserID])
	if err != nil {
		return nil, fmt.Errorf("%w: recipients: %w", ErrStore, err)
	}
	return ids, nil
}
