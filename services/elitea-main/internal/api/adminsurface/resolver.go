package adminsurface

import (
	"context"
	"sync"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/audit"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// Resolver is the recording permission resolver. It holds no state of its
// own: every request Drive sends carries a recorder in its context, and the
// resolver answers from it. A resolution with no recorder in its context (a
// goroutine that outlived its request, or a request Drive did not send) is
// refused and counted as an orphan, so it cannot pass unnoticed.
//
// It implements auth.PermissionResolver and auth.MembershipPermissionResolver.
type Resolver struct {
	mu      sync.Mutex
	orphans []Call
}

// Call is one permission resolution a request made.
type Call struct {
	Mode      string
	ProjectID string
	// Caller is the function that asked, e.g.
	// ".../internal/api/v2/admin.(*Handler).hasAdministrationPermission".
	Caller string
	// Gate is true when the caller is in internal/api/middleware, in front of
	// the handler (RequireCentralPermissions and its siblings, the maintenance
	// window), false when the check is in a handler. The in-handler helpers of
	// that package (HoldsPermissionIn, HoldsResolvedPermission) name the
	// handler that called them instead.
	Gate bool
}

// Orphans answers the resolutions that reached the resolver without a recorder.
func (r *Resolver) Orphans() []Call {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Call(nil), r.orphans...)
}

// ResolvePermissions answers through the request's recorder.
func (r *Resolver) ResolvePermissions(
	ctx context.Context, _ auth.User, mode string, projectID string,
) (auth.PermissionResolution, error) {
	return r.answer(ctx, mode, projectID)
}

// ResolveMembershipPermissions answers through the request's recorder, as a
// resolution with no project.
func (r *Resolver) ResolveMembershipPermissions(
	ctx context.Context, _ auth.User, mode string,
) (auth.PermissionResolution, error) {
	return r.answer(ctx, mode, "")
}

func (r *Resolver) answer(ctx context.Context, mode, projectID string) (auth.PermissionResolution, error) {
	call := Call{Mode: mode, ProjectID: projectID}
	call.Caller, call.Gate = caller()
	rec, ok := ctx.Value(recorderKey{}).(*recorder)
	if !ok {
		r.mu.Lock()
		r.orphans = append(r.orphans, call)
		r.mu.Unlock()
		return auth.PermissionResolution{}, auth.ErrPermissionDenied
	}
	permissions := rec.record(call)
	resolution := auth.PermissionResolution{UserID: principalUserID, Permissions: permissions}
	if mode == auth.PermissionModeAdministration {
		// What the production resolver (legacyrbac.PostgresResolver) records
		// on the request being audited (ADR-0059 R1.4a): the standing roles
		// the caller acted with, none under an elevation, and the elevation.
		// It reaches the row only when the caller resolved with the request's
		// own context, which is what the audit coverage test asserts.
		roles := []string{ActingRole}
		if rec.elevation != nil {
			roles = []string{}
		}
		resolution.Roles = roles
		audit.RecordAdministration(ctx, audit.Administration{ActingRoles: roles})
	}
	if rec.elevation != nil && mode == auth.PermissionModeAdministration {
		// No standing set: everything the answer holds the elevation gave.
		resolution.ElevationSessionRef = ElevatedSessionRef
		resolution.ElevatedPermissions = append([]string(nil), permissions...)
		resolution.ElevationID = ElevationID
		resolution.ElevationIDs = []string{ElevationID}
		resolution.Elevations = []auth.ElevationGrant{{
			ID: ElevationID, Level: rec.elevation.Level, Path: rec.elevation.Path,
		}}
		_ = audit.ContextWithElevationID(ctx, ElevationID)
	}
	return resolution, nil
}

// ActingRole is the standing administration role the synthetic principal
// acts with: the acting_roles of every administration-mode audit row of a
// request that is not elevated.
const ActingRole = "adminsurface_role"

// principalUserID is the id of the synthetic principal. It names no account:
// the GUID is fixed so a test can read it, and no user row holds it.
var principalUserID = objectids.UserID{0x5e, 0x1f, 0xc4, 0x07, 0x0a, 0x2b, 0x4d, 0x3c, 0x9e, 0x60, 0x71, 0x8a, 0x00, 0x00, 0x00, 0x01}

type recorderKey struct{}

// recorder holds one request's resolutions and the probe that answers them.
type recorder struct {
	mu sync.Mutex
	// grant answers the n-th administration-mode resolution of the request.
	grant func(n int) []string
	// others answers every other mode.
	others []string
	calls  []Call
	admin  int
	// elevation makes every administration-mode answer elevated
	// (Variant.Elevation).
	elevation *Elevation
	flagged   bool
	audited   []audit.Event
}

func (rec *recorder) record(call Call) []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.calls = append(rec.calls, call)
	if call.Mode != auth.PermissionModeAdministration {
		return append([]string{}, rec.others...)
	}
	n := rec.admin
	rec.admin++
	return append([]string{}, rec.grant(n)...)
}

// keep records an admin audit row the request wrote, and whether it was
// marked for the elevation review.
func (rec *recorder) keep(event audit.Event) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	rec.audited = append(rec.audited, event)
	if event.ElevationFlagged {
		rec.flagged = true
	}
}

func (rec *recorder) auditedEvents() []audit.Event {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]audit.Event(nil), rec.audited...)
}

func (rec *recorder) isFlagged() bool {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.flagged
}

func (rec *recorder) snapshot() []Call {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return append([]Call(nil), rec.calls...)
}
