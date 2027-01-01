package guidswitch_test

// A tenant migration that runs AFTER the switch (issue 4476, ADR-0068): the
// columns it adds for ids take the type that the ids have in that database, so
// a database that has been switched gets uuid columns and one that has not gets
// number columns, which the switch converts. Tenant 0277 and 0278 are the case:
// the version and release of a webhook delivery, and the two users of a request
// to change an owner.

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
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
	runCoreWithList(t, pool, 1, listAtTheSwitch(t))
	return pool
}

// listAtTheSwitch is id_columns.json as the release of the switch had it: the
// columns of tenant 0277, 0278 and 0291 and the record of an apply (shared 0443)
// were not there, and the switch refuses a column that the list names and the
// database does not have.
func listAtTheSwitch(t *testing.T) []byte {
	t.Helper()
	var lines []map[string]any
	require.NoError(t, json.Unmarshal(platformmigrations.IDColumns, &lines))
	later := map[string]bool{
		"project/inbound_webhook_deliveries.version_id": true, "project/inbound_webhook_deliveries.release_id": true,
		"project/inbound_webhooks.pending_owner_id": true, "project/inbound_webhooks.owner_change_requested_by": true,
		"shared/elitea_lifecycle.version_revisions.apply_record": true,
		// Tenant 0291 (issue 5040).
		"project/conversation_discovery_clearances.conversation_id": true,
		"project/conversation_discovery_clearances.person_id":       true,
		"project/conversation_discovery_clearances.toolkit_id":      true,
		"project/conversation_discovery_clearances.version_id":      true,
		"project/conversation_discovery_clearances.ledger_row_id":   true,
		"project/conversation_discovery_asks.conversation_id":       true,
		"project/conversation_discovery_asks.person_id":             true,
		"project/conversation_discovery_asks.toolkit_id":            true,
		"project/conversation_discovery_asks.version_id":            true,
	}
	kept := lines[:0]
	for _, line := range lines {
		if later[fmt.Sprint(line["scope"])+"/"+fmt.Sprint(line["table"])+"."+fmt.Sprint(line["column"])] {
			continue
		}
		kept = append(kept, line)
	}
	require.Len(t, kept, len(lines)-len(later))
	out, err := json.Marshal(kept)
	require.NoError(t, err)
	return out
}

// runCoreWithList is runCore with the list of another release.
func runCoreWithList(t *testing.T, pool *pgxpool.Pool, public int64, list []byte) {
	t.Helper()
	ctx := context.Background()
	report, err := guidswitch.Check(ctx, pool, list, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		PublicProject: public, MappingFile: filepath.Join(t.TempDir(), "guid-mapping.csv"), After: []guidswitch.Step{claimStep{keys: keys}}}
	summary, err := guidswitch.RunWithSummary(ctx, pool, list, options)
	require.NoError(t, err)
	require.True(t, summary.Finished)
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
INSERT INTO `+schema+`.inbound_webhooks (id, name, application_id, version_id, target_kind, owner_id, secret_name, secret_hash, created_by)
SELECT gen_random_uuid(), 'hook', gen_random_uuid(), gen_random_uuid(), 'pipeline', u.id, 'secret-name', decode(repeat('00', 32), 'hex'), u.id
  FROM public.auth_core__user AS u LIMIT 1`)
	exec(t, pool, `
UPDATE `+schema+`.inbound_webhooks
   SET owner_change_previous_state = state, state = 'pending_acceptance',
       pending_owner_id = (SELECT id FROM public.auth_core__user ORDER BY seq LIMIT 1 OFFSET 1),
       owner_change_requested_by = owner_id, owner_change_requested_at = now()`)
	exec(t, pool, `
INSERT INTO `+schema+`.inbound_webhook_deliveries (webhook_id, outcome, http_status, signature_result, version_id, release_id)
SELECT w.id, 'accepted', 202, 'not_signed', w.version_id, gen_random_uuid() FROM `+schema+`.inbound_webhooks AS w`)
	require.Positive(t, scalar[int](t, pool, `
SELECT count(DISTINCT w.id) FROM `+schema+`.inbound_webhooks AS w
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
	requireProjectKeysFollowTheProject(t, pool)
	requireTheHiddenProjectMarkerFollowsTheProject(t, pool)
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
	// A key that exists before the switch stays with its project (shared 0439).
	exec(t, pool, `INSERT INTO elitea_storage.project_keys (project_guid, version, state, provider, root_key_id, wrapped_kek)
SELECT uuid, 1, 'active', 'ring', 'legacy', '\x01' FROM centry.project WHERE id = 1`)
	// The marker of the hidden project, written by a release that has 0448 before
	// the switch, names the project by its uuid column and keeps it after.
	exec(t, pool, `INSERT INTO elitea_auth.admin_assistant_project (singleton, project_guid) SELECT true, uuid FROM centry.project WHERE id = 2`)
	runCore(t, pool, 1)
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*)::int FROM elitea_storage.project_keys AS k JOIN centry.project AS p ON p.id = k.project_guid`))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*)::int FROM elitea_auth.admin_assistant_project AS m JOIN centry.project AS p ON p.id = m.project_guid`))
	requireProjectKeysFollowTheProject(t, pool)
	exec(t, pool, `DELETE FROM elitea_auth.admin_assistant_project`)
	requireTheHiddenProjectMarkerFollowsTheProject(t, pool)
	for _, schema := range projectSchemas(t, pool) {
		requireWebhookColumns(t, pool, schema, "uuid", "uuid", "uuid")
		useTheWebhookColumns(t, pool, schema)
	}
}

