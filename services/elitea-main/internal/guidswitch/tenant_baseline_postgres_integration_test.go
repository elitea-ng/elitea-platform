package guidswitch_test

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The tests of the tenant baseline (tenant_baseline.go): a project that is made
// after the switch has the catalog of a converted project. The comparison is
// TenantFingerprint, which reads every table, column, default, constraint, index,
// trigger, sequence and function (with its settings) of a schema.

// switchedDatabase is the upgraded installation: two projects with rows, then the
// switch.
func switchedDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := realDatabase(t)
	exec(t, pool, realRows)
	runCore(t, pool, 1)
	return pool
}

// freshInstallDatabase is the fresh install: the migrations on an empty database
// (one project, the one that the legacy-era schema makes), then the conversion.
func freshInstallDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := newEmptyDatabase(t)
	ctx := context.Background()
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	require.NoError(t, runner.ApplyTenantProject(ctx, "1"))
	runCore(t, pool, 0)
	return pool
}

func projectSchemas(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$' ORDER BY 1`)
	require.NoError(t, err)
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return names
}

// newProject makes a project the way provisioning does: the row of the project,
// then create_tenant_schema.
func newProject(t *testing.T, pool *pgxpool.Pool) (guid, schema string) {
	t.Helper()
	guid = scalar[string](t, pool, `INSERT INTO centry.project (name, owner_id, create_success) VALUES ('new', (SELECT id FROM public.auth_core__user WHERE seq = 1), true) RETURNING id::text`)
	schema = "p_" + strings.ReplaceAll(guid, "-", "")
	exec(t, pool, `SELECT create_tenant_schema($1)`, schema)
	return guid, schema
}

func schemaLines(t *testing.T, pool *pgxpool.Pool, schema string) []string {
	t.Helper()
	lines, err := guidswitch.TenantFingerprint(context.Background(), pool, schema)
	require.NoError(t, err)
	require.NotEmpty(t, lines, schema)
	return lines
}

// requireSameCatalog compares two schemas and prints the lines that differ.
func requireSameCatalog(t *testing.T, pool *pgxpool.Pool, want, have string) {
	t.Helper()
	a, b := schemaLines(t, pool, want), schemaLines(t, pool, have)
	inA, inB := map[string]bool{}, map[string]bool{}
	for _, l := range a {
		inA[l] = true
	}
	for _, l := range b {
		inB[l] = true
	}
	var diff []string
	for _, l := range a {
		if !inB[l] {
			diff = append(diff, "only in "+want+": "+l)
		}
	}
	for _, l := range b {
		if !inA[l] {
			diff = append(diff, "only in "+have+": "+l)
		}
	}
	require.Empty(t, diff, "the catalogs differ")
	require.Len(t, b, len(a))
}

type ledgerLine struct {
	Version  int64
	Name     string
	Checksum string
}

func ledgerOf(t *testing.T, pool *pgxpool.Pool, project string) []ledgerLine {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT version, name, encode(checksum, 'hex') FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' AND target_id = $1 ORDER BY version`, project)
	require.NoError(t, err)
	lines, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (ledgerLine, error) {
		var l ledgerLine
		err := r.Scan(&l.Version, &l.Name, &l.Checksum)
		return l, err
	})
	require.NoError(t, err)
	return lines
}

func projectGUID(schema string) string {
	d := strings.TrimPrefix(schema, "p_")
	return d[0:8] + "-" + d[8:12] + "-" + d[12:16] + "-" + d[16:20] + "-" + d[20:]
}

