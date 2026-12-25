package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
	defer func() { _ = admin.Close(ctx) }()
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
		`INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', '00000000-0000-0000-0000-000000000001', true)`,
		`SELECT create_tenant_schema('p_2')`,
	} {
		_, err := pool.Exec(ctx, sql)
		require.NoError(f.t, err, sql)
	}
	require.NoError(f.t, migrate.New(pool, platformmigrations.Files).ApplyTenantProject(ctx, "2"))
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

// DeepWiki and Inventory may keep their tables in databases of their own. Their
// wikis and graphs come through the upgrade with the map of the main database.
func TestAServiceDatabaseOfItsOwnIsConvertedWithTheMap(t *testing.T) {
	f := newConvertFixture(t)
	ctx := context.Background()

	// Each service has a database and the copy of it that the upgrade makes.
	type service struct {
		role, setting, dir, rows string
	}
	services := []service{
		{upgrade.RoleDeepWiki, upgrade.EnvDeepWikiDatabaseURL, "../../../elitea-deepwiki-engine/migrations",
			`INSERT INTO public.wikis (project_id, wiki_id, repo, branch, display_name) VALUES (1, 'w', 'o/r', 'main', 'W'), (2, 'w', 'o/r', 'main', 'W2'), (77, 'gone', 'o/g', 'main', 'G');
			 INSERT INTO public.wiki_sections (project_id, wiki_id, section_id, page_key, ordinal, markdown) VALUES (1, 'w', 's', 'p', 0, 'text'), (77, 'gone', 's', 'p', 0, 'x')`},
		{upgrade.RoleInventory, upgrade.EnvInventoryDatabaseURL, "../../../elitea-inventory-engine/migrations",
			`INSERT INTO inventory_graph.graphs (project_id, application_id) VALUES (1, 1), (2, 1), (77, 1);
			 INSERT INTO inventory_graph.entities (project_id, application_id, entity_id, ordinal, attributes, embedding) VALUES (1, 1, 'e', 0, '{"name": "n"}', '{0.5, 0.25}'), (77, 1, 'e', 0, '{}', NULL);
			 INSERT INTO inventory_graph.sources (project_id, application_id, toolkit_id, toolkit_name, toolkit_type, status) VALUES (1, 1, '1', 'r', 'github', 'completed')`},
	}
	f.c.lookup = lookupOf(map[string]string{upgrade.EnvMainDatabaseURL: f.dsn, envUpgradeAdminURL: f.dsn, upgrade.EnvAgentStateURL: f.dsn})
	require.NoError(t, f.c.Migrate(ctx, f.env, upgrade.OnCopy))
	f.seedOldForm()
	_, err := f.copyPool().Exec(ctx, `INSERT INTO p_1.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, '00000000-0000-0000-0000-000000000001')`)
	require.NoError(t, err)
	_, err = f.copyPool().Exec(ctx, `INSERT INTO p_2.elitea_tools (name, type, owner_id, author_id) VALUES ('t1', 'x', 1, '00000000-0000-0000-0000-000000000001')`)
	require.NoError(t, err)
	admin, err := pgx.Connect(ctx, f.dsn)
	require.NoError(t, err)
	defer func() { _ = admin.Close(ctx) }()
	lookup := map[string]string{upgrade.EnvMainDatabaseURL: f.dsn, envUpgradeAdminURL: f.dsn, upgrade.EnvAgentStateURL: f.dsn}
	pools := map[string]*pgxpool.Pool{}
	for i, svc := range services {
		db := upgrade.Database{Role: svc.role, Name: fmt.Sprintf("%s_svc%d", f.main.Name, i)}
		_, err := admin.Exec(ctx, `CREATE DATABASE `+pgx.Identifier{db.CopyName()}.Sanitize())
		require.NoError(t, err)
		name := db.CopyName()
		t.Cleanup(func() {
			c, err := pgx.Connect(ctx, f.dsn)
			if err == nil {
				_, _ = c.Exec(ctx, `DROP DATABASE IF EXISTS `+pgx.Identifier{name}.Sanitize()+` WITH (FORCE)`)
				_ = c.Close(ctx)
			}
		})
		f.env.Run.Databases = append(f.env.Run.Databases, db)
		lookup[svc.setting] = f.dsn
		pool := openCopy(t, f.dsn, name)
		pools[svc.role] = pool
		files, err := filepath.Glob(filepath.Join(svc.dir, "*.sql"))
		require.NoError(t, err)
		sort.Strings(files)
		for _, file := range files {
			if strings.HasSuffix(file, "_guid_ids.sql") {
				continue // the old release has no such file
			}
			text, err := os.ReadFile(file)
			require.NoError(t, err)
			_, err = pool.Exec(ctx, string(text))
			require.NoError(t, err, file)
		}
		_, err = pool.Exec(ctx, svc.rows)
		require.NoError(t, err)
	}
	f.c.lookup = lookupOf(lookup)

	require.NoError(t, f.c.Prepare(ctx, f.env, upgrade.OnCopy))
	require.NoError(t, f.c.Convert(ctx, f.env, upgrade.OnCopy))
	require.NoError(t, f.c.Verify(ctx, f.env))

	project1 := scalarString(t, f.copyPool(), `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 1`)
	project2 := scalarString(t, f.copyPool(), `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_number = 2`)
	wiki, graph := pools[upgrade.RoleDeepWiki], pools[upgrade.RoleInventory]
	require.ElementsMatch(t, []string{project1, project2}, stringsOf(t, wiki, `SELECT project_id::text FROM public.wikis`), "the wiki of a project that is gone is removed")
	require.Equal(t, project1, scalarString(t, wiki, `SELECT project_id::text FROM public.wiki_sections`))
	require.Equal(t, "text", scalarString(t, wiki, `SELECT markdown FROM public.wiki_sections`))
	require.ElementsMatch(t, []string{project1, project2}, stringsOf(t, graph, `SELECT project_id::text FROM inventory_graph.graphs`))
	require.Equal(t, "0.5,0.25", scalarString(t, graph, `SELECT array_to_string(embedding, ',') FROM inventory_graph.entities`), "the vectors are kept")
	toolkit := scalarString(t, f.copyPool(), `SELECT guid::text FROM elitea_audit.guid_number_map WHERE kind = 'toolkit' AND old_project_number = 1 AND old_number = 1`)
	require.Equal(t, toolkit, scalarString(t, graph, `SELECT toolkit_id FROM inventory_graph.sources`))

	// The migration of the service on the converted copy changes nothing.
	for _, file := range []string{"../../../elitea-deepwiki-engine/migrations/0013_guid_ids.sql", "../../../elitea-inventory-engine/migrations/0014_guid_ids.sql"} {
		text, err := os.ReadFile(file)
		require.NoError(t, err)
		pool := wiki
		if strings.Contains(file, "inventory") {
			pool = graph
		}
		_, err = pool.Exec(ctx, string(text))
		require.NoError(t, err)
	}
	require.Equal(t, 2, scalarInt(t, wiki, `SELECT count(*) FROM public.wikis`))
	require.Equal(t, 2, scalarInt(t, graph, `SELECT count(*) FROM inventory_graph.graphs`))

}

func openCopy(t *testing.T, dsn, database string) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(dsn)
	require.NoError(t, err)
	cfg.ConnConfig.Database = database
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	return pool
}

func scalarString(t *testing.T, pool *pgxpool.Pool, sql string) string {
	t.Helper()
	var v string
	require.NoError(t, pool.QueryRow(context.Background(), sql).Scan(&v), sql)
	return v
}

func scalarInt(t *testing.T, pool *pgxpool.Pool, sql string) int {
	t.Helper()
	var v int
	require.NoError(t, pool.QueryRow(context.Background(), sql).Scan(&v), sql)
	return v
}

func stringsOf(t *testing.T, pool *pgxpool.Pool, sql string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), sql)
	require.NoError(t, err)
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		require.NoError(t, rows.Scan(&v))
		out = append(out, v)
	}
	require.NoError(t, rows.Err())
	return out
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
