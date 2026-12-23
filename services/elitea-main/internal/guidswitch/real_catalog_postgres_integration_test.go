package guidswitch_test

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// TestCheckReadsTheRealListOnTheRealSchema reads the checked-in list against a
// database that the migrations built. The check changes nothing, and what it
// reports is what stands between this command and a run on a real database.
func TestCheckReadsTheRealListOnTheRealSchema(t *testing.T) {
	pool, _ := newEmptyDatabase(t)
	ctx := context.Background()
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`)
	exec(t, pool, `SELECT create_tenant_schema('p_2')`)
	for _, id := range []int64{1, 2} {
		require.NoError(t, runner.ApplyTenant(ctx, id))
	}
	before, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.Rules{})
	require.NoError(t, err)
	require.Equal(t, 2, report.Projects)
	require.Greater(t, report.Moving, 400)
	for _, problem := range report.Problems {
		t.Logf("problem: %s: %s", problem.Column, problem.Problem)
	}
	for _, d := range report.Deferred {
		t.Logf("deferred: %s: %s", d.Column, d.Problem)
	}
	t.Logf("moving %d, problems %d, deferred %d", report.Moving, len(report.Problems), len(report.Deferred))
	for _, p := range report.Problems {
		require.NotContains(t, p.Problem, "not in the database", "the list names a column the schema does not have: %s", p.Column)
		require.NotContains(t, p.Problem, "the type is", "the list gives another type than the schema has: %s", p.Column)
	}

	after, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	require.Equal(t, before, after, "the check changed the catalog")
	require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace('elitea_switch') IS NOT NULL`))
	_ = fmt.Sprint()
}