// assertNewProjectIsConverted is the main claim: a project made after the switch
// has the catalog, the seed rows and the migration ledger of a converted one.
func assertNewProjectIsConverted(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	converted := projectSchemas(t, pool)
	require.NotEmpty(t, converted)
	// What the check says of the database as it is (a column that another story
	// converts is named there, and the test does not run that story).
	reportBefore, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, reportBefore.Finished)
	guid, schema := newProject(t, pool)

	for _, existing := range converted {
		requireSameCatalog(t, pool, existing, schema)
		require.Equal(t, ledgerOf(t, pool, projectGUID(existing)), ledgerOf(t, pool, guid), "the ledger of a converted project is the one of the new project")
	}
	// The keys that the switch changed are GUIDs in the new project too.
	for table, column := range map[string]string{"applications": "id", "application_versions": "application_id", "elitea_tools": "id", "skills": "id", "chat_conversations": "id"} {
		require.Equal(t, "uuid", scalar[string](t, pool, `SELECT data_type FROM information_schema.columns WHERE table_schema = $1 AND table_name = $2 AND column_name = $3`, schema, table, column), table)
	}
	require.Equal(t, "gen_random_uuid()", scalar[string](t, pool, `SELECT column_default FROM information_schema.columns WHERE table_schema = $1 AND table_name = 'applications' AND column_name = 'id'`, schema))
	// A real insert and a trigger of the schema work: the sequences of the ids that
	// stay numbers are the new schema's own.
	exec(t, pool, fmt.Sprintf(`INSERT INTO %s.chat_participants (entity_name) VALUES ('x'), ('y')`, pgx.Identifier{schema}.Sanitize()))
	require.Equal(t, 1, scalar[int](t, pool, fmt.Sprintf(`SELECT min(seq) FROM %s.chat_participants`, pgx.Identifier{schema}.Sanitize())), "a sequence of its own starts at 1")
	exec(t, pool, fmt.Sprintf(`INSERT INTO %s.applications (name, owner_id) VALUES ('a', $1::uuid)`, pgx.Identifier{schema}.Sanitize()), guid)

	// The only row that a new project starts with.
	rows, err := pool.Query(ctx, `SELECT c.relname FROM pg_class c WHERE c.relnamespace = $1::regnamespace AND c.relkind = 'r' AND c.relname NOT IN ('chat_participants', 'applications') ORDER BY 1`, pgx.Identifier{schema}.Sanitize())
	require.NoError(t, err)
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	var withRows []string
	for _, table := range tables {
		if scalar[int](t, pool, fmt.Sprintf(`SELECT count(*) FROM %s.%s`, pgx.Identifier{schema}.Sanitize(), pgx.Identifier{table}.Sanitize())) > 0 {
			withRows = append(withRows, table)
		}
	}
	require.Equal(t, []string{"chat_conversation_read_settings"}, withRows)
	require.WithinDuration(t, time.Now().UTC(), scalar[time.Time](t, pool, fmt.Sprintf(`SELECT baseline FROM %s.chat_conversation_read_settings`, pgx.Identifier{schema}.Sanitize())), time.Minute)

	// The check of the switch stays clean after a new project, and the catalog is
	// still the fresh install's, with the template left out.
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.True(t, report.Finished)
	require.Equal(t, reportBefore.Problems, report.Problems, "switch -check after a new project says what it said before")
	require.NoError(t, guidswitch.CheckNewProject(ctx, pool))
}

func TestANewProjectAfterTheUpgradeHasTheCatalogOfAConvertedProject(t *testing.T) {
	assertNewProjectIsConverted(t, switchedDatabase(t))
}

func TestANewProjectOnAFreshInstallHasTheCatalogOfAConvertedProject(t *testing.T) {
	assertNewProjectIsConverted(t, freshInstallDatabase(t))
}

