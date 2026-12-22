package main

// The start-up record of the posture check `no_emergency_path` (ADR-0059
// R2.14b, story R4.2, issue 2548).
//
// With token-based repair of an identity provider ended (`inherit` is gone),
// a deployment on single sign-on only has one way left to repair a broken
// provider: a sealed credential of the level super_admin. When none is
// usable, the check fails. Main writes that failure to the log once at start
// and goes on: a deployment that boots in this state is exactly the one that
// must still be able to start and issue the credential, so the check never
// stops the start. The log line carries the check id and its finding text,
// which hold no secret (never a credential's selector or digest).

import (
	"context"
	"log/slog"
	"time"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
)

// emergencyPathStartupTimeout bounds the read.
const emergencyPathStartupTimeout = 10 * time.Second

// logEmergencyPathAtStart runs the `no_emergency_path` check and logs it at
// ERROR when it fails. It returns nothing and never blocks the start: an
// unreadable source is logged at WARN and the start goes on.
func logEmergencyPathAtStart(ctx context.Context, db adminaccess.Querier, sources adminaccess.PostureSources, logger *slog.Logger) {
	if db == nil || logger == nil {
		return
	}
	var checks []adminaccess.PostureCheck
	for _, check := range adminaccess.PostureChecks() {
		if check.ID == adminaccess.PostureNoEmergencyPath {
			checks = append(checks, check)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, emergencyPathStartupTimeout)
	defer cancel()
	sources.DB = db
	results, err := adminaccess.RunPosture(ctx, sources, checks)
	if err != nil {
		logger.WarnContext(ctx, "could not read the emergency path posture at start-up",
			"check", adminaccess.PostureNoEmergencyPath, "error", err)
		return
	}
	for _, result := range results {
		if result.Pass {
			continue
		}
		logger.ErrorContext(ctx, "posture check failed at start-up: "+result.Check.ID,
			"check", result.Check.ID, "severity", string(result.Check.Severity), "finding", result.Text)
	}
}
