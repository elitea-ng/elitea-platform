package notify

// The routes API's service (ADR-0058 decision 8 and decision 9, story
// E5.6d, issue 2673): the list and the reads of the routes, and the create,
// update and delete of one route with their audit event.
//
// Every write runs in one transaction that
//   - takes the routes' advisory lock, so the route before a change is the
//     one it replaces;
//   - refuses what would leave a floor type without its route
//     (securitysignal.ValidateFloorRoute: the default route cannot be
//     deleted, disabled, limited to projects or categories, or lose its
//     recipients), before the store's own refusals;
//   - writes the change and appends one config.changed security audit event
//     naming the route by id and the fields that changed, never a
//     recipient; a change that deletes, empties or narrows a route marks
//     that event with route_removed or route_narrowed
//     (securityaudit.MarkControlDisabled), and the audit observer
//     (securitysignal.InstallAuditSignals) raises one
//     platform.control_disabled per kind in the same transaction. A
//     widening change raises neither.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/userref"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal"
)

// The actions of the config.changed events of a route change.
const (
	ActionRouteCreated = "config.security_signal_routes.created"
	ActionRouteUpdated = "config.security_signal_routes.updated"
	ActionRouteDeleted = "config.security_signal_routes.deleted"
)

// RouteResource is the resource type of those events.
const RouteResource = "security_signal_notification_route"

// lockRoutesSQL serialises the route changes of every replica.
const lockRoutesSQL = `SELECT pg_advisory_xact_lock(hashtextextended('elitea.security_signal_notification_routes', 0))`

// TxDB is a pool: the reads run on it, each write in a transaction.
type TxDB interface {
	DB
	Begin(ctx context.Context) (pgx.Tx, error)
}

// RouteManager lists and changes the notification routes.
type RouteManager struct{ db TxDB }

// NewRouteManager builds the manager over db; nil without one.
func NewRouteManager(db TxDB) *RouteManager {
	if db == nil {
		return nil
	}
	return &RouteManager{db: db}
}

// List answers every route, the default first.
func (m *RouteManager) List(ctx context.Context) ([]Route, error) {
	return NewStore(m.db).ListRoutes(ctx)
}

// Get answers one route.
func (m *RouteManager) Get(ctx context.Context, id objectids.ObjectID) (Route, error) {
	return NewStore(m.db).GetRoute(ctx, id)
}

// Create writes a new route (never a default one).
func (m *RouteManager) Create(ctx context.Context, r Route, authorID objectids.UserID) (Route, error) {
	var created Route
	err := m.change(ctx, authorID, ActionRouteCreated, func(tx pgx.Tx) (*Route, *Route, error) {
		if err := CheckFloorRoute(nil, &r); err != nil {
			return nil, nil, err
		}
		var err error
		created, err = NewStore(tx).CreateRoute(ctx, r)
		return nil, &created, err
	})
	return created, err
}

// Update replaces every field of route r.ID but whether it is the default.
func (m *RouteManager) Update(ctx context.Context, r Route, authorID objectids.UserID) (Route, error) {
	var updated Route
	err := m.change(ctx, authorID, ActionRouteUpdated, func(tx pgx.Tx) (*Route, *Route, error) {
		store := NewStore(tx)
		before, err := store.GetRoute(ctx, r.ID)
		if err != nil {
			return nil, nil, err
		}
		after := r
		after.IsDefault = before.IsDefault
		if err := CheckFloorRoute(&before, &after); err != nil {
			return nil, nil, err
		}
		updated, err = store.UpdateRoute(ctx, r)
		return &before, &updated, err
	})
	return updated, err
}