// The template is not a project: it is not a name that a scan of the projects
// matches, and the signature that is compared with a fresh install leaves it out.
func TestTheTemplateIsNotAProjectAndTheCatalogStaysAFreshInstalls(t *testing.T) {
	ctx := context.Background()
	pool := switchedDatabase(t)
	require.True(t, scalar[bool](t, pool, `SELECT to_regnamespace($1) IS NOT NULL`, guidswitch.BaselineSchema))
	require.NotContains(t, projectSchemas(t, pool), guidswitch.BaselineSchema)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM pg_namespace WHERE nspname ~ '^p_([0-9]+|[0-9a-f]{32})$' AND nspname = $1`, guidswitch.BaselineSchema))

	fresh := realDatabase(t)
	want, err := guidswitch.ReadSignature(ctx, fresh)
	require.NoError(t, err)
	before, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	differencesBefore, err := guidswitch.Compare(before, want, platformmigrations.IDColumns)
	require.NoError(t, err)
	for _, key := range []string{"function " + guidswitch.CloneFunction + "(src text, dst text)"} {
		_, ok := before[key]
		require.True(t, ok, key)
	}
	for key := range before {
		require.NotContains(t, key, guidswitch.BaselineSchema, "the template is left out of the signature")
	}

	newProject(t, pool)
	newProject(t, pool)
	after, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	differencesAfter, err := guidswitch.Compare(after, want, platformmigrations.IDColumns)
	require.NoError(t, err)
	require.Equal(t, differencesBefore, differencesAfter, "two new projects add no difference to the fresh install")

	counts, err := guidswitch.CountRows(ctx, pool)
	require.NoError(t, err)
	for key := range counts {
		require.NotContains(t, key, guidswitch.BaselineSchema)
	}
}

// Two projects made at once, and two calls for one project.
func TestProjectsMadeAtTheSameTime(t *testing.T) {
	ctx := context.Background()
	pool := switchedDatabase(t)
	converted := projectSchemas(t, pool)[0]

	const distinct = 6
	var guids, schemas []string
	for i := 0; i < distinct+1; i++ {
		guid := scalar[string](t, pool, `INSERT INTO centry.project (name, owner_id, create_success) VALUES ('parallel', (SELECT id FROM public.auth_core__user WHERE seq = 1), true) RETURNING id::text`)
		guids = append(guids, guid)
		schemas = append(schemas, "p_"+strings.ReplaceAll(guid, "-", ""))
	}
	var wg sync.WaitGroup
	errs := make(chan error, distinct+3)
	call := func(schema string) {
		defer wg.Done()
		_, err := pool.Exec(ctx, `SELECT create_tenant_schema($1)`, schema)
		errs <- err
	}
	for i := 0; i < distinct; i++ {
		wg.Add(1)
		go call(schemas[i])
	}
	// Three calls for the last project.
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go call(schemas[distinct])
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	for i, schema := range schemas {
		requireSameCatalog(t, pool, converted, schema)
		require.Equal(t, ledgerOf(t, pool, projectGUID(converted)), ledgerOf(t, pool, guids[i]), schema)
	}
	require.Equal(t, 1, scalar[int](t, pool, fmt.Sprintf(`SELECT count(*) FROM %s.chat_conversation_read_settings`, pgx.Identifier{schemas[distinct]}.Sanitize())))
}

// A call that fails leaves nothing: no schema and no ledger row. A call inside a
// transaction that is rolled back leaves nothing either.
func TestAFailedCallLeavesNothing(t *testing.T) {
	ctx := context.Background()
	pool := switchedDatabase(t)
	guid := scalar[string](t, pool, `INSERT INTO centry.project (name, owner_id, create_success) VALUES ('doomed', (SELECT id FROM public.auth_core__user WHERE seq = 1), true) RETURNING id::text`)
	schema := "p_" + strings.ReplaceAll(guid, "-", "")
	nothing := func() {
		t.Helper()
		require.False(t, scalar[bool](t, pool, `SELECT to_regnamespace($1) IS NOT NULL`, schema), "the schema is gone")
		require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_id = $1`, guid), "no ledger row")
	}

	// A template that holds an object that cannot be copied: recording its recipe
	// stops and says so, and the recipe that is recorded stays.
	recipe := scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.tenant_baseline_recipe()`)
	exec(t, pool, `CREATE VIEW `+guidswitch.BaselineSchema+`.a_view AS SELECT 1 AS one`)
	_, err := pool.Exec(ctx, `SELECT `+guidswitch.RecordRecipeFunction+`()`)
	require.ErrorContains(t, err, "does not copy")
	require.Equal(t, recipe, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.tenant_baseline_recipe()`))
	nothing()
	exec(t, pool, `DROP VIEW `+guidswitch.BaselineSchema+`.a_view`)

	// A rolled-back transaction.
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = tx.Exec(ctx, `SELECT create_tenant_schema($1)`, schema)
	require.NoError(t, err)
	require.NoError(t, tx.Rollback(ctx))
	nothing()

	// A name that is not a project: refused, and nothing is made.
	for _, bad := range []string{"p_1", "p_00000000000000000000000000000000", "public", "P_" + strings.ToUpper(strings.TrimPrefix(schema, "p_"))} {
		_, err := pool.Exec(ctx, `SELECT create_tenant_schema($1)`, bad)
		require.ErrorContains(t, err, "not the schema of a project", bad)
	}

	// And then it works.
	exec(t, pool, `SELECT create_tenant_schema($1)`, schema)
	requireSameCatalog(t, pool, projectSchemas(t, pool)[0], schema)
	// A repeat does nothing.
	before := scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_id = $1`, guid)
	exec(t, pool, `SELECT create_tenant_schema($1)`, schema)
	require.Equal(t, before, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.schema_migrations WHERE target_id = $1`, guid))
}

