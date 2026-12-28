package guidswitch_test

// The switch empties the sandbox dependency cache index and converts the
// columns of the table like any other (shared 0418).

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const depCacheRowSQL = `
INSERT INTO elitea_runtime.sandbox_dependency_cache
  (tenant_id, project_id, bundle_kind, cache_key, bundle_root, bundle_json, content_bytes, state, expires_at)
VALUES ($1, $2, 'python', decode(repeat($3, 32), 'hex'), decode(repeat('ab', 32), 'hex'), '{}'::bytea, 10, 'ready', now() + interval '1 hour')`

func TestSwitchEmptiesTheSandboxDependencyCacheAndConvertsItsColumns(t *testing.T) {
	pool, agent, _, _ := runtimeDatabases(t)
	ctx := context.Background()
	exec(t, pool, depCacheRowSQL, "1", 1, "11")
	exec(t, pool, depCacheRowSQL, "2", 2, "22")
	require.Equal(t, 2, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.sandbox_dependency_cache`))

	require.NoError(t, guidswitch.Run(ctx, pool, platformmigrations.IDColumns, runtimeOptions(pool, agent)))

	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_runtime.sandbox_dependency_cache`),
		"an entry names a bundle by a key that holds the old number: it could only miss")
	columns := scalar[string](t, pool, `
SELECT string_agg(column_name || ':' || data_type, ',' ORDER BY column_name) FROM information_schema.columns
 WHERE table_schema = 'elitea_runtime' AND table_name = 'sandbox_dependency_cache' AND column_name IN ('project_id', 'tenant_id')`)
	require.Equal(t, "project_id:uuid,tenant_id:text", columns)

	// The primary key and the four indexes name the converted column and are back.
	require.Equal(t, "tenant_id,project_id,bundle_kind,cache_key", scalar[string](t, pool, `
SELECT string_agg(a.attname, ',' ORDER BY k.ord) FROM pg_index i
  CROSS JOIN LATERAL unnest(i.indkey) WITH ORDINALITY AS k(attnum, ord)
  JOIN pg_attribute a ON a.attrelid = i.indrelid AND a.attnum = k.attnum
 WHERE i.indrelid = 'elitea_runtime.sandbox_dependency_cache'::regclass AND i.indisprimary`))
	require.Equal(t, 4, scalar[int](t, pool, `
SELECT count(*) FROM pg_indexes WHERE schemaname = 'elitea_runtime' AND tablename = 'sandbox_dependency_cache' AND indexname LIKE 'sandbox_dependency_cache\_%' AND indexname <> 'sandbox_dependency_cache_pkey'`))

	// A project is a GUID now: the nil GUID is no project, and a number is no uuid.
	// The statement has a new text, so the pool does not reuse the plan of the
	// old column type.
	after := depCacheRowSQL + " -- after the switch"
	project := "00000000-0000-4000-8000-000000000001"
	exec(t, pool, after, project, project, "33")
	_, err := pool.Exec(ctx, after, "x", "00000000-0000-0000-0000-000000000000", "44")
	require.ErrorContains(t, err, "check constraint")
	_, err = pool.Exec(ctx, after, "x", "7", "55")
	require.Error(t, err)
}
