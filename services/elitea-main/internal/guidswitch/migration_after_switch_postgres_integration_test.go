package guidswitch_test

// A tenant migration that runs AFTER the switch (issue 4476, ADR-0068): the
// columns it adds for ids take the type that the ids have in that database, so
// a database that has been switched gets uuid columns and one that has not gets
// number columns, which the switch converts. Tenant 0277 and 0278 are the case:
// the version and release of a webhook delivery, and the two users of a request
// to change an owner.

import (
	"context"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	bootstrapschema "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrations"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The last migrations that existed when the switch was written.
const (
	switchTenantHead = "0276"
	switchSharedHead = "0437"
)

// corpusAtTheSwitch is the migrations as they were at the switch: nothing above
// tenant 0276 or shared 0437.
func corpusAtTheSwitch(t *testing.T) fs.FS {
	t.Helper()
	old := fstest.MapFS{}
	require.NoError(t, fs.WalkDir(platformmigrations.Files, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		name := path[strings.LastIndex(path, "/")+1:]
		switch {
		case strings.HasPrefix(path, "tenant/") && name[:4] > switchTenantHead:
			return nil
		case strings.HasPrefix(path, "shared/") && name[:4] > switchSharedHead:
			return nil
		}
		data, err := fs.ReadFile(platformmigrations.Files, path)
		old[path] = &fstest.MapFile{Data: data}
		return err
	}))
	return old
}

// switchedAtTheSwitchHead is an installation that was migrated to the head of
// the switch, then switched. The later migrations have not run.
func switchedAtTheSwitchHead(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := newEmptyDatabase(t)
	ctx := context.Background()
	exec(t, pool, bootstrapschema.Initial)
	runner := migrate.New(pool, corpusAtTheSwitch(t))
	require.NoError(t, runner.ApplyShared(ctx))
	exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES (2, 'two', 1, true)`)
	exec(t, pool, `SELECT create_tenant_schema('p_2')`)
	for _, id := range []string{"1", "2"} {
		require.NoError(t, runner.ApplyTenantProject(ctx, id))
	}
	exec(t, pool, `INSERT INTO public.auth_core__user (id, email, name) VALUES (1, 'one@example.test', 'one'), (2, 'two@example.test', 'two') ON CONFLICT (id) DO NOTHING`)
	exec(t, pool, realRows)
	runCore(t, pool, 1)
	return pool
}

// webhookColumnTypes reads the types of the four columns of a project schema.
func webhookColumnTypes(t *testing.T, pool *pgxpool.Pool, schema string) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `
SELECT table_name || '.' || column_name, data_type FROM information_schema.columns
 WHERE table_schema = $1
   AND (table_name, column_name) IN (('inbound_webhook_deliveries', 'version_id'), ('inbound_webhook_deliveries', 'release_id'),
                                     ('inbound_webhooks', 'pending_owner_id'), ('inbound_webhooks', 'owner_change_requested_by'))`, schema)
	require.NoError(t, err)
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var key, kind string
		require.NoError(t, rows.Scan(&key, &kind))
		out[key] = kind
	}
	require.NoError(t, rows.Err())
	return out
}

func requireWebhookColumns(t *testing.T, pool *pgxpool.Pool, schema string, version, release, user string) {
	t.Helper()
	require.Equal(t, map[string]string{
		"inbound_webhook_deliveries.version_id":      version,
		"inbound_webhook_deliveries.release_id":      release,
		"inbound_webhooks.pending_owner_id":          user,
		"inbound_webhooks.owner_change_requested_by": user,
	}, webhookColumnTypes(t, pool, schema), schema)
}

// useTheWebhookColumns does what an owner change and a delivery with a version
// and a release do: it writes uuids into the four columns and reads them back.
func useTheWebhookColumns(t *testing.T, pool *pgxpool.Pool, schema string) {
	t.Helper()
	exec(t, pool, `
INSERT INTO `+schema+`.inbound_webhooks (name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by)
SELECT 'hook', v.application_id, v.id, 'pipeline', u.id, 'secret-name', '\x00', u.id
  FROM `+schema+`.application_versions AS v, public.auth_core__user AS u LIMIT 1`)
	exec(t, pool, `
UPDATE `+schema+`.inbound_webhooks
   SET owner_change_previous_state = state, state = 'pending_acceptance',
       pending_owner_id = (SELECT id FROM public.auth_core__user ORDER BY seq LIMIT 1 OFFSET 1),
       owner_change_requested_by = owner_id, owner_change_requested_at = now()`)
	exec(t, pool, `
INSERT INTO `+schema+`.inbound_webhook_deliveries (webhook_id, outcome, http_status, signature_result, version_id, release_id)
SELECT w.id, 'accepted', 202, 'not_signed', w.version_id, gen_random_uuid() FROM `+schema+`.inbound_webhooks AS w`)
	require.Equal(t, 1, scalar[int](t, pool, `
SELECT count(*) FROM `+schema+`.inbound_webhooks AS w
  JOIN `+schema+`.inbound_webhook_deliveries AS d ON d.webhook_id = w.id AND d.version_id = w.version_id
 WHERE w.pending_owner_id IS NOT NULL AND w.owner_change_requested_by = w.owner_id AND d.release_id IS NOT NULL`))
}

// (a) A database that was switched at tenant 0276 and shared 0437, then migrated
// to the head: the four columns are uuid and they work.
func TestMigrationsAfterTheSwitchAddUUIDColumns(t *testing.T) {
	ctx := context.Background()
	pool := switchedAtTheSwitchHead(t)
	schemas := projectSchemas(t, pool)
	require.NotEmpty(t, schemas)
	for _, schema := range schemas {
		require.Empty(t, webhookColumnTypes(t, pool, schema), "the head of the switch has none of the four columns")
	}
	runner := migrate.New(pool, platformmigrations.Files)
	require.NoError(t, runner.ApplyShared(ctx))
	for _, schema := range schemas {
		require.NoError(t, runner.ApplyTenantProject(ctx, projectGUID(schema)))
		requireWebhookColumns(t, pool, schema, "uuid", "uuid", "uuid")
		useTheWebhookColumns(t, pool, schema)
	}
	// A repeat changes nothing and fails nowhere.
	for _, schema := range schemas {
		require.NoError(t, runner.ApplyTenantProject(ctx, projectGUID(schema)))
		requireWebhookColumns(t, pool, schema, "uuid", "uuid", "uuid")
	}

	// (c) A project made after the switch, from the baseline, then migrated to
	// the head, has the uuid columns too.
	guid, schema := newProject(t, pool)
	require.NoError(t, runner.ApplyTenantProject(ctx, guid))
	requireWebhookColumns(t, pool, schema, "uuid", "uuid", "uuid")
	useTheWebhookColumns(t, pool, schema)
}

// (b) The present order: every migration first, the switch after. The columns
// are numbers before the switch, which id_columns.json lists, and uuid after it.
func TestMigrationsBeforeTheSwitchAddNumberColumnsThatTheSwitchConverts(t *testing.T) {
	pool := realDatabase(t)
	requireWebhookColumns(t, pool, "p_1", "integer", "bigint", "integer")
	requireWebhookColumns(t, pool, "p_2", "integer", "bigint", "integer")
	exec(t, pool, realRows)
	runCore(t, pool, 1)
	for _, schema := range projectSchemas(t, pool) {
		requireWebhookColumns(t, pool, schema, "uuid", "uuid", "uuid")
		useTheWebhookColumns(t, pool, schema)
	}
}
