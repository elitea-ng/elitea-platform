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
	// Story #4681.
	"configuration":                    "configuration",
	"tags":                             "tag",
	"agent_memory_entries":             "agent_memory_entry",
	"personal_memory_entries":          "personal_memory_entry",
	"project_folders":                  "project_folder",
	"pipeline_triggers":                "pipeline_trigger",
	"pipeline_schedules":               "pipeline_schedule",
	"inbound_webhook_deliveries":       "webhook_delivery",
	"conversation_skills":              "conversation_skill",
	"skill_trust":                      "skill_trust",
	"skill_version_files":              "skill_version_file",
	"index_meta":                       "index_meta",
	"social_pins":                      "project_pin",
	"social_feedbacks":                 "project_feedback",
	"social_likes":                     "social_like",
	"centry.social_pins":               "social_pin",
	"centry.social_feedbacks":          "social_feedback",
	"elitea_runtime.http_action_rules": "http_action_rule",
	"elitea_runtime.db_action_rules":   "db_action_rule",
	"elitea_runtime.run_cap_overrides": "run_cap_override",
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
	// WaitingFor marks a line of a kind that waits for epic #4672 (ADR-0068: every
	// object has a GUID): the decision stays "stays" until the story of the kind
	// does it. Internal marks a row that is not an object (a journal, an outbox, a
	// join row, a counter); it names why, and the row gets no GUID.
	WaitingFor string `json:"waiting_for"`
	Internal   string `json:"internal"`
}

func (c idColumn) key() string { return c.Scope + " " + c.Table + "." + c.Column }

