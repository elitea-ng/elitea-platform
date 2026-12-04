package api

// The controls a route that STARTS an elevation needs (ADR-0059 decision 5,
// "Consequences", the merge order of break-glass; stories R2.2c, issue 2597,
// and R2.7b, issue 2600).
//
// An elevation must never start in a build that lacks one of its controls:
// the event writer (R2.3), the notice writer (R2.5a), the restriction
// middleware (R2.8a/b), the end with the session (R2.11) and the
// interception of the roles and memberships given under it (R2.12a/b). The
// composition root fills ElevationStartControls; the router mounts a start
// route only when Missing answers nothing and its own restriction middleware
// is composed (elevationStartMissing). Otherwise it logs what is missing and
// mounts no start route: a start is then a 404, never an elevation without
// its controls. cmd/elitea-main's wiring test asserts that the production
// composition is complete.

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit"
)

// ElevationStartControls are the controls the composition root composes for
// the routes that start an elevation.
type ElevationStartControls struct {
	// Events writes the admin.elevation security audit events (R2.3).
	Events securityaudit.Appender
	// Notices writes the access notice rows (R2.5a):
	// adminaccess.WriteElevationNotices.
	Notices adminaccess.NoticeWriter
	// SessionEnds is the browser session store, which ends a session's
	// elevation with the session (R2.11).
	SessionEnds adminaccess.SessionElevationEnder
	// ProvisionalGrants reports whether the provisional grant readers and
	// writers are on (R2.12a/b): provisionalgrants.Enabled. A start while it
	// answers false is refused (503): a role given under the elevation would
	// otherwise have nowhere to be recorded.
	ProvisionalGrants func() bool
}

// The names Missing answers.
const (
	ElevationControlEvents            = "the security audit event writer (R2.3)"
	ElevationControlNotices           = "the access notice writer (R2.5a)"
	ElevationControlSessionEnds       = "the session-end hooks of the browser session store (R2.11)"
	ElevationControlProvisionalGrants = "the provisional grant interception (R2.12a/b)"
	ElevationControlRestrictions      = "the elevation restriction middleware (R2.8a/b)"
)

// Missing names each control that is not composed; nil when all are.
func (c ElevationStartControls) Missing() []string {
	var missing []string
	if c.Events == nil {
		missing = append(missing, ElevationControlEvents)
	}
	if c.Notices == nil {
		missing = append(missing, ElevationControlNotices)
	}
	if c.SessionEnds == nil || !c.SessionEnds.EndsSessionElevations() {
		missing = append(missing, ElevationControlSessionEnds)
	}
	if c.ProvisionalGrants == nil {
		missing = append(missing, ElevationControlProvisionalGrants)
	}
	return missing
}

// elevationStartMissing is Missing plus the router's own restriction
// middleware: composed with a permission resolver and a usable announcer.
func elevationStartMissing(controls ElevationStartControls, restrictions *elevationRestrictions) []string {
	missing := controls.Missing()
	if restrictions == nil || restrictions.resolver == nil || restrictions.announcer == nil ||
		restrictions.announcer.Appender == nil || restrictions.announcer.Now == nil {
		missing = append(missing, ElevationControlRestrictions)
	}
	return missing
}