// A tenant migration of a later release applies to the new project and to the
// converted one alike, and the new project only gets the migrations that the
// baseline does not hold.
func TestALaterTenantMigrationAppliesToBothKinds(t *testing.T) {
	ctx := context.Background()
	pool := switchedDatabase(t)
	converted := projectSchemas(t, pool)[0]
	guid, schema := newProject(t, pool)

	later := fstest.MapFS{}
	require.NoError(t, fs.WalkDir(platformmigrations.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || (!strings.HasPrefix(path, "shared/") && !strings.HasPrefix(path, "tenant/") && !strings.HasPrefix(path, "agentstate/")) {
			return err
		}
		data, err := fs.ReadFile(platformmigrations.Files, path)
		later[path] = &fstest.MapFile{Data: data}
		return err
	}))
	later["tenant/0900_later_note.sql"] = &fstest.MapFile{Data: []byte(`
ALTER TABLE tags ADD COLUMN IF NOT EXISTS later_note text;
CREATE INDEX IF NOT EXISTS tags_later_note_idx ON tags (later_note);
`)}
	runner := migrate.New(pool, later)
	before := len(ledgerOf(t, pool, guid))
	require.NoError(t, runner.ApplyTenantProject(ctx, guid), "the new project is at the head of the baseline, so only the new file is applied")
	require.NoError(t, runner.ApplyTenantProject(ctx, projectGUID(converted)))
	require.Equal(t, before+1, len(ledgerOf(t, pool, guid)))
	require.Equal(t, ledgerOf(t, pool, projectGUID(converted)), ledgerOf(t, pool, guid))
	requireSameCatalog(t, pool, converted, schema)
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM information_schema.columns WHERE table_schema = $1 AND table_name = 'tags' AND column_name = 'later_note'`, schema))

	// A project made after that migration exists: the baseline is still the head
	// of the switch, and the migrator brings the project up.
	guid2, schema2 := newProject(t, pool)
	require.NoError(t, runner.ApplyTenantProject(ctx, guid2))
	requireSameCatalog(t, pool, converted, schema2)
	require.NoError(t, guidswitch.CheckNewProject(ctx, pool), "the template stays what it was")
}

// A role that has only the app role's rights sees a new project like a converted one.
func TestTheAppRoleSeesANewProjectLikeAConvertedOne(t *testing.T) {
	ctx := context.Background()
	pool := switchedDatabase(t)
	role := fmt.Sprintf("app_baseline_%d", time.Now().UnixNano())
	exec(t, pool, fmt.Sprintf(`CREATE ROLE %s NOLOGIN`, role))
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP OWNED BY %s`, role))
		_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DROP ROLE IF EXISTS %s`, role))
	})
	_, err := migrate.GrantAppRole(ctx, pool, role)
	require.NoError(t, err)
	converted := projectSchemas(t, pool)[0]
	_, schema := newProject(t, pool)

	rights := func(s string) []string {
		rows, err := pool.Query(ctx, `
