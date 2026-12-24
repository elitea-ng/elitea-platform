package migrations_test

// id_columns.json says for every integer id column whether it moves to a GUID
// (issue #4462, epic #4459). scripts/ci/check-numeric-ids.mjs reads the changed
// migration files of a pull request and cannot see a column that dynamic SQL
// adds. This test reads the catalogue of a freshly migrated database, so the
// list is complete, and every entry names a column that exists.

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

const idColumnsPath = "id_columns.json"

// The scopes of the list. The agent-state history has its own database.
const (
	idScopeShared     = "shared"
	idScopeProject    = "project"
	idScopeAgentState = "agentstate"
)

// idObjects are the objects whose ids become GUIDs, with the tables that hold
// them. The plain `id` column of these tables is in the list too.
var idObjects = map[string]string{
	"centry.project":          "project",
	"chat_conversations":      "chat",
	"applications":            "agent",
	"application_versions":    "agent_version",
	"elitea_tools":            "toolkit",
	"skills":                  "skill",
	"skill_versions":          "skill_version",
	"elitea_chat.agent_teams": "agent_team",
}

type idColumn struct {
	Scope     string `json:"scope"`
	Table     string `json:"table"`
	Column    string `json:"column"`
	Path      string `json:"path"`
	Type      string `json:"type"`
	Object    string `json:"object"`
	Decision  string `json:"decision"`
	OnDeleted string `json:"on_deleted"`
	Provider  string `json:"provider"`
}

func (c idColumn) key() string { return c.Scope + " " + c.Table + "." + c.Column }

// catalogueColumn is one column of the migrated database. References is the
// table that a foreign key of the column points to, or empty.
type catalogueColumn struct {
	idColumn
	Integer    bool
	References []string
}

func TestIDColumnListMatchesTheMigratedDatabase(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	raw, err := os.ReadFile(idColumnsPath)
	require.NoError(t, err)
	var entries []idColumn
	require.NoError(t, json.Unmarshal(raw, &entries))

	catalogue := readCatalogue(t, ctx, pool, idScopeShared)
	for key, column := range readCatalogue(t, ctx, newAgentStatePool(t, ctx, pool), idScopeAgentState) {
		catalogue[key] = column
	}
	require.Greater(t, len(catalogue), 3000, "the catalogue query stopped matching")

	listed := map[string]idColumn{}
	var problems []string
	for _, entry := range entries {
		column, exists := catalogue[entry.key()]
		if !exists && entry.Provider != "" {
			// A service makes its own tables, and the test reads them with the
			// history of that service (TestProviderLinesMatchTheServiceSchemas).
			continue
		}
		if !exists {
			problems = append(problems, "in the list and not in the database, remove the line: "+entry.key())
			continue
		}
		if entry.Type != column.Type {
			problems = append(problems, fmt.Sprintf("%s has the type %s, and the list says %s", entry.key(), column.Type, entry.Type))
		}
		if entry.Path == "" {
			listed[entry.key()] = entry
		}
		for _, table := range column.References {
			if object := idObjects[table]; entry.Path == "" && object != "" && (entry.Object != object || entry.Decision != "moves") {
				problems = append(problems, fmt.Sprintf("%s references %s, so its object is %q and it moves", entry.key(), table, object))
			}
		}
	}

	for key, column := range catalogue {
		if _, ok := listed[key]; ok || !needsIDEntry(column) {
			continue
		}
		line, err := json.Marshal(map[string]string{
			"scope": column.Scope, "table": column.Table, "column": column.Column, "type": column.Type,
			"object": "?", "decision": "moves or stays", "on_deleted": "?",
		})
		require.NoError(t, err)
		problems = append(problems, "an integer id column without a line in the list: "+string(line))
	}
	sort.Strings(problems)
	require.Empty(t, problems, "services/elitea-main/migrations/%s; see docs/contributing/ci.md, \"Numeric ids only shrink\"", idColumnsPath)
}

const idStatementsPath = "id_statements.json"

// idStatement says that a jsonb column holds no id of an object, and why.
type idStatement struct {
	Scope  string `json:"scope"`
	Table  string `json:"table"`
	Column string `json:"column"`
	Holds  string `json:"holds"`
	Reason string `json:"reason"`
}

func (s idStatement) key() string { return s.Scope + " " + s.Table + "." + s.Column }

// jsonColumnsOfAnotherStory are jsonb columns whose ids the security signal and run
// step stories (F1) list or declare. Remove a column from here when that story
// lists it or writes its statement: the test fails while it is in both.
var jsonColumnsOfAnotherStory = map[string]bool{
	"shared elitea_runtime.run_steps.retrieval":                             true,
	"shared elitea_runtime.run_steps.summary":                               true,
	"shared elitea_runtime.security_signal_notification_deliveries.payload": true,
	"shared elitea_runtime.security_signal_notification_digests.payload":    true,
	"shared elitea_runtime.security_signal_rules.params":                    true,
	"shared elitea_runtime.security_signal_rules.responses":                 true,
}

