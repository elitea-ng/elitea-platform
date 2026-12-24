package guidswitch_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	platformmigrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// The upgrade keeps the mapping in a table of the converted database. The table
// holds one row for each row of the map, only the owner role can read it, its
// SHA-256 is the one in the closing events, and the comparison with a fresh
// install does not see it.
func TestTheMappingIsKeptInATableThatOnlyTheOwnerReads(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	// A role that stands for the app role. The migrate function gives such a role
	// a right on every table of the owner, so the test gives it one too.
	role := "gsw_map_reader_" + strings.ToLower(hex.EncodeToString([]byte(t.Name()))[:8])
	exec(t, pool, `DROP ROLE IF EXISTS `+role)
	exec(t, pool, `CREATE ROLE `+role)
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), `DROP OWNED BY `+role+`; DROP ROLE IF EXISTS `+role) })
	exec(t, pool, `CREATE SCHEMA IF NOT EXISTS elitea_audit`)
	exec(t, pool, `ALTER DEFAULT PRIVILEGES IN SCHEMA elitea_audit GRANT ALL ON TABLES TO `+role)

	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var keys []string
	for _, d := range report.Deferred {
		keys = append(keys, d.Column)
	}
	options := guidswitch.Options{Confirm: true, Parallel: 4, AllowDeferred: true, Rules: guidswitch.DefaultRules(), Replacements: guidswitch.DefaultReplacements(),
		PublicProject: 1, MappingTable: true, MappingTableRevoke: []string{role, "role_that_is_not_there"}, RunID: "run-1", After: []guidswitch.Step{claimStep{keys: keys}}}
	summary, err := guidswitch.RunWithSummary(ctx, pool, platformmigrations.IDColumns, options)
	require.NoError(t, err, "a run with the table needs no file")
	require.True(t, summary.Finished)

	rows := scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map`)
	require.Positive(t, rows)
	require.Equal(t, rows, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE run_id = 'run-1'`))
	require.Equal(t, 1, scalar[int](t, pool, `SELECT count(*) FROM elitea_audit.guid_number_map WHERE kind = 'project' AND old_project_number = 2 AND old_number = 2`),
		"the project 2 is in the table by its old number")

	// No right for anyone but the owner.
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, role),
		"the role has no right on the table, although the default privileges gave it one")
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege('public', 'elitea_audit.guid_number_map', 'SELECT')`))

	// A migrate that runs again gives the rights again; the command takes them back.
	exec(t, pool, `GRANT SELECT ON elitea_audit.guid_number_map TO `+role)
	require.True(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, role))
	require.NoError(t, guidswitch.RevokeMappingTable(ctx, pool, []string{role}))
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, role))

	// The hash in the closing events is the hash of the table, and the export of
	// the table hashes the same.
	sum, err := guidswitch.MappingSHA256(ctx, pool)
	require.NoError(t, err)
	require.NotEmpty(t, sum)
	var out bytes.Buffer
	n, err := guidswitch.ExportMappingTable(ctx, pool, &out)
	require.NoError(t, err)
	require.Equal(t, rows, n)
	digest := sha256.Sum256(out.Bytes())
	require.Equal(t, sum, hex.EncodeToString(digest[:]))
	require.True(t, strings.HasPrefix(out.String(), strings.Join(guidswitch.MappingHeader, ",")))

	// The comparison with a fresh install does not see the table.
	signature, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	for key := range signature {
		require.NotContains(t, key, "guid_number_map", key)
	}
}
