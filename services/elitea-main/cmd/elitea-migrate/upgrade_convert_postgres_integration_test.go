package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/upgrade/upgradetest"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// convertFixture is a converter on an empty database whose copy (name_guid_new)
// is where the work happens, like the window.
type convertFixture struct {
	t     *testing.T
	dsn   string
	main  upgrade.Database
	env   upgrade.Env
	c     *converter
	copy  *pgxpool.Pool
	store *upgradetest.MemStore
}

func newConvertFixture(t *testing.T) *convertFixture {
	t.Helper()
	url, name := newUpgradeDatabase(t)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, url)
	require.NoError(t, err)
	defer admin.Close(ctx)
	main := upgrade.Database{Role: upgrade.RoleMain, Name: name}
	_, err = admin.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{main.CopyName()}.Sanitize())
	require.NoError(t, err)
	t.Cleanup(func() {
		c, err := pgx.Connect(ctx, url)
		if err == nil {
			_, _ = c.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{main.CopyName()}.Sanitize()+` WITH (FORCE)`)
			_, _ = c.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{main.Name + comparisonSuffix}.Sanitize()+` WITH (FORCE)`)
			_ = c.Close(ctx)
		}
	})
	store := upgradetest.NewMemStore()
	sess, err := store.Acquire(ctx, 0)
	require.NoError(t, err)
	clock := upgradetest.NewClock()
	_, err = sess.Begin(ctx, "0123456789ab", []upgrade.Database{main}, clock.Now())
	require.NoError(t, err)
	f := &convertFixture{t: t, dsn: url, main: main, store: store}
	f.env = upgrade.Env{Run: upgrade.Run{ID: "0123456789ab", Databases: []upgrade.Database{main}}, Ledger: sess, Log: quiet, Clock: clock, Bounds: upgrade.DefaultBounds()}
	f.c = &converter{
		lookup: lookupOf(map[string]string{
			upgrade.EnvMainDatabaseURL: url, envUpgradeAdminURL: url,
			// The agent worker keeps its tables in the main database here.
			upgrade.EnvAgentStateURL: url,
		}),
		log:      quiet,
		parallel: 4,
		lockWait: 20 * time.Second,
	}
	return f
}

func (f *convertFixture) copyPool() *pgxpool.Pool {
	f.t.Helper()
	if f.copy == nil {
		cfg, err := pgxpool.ParseConfig(f.dsn)
		require.NoError(f.t, err)
		cfg.ConnConfig.Database = f.main.CopyName()
		f.copy, err = pgxpool.NewWithConfig(context.Background(), cfg)
		require.NoError(f.t, err)
		f.t.Cleanup(f.copy.Close)
	}
	return f.copy
}

// seedOldForm adds a second project and an agent to the migrated copy: the old
// form has numbers for ids.
func (f *convertFixture) seedOldForm() {
	f.t.Helper()
	ctx := context.Background()
	pool := f.copyPool()
	for _, sql := range []string{
		`INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`,
		`SELECT create_tenant_schema('p_2')`,
	} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(f.t, err, sql)
	}
	require.NoError(f.t, migrate.New(pool, platformmigrations.Files).ApplyTenant(ctx, 2))
	for _, sql := range []string{
		`INSERT INTO p_1.applications (name, owner_id) VALUES ('a1', 1)`,
		`INSERT INTO p_2.applications (name, owner_id) VALUES ('b1', 1)`,
	} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(f.t, err, sql)
	}
}