// TestEveryJSONColumnSaysWhetherItHoldsIDs: a jsonb column can hold the id of an
// object at any path, and the integer test above cannot see it. So every jsonb
// column has lines in id_columns.json (one for each path that holds an id), or a
// statement in id_statements.json that it holds none. A new jsonb column without
// either fails here, and the author has to look at what the code writes into it.
func TestEveryJSONColumnSaysWhetherItHoldsIDs(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var entries []idColumn
	raw, err := os.ReadFile(idColumnsPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &entries))
	var statements []idStatement
	raw, err = os.ReadFile(idStatementsPath)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &statements))

	catalogue := readCatalogue(t, ctx, pool, idScopeShared)
	for key, column := range readCatalogue(t, ctx, newAgentStatePool(t, ctx, pool), idScopeAgentState) {
		catalogue[key] = column
	}
	withLines := map[string]bool{}
	for _, entry := range entries {
		if entry.Type == "jsonb" {
			withLines[entry.key()] = true
		}
	}
	stated := map[string]bool{}
	var problems []string
	for _, statement := range statements {
		column, exists := catalogue[statement.key()]
		switch {
		case !exists:
			problems = append(problems, "a statement for a column that is not in the database, remove it: "+statement.key())
		case column.Type != "jsonb":
			problems = append(problems, "a statement for a column that is not jsonb: "+statement.key())
		case statement.Holds != "no object id" || strings.TrimSpace(statement.Reason) == "":
			problems = append(problems, `a statement needs holds "no object id" and a reason: `+statement.key())
		case withLines[statement.key()]:
			problems = append(problems, "the column has lines in the list and a statement that it holds no id; remove one: "+statement.key())
		case stated[statement.key()]:
			problems = append(problems, "two statements for the column: "+statement.key())
		}
		stated[statement.key()] = true
	}
	for key, column := range catalogue {
		if column.Type != "jsonb" {
			continue
		}
		switch {
		case jsonColumnsOfAnotherStory[key] && (withLines[key] || stated[key]):
			problems = append(problems, "the column is listed or stated now, remove it from jsonColumnsOfAnotherStory: "+key)
		case jsonColumnsOfAnotherStory[key], withLines[key], stated[key]:
		default:
			problems = append(problems, "a jsonb column without a line in id_columns.json or a statement in id_statements.json (read what the code writes into it): "+key)
		}
	}
	sort.Strings(problems)
	require.Empty(t, problems, "services/elitea-main/migrations/%s and %s", idColumnsPath, idStatementsPath)
}

// needsIDEntry reports whether the column holds the integer id of some object.
func needsIDEntry(column catalogueColumn) bool {
	if !column.Integer {
		return false
	}
	if strings.HasSuffix(column.Column, "_id") || strings.HasSuffix(column.Column, "_ids") {
		return true
	}
	if column.Column == "id" && idObjects[column.Table] != "" {
		return true
	}
	for _, table := range column.References {
		if idObjects[table] != "" {
			return true
		}
	}
	return false
}

// readCatalogue reads every column of every table. Tables of project 1 get the
// scope "project" and lose the schema name; the others get scope.
func readCatalogue(t *testing.T, ctx context.Context, pool *pgxpool.Pool, scope string) map[string]catalogueColumn {
	t.Helper()
	projectSchema, err := tenantschema.LegacyNameInt(1)
	require.NoError(t, err)
	rows, err := pool.Query(ctx, `
SELECT n.nspname, c.relname, a.attname, format_type(a.atttypid, a.atttypmod),
       a.atttypid = ANY (ARRAY['int2', 'int4', 'int8', 'int2[]', 'int4[]', 'int8[]']::regtype[]),
       ARRAY(SELECT CASE WHEN fn.nspname = $1 THEN fc.relname::text ELSE fn.nspname || '.' || fc.relname END
             FROM pg_constraint k
             JOIN pg_class fc ON fc.oid = k.confrelid
             JOIN pg_namespace fn ON fn.oid = fc.relnamespace
             JOIN LATERAL unnest(k.conkey, k.confkey) pair(own, other) ON pair.own = a.attnum
             JOIN pg_attribute fa ON fa.attrelid = k.confrelid AND fa.attnum = pair.other AND fa.attname = 'id'
             WHERE k.contype = 'f' AND k.conrelid = c.oid)
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
  AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'`, projectSchema)
	require.NoError(t, err)
	columns := map[string]catalogueColumn{}
	for rows.Next() {
		var schema string
		column := catalogueColumn{idColumn: idColumn{Scope: scope}}
		require.NoError(t, rows.Scan(&schema, &column.Table, &column.Column, &column.Type, &column.Integer, &column.References))
		if schema == projectSchema {
			column.Scope = idScopeProject
		} else {
			column.Table = schema + "." + column.Table
		}
		columns[column.key()] = column
	}
	require.NoError(t, rows.Err())
	return columns
}