SELECT c.relname || ' ' || c.relkind::text || ' ' ||
       CASE c.relkind WHEN 'S' THEN has_sequence_privilege($2, c.oid, 'USAGE, SELECT, UPDATE')::text
            ELSE has_table_privilege($2, c.oid, 'SELECT, INSERT, UPDATE, DELETE')::text END
  FROM pg_class c WHERE c.relnamespace = $1::regnamespace AND c.relkind IN ('r', 'S') ORDER BY 1`, pgx.Identifier{s}.Sanitize(), role)
		require.NoError(t, err)
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		require.NoError(t, err)
		return lines
	}
	require.Equal(t, rights(converted), rights(schema))
	require.True(t, scalar[bool](t, pool, `SELECT has_schema_privilege($1, $2, 'USAGE')`, role, schema))
	for _, line := range rights(schema) {
		require.True(t, strings.HasSuffix(line, " true"), line)
	}
}

// emptyRecipeSQL puts the recipe function in the state before the recipe is
// recorded: the copy then reads the catalog, as it did before migration 0470.
const emptyRecipeSQL = `
CREATE OR REPLACE FUNCTION elitea_runtime.tenant_baseline_recipe()
RETURNS TABLE (o_ord integer, o_stmt text, o_guard_table text, o_guard_trigger text)
LANGUAGE sql STABLE SET search_path = pg_catalog, pg_temp
AS $r$ SELECT NULL::integer, NULL::text, NULL::text, NULL::text WHERE false $r$`

// tableRights lists owner and privileges of every table and sequence of a schema.
func tableRights(ctx context.Context, t *testing.T, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, schema string) []string {
	t.Helper()
	rows, err := q.Query(ctx, `SELECT c.relname || ' ' || c.relkind::text || ' ' || pg_get_userbyid(c.relowner) || ' ' || COALESCE(c.relacl::text, '')
  FROM pg_class c WHERE c.relnamespace = $1::regnamespace AND c.relkind IN ('r', 'S') ORDER BY 1`, pgx.Identifier{schema}.Sanitize())
	require.NoError(t, err)
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	return lines
}

// A project made from the recorded recipe is the project that the copy makes by
// reading the catalog: the same catalog, rows, ledger and rights.
func TestTheRecipeMakesTheProjectThatTheCatalogCopyMakes(t *testing.T) {
	ctx := context.Background()
	for name, build := range map[string]func(*testing.T) *pgxpool.Pool{"upgrade": switchedDatabase, "fresh install": freshInstallDatabase} {
		t.Run(name, func(t *testing.T) {
			pool := build(t)
			require.Greater(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.tenant_baseline_recipe()`), 50, "the conversion records the recipe of the template")
			// The recipe is what the producer says now: nothing in the template changed.
			require.Equal(t,
				column(t, pool, `SELECT o_ord || ' ' || o_stmt || ' ' || COALESCE(o_guard_table, '') || ' ' || COALESCE(o_guard_trigger, '') FROM elitea_runtime.tenant_baseline_recipe() ORDER BY o_ord`),
				column(t, pool, `SELECT o_ord || ' ' || o_stmt || ' ' || COALESCE(o_guard_table, '') || ' ' || COALESCE(o_guard_trigger, '') FROM elitea_runtime.tenant_clone_statements($1, 'elitea_clone_target') ORDER BY o_ord`, guidswitch.BaselineSchema))

			guid, fast := newProject(t, pool)

			// The same project by the old path, in a transaction that is rolled back.
			tx, err := pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			_, err = tx.Exec(ctx, emptyRecipeSQL)
			require.NoError(t, err)
			slowGUID := "00000000-0000-4000-8000-0000000000aa"
			slow := "p_" + strings.ReplaceAll(slowGUID, "-", "")
			_, err = tx.Exec(ctx, `SELECT create_tenant_schema($1)`, slow)
			require.NoError(t, err)

			a, err := guidswitch.TenantFingerprint(ctx, tx, fast)
			require.NoError(t, err)
			b, err := guidswitch.TenantFingerprint(ctx, tx, slow)
			require.NoError(t, err)
			require.NotEmpty(t, a)
			require.Empty(t, diffOf(a, b), "the catalogs differ")
			require.Equal(t, tableRights(ctx, t, tx, fast), tableRights(ctx, t, tx, slow), "owner and rights differ")
			var ledgerFast, ledgerSlow []string
			for _, row := range []struct {
				id  string
				out *[]string
			}{{guid, &ledgerFast}, {slowGUID, &ledgerSlow}} {
				rows, err := tx.Query(ctx, `SELECT version || ' ' || name || ' ' || encode(checksum, 'hex') FROM elitea_runtime.schema_migrations WHERE target_kind = 'tenant' AND target_id = $1 ORDER BY version`, row.id)
				require.NoError(t, err)
				*row.out, err = pgx.CollectRows(rows, pgx.RowTo[string])
				require.NoError(t, err)
			}
			require.NotEmpty(t, ledgerFast)
			require.Equal(t, ledgerFast, ledgerSlow, "the ledger differs")
			for _, s := range []string{fast, slow} {
				var seeded int
				require.NoError(t, tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.chat_conversation_read_settings`, pgx.Identifier{s}.Sanitize())).Scan(&seeded))
				require.Equal(t, 1, seeded, s)
			}
		})
	}
}

func diffOf(a, b []string) []string {
	have := map[string]int{}
	for _, l := range a {
		have[l]++
	}
	var out []string
	for _, l := range b {
		if have[l] > 0 {
			have[l]--
			continue
		}
		out = append(out, "only in the second: "+l)
	}
	for _, l := range a {
		if have[l] > 0 {
			have[l]--
			out = append(out, "only in the first: "+l)
		}
	}
	return out
}

// The point of the recipe: a new project does not read the catalog by namespace,
// which has no index and so reads every row, one pass per query. The reads of
// pg_class by a full scan are counted.
func TestANewProjectDoesNotScanTheCatalog(t *testing.T) {
	ctx := context.Background()
	pool := switchedDatabase(t)
	conn, err := pool.Acquire(ctx)
	require.NoError(t, err)
	defer conn.Release()
	// Whether the planner takes a full scan or an index depends on the size of the
	// catalog and on when autovacuum analyzed it last. Without index plans every
	// query over pg_class is a full scan, so the count is the number of such
	// queries. The DDL itself looks names up in the system cache, not in a plan.
	for _, plan := range []string{"enable_indexscan", "enable_indexonlyscan", "enable_bitmapscan"} {
		_, err = conn.Exec(ctx, `SELECT set_config($1, 'off', false)`, plan)
		require.NoError(t, err)
	}
	defer func() { _, _ = conn.Exec(ctx, `RESET ALL`) }()
	scans := func(f func()) int {
		read := func() int {
			_, err := conn.Exec(ctx, `SELECT pg_stat_force_next_flush()`)
			require.NoError(t, err)
			var n int
			require.NoError(t, conn.QueryRow(ctx, `SELECT seq_scan FROM pg_stat_sys_tables WHERE relid = 'pg_catalog.pg_class'::regclass`).Scan(&n))
			return n
		}
		before := read()
		f()
		return read() - before
	}
	create := func(name string) func() {
		return func() {
			_, err := conn.Exec(ctx, `SELECT create_tenant_schema($1)`, name)
			require.NoError(t, err)
		}
	}
	fast := scans(create("p_00000000000000000000000000000a01"))
	_, err = conn.Exec(ctx, emptyRecipeSQL)
	require.NoError(t, err)
	slow := scans(create("p_00000000000000000000000000000a02"))
	t.Logf("pg_class full scans: recipe %d, catalog copy %d", fast, slow)
	require.Less(t, fast+8, slow, "the recipe reads pg_class by a full scan about as often as the catalog copy")
}

// An installation that is converted already gets the recipe, and the cheaper
// check in create_tenant_schema, from the migration alone.
func TestMigration0470RecordsTheRecipeOfAConvertedInstallation(t *testing.T) {
	pool := switchedDatabase(t)
	const oldGuard = "    IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = to_regnamespace(quote_ident(schema_name)) AND c.relkind = 'r') THEN\n        RETURN;\n    END IF;"
	const newGuard = "    -- The catalog is read by namespace only when the schema exists: that read has no index.\n    IF to_regnamespace(quote_ident(schema_name)) IS NOT NULL THEN\n        IF EXISTS (SELECT 1 FROM pg_class c WHERE c.relnamespace = to_regnamespace(quote_ident(schema_name)) AND c.relkind = 'r') THEN\n            RETURN;\n        END IF;\n    END IF;"
	definition := func() string {
		return scalar[string](t, pool, `SELECT pg_get_functiondef('public.create_tenant_schema(text)'::regprocedure)`)
	}
	converted := definition()
	require.Contains(t, converted, newGuard, "the conversion makes the function with the cheaper check")

	// The state of an installation that converted before the migration existed.
	exec(t, pool, emptyRecipeSQL)
	exec(t, pool, strings.Replace(converted, newGuard, oldGuard, 1))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.tenant_baseline_recipe()`))
	require.Contains(t, definition(), oldGuard)

	file, err := fs.ReadFile(platformmigrations.Files, "shared/0470_tenant_clone_recipe.sql")
	require.NoError(t, err)
	exec(t, pool, string(file))
	exec(t, pool, string(file)) // and it is the same when it runs twice

	require.Greater(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.tenant_baseline_recipe()`), 50)
	require.Equal(t, converted, definition(), "the function is the one that the conversion makes")
	assertNewProjectIsConverted(t, pool)
}
