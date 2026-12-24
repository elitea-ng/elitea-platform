package guidswitch_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/guidswitch"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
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

	// The server role gets back one right, reading, so that it can find the number a
	// project had (decision 5): its legacy PgVector database is named by it. The
	// right to write is not given, and a role that does not exist is not an error.
	require.NoError(t, guidswitch.GrantMappingTableRead(ctx, pool, role))
	require.NoError(t, guidswitch.GrantMappingTableRead(ctx, pool, "role_that_is_not_there"))
	require.True(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, role))
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'INSERT, UPDATE, DELETE, TRUNCATE, REFERENCES, TRIGGER')`, role))
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege('public', 'elitea_audit.guid_number_map', 'SELECT')`))
	require.NoError(t, guidswitch.RevokeMappingTable(ctx, pool, []string{role}))
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, role), "the revoke is total; the command grants again after it")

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

	// A role that the command was never told about, and that holds a right on the
	// table, loses it too: the table's own list of rights is what counts.
	stranger := role + "_x"
	exec(t, pool, `DROP ROLE IF EXISTS `+stranger)
	exec(t, pool, `CREATE ROLE `+stranger)
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DROP OWNED BY `+stranger+`; DROP ROLE IF EXISTS `+stranger)
	})
	exec(t, pool, `GRANT SELECT ON elitea_audit.guid_number_map TO `+stranger)
	require.True(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, stranger))
	require.NoError(t, guidswitch.RevokeMappingTable(ctx, pool, []string{role}))
	require.False(t, scalar[bool](t, pool, `SELECT has_table_privilege($1, 'elitea_audit.guid_number_map', 'SELECT')`, stranger),
		"a role that nobody named has no right on the table")

	// The comparison with a fresh install does not see the table.
	signature, err := guidswitch.ReadSignature(ctx, pool)
	require.NoError(t, err)
	for key := range signature {
		require.NotContains(t, key, "guid_number_map", key)
	}
}

// The plan reads the column types of every project schema, not the first one. A
// column that has another type in a later schema is a problem before any change.
func TestTheCheckReadsTheColumnTypesOfEveryProjectSchema(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	require.Empty(t, report.Problems)

	exec(t, pool, `ALTER TABLE p_2.application_versions ALTER COLUMN application_id TYPE bigint`)
	report, err = guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var found bool
	for _, p := range report.Problems {
		found = found || (p.Column == "project application_versions.application_id" && strings.Contains(p.Problem, "bigint"))
	}
	require.True(t, found, "the type of the second schema is read: %v", report.Problems)
}

// The check of a finished database reads every project schema. Seven projects are
// more than the five that an earlier check sampled; the number is left in a
// schema that the sample skipped.
func TestTheCheckOfAFinishedDatabaseReadsEveryProjectSchema(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	runner := migrate.New(pool, platformmigrations.Files)
	for id := 3; id <= 7; id++ {
		exec(t, pool, `INSERT INTO centry.project (id, name, owner_id, create_success) VALUES ($1, 'p', 1, true)`, id)
		exec(t, pool, fmt.Sprintf(`SELECT create_tenant_schema('p_%d')`, id))
		require.NoError(t, runner.ApplyTenantProject(ctx, strconv.FormatInt(int64(id), 10)))
	}
	runCore(t, pool, 0)
	rows, err := pool.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$' ORDER BY 1`)
	require.NoError(t, err)
	schemas, err := pgx.CollectRows(rows, pgx.RowTo[string])
	require.NoError(t, err)
	require.Len(t, schemas, 7)
	// The sample of five took the indexes 0, 1, 3, 4 and 6.
	exec(t, pool, fmt.Sprintf(`INSERT INTO %s.applications (name, owner_id, meta) VALUES ('late', (SELECT id FROM centry.project LIMIT 1), '{"parent_project_id": 5}')`, pgx.Identifier{schemas[2]}.Sanitize()))
	report, err := guidswitch.Check(ctx, pool, platformmigrations.IDColumns, guidswitch.DefaultRules())
	require.NoError(t, err)
	var found bool
	for _, p := range report.Problems {
		found = found || (p.Column == "data" && strings.Contains(p.Problem, schemas[2]) && strings.Contains(p.Problem, "a number is left"))
	}
	require.True(t, found, "a number in the third schema is found: %v", report.Problems)
}

// Every unit records how long it ran, and the window table reads it.
func TestEveryUnitRecordsItsDuration(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	runCore(t, pool, 1)
	require.Zero(t, scalar[int](t, pool, `SELECT count(*) FROM elitea_switch.progress WHERE detail -> 'duration_ms' IS NULL`), "a unit has no duration")
	steps, err := guidswitch.Durations(ctx, pool)
	require.NoError(t, err)
	var names []string
	for _, s := range steps {
		names = append(names, s.Step)
		require.Positive(t, s.Units, s.Step)
	}
	require.Contains(t, names, "convert")
	require.Contains(t, names, "verify")
}

// The row counts of the copy before the conversion and after it: a correct run
// loses rows only where a rule of the list removes them (and where a cascade
// follows), and a table that loses rows without a rule is a problem.
func TestRowCountsFindARowThatNoRuleRemoves(t *testing.T) {
	pool := realDatabase(t)
	ctx := context.Background()
	exec(t, pool, realRows)
	before, err := guidswitch.CountRows(ctx, pool)
	require.NoError(t, err)
	require.Positive(t, before["p_*.applications"], "the project schemas are counted together")
	may, err := guidswitch.RowsThatMayShrink(ctx, pool, platformmigrations.IDColumns)
	require.NoError(t, err)
	require.True(t, may["p_*.application_versions"], "a remove-row table")

	runCore(t, pool, 1)
	after, err := guidswitch.CountRows(ctx, pool)
	require.NoError(t, err)
	require.Empty(t, guidswitch.CompareRowCounts(before, after, may), "a correct run loses no row that a rule does not remove")
	require.Equal(t, before["p_*.applications"], after["p_*.applications"])

	// A row that goes without a rule.
	lost := guidswitch.RowCounts{}
	for k, v := range after {
		lost[k] = v
	}
	lost["centry.platform_config"] = after["centry.platform_config"] - 1
	problems := guidswitch.CompareRowCounts(after, lost, may)
	require.Len(t, problems, 1)
	require.Contains(t, problems[0], "centry.platform_config")
}