// newAgentStatePool applies the agent-state history to its own empty database.
func newAgentStatePool(t *testing.T, ctx context.Context, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	name := fmt.Sprintf("elitea_id_columns_%d_%d", os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	_, err := pool.Exec(ctx, "CREATE DATABASE "+quoted)
	require.NoError(t, err)
	config := pool.Config()
	config.ConnConfig.Database = name
	statePool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		statePool.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		if _, err := pool.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the agent-state database: %v", err)
		}
	})
	require.NoError(t, migrate.New(statePool, migrations.Files).ApplyAgentState(ctx))
	return statePool
}

// providerHistories are the migrations of the services that keep their tables
// in the platform database or in one of their own. The two files that give the
// columns the uuid type are not part of the history of the old release, so a
// database that ran the rest has the columns that the upgrade converts.
var providerHistories = map[string]string{
	"deepwiki":  "../../elitea-deepwiki-engine/migrations",
	"inventory": "../../elitea-inventory-engine/migrations",
}

// providerSchemas are the schemas that a service owns. DeepWiki shares public
// with the platform; its tables are named in the list.
var providerSchemas = map[string][]string{
	"deepwiki":  {"public", "deepwiki_build"},
	"inventory": {"inventory_graph"},
}

// newProviderPool applies the history of one service, without the migration that
// gives its id columns the uuid type, to an empty database. With withGUIDs it
// applies that migration too, as a new install does.
func newProviderPool(t *testing.T, ctx context.Context, admin *pgxpool.Pool, provider string, withGUIDs bool) *pgxpool.Pool {
	t.Helper()
	name := fmt.Sprintf("elitea_provider_%s_%d_%d", provider, os.Getpid(), time.Now().UnixNano())
	quoted := pgx.Identifier{name}.Sanitize()
	_, err := admin.Exec(ctx, "CREATE DATABASE "+quoted)
	require.NoError(t, err)
	config := admin.Config()
	config.ConnConfig.Database = name
	pool, err := pgxpool.NewWithConfig(ctx, config)
	require.NoError(t, err)
	t.Cleanup(func() {
		pool.Close()
		dropCtx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
		defer cancel()
		if _, err := admin.Exec(dropCtx, "DROP DATABASE "+quoted+" WITH (FORCE)"); err != nil {
			t.Errorf("drop the %s database: %v", provider, err)
		}
	})
	files, err := filepath.Glob(filepath.Join(providerHistories[provider], "*.sql"))
	require.NoError(t, err)
	sort.Strings(files)
	require.NotEmpty(t, files)
	for _, file := range files {
		if strings.HasSuffix(file, "_guid_ids.sql") && !withGUIDs {
			continue
		}
		text, err := os.ReadFile(file)
		require.NoError(t, err)
		_, err = pool.Exec(ctx, string(text))
		require.NoErrorf(t, err, "apply %s", filepath.Base(file))
	}
	return pool
}

// TestProviderLinesMatchTheServiceSchemas holds the lines of the services in the
// list to the schemas that the services make: every integer id column of their
// tables is listed with the right type, every line names a column that exists,
// and after the service's own migration every listed id column is a uuid (the
// new install).
func TestProviderLinesMatchTheServiceSchemas(t *testing.T) {
	admin := newMigratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	raw, err := os.ReadFile(idColumnsPath)
	require.NoError(t, err)
	var entries []idColumn
	require.NoError(t, json.Unmarshal(raw, &entries))

	for provider, schemas := range providerSchemas {
		listed := map[string]idColumn{}
		for _, entry := range entries {
			if entry.Provider == provider {
				listed[entry.key()] = entry
			}
		}
		require.NotEmpty(t, listed, provider)
		// DeepWiki shares the schema public with the platform, so only the tables that
		// the list names are its own there.
		owned := map[string]bool{}
		for _, entry := range listed {
			owned[entry.Table] = true
		}

		old := readCatalogue(t, ctx, newProviderPool(t, ctx, admin, provider, false), idScopeShared)
		for key, entry := range listed {
			column, exists := old[key]
			require.Truef(t, exists, "the list has a line for a column that the %s history does not make: %s", provider, key)
			require.Equalf(t, column.Type, entry.Type, "%s", key)
		}
		for key, column := range old {
			schema, _, _ := strings.Cut(column.Table, ".")
			if !slices.Contains(schemas, schema) || (schema == "public" && !owned[column.Table]) || !needsIDEntry(column) {
				continue
			}
			_, ok := listed[key]
			require.Truef(t, ok, "an integer id column of %s without a line in the list: %s", provider, key)
		}
		for _, schema := range schemas {
			require.True(t, hasSchema(old, schema), "the %s history makes nothing in the schema %s", provider, schema)
		}

		fresh := readCatalogue(t, ctx, newProviderPool(t, ctx, admin, provider, true), idScopeShared)
		for key, entry := range listed {
			column, exists := fresh[key]
			require.Truef(t, exists, "%s", key)
			want := "uuid"
			if entry.Type == "text" {
				want = "text"
			}
			require.Equalf(t, want, column.Type, "a new install of %s makes the column %s with this type", provider, key)
		}
	}
}

func hasSchema(columns map[string]catalogueColumn, schema string) bool {
	for _, c := range columns {
		if strings.HasPrefix(c.Table, schema+".") {
			return true
		}
	}
	return false
}
