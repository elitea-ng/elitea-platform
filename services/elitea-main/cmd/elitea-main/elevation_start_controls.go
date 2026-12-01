package main

import (
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/browsersession"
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
// sessions is nil on a deployment without server-side browser sessions: no
// session can then hold an elevation, and no start route is mounted.
func elevationStartControls(sessions *browsersession.PostgresStore) api.ElevationStartControls {
	controls := api.ElevationStartControls{
		Events:            accessevent.DefaultAppender("elitea-main/admin"),
		Notices:           adminaccess.WriteElevationNotices,
		ProvisionalGrants: provisionalgrants.Enabled,
	}
	if sessions != nil {
		controls.SessionEnds = sessions
	}
	return controls
}