// catalogueColumn is one column of the migrated database. References is the
// table that a foreign key of the column points to, or empty.
type catalogueColumn struct {
	idColumn
	Integer    bool
	PrimaryKey bool // the only column of the primary key of its table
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

// needsIDEntry reports whether the column holds the integer id of some object,
// or a text that can hold one by its name.
func needsIDEntry(column catalogueColumn) bool {
	if !column.Integer {
		return isTextIDForm(column)
	}
	if strings.HasSuffix(column.Column, "_id") || strings.HasSuffix(column.Column, "_ids") {
		return true
	}
	// A number in a column that ends in _by is the user that did it (story #4674).
	if strings.HasSuffix(column.Column, "_by") {
		return true
	}
	// Every integer array can hold ids (addressed_to, floor_targets), whatever its name.
	if strings.HasSuffix(column.Type, "[]") {
		return true
	}
	// Every integer primary key named id is the id of an object, or the key of a
	// row that is not an object and says so.
	if column.Column == "id" && (column.PrimaryKey || idObjects[column.Table] != "") {
		return true
	}
	for _, table := range column.References {
		if idObjects[table] != "" {
			return true
		}
	}
	return false
}

// isTextIDForm finds a text column that holds an actor as "user:<number>" by its
// name: the columns that end in _by, and the actor and owner references.
func isTextIDForm(column catalogueColumn) bool {
	if column.Type != "text" && !strings.HasPrefix(column.Type, "character varying") {
		return false
	}
	switch column.Column {
	case "actor", "actor_ref", "owner_ref":
		return true
	}
	return strings.HasSuffix(column.Column, "_by")
}

// idFormsByRule are the places where an id hides in a JSON document or in a blob
// and that no rule of a column name can find. A line for each must be in the
// list. They are the forms of the users and of the chat that the survey of epic
// #4672 found (the engine converts a JSON id by the path, so the path is the key).
var idFormsByRule = []string{
	"shared gateway.governance_config.data $.user_ids[*]",
	"shared gateway.governance_config.data $.scope.user_ids[*]",
	"shared elitea_auth.form_sessions.record $.user_id",
	"project chat_message_group.meta $.mentioned_user_ids[*]",
	"project chat_conversations.meta $.floor.lead_participant_id",
	"project chat_participants.entity_meta $.id",
	"project chat_conversations.meta $.single_participant.entity_meta.id",
	"project chat_conversations.meta $.schedule_id",
	"project chat_conversations.meta $.trigger_id",
	"project chat_message_group.meta $.schedule_id",
	"project chat_message_group.meta $.trigger_id",
	"project chat_message_group.meta $.local_work.memories_saved[*]",
	"project elitea_tools.settings $.code_toolkit",
	"project elitea_tools.settings $.wikis_toolkit",
	"project elitea_tools.settings $.inventory_toolkit",
	"project elitea_tools.settings $.sources[*]",
	"project elitea_tools.settings $.source_configs.~",
	"project eval_runs.snapshot $.cases[*].id",
	"project eval_runs.snapshot $.dimensions.~",
	"project eval_runs.snapshot $.bindings[*].dimension_id",
	"project eval_runs.snapshot $.suite_id",
	"project eval_runs.snapshot $.suite_overrides.dimensions[*]",
	"project eval_runs.snapshot $.suite_overrides.excluded_cases[*]",
	"project eval_suites.dimension_overrides $.~",
	"project eval_suites.excluded_case_ids $[*]",
	"project monitoring_turn_results.dimension_scores $.~",
	"shared elitea_lifecycle.release_gate_suites.criteria $[*].dimension_id",
	"shared elitea_lifecycle.release_gates.suites $[*].dataset_id",
	"shared elitea_lifecycle.release_gates.outcome $[*].regressed_cases[*].case_id",
	"shared elitea_lifecycle.release_gates.failures $[*].eval_run_id",
	"shared elitea_lifecycle.scheduled_evaluations.suite_scores $.~",
}

// waitingObjects are the objects of the kinds that wait for epic #4672, with the
// story that does them. A line of such an object keeps the decision "stays" and
// says in waiting_for which story it waits for.
var waitingObjects = map[string]string{
	"agent_heartbeat": "#4682", "agent_proposal": "#4682",
	"automatic_action": "#4682", "bucket": "#4683", "canvas_item": "#4679",
	"canvas_version": "#4679", "change_request": "#4682", "change_request_approval": "#4682",
	"chat_folder": "#4679", "connector_request": "#4683", "context_frame": "#4679",
	"delegation_grant": "#4674",
	"listing":          "#4682", "listing_feedback": "#4682", "mcp_prebuilt_server": "#4683",
	"mcp_server": "#4683", "mcp_tool": "#4683", "message_feedback": "#4679",
	"message_group": "#4679", "message_item": "#4679", "moderation_state": "#4683",
	"monitoring_consent": "#4682",
	"notification":       "#4683", "participant": "#4679",

	"project_quota": "#4683", "release": "#4682", "release_gate": "#4682",
	"retention_policy": "#4683", "run_step": "#4683",
	"schedule":        "#4683",
	"security_signal": "#4683", "security_signal_digest": "#4683", "security_signal_response": "#4683",
	"security_signal_review": "#4683", "security_signal_route": "#4683", "security_signal_window": "#4683",
	"shared_chat_link": "#4679",
	"statistic":        "#4683", "stored_object": "#4683", "suspension": "#4683",
	"trace_step": "#4679", "version_revision": "#4682",
	"workforce_proposal": "#4682",
}

func TestIDColumnMarkersAreComplete(t *testing.T) {
	raw, err := os.ReadFile(idColumnsPath)
	require.NoError(t, err)
	var entries []idColumn
	require.NoError(t, json.Unmarshal(raw, &entries))
	stories := map[string]bool{"#4674": true, "#4679": true, "#4680": true, "#4681": true, "#4682": true, "#4683": true}
	var problems []string
	listedForms := map[string]bool{}
	for _, entry := range entries {
		if entry.Path != "" {
			listedForms[entry.Scope+" "+entry.Table+"."+entry.Column+" "+entry.Path] = true
		}
		if story, waiting := waitingObjects[entry.Object]; waiting && entry.Decision == "stays" && entry.WaitingFor == "" {
			problems = append(problems, fmt.Sprintf("%s holds a %s and stays; add waiting_for %q", entry.key(), entry.Object, "epic #4672, story "+story))
		}
		if entry.WaitingFor != "" {
			epic, story, ok := strings.Cut(entry.WaitingFor, ", story ")
			switch {
			case epic != "epic #4672" || !ok || !stories[story]:
				problems = append(problems, fmt.Sprintf(`%s: waiting_for must be "epic #4672, story #<number of a story of the epic>", it is %q`, entry.key(), entry.WaitingFor))
			case entry.Decision != "stays":
				problems = append(problems, entry.key()+": a line that waits for epic #4672 keeps the decision stays; the story changes it")
			case entry.Internal != "":
				problems = append(problems, entry.key()+": a row is either waiting for a story or internal")
			}
		}
		if entry.Internal != "" && (entry.Decision != "stays" || strings.TrimSpace(entry.Internal) == "") {
			problems = append(problems, entry.key()+": an internal row stays and says why")
		}
	}
	for _, form := range idFormsByRule {
		if !listedForms[form] {
			problems = append(problems, "no line in the list for the id form "+form)
		}
	}
	sort.Strings(problems)
	require.Empty(t, problems, "services/elitea-main/migrations/%s", idColumnsPath)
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
       EXISTS (SELECT 1 FROM pg_constraint pk WHERE pk.contype = 'p' AND pk.conrelid = c.oid AND pk.conkey = ARRAY[a.attnum]),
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
		require.NoError(t, rows.Scan(&schema, &column.Table, &column.Column, &column.Type, &column.Integer, &column.PrimaryKey, &column.References))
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
		var missing []string
		for key, column := range old {
			schema, _, _ := strings.Cut(column.Table, ".")
			if !slices.Contains(schemas, schema) || (schema == "public" && !owned[column.Table]) || !needsIDEntry(column) {
				continue
			}
			if _, ok := listed[key]; !ok {
				line, err := json.Marshal(map[string]string{"scope": column.Scope, "table": column.Table, "column": column.Column, "type": column.Type})
				require.NoError(t, err)
				missing = append(missing, string(line))
			}
		}
		sort.Strings(missing)
		if len(missing) > 0 {
			t.Errorf("an id column of %s without a line in the list: %v", provider, missing)
		}
		for _, schema := range schemas {
			require.True(t, hasSchema(old, schema), "the %s history makes nothing in the schema %s", provider, schema)
		}

		fresh := readCatalogue(t, ctx, newProviderPool(t, ctx, admin, provider, true), idScopeShared)
		for key, entry := range listed {
			column, exists := fresh[key]
			require.Truef(t, exists, "%s", key)
			want := "uuid"
			if entry.Type == "text" || entry.Type == "jsonb" || entry.Decision != "moves" {
				// A text id, and a column that stays (it waits for epic #4672 or is not an object), keep their type.
				want = entry.Type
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
