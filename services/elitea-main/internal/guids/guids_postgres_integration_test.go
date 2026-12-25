package guids_test

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/testpg"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const (
	sharedFile = "0407_project_and_team_guids.sql"
	tenantFile = "0266_object_guids.sql"
)

var objectTables = []string{"chat_conversations", "applications", "application_versions", "elitea_tools", "skills", "skill_versions"}

// before is the corpus of the previous release: it ends before the two files.
type before struct{ fs.FS }

func (b before) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(b.FS, name)
	if err != nil {
		return nil, err
	}
	first := map[string]string{"shared": sharedFile, "tenant": tenantFile}[name]
	kept := entries[:0:0]
	for _, entry := range entries {
		if first == "" || entry.Name() < first {
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

func newDatabase(t *testing.T) *pgxpool.Pool {
	t.Helper()
	databaseURL := testpg.DSN(os.Getenv("ELITEA_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("set ELITEA_TEST_DATABASE_URL to run the GUID upgrade tests")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, databaseURL)
	require.NoError(t, err)
	name := fmt.Sprintf("elitea_guids_%d_%d", os.Getpid(), time.Now().UnixNano())
	_, err = admin.Exec(ctx, "CREATE DATABASE "+name)
	require.NoError(t, err)
	config, err := pgxpool.ParseConfig(databaseURL)
	require.NoError(t, err)
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	return pool
}

// previousRelease is a database of the previous release with the projects 1..n.
func previousRelease(t *testing.T, projects int) *pgxpool.Pool {
	t.Helper()
	pool := newDatabase(t)
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, before{platformmigrations.Files})
	require.NoError(t, runner.ApplyShared(context.Background()))
	for id := 1; id <= projects; id++ {
		if id > 1 {
			addProject(t, pool, id)
		}
		require.NoError(t, runner.ApplyTenantProject(context.Background(), strconv.FormatInt(int64(id), 10)))
	}
	return pool
}

// addProject inserts a project the way every server does: without a GUID.
func addProject(t *testing.T, pool *pgxpool.Pool, id int) {
	t.Helper()
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES ($1, $2, '00000000-0000-0000-0000-000000000001', true)`, id, fmt.Sprint("P", id))
	exec(t, pool, fmt.Sprintf(`SELECT create_tenant_schema('p_%d')`, id))
}

func upgrade(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	projects, err := migrate.TenantProjects(ctx, pool)
	require.NoError(t, err)
	for _, key := range projects {
		require.NoError(t, runner.ApplyTenantProject(ctx, key))
	}
	require.NoError(t, guids.Finish(ctx, pool, slog.New(slog.DiscardHandler)))
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	_, err := pool.Exec(context.Background(), sql, args...)
	require.NoError(t, err, sql)
}

func one[T any](t *testing.T, pool *pgxpool.Pool, sql string, args ...any) T {
	t.Helper()
	var value T
	require.NoError(t, pool.QueryRow(context.Background(), sql, args...).Scan(&value), sql)
	return value
}

// objects inserts one object of each kind with the ids given, and without
// naming the uuid column: the inserts of the previous release.
func objects(t *testing.T, pool *pgxpool.Pool, project, id int) {
	t.Helper()
	for _, statement := range []string{
		`INSERT INTO p_%[1]d.chat_conversations (id, name, author_id) VALUES (%[2]d, 'c', 1)`,
		`INSERT INTO p_%[1]d.applications (id, name, owner_id) VALUES (%[2]d, 'a%[2]d', %[1]d)`,
		`INSERT INTO p_%[1]d.application_versions (id, application_id, name, author_id) VALUES (%[2]d, %[2]d, 'base', 1)`,
		`INSERT INTO p_%[1]d.elitea_tools (id, name, type, owner_id, author_id) VALUES (%[2]d, 't%[2]d', 'github', %[1]d, 1)`,
		`INSERT INTO p_%[1]d.skills (id, name, description, owner_id, author_id) VALUES (%[2]d, 's%[2]d', 'd', %[1]d, 1)`,
		`INSERT INTO p_%[1]d.skill_versions (id, skill_id, name, instructions, author_id) VALUES (%[2]d, %[2]d, 'base', 'i', 1)`,
	} {
		exec(t, pool, fmt.Sprintf(statement, project, id))
	}
}

func guidOf(t *testing.T, pool *pgxpool.Pool, project int, table string, id int) string {
	t.Helper()
	return one[string](t, pool, fmt.Sprintf(`SELECT uuid::text FROM p_%d.%s WHERE id = $1`, project, table), id)
}

func check(t *testing.T, pool *pgxpool.Pool) guids.Report {
	t.Helper()
	report, err := guids.Check(context.Background(), pool)
	require.NoError(t, err)
	return report
}

func TestUpgradeGivesEveryObjectOneGUID(t *testing.T) {
	pool := previousRelease(t, 3)
	exec(t, pool, `INSERT INTO elitea_chat.agent_teams (project_id, name, created_by) VALUES (1, 'A', '00000000-0000-0000-0000-000000000001'), (2, 'B', '00000000-0000-0000-0000-000000000001')`)
	kept := map[string]string{}
	for project := 1; project <= 3; project++ {
		objects(t, pool, project, 901)
		objects(t, pool, project, 902)
		for _, table := range objectTables {
			kept[fmt.Sprint(project, table)] = guidOf(t, pool, project, table, 901)
			exec(t, pool, fmt.Sprintf(`UPDATE p_%d.%s SET uuid = NULL WHERE id = 902`, project, table))
		}
	}

	upgrade(t, pool)

	report := check(t, pool)
	require.True(t, report.Complete(), "%+v", report)
	require.EqualValues(t, 2, report.Objects[guids.KindTeam])
	for project := 1; project <= 3; project++ {
		for _, table := range objectTables {
			require.Equal(t, kept[fmt.Sprint(project, table)], guidOf(t, pool, project, table, 901), "an existing GUID changed")
			filled, err := uuid.Parse(guidOf(t, pool, project, table, 902))
			require.NoError(t, err)
			require.EqualValues(t, 4, filled.Version())
			require.True(t, one[bool](t, pool, `SELECT attnotnull FROM pg_attribute WHERE attrelid = $1::regclass AND attname = 'uuid'`, fmt.Sprintf("p_%d.%s", project, table)))
		}
	}
	for _, table := range []string{"centry.project", "elitea_chat.agent_teams"} {
		require.Zero(t, one[int](t, pool, `SELECT count(*) FROM `+table+` WHERE uuid IS NULL OR substr(uuid::text, 15, 1) <> '4'`))
	}

	// A server of the previous release goes on inserting without the column.
	addProject(t, pool, 4)
	require.NoError(t, migrate.New(pool, platformmigrations.Files).ApplyTenantProject(context.Background(), "4"))
	objects(t, pool, 4, 903)
	objects(t, pool, 1, 903)
	exec(t, pool, `INSERT INTO elitea_chat.agent_teams (project_id, name, created_by) VALUES (4, 'C', '00000000-0000-0000-0000-000000000001')`)
	report = check(t, pool)
	require.True(t, report.Complete(), "%+v", report)

	// And nobody can store an object without one.
	_, err := pool.Exec(context.Background(), `UPDATE p_1.applications SET uuid = NULL WHERE id = 901`)
	require.Error(t, err)
	_, err = pool.Exec(context.Background(), `UPDATE centry.project SET uuid = NULL WHERE id = 1`)
	require.Error(t, err)
}

func TestSharedGUIDsAreSettledOnlyWhenNothingStoresThem(t *testing.T) {
	pool := previousRelease(t, 3)
	for project := 1; project <= 3; project++ {
		objects(t, pool, project, 901)
	}
	share := func(table, guid string, projects ...int) {
		for _, project := range projects {
			exec(t, pool, fmt.Sprintf(`UPDATE p_%d.%s SET uuid = $1 WHERE id = 901`, project, table), guid)
		}
	}
	const unstored, once, twice = "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222", "33333333-3333-4333-8333-333333333333"
	// Nothing stores it: the oldest keeps it.
	share("applications", unstored, 1, 2, 3)
	exec(t, pool, `UPDATE p_2.applications SET created_at = now() - interval '9 days' WHERE id = 901`)
	// One project stores it, inside JSON: that object keeps it.
	share("elitea_tools", once, 1, 3)
	exec(t, pool, `UPDATE p_3.chat_conversations SET meta = jsonb_build_object('toolkit', jsonb_build_object('uuid', $1::text)) WHERE id = 901`, strings.ToUpper(once))
	// Two projects store it: both keep it and it is reported.
	share("skills", twice, 1, 2)
	for _, project := range []int{1, 2} {
		exec(t, pool, fmt.Sprintf(`UPDATE p_%d.chat_conversations SET meta = jsonb_build_object('skill', $1::text) WHERE id = 901`, project), twice)
	}

	upgrade(t, pool)

	require.Equal(t, unstored, guidOf(t, pool, 2, "applications", 901))
	require.NotEqual(t, unstored, guidOf(t, pool, 1, "applications", 901))
	require.NotEqual(t, unstored, guidOf(t, pool, 3, "applications", 901))
	require.Equal(t, once, guidOf(t, pool, 3, "elitea_tools", 901))
	require.NotEqual(t, once, guidOf(t, pool, 1, "elitea_tools", 901))
	require.Equal(t, twice, guidOf(t, pool, 1, "skills", 901))
	require.Equal(t, twice, guidOf(t, pool, 2, "skills", 901))

	report := check(t, pool)
	require.False(t, report.Complete())
	require.Len(t, report.Duplicates, 1)
	require.Equal(t, twice, report.Duplicates[0].GUID)
	require.Len(t, report.Duplicates[0].Objects, 2)
	require.True(t, report.Duplicates[0].Objects[0].Stored)
	require.Equal(t, 1, one[int](t, pool, `SELECT jsonb_array_length(duplicates) FROM elitea_runtime.guid_check`))

	// The operator removes one reference; the next run settles the rest.
	exec(t, pool, `UPDATE p_1.chat_conversations SET meta = '{}' WHERE id = 901`)
	require.NoError(t, guids.Finish(context.Background(), pool, slog.New(slog.DiscardHandler)))
	report = check(t, pool)
	require.True(t, report.Complete(), "%+v", report)
	require.Equal(t, twice, guidOf(t, pool, 2, "skills", 901))
}

// A schema of the legacy runtime can lack the default and the unique index, and
// one table can then hold a GUID twice.
func TestUpgradeRepairsAColumnWithoutDefaultAndIndex(t *testing.T) {
	pool := previousRelease(t, 1)
	exec(t, pool, `ALTER TABLE p_1.elitea_tools DROP COLUMN uuid CASCADE; ALTER TABLE p_1.elitea_tools ADD COLUMN uuid uuid`)
	exec(t, pool, `ALTER TABLE p_1.applications ALTER COLUMN uuid DROP DEFAULT, DROP CONSTRAINT applications_uuid_key`)
	exec(t, pool, `INSERT INTO p_1.elitea_tools (id, name, type, owner_id, author_id) VALUES (901, 'x', 'github', 1, '00000000-0000-0000-0000-000000000001')`)
	exec(t, pool, `INSERT INTO p_1.applications (id, name, owner_id, uuid) VALUES (901, 'x', 1, $1), (902, 'y', 1, $1)`, uuid.NewString())

	upgrade(t, pool)
	objects(t, pool, 1, 903)

	report := check(t, pool)
	require.True(t, report.Complete(), "%+v", report)
	require.NotEqual(t, guidOf(t, pool, 1, "applications", 901), guidOf(t, pool, 1, "applications", 902))
}

// A table over the size limit leaves the migration with a NOT VALID check, which
// already refuses a NULL, and leaves Finish with NOT NULL. Readers and writers
// are not blocked while Finish reads the table.
func TestALargeTableIsFinishedAfterTheMigration(t *testing.T) {
	pool := previousRelease(t, 1)
	ctx := context.Background()
	exec(t, pool, `INSERT INTO p_1.applications (name, owner_id, description, uuid)
SELECT 'n' || i, 1, repeat('x', 500), CASE WHEN i % 100 <> 0 THEN gen_random_uuid() END FROM generate_series(1, 80000) AS i`)
	require.Greater(t, one[int64](t, pool, `SELECT pg_relation_size('p_1.applications')`), int64(32<<20))

	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	node := `SELECT pg_relation_filenode('p_1.applications')::bigint`
	was := one[int64](t, pool, node)
	require.NoError(t, runner.ApplyTenantProject(ctx, "1"))
	require.Equal(t, was, one[int64](t, pool, node), "the table was rewritten")
	require.False(t, one[bool](t, pool, `SELECT convalidated FROM pg_constraint WHERE conname = 'applications_uuid_present'`))
	_, err := pool.Exec(ctx, `UPDATE p_1.applications SET uuid = NULL WHERE id = (SELECT min(id) FROM p_1.applications)`)
	require.ErrorContains(t, err, "applications_uuid_present")
	require.Equal(t, []string{"p_1.applications"}, check(t, pool).Unenforced)

	require.NoError(t, guids.Finish(ctx, pool, slog.New(slog.DiscardHandler)))
	require.True(t, check(t, pool).Complete())
	require.Zero(t, one[int](t, pool, `SELECT count(*) FROM pg_constraint WHERE conname LIKE '%_uuid_present'`))
	require.Equal(t, was, one[int64](t, pool, node), "the table was rewritten")
}

// The migration gives up its place in the lock queue and tries again, so a long
// transaction delays it and not the sessions behind it.
func TestTheMigrationWaitsShortlyForALock(t *testing.T) {
	pool := previousRelease(t, 1)
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	require.NoError(t, err)
	_, err = holder.Exec(ctx, `SELECT count(*) FROM centry.project`)
	require.NoError(t, err)
	released := make(chan struct{})
	go func() {
		defer close(released)
		time.Sleep(6 * time.Second) // longer than one lock_timeout
		_ = holder.Rollback(ctx)
	}()
	require.NoError(t, migrate.New(pool, platformmigrations.Files).ApplyShared(ctx))
	<-released
	require.Zero(t, one[int](t, pool, `SELECT count(*) FROM centry.project WHERE uuid IS NULL`))
}

// TestMeasureOneThousandProjects reports the time of the upgrade and the longest
// ACCESS EXCLUSIVE lock. It runs only when ELITEA_TEST_GUID_SCALE is set.
func TestMeasureOneThousandProjects(t *testing.T) {
	if os.Getenv("ELITEA_TEST_GUID_SCALE") == "" {
		t.Skip("set ELITEA_TEST_GUID_SCALE=1 to measure the upgrade of 1,000 projects")
	}
	const projects = 1000
	pool := previousRelease(t, 1)
	ctx := context.Background()
	// The other projects have the six tables with the shape of project 1, and
	// the ledger of project 1: the measurement is of 0266 alone.
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) SELECT i, 'P' || i, '00000000-0000-0000-0000-000000000001', true FROM generate_series(2, 1000) AS i`)
	for id := 2; id <= projects; id++ {
		var sql strings.Builder
		fmt.Fprintf(&sql, "CREATE SCHEMA p_%d;", id)
		for _, table := range objectTables {
			fmt.Fprintf(&sql, "CREATE TABLE p_%[1]d.%[2]s (LIKE p_1.%[2]s INCLUDING DEFAULTS INCLUDING INDEXES);", id, table)
		}
		exec(t, pool, sql.String())
	}
	exec(t, pool, `INSERT INTO p_1.applications (name, owner_id, uuid) SELECT 'n' || i, 1, CASE WHEN i % 10 <> 0 THEN gen_random_uuid() END FROM generate_series(1, 100) AS i`)
	for id := 2; id <= projects; id++ {
		exec(t, pool, fmt.Sprintf(`INSERT INTO p_%[1]d.applications (id, name, owner_id, uuid)
SELECT 1000000 + i, 'n' || i, 1, CASE WHEN i %% 10 <> 0 THEN gen_random_uuid() END FROM generate_series(1, 200) AS i;
INSERT INTO p_%[1]d.chat_conversations (id, name, author_id) SELECT 1000000 + i, 'c', 1 FROM generate_series(1, 500) AS i`, id))
	}
	file, err := fs.ReadFile(platformmigrations.Files, "tenant/"+tenantFile)
	require.NoError(t, err)

	begun := time.Now()
	require.NoError(t, migrate.New(pool, platformmigrations.Files).ApplyShared(ctx))
	t.Logf("shared history (0407, 0408): %s", time.Since(begun))

	begun = time.Now()
	var longest time.Duration
	for id := 1; id <= projects; id++ {
		one := time.Now()
		require.NoError(t, pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL search_path = p_%d", id)); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, string(file))
			return err
		}))
		longest = max(longest, time.Since(one))
	}
	t.Logf("0266 in %d projects: %s, longest transaction %s", projects, time.Since(begun), longest)

	begun = time.Now()
	require.NoError(t, guids.Finish(ctx, pool, slog.New(slog.DiscardHandler)))
	t.Logf("Finish, first run: %s", time.Since(begun))
	begun = time.Now()
	require.NoError(t, guids.Finish(ctx, pool, slog.New(slog.DiscardHandler)))
	t.Logf("Finish, next run: %s", time.Since(begun))
	begun = time.Now()
	report := check(t, pool)
	t.Logf("Check: %s, objects %v", time.Since(begun), report.Objects)
	require.True(t, report.Complete(), "%+v", report.Unenforced)
}

// After the switch the id of an object is its GUID, so nothing is listed,
// scanned or recorded.
func TestAConvertedDatabaseHasNothingToFinish(t *testing.T) {
	pool := newDatabase(t)
	exec(t, pool, `CREATE SCHEMA centry; CREATE TABLE centry.project (id uuid PRIMARY KEY, create_success boolean NOT NULL)`)
	exec(t, pool, `INSERT INTO centry.project VALUES (gen_random_uuid(), true)`)
	require.NoError(t, guids.Finish(context.Background(), pool, slog.New(slog.DiscardHandler)))
	report, err := guids.Check(context.Background(), pool)
	require.NoError(t, err)
	require.True(t, report.Complete())
}
