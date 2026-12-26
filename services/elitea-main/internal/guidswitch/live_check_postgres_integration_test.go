package guidswitch_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

func tenantCanon(t *testing.T) guidswitch.CanonicalRow {
	t.Helper()
	manifest, err := migrate.LoadManifest(platformmigrations.Files, migrate.ScopeTenant)
	require.NoError(t, err)
	return guidswitch.CanonicalRow(migrate.CanonicalRow(manifest))
}

const keyRows = `
INSERT INTO elitea_lifecycle.permission_trimming_observed (tenant_project_id, application_id, item_kind, item_key) VALUES
  (1, 1, 'toolkit', '2/1'), (1, 1, 'tool', '2/2/search files'), (1, 1, 'egress_host', 'platform:example.test'),
  (1, 1, 'credential_grant', '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/1/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02');
-- A journal entry in flight: the object of a step that is not yet in a step row.
INSERT INTO elitea_runtime.run_step_content_pending (object_key, run_id, step_id, project_id)
  VALUES ('1/runs/run-1/0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/inputs', 'run-1', '0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01', 1);
INSERT INTO elitea_runtime.workspace_segments (project_id, conversation_uuid, seq, epoch, kind, sha256, byte_length, writer, object_key, physical_bucket)
  VALUES (1, gen_random_uuid(), 1, 1, 'PUSH', repeat('ab', 32), 5, 'desktop', 't/0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/seg/' || repeat('ab', 32) || '.seg', 'b');
`

// The live check reads the data that still serves and says what the conversion
// would refuse, naming column and count and never a value.
func TestCheckLiveSaysWhatTheConversionWouldRefuse(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, keyRows)
	canon := tenantCanon(t)

	found, err := guidswitch.CheckLive(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon, time.Minute)
	require.NoError(t, err)
	require.Empty(t, found.Problems, "keys and documents of the forms the code writes")
	require.Empty(t, found.NotProven)

	exec(t, pool, `INSERT INTO elitea_lifecycle.permission_trimming_observed (tenant_project_id, application_id, item_kind, item_key) VALUES (1, 1, 'tool', 'SECRET-LOOKING/odd form')`)
	exec(t, pool, `UPDATE elitea_runtime.workspace_segments SET object_key = 'segments/odd'`)
	found, err = guidswitch.CheckLive(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon, time.Minute)
	require.NoError(t, err)
	joined := strings.Join(found.Problems, "\n")
	require.Contains(t, joined, "permission_trimming_observed.item_key")
	require.Contains(t, joined, "workspace_segments.object_key")
	require.NotContains(t, joined, "SECRET-LOOKING", "a value is never printed")
	require.NotContains(t, joined, "segments/odd")
}

func TestCheckLiveReadsEncodedDocuments(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	canon := tenantCanon(t)
	doc, err := json.Marshal(map[string]any{"start": map[string]any{"llm_settings": base64.StdEncoding.EncodeToString([]byte(`{"model_project_id":1}`))}})
	require.NoError(t, err)
	exec(t, pool, `
INSERT INTO elitea_runtime.run_chains (root_execution_id, project_id, owner_user_id, conversation_uuid, origin, grant_id, grant_json, max_continuations, deadline, last_execution_id)
VALUES (repeat('a', 32), 1, 1, gen_random_uuid(), 'cloud', gen_random_uuid(), $1::jsonb, 3, now(), repeat('a', 32))`, string(doc))
	found, err := guidswitch.CheckLive(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon, time.Minute)
	require.NoError(t, err)
	require.Empty(t, found.Problems)

	bad, err := json.Marshal(map[string]any{"start": map[string]any{"llm_settings": "not base64 at all %"}})
	require.NoError(t, err)
	exec(t, pool, `UPDATE elitea_runtime.run_chains SET grant_json = $1::jsonb`, string(bad))
	found, err = guidswitch.CheckLive(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon, time.Minute)
	require.NoError(t, err)
	require.Contains(t, strings.Join(found.Problems, "\n"), "run_chains.grant_json")
}

func TestConversionRewritesTheKeysAndTheEncodedDocument(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	exec(t, pool, keyRows)
	doc, err := json.Marshal(map[string]any{"start": map[string]any{"llm_settings": base64.StdEncoding.EncodeToString([]byte(`{"model_project_id":1,"temperature":0.5}`))}})
	require.NoError(t, err)
	exec(t, pool, `
INSERT INTO elitea_runtime.run_chains (root_execution_id, project_id, owner_user_id, conversation_uuid, origin, grant_id, grant_json, max_continuations, deadline, last_execution_id)
VALUES (repeat('a', 32), 1, 1, gen_random_uuid(), 'cloud', gen_random_uuid(), $1::jsonb, 3, now(), repeat('a', 32))`, string(doc))
	segmentKey := scalar[string](t, pool, `SELECT object_key FROM elitea_runtime.workspace_segments`)
	project1 := scalar[string](t, pool, `SELECT uuid::text FROM centry.project WHERE id = 1`)
	version2 := scalar[string](t, pool, `SELECT uuid::text FROM p_1.application_versions WHERE name = 'v2'`)
	tool1 := scalar[string](t, pool, `SELECT uuid::text FROM p_1.elitea_tools WHERE name = 't1'`)
	tool2 := scalar[string](t, pool, `SELECT uuid::text FROM p_1.elitea_tools WHERE name = 't2'`)
	runCore(t, pool, 1)

	require.ElementsMatch(t, []string{version2 + "/" + tool1, version2 + "/" + tool2 + "/search files", "platform:example.test",
		"0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/" + tool1 + "/9c2f3b44-1d52-4f3b-8d0e-6a8f2c5b7e02"},
		column(t, pool, `SELECT item_key FROM elitea_lifecycle.permission_trimming_observed`))
	// The journal entry keeps the key as written (so it still agrees with the step row and the
	// object, which the switch does not rename); its project is the GUID.
	require.Equal(t, "1/runs/run-1/0b0d9d3e-5a53-4a52-9a43-0e7f6c1d8a01/inputs", scalar[string](t, pool, `SELECT object_key FROM elitea_runtime.run_step_content_pending`))
	require.Equal(t, project1, scalar[string](t, pool, `SELECT project_id::text FROM elitea_runtime.run_step_content_pending`))
	require.Equal(t, segmentKey, scalar[string](t, pool, `SELECT object_key FROM elitea_runtime.workspace_segments`), "a key with no number stays")

	var stored string
	require.NoError(t, pool.QueryRow(ctx, `SELECT grant_json #>> '{start,llm_settings}' FROM elitea_runtime.run_chains`).Scan(&stored))
	raw, err := base64.StdEncoding.DecodeString(stored)
	require.NoError(t, err)
	require.JSONEq(t, `{"model_project_id":"`+project1+`","temperature":0.5}`, string(raw))
}