// The whole of B6 on a copy: migrate, prepare, convert, verify. Then the facts
// that the upgrade promises: the project schemas carry GUIDs, the mapping is in a
// table that only the owner reads, and verify counted the rows.
func TestTheConverterMigratesPreparesConvertsAndVerifiesACopy(t *testing.T) {
	f := newConvertFixture(t)
	ctx := context.Background()
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy))
	f.seedOldForm()
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy), "a second run of the part is allowed")
	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	saved, err := f.env.Ledger.Saved(ctx, upgrade.ScopeRun, ledgerRowCountsKind)
	require.NoError(t, err)
	require.NotEmpty(t, saved[ledgerRowCountsKey], "Prepare saves the row counts that Verify reads")
	stable, err := f.env.Ledger.Saved(ctx, upgrade.ScopeStable, ledgerGUIDKind)
	require.NoError(t, err)
	require.Contains(t, stable, "project:2", "the GUID of each project is saved for the next attempt")

	require.NoError(t, f.c.Convert(ctx, f.env, upgrade.OnCopy))
	pool := f.copyPool()
	var schemas int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$'`).Scan(&schemas))
	require.Equal(t, 2, schemas, "the project schemas are named by GUIDs")
	var mapped int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE run_id = '0123456789ab' AND kind = 'project'`).Scan(&mapped))
	require.Equal(t, 2, mapped, "the mapping table is kept, with the run that made it")

	require.NoError(t, f.c.Verify(ctx, f.env))

	// The comparison database is gone.
	var cmp bool
	require.NoError(t, pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, f.main.Name+comparisonSuffix).Scan(&cmp))
	require.False(t, cmp)

	// The export is the CSV of the table, and a database without it says so.
	var out strings.Builder
	require.NoError(t, (&mappingExporter{lookup: lookupOf(map[string]string{upgrade.EnvMainDatabaseURL: withDatabase(t, f.dsn, f.main.CopyName())})}).Export(ctx, &out))
	require.True(t, strings.HasPrefix(out.String(), strings.Join(guidswitch.MappingHeader, ",")))
	require.Equal(t, 2, strings.Count(out.String(), "\nproject,"))
	err = (&mappingExporter{lookup: lookupOf(map[string]string{upgrade.EnvMainDatabaseURL: f.dsn})}).Export(ctx, &out)
	require.ErrorContains(t, err, "no mapping table")
}

// A copy that is made again after a failure keeps the GUIDs of the projects.
func TestThePreparePartPutsBackTheGUIDsOfTheEarlierAttempt(t *testing.T) {
	f := newConvertFixture(t)
	ctx := context.Background()
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy))
	f.seedOldForm()
	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	pool := f.copyPool()
	var before string
	require.NoError(t, pool.QueryRow(ctx, `SELECT uuid::text FROM centry.project WHERE id = 2`).Scan(&before))

	// The attempt fails and the copy is made again from the original: the project
	// has another GUID now.
	_, err := pool.Exec(ctx, `UPDATE centry.project SET uuid = gen_random_uuid() WHERE id = 2`)
	require.NoError(t, err)
	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	var after string
	require.NoError(t, pool.QueryRow(ctx, `SELECT uuid::text FROM centry.project WHERE id = 2`).Scan(&after))
	require.Equal(t, before, after)
}

func TestADeploymentWithAProviderDatabaseOfItsOwnIsRefused(t *testing.T) {
	err := providerDatabaseProblem([]upgrade.Database{{Role: upgrade.RoleMain, Name: "app"}, {Role: upgrade.RoleDeepWiki, Name: "wiki"}, {Role: upgrade.RoleInventory, Name: "inv"}})
	require.Error(t, err)
	require.ErrorIs(t, err, upgrade.ErrRefused)
	require.Contains(t, err.Error(), upgrade.EnvDeepWikiDatabaseURL)
	require.Contains(t, err.Error(), upgrade.EnvInventoryDatabaseURL)
	require.NoError(t, providerDatabaseProblem([]upgrade.Database{{Role: upgrade.RoleMain, Name: "app"}, {Role: upgrade.RoleAgentState, Name: "as"}}))
}

// Verify stops a copy that lost a row that no rule removes.
func TestVerifyStopsACopyThatLostARowNoRuleRemoves(t *testing.T) {
	f := newConvertFixture(t)
	ctx := context.Background()
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy))
	f.seedOldForm()
	_, err := f.copyPool().Exec(ctx, `INSERT INTO centry.platform_config (section, key, value) VALUES ('probe', 'k', '1')`)
	require.NoError(t, err)
	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	require.NoError(t, f.c.Convert(ctx, f.env, upgrade.OnCopy))
	_, err = f.copyPool().Exec(ctx, `DELETE FROM centry.platform_config WHERE section = 'probe'`)
	require.NoError(t, err)
	err = f.c.Verify(ctx, f.env)
	require.ErrorContains(t, err, "rows are missing")
	require.ErrorContains(t, err, "centry.platform_config")
}

// A copy that was converted by a run that stopped before its end is not verified.
func TestVerifyStopsACopyThatIsNotConverted(t *testing.T) {
	f := newConvertFixture(t)
	ctx := context.Background()
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy))
	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	require.ErrorContains(t, f.c.Verify(ctx, f.env), "did not finish")
}
