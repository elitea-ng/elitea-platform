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
	"strconv"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// ProjectViews answers whether a user holds security.signals.project.view
// in a project. A refusal is false; an error is a failure to decide, and
// fails the page (it is read again on the next pass).
type ProjectViews interface {
	HoldsProjectView(ctx context.Context, userID, projectID int64) (bool, error)
}

// ResolverProjectViews answers through a permission resolver in the
// default mode, the resolver the project surface's gate uses
// (apimw.RequireResolvedPermissions). auth.ErrPermissionDenied (an unknown
// or suspended user, a missing or suspended project) is false.
type ResolverProjectViews struct {
	Resolver auth.PermissionResolver
}

// HoldsProjectView implements ProjectViews.
func (r ResolverProjectViews) HoldsProjectView(ctx context.Context, userID, projectID int64) (bool, error) {
	if r.Resolver == nil || userID <= 0 || projectID <= 0 {
		return false, nil
	}
	id := strconv.FormatInt(userID, 10)
	res, err := r.Resolver.ResolvePermissions(ctx, auth.User{ID: id, UserID: id}, auth.PermissionModeDefault,
		strconv.FormatInt(projectID, 10))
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

type viewKey struct{ user, project int64 }

// recipientScope applies the rule for one page: the central holders read
// once, each (recipient, project) answer cached for the page.
type recipientScope struct {
	views   ProjectViews
	central map[int64]bool
	held    map[viewKey]bool
}

// allows reports whether user may receive a signal of projectID (0 is the
// platform partition).
func (s recipientScope) allows(ctx context.Context, user, projectID int64) (bool, error) {
	if s.central[user] {
		return true, nil
	}
	if projectID <= 0 || s.views == nil {
		return false, nil
	}
	key := viewKey{user, projectID}
	if held, ok := s.held[key]; ok {
		return held, nil
	}
	held, err := s.views.HoldsProjectView(ctx, user, projectID)
	if err != nil {
		return false, err
	}
	s.held[key] = held
	return held, nil
}
