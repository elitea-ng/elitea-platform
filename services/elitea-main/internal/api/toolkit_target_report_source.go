package api

import (
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/toolkittargetreport"
)

// toolkitTargetReportSource is the source of GET /console/toolkit_target_report:
// the platform database, or nil (the route then answers 503) when the process
// has none. A nil pool must not become a non-nil interface.
func toolkitTargetReportSource(pool *pgxpool.Pool) toolkittargetreport.Source {
	if pool == nil {
		return nil
	}
	return toolkittargetreport.Postgres{Pool: pool}
}