// Delete deletes a route that is not the default.
func (m *RouteManager) Delete(ctx context.Context, id objectids.ObjectID, authorID objectids.UserID) error {
	return m.change(ctx, authorID, ActionRouteDeleted, func(tx pgx.Tx) (*Route, *Route, error) {
		store := NewStore(tx)
		before, err := store.GetRoute(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		if err := CheckFloorRoute(&before, nil); err != nil {
			return nil, nil, err
		}
		return &before, nil, store.DeleteRoute(ctx, id)
	})
}

// CheckFloorRoute is securitysignal.ValidateFloorRoute over a change of the
// store's routes: before nil is a create, after nil a delete.
func CheckFloorRoute(before, after *Route) error {
	return securitysignal.ValidateFloorRoute(securitysignal.RouteChange{Before: floorView(before), After: floorView(after)})
}

// floorView is what ValidateFloorRoute reads of a route. A disabled route
// sends no floor type.
func floorView(r *Route) *securitysignal.Route {
	if r == nil {
		return nil
	}
	v := &securitysignal.Route{
		Default: r.IsDefault, AllFloorTypes: r.Enabled && r.IncludeFloorTypes,
		Projects: r.ProjectIDs, Categories: r.Categories,
	}
	switch r.Recipients.Kind {
	case RecipientPermission:
		v.RecipientPermission = r.Recipients.Permission
	case RecipientUsers:
		v.Recipients = r.Recipients.UserIDs
	}
	return v
}

// change runs one write in a transaction with its audit event: write
// answers the route before (nil for a create) and after (nil for a delete).
func (m *RouteManager) change(ctx context.Context, authorID objectids.UserID, action string,
	write func(pgx.Tx) (*Route, *Route, error)) error {
	if !authorID.Valid() {
		return errors.New("security signal notification routes: an author is required")
	}
	tx, err := m.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("%w: begin: %w", ErrStore, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := tx.Exec(ctx, lockRoutesSQL); err != nil {
		return fmt.Errorf("%w: lock: %w", ErrStore, err)
	}
	before, after, err := write(tx)
	if err != nil {
		return err
	}
	if err := appendRouteEvent(ctx, tx, action, authorID, before, after); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("%w: commit: %w", ErrStore, err)
	}
	return nil
}

var (
	routeAuditOnce     sync.Once
	routeAuditAppender *securityaudit.PostgresAppender
	routeAuditErr      error
)

func routeAppender() (*securityaudit.PostgresAppender, error) {
	routeAuditOnce.Do(func() {
		routeAuditAppender, routeAuditErr = securityaudit.NewPostgresAppender("elitea-main")
	})
	return routeAuditAppender, routeAuditErr
}

// appendRouteEvent appends the config.changed event of one route change,
// marked with its detection-weakening change kinds.
func appendRouteEvent(ctx context.Context, tx pgx.Tx, action string, authorID objectids.UserID, before, after *Route) error {
	appender, err := routeAppender()
	if err != nil {
		return fmt.Errorf("security signal notification routes: the audit appender: %w", err)
	}
	var id objectids.ObjectID
	if after != nil {
		id = after.ID
	} else if before != nil {
		id = before.ID
	}
	event := securityaudit.SecurityEvent{
		Type:         securityaudit.TypeConfigChanged,
		Action:       action,
		Effect:       securityaudit.EffectAllow,
		Reasons:      RouteChangeReasons(before, after),
		PrincipalRef: userref.Ref(authorID),
		ResourceType: RouteResource,
		ResourceID:   id.String(),
	}
	securityaudit.MarkControlDisabled(&event, RouteWeakening(before, after)...)
	if _, err := appender.AppendRecord(ctx, tx, event); err != nil {
		return fmt.Errorf("security signal notification routes: append the audit event: %w", err)
	}
	return nil
}

// RouteChangeReasons answers the reason codes of a route change's
// config.changed event: "created", "deleted", or "changed:<field>" for each
// field whose value changed (never the value: a recipient list names
// people), or "no_change".
func RouteChangeReasons(before, after *Route) []string {
	switch {
	case before == nil:
		return []string{"created"}
	case after == nil:
		return []string{"deleted"}
	}
	var out []string
	for _, f := range changedFields(*before, *after) {
		if reason := "changed:" + f; securityaudit.IsReasonCode(reason) {
			out = append(out, reason)
		}
	}
	if len(out) == 0 {
		return []string{"no_change"}
	}
	return out
}

func changedFields(b, a Route) []string {
	var out []string
	add := func(changed bool, field string) {
		if changed {
			out = append(out, field)
		}
	}
	add(b.Name != a.Name, "name")
	add(b.Enabled != a.Enabled, "enabled")
	add(b.MinSeverity != a.MinSeverity, "min_severity")
	add(b.MinConfidence != a.MinConfidence, "min_confidence")
	add(!sameSet(b.Categories, a.Categories), "categories")
	add(!sameSet(b.ProjectIDs, a.ProjectIDs), "project_ids")
	add(b.IncludeFloorTypes != a.IncludeFloorTypes, "include_floor_types")
	add(b.IncludeDerived != a.IncludeDerived, "include_derived")
	add(b.Recipients.Kind != a.Recipients.Kind || b.Recipients.Permission != a.Recipients.Permission ||
		!sameSet(b.Recipients.Roles, a.Recipients.Roles) || !sameSet(b.Recipients.UserIDs, a.Recipients.UserIDs), "recipients")
	add(!sameSet(b.Channels, a.Channels), "channels")
	add(b.RateCapPerHour != a.RateCapPerHour, "rate_cap_per_hour")
	add(b.DigestHour() != a.DigestHour(), "digest_hour_utc")
	return out
}

// RouteWeakening answers the change kinds of platform.control_disabled
// (ADR-0058 decision 8) that a route change makes: route_removed when the
// route is deleted, switched off, or left with nobody to reach (an empty
// list of roles or users), and otherwise route_narrowed when it now matches
// fewer signals (a higher severity or confidence threshold; categories or
// projects where it had none, or fewer of them; floor types or derived
// signals dropped), reaches fewer people (recipients that are not a
// superset of the ones before) or delivers less (a channel dropped, a lower
// rate cap). A create, and a change that only widens or renames, answers
// none.
func RouteWeakening(before, after *Route) []string {
	if before == nil {
		return nil
	}
	if !before.Enabled || before.reachesNobody() {
		// It sent nothing before: nothing can be removed or narrowed.
		return nil
	}
	if after == nil || !after.Enabled || after.reachesNobody() {
		return []string{securitysignal.ChangeRouteRemoved}
	}
	if narrows(*before, *after) {
		return []string{securitysignal.ChangeRouteNarrowed}
	}
	return nil
}

// reachesNobody: a route of named roles or users that names none.
func (r Route) reachesNobody() bool {
	switch r.Recipients.Kind {
	case RecipientRoles:
		return len(r.Recipients.Roles) == 0
	case RecipientUsers:
		return len(r.Recipients.UserIDs) == 0
	}
	return false
}

func narrows(b, a Route) bool {
	return a.MinSeverity.Rank() > b.MinSeverity.Rank() ||
		ConfidenceRank(a.MinConfidence, "") > ConfidenceRank(b.MinConfidence, "") ||
		narrowsFilter(b.Categories, a.Categories) ||
		narrowsFilter(b.ProjectIDs, a.ProjectIDs) ||
		(b.IncludeFloorTypes && !a.IncludeFloorTypes) ||
		(b.IncludeDerived && !a.IncludeDerived) ||
		!recipientsCover(b.Recipients, a.Recipients) ||
		!covers(a.Channels, b.Channels) ||
		a.RateCapPerHour < b.RateCapPerHour
}

// narrowsFilter: a filter (empty is everything) that now admits less.
func narrowsFilter[T comparable](before, after []T) bool {
	if len(after) == 0 {
		return false
	}
	return len(before) == 0 || !covers(after, before)
}

// recipientsCover: the recipients after reach everyone the ones before did,
// judged by what the route names (the same permission, or a superset of
// roles or users); a change of kind narrows.
func recipientsCover(before, after Recipients) bool {
	if before.Kind != after.Kind {
		return false
	}
	switch before.Kind {
	case RecipientPermission:
		return before.Permission == after.Permission
	case RecipientRoles:
		return covers(after.Roles, before.Roles)
	case RecipientUsers:
		return covers(after.UserIDs, before.UserIDs)
	}
	return false
}

// covers: every element of part is in whole.
func covers[T comparable](whole, part []T) bool {
	for _, v := range part {
		if !slices.Contains(whole, v) {
			return false
		}
	}
	return true
}

func sameSet[T comparable](a, b []T) bool { return covers(a, b) && covers(b, a) }