// requireProjectKeysFollowTheProject checks shared 0439 and 0463 in a switched
// database: the closed classes have a foreign key to the id of the project, which
// holds the GUID, and go with their project. The project keys have none: a key
// outlives the project row until the last step of the project delete destroys it,
// and nothing reads it without its project (ADR-0063, issue 4522).
func requireProjectKeysFollowTheProject(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	require.Equal(t, "FOREIGN KEY (project_guid) REFERENCES centry.project(id) ON DELETE CASCADE",
		scalar[string](t, pool, `SELECT string_agg(pg_get_constraintdef(oid), '; ') FROM pg_constraint
 WHERE contype = 'f' AND conrelid = $1::regclass`, "elitea_storage.closed_classes"))
	require.Zero(t, scalar[int](t, pool, `SELECT count(*)::int FROM pg_constraint
 WHERE contype = 'f' AND conrelid = 'elitea_storage.project_keys'::regclass`))
	const insertKey = `INSERT INTO elitea_storage.project_keys (project_guid, version, state, provider, root_key_id, wrapped_kek)
VALUES ($1::uuid, 1, 'active', 'ring', 'legacy', '\x01')`
	project := scalar[string](t, pool, `INSERT INTO centry.project (name, owner_id, create_success)
SELECT 'keys', owner_id, true FROM centry.project LIMIT 1 RETURNING id::text`)
	_, err := pool.Exec(ctx, insertKey, project)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO elitea_storage.closed_classes (project_guid, class) VALUES ($1::uuid, 'artifacts')`, project)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `DELETE FROM centry.project WHERE id = $1::uuid`, project)
	require.NoError(t, err)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*)::int FROM elitea_storage.closed_classes WHERE project_guid = $1::uuid`, project))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*)::int FROM elitea_storage.project_keys WHERE project_guid = $1::uuid`, project),
		"the key stays until the last step of the delete")
	_, err = pool.Exec(ctx, `DELETE FROM elitea_storage.project_keys WHERE project_guid = $1::uuid`, project)
	require.NoError(t, err)
}

// requireTheHiddenProjectMarkerFollowsTheProject checks shared 0448 in a switched
// database: the marker names the project by its id (the GUID), its foreign key
// points to that id, a marker goes with its project, and a project that does not
// exist gets no marker.
func requireTheHiddenProjectMarkerFollowsTheProject(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	require.Equal(t, "uuid", scalar[string](t, pool, `SELECT data_type FROM information_schema.columns
 WHERE table_schema = 'elitea_auth' AND table_name = 'admin_assistant_project' AND column_name = 'project_guid'`))
	require.Contains(t, scalar[string](t, pool, `SELECT string_agg(pg_get_constraintdef(oid), '; ') FROM pg_constraint
 WHERE contype = 'f' AND conrelid = 'elitea_auth.admin_assistant_project'::regclass`),
		"FOREIGN KEY (project_guid) REFERENCES centry.project(id) ON DELETE CASCADE")
	project := scalar[string](t, pool, `INSERT INTO centry.project (name, owner_id, create_success)
SELECT 'hidden', owner_id, true FROM centry.project LIMIT 1 RETURNING id::text`)
	const insertMarker = `INSERT INTO elitea_auth.admin_assistant_project (singleton, project_guid) VALUES (true, $1::uuid)`
	_, err := pool.Exec(ctx, insertMarker, project)
	require.NoError(t, err)
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*)::int FROM elitea_auth.admin_assistant_project AS m
 JOIN centry.project AS p ON p.id = m.project_guid WHERE p.id = $1::uuid`, project))
	_, err = pool.Exec(ctx, `DELETE FROM centry.project WHERE id = $1::uuid`, project)
	require.NoError(t, err)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*)::int FROM elitea_auth.admin_assistant_project`))
	_, err = pool.Exec(ctx, insertMarker, project)
	require.ErrorContains(t, err, "admin_assistant_project_project_guid_fkey")
}
