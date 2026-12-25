package notify

// The recipient scope of a notification (ADR-0058 decision 9; the tenant
// scope of E0.18, issue 2644). A route names its recipients (a permission,
// administration roles or named users), and a route may span projects, so
// the route alone does not say what a recipient may see. The dispatcher
// decides it per signal, at delivery time, because permissions change after
// a route is saved:
//
//   - a recipient who holds the central security.signals.view receives
//     every signal the route matches;
//   - any other recipient receives a signal (bell, e-mail, digest) only
//     when it is of a project in which they hold
//     security.signals.project.view now, resolved the way the project
//     surface's gate resolves it;
//   - a platform-partition signal reaches only holders of the central view.
//
// The hourly "more signals" notice names no signal and is unchanged.

import (
	"context"
	"errors"
	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"log/slog"
	"sync"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ProjectViews answers whether a user holds security.signals.project.view
// in a project. A refusal is false; an error is a failure to decide, and
// fails the page (it is read again on the next pass).
type ProjectViews interface {
	HoldsProjectView(ctx context.Context, userID objectids.UserID, projectID objectids.ProjectID) (bool, error)
}

// ResolverProjectViews answers through a permission resolver in the
// default mode, the resolver the project surface's gate uses
// (apimw.RequireResolvedPermissions). auth.ErrPermissionDenied (an unknown
// or suspended user, a missing or suspended project) is false.
type ResolverProjectViews struct {
	Resolver auth.PermissionResolver
}

// HoldsProjectView implements ProjectViews.
func (r ResolverProjectViews) HoldsProjectView(ctx context.Context, userID objectids.UserID, projectID objectids.ProjectID) (bool, error) {
	if r.Resolver == nil || !userID.Valid() || !projectID.Valid() {
		return false, nil
	}
	id := userID.String()
	res, err := r.Resolver.ResolvePermissions(ctx, auth.User{ID: id, UserID: id}, auth.PermissionModeDefault,
		projectID.String())
	if errors.Is(err, auth.ErrPermissionDenied) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	for _, p := range res.Permissions {
		if p == adminaccess.SecuritySignalsProjectView {
			return true, nil
		}
	}
	return false, nil
}

// DenyProjectViews is a ProjectViews that holds no project view for anyone:
// only holders of the central view receive notifications. For a dispatcher
// built where no recipient scope is wanted (a route surface composition);
// production passes ResolverProjectViews.
type DenyProjectViews struct{}

// HoldsProjectView implements ProjectViews.
func (DenyProjectViews) HoldsProjectView(context.Context, objectids.UserID, objectids.ProjectID) (bool, error) {
	return false, nil
}

type viewKey struct {
	user    objectids.UserID
	project objectids.ProjectID
}

// viewCache answers ProjectViews for the dispatcher, each (user, project)
// answer kept for one pass (RunOnce resets it), so a pass's pages and its
// digest fold ask the resolver once per pair, not once per signal, and a
// permission change counts from the next pass. A failed resolution is
// logged and answers false for this signal (the rule fails closed) without
// failing the page: one recipient's lookup must not hold back every other
// recipient's notifications. It is not cached, so the next signal asks
// again.
type viewCache struct {
	views  ProjectViews
	logger *slog.Logger

	mu   sync.Mutex
	held map[viewKey]bool
}

func newViewCache(views ProjectViews, logger *slog.Logger) *viewCache {
	return &viewCache{views: views, logger: logger, held: map[viewKey]bool{}}
}

// reset forgets every answer: the start of a pass.
func (c *viewCache) reset() {
	c.mu.Lock()
	c.held = map[viewKey]bool{}
	c.mu.Unlock()
}

func (c *viewCache) holds(ctx context.Context, user objectids.UserID, project objectids.ProjectID) bool {
	if c == nil || c.views == nil {
		return false
	}
	key := viewKey{user, project}
	c.mu.Lock()
	held, ok := c.held[key]
	c.mu.Unlock()
	if ok {
		return held
	}
	held, err := c.views.HoldsProjectView(ctx, user, project)
	if err != nil {
		c.logger.ErrorContext(ctx, "security signal notification: the recipient's project view could not be resolved; not sent to them",
			"user_id", user, "project_id", project, "err", err)
		return false
	}
	c.mu.Lock()
	c.held[key] = held
	c.mu.Unlock()
	return held
}

// recipientScope applies the rule with the central holders of one page or
// fold.
type recipientScope struct {
	views   *viewCache
	central map[objectids.UserID]bool
}

// allows reports whether user may receive a signal of projectID (0 is the
// platform partition).
func (s recipientScope) allows(ctx context.Context, user objectids.UserID, projectID objectids.ProjectID) bool {
	if s.central[user] {
		return true
	}
	if !projectID.Valid() {
		return false
	}
	return s.views.holds(ctx, user, projectID)
}