// A project made after the rewrite of released migration texts records the
// current checksums, the others the released ones: both are the same history.
// Only a text that is neither is drift.
func TestTenantLedgerAcceptsReleasedAndCurrentAndRefusesDrift(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	canon := tenantCanon(t)
	problems, err := guidswitch.CheckTenantLedgers(ctx, pool, canon)
	require.NoError(t, err)
	require.Empty(t, problems)

	// Project 2 records the text that version 151 was released with.
	const released = "19e74029405aafb5768d68a857901df9c30880141dba25dd5ee587d8c81e7fc9"
	exec(t, pool, `UPDATE elitea_runtime.schema_migrations SET checksum = decode($1, 'hex') WHERE target_kind = 'tenant' AND target_id = '2' AND version = 151`, released)
	problems, err = guidswitch.CheckTenantLedgers(ctx, pool, canon)
	require.NoError(t, err)
	require.Empty(t, problems, "the released text is the same migration")

	exec(t, pool, `UPDATE elitea_runtime.schema_migrations SET checksum = decode(repeat('00', 32), 'hex') WHERE target_kind = 'tenant' AND target_id = '2' AND version = 150`)
	problems, err = guidswitch.CheckTenantLedgers(ctx, pool, canon)
	require.NoError(t, err)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "150")
}

// A scan that runs out of time says which columns it did not read.
func TestCheckLiveSaysWhatItDidNotRead(t *testing.T) {
	pool := realDatabase(t)
	exec(t, pool, realRows)
	found, err := guidswitch.CheckLive(context.Background(), pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), tenantCanon(t), time.Nanosecond)
	require.NoError(t, err)
	require.Empty(t, found.Problems)
	require.NotEmpty(t, found.NotProven)
	require.Contains(t, found.NotProven[0], "time limit")
}

// The running database of an older release does not have the tables that a later
// release adds. The check before the stop must go to the end without a refusal and
// without a NOT PROVEN on an empty and on a seeded database, while the tables that
// are newer than shared 0404 and tenant 0265 are taken away one after the other.
func TestCheckLiveOnADatabaseOfAnOlderRelease(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	canon := tenantCanon(t)
	run := func(label string) {
		found, err := guidswitch.CheckLive(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules(), canon, time.Minute)
		require.NoError(t, err, label)
		require.Empty(t, found.Problems, label)
		require.Empty(t, found.NotProven, label)
	}
	run("empty, the current release")
	exec(t, pool, realRows)
	run("seeded, the current release")

	create := regexp.MustCompile(`(?im)^\s*CREATE TABLE (?:IF NOT EXISTS )?([a-z_0-9]+(?:\.[a-z_0-9]+)?)\s*\(`)
	var drops []string
	for _, scope := range []struct {
		dir   string
		first int
		pre   string
	}{{"shared", 405, ""}, {"tenant", 266, "p_1."}} {
		files, err := fs.Glob(platformmigrations.Files, scope.dir+"/*.sql")
		require.NoError(t, err)
		for _, name := range files {
			number, err := strconv.Atoi(strings.SplitN(strings.TrimPrefix(name, scope.dir+"/"), "_", 2)[0])
			require.NoError(t, err)
			if number < scope.first {
				continue
			}
			text, err := fs.ReadFile(platformmigrations.Files, name)
			require.NoError(t, err)
			for _, m := range create.FindAllStringSubmatch(string(text), -1) {
				table := m[1]
				if scope.pre != "" && !strings.Contains(table, ".") {
					table = scope.pre + table
				}
				drops = append(drops, table)
			}
		}
	}
	require.NotEmpty(t, drops)
	for i := len(drops) - 1; i >= 0; i-- {
		exec(t, pool, `DROP TABLE IF EXISTS `+drops[i]+` CASCADE`)
		if strings.HasPrefix(drops[i], "p_1.") {
			exec(t, pool, `DROP TABLE IF EXISTS p_2.`+strings.TrimPrefix(drops[i], "p_1.")+` CASCADE`)
		}
		run("without " + drops[i])
	}
}
