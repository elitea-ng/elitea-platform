package main

import (
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agentmonitoring"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2agentmonitoring "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentmonitoring"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/legacyrbac"
)

// composeAgentMonitoring builds the routes of project monitoring (ADR-0040
// Amendment 1, issue 4129): the watch list and the project's consent. The gate
// reads the platform switch and the newest consent row on every call, with no
// cache. No pool: no handler, and the routes are not mounted. This composition
// holds no turn reader; the reader is built by the run starter of story 3 and
// reaches a chat only through the same gate.
func composeAgentMonitoring(pool *pgxpool.Pool) (*v2agentmonitoring.Handler, error) {
	if pool == nil {
		return nil, nil
	}
	store, err := repos.NewMonitoringWatch(pool)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring: %w", err)
	}
	gate, err := agentmonitoring.NewGate(agentmonitoring.NewPlatformStore(pool), store)
	if err != nil {
		return nil, fmt.Errorf("compose agent monitoring: %w", err)
	}
	resolver := legacyrbac.NewPostgresResolver(pool)
	holds := func(r *http.Request, permission string) (bool, error) {
		return apimw.HoldsResolvedPermission(resolver, auth.PermissionModeDefault, permission)(r)
	}
	return v2agentmonitoring.New(store, gate, holds), nil
}
