package guidswitch_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The runs that the switch ends carry the reason of an upgrade, which the check
// of execution_jobs accepts (shared 0431), so the chat can say why they ended.
func TestRuntimeStepsEndRunsWithTheReasonOfAnUpgrade(t *testing.T) {
	pool, agent, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	o := runtimeOptions(pool, agent)
	o.Before = guidswitch.RuntimeSteps(guidswitch.RuntimeOptions{AgentState: agent, CancelReason: repos.UpgradeCancelReason})
	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, o))

	got := scalar[string](t, pool, `SELECT string_agg(execution_id || ':' || desired_state || ':' || COALESCE(cancel_reason, '-'), ',' ORDER BY execution_id) FROM elitea_runtime.execution_jobs`)
	require.Equal(t, "exec-1:CANCELLED:platform_upgrade,exec-done:RUNNING:-,exec-paused:CANCELLED:platform_upgrade", got)
}
