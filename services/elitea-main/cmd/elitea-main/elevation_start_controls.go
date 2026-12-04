package main

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/authsession"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/provisionalgrants"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securityaudit/accessevent"
)

// elevationStartControls composes the controls of the routes that start an
// elevation (ADR-0059 R2.2c, R2.7b; internal/api/elevation_start_controls.go):
// the admin.elevation event writer (R2.3), the access notice writer (R2.5a),
// the browser session store that ends a session's elevation with it (R2.11)
// and the switch of the provisional grants (R2.12a/b, which
// enableProvisionalGrants turns on). The router adds its own restriction
// middleware (R2.8a/b) and mounts a start route only when none is missing.
//
// browserSessions and formSessions are the session stores this deployment
// composed; either is nil when its plane is off. Every composed store must
// end a session's elevation with the session, since an elevation binds to a
// session of either plane. With neither, no session can hold an elevation,
// and no start route is mounted.
func elevationStartControls(browserSessions *browsersession.PostgresStore, formSessions *authsession.PostgresStore) api.ElevationStartControls {
	controls := api.ElevationStartControls{
		Events:            accessevent.DefaultAppender("elitea-main/admin"),
		Notices:           adminaccess.WriteElevationNotices,
		ProvisionalGrants: provisionalgrants.Enabled,
	}
	// Typed nils are dropped here: a nil *PostgresStore in the interface
	// would not compare equal to nil.
	var enders sessionEnders
	if browserSessions != nil {
		enders = append(enders, browserSessions)
	}
	if formSessions != nil {
		enders = append(enders, formSessions)
	}
	if len(enders) > 0 {
		controls.SessionEnds = enders
	}
	return controls
}

// sessionEnders is every session store of the deployment. It ends a
// session's elevation only when each store does.
type sessionEnders []adminaccess.SessionElevationEnder

func (e sessionEnders) EndsSessionElevations() bool {
	if len(e) == 0 {
		return false
	}
	for _, ender := range e {
		if !ender.EndsSessionElevations() {
			return false
		}
	}
	return true
}
