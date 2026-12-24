package migrations_test

// Shared 0435 and tenant 0274 (ADR-0068, issue 4673): a uuid column on every
// object table that has a number for its id, seq (the internal order) on the
// tables that are read in the order of their number, and guid and lookup_no on
// the tokens. Nothing reads these columns yet.
//
// Three things are checked.
//   - On a fresh database, every table with an integer id either has a complete
//     uuid column (NOT NULL or a check, a default, a unique index) or is named
//     in internalRows with the reason it is no object. A new table with a number
//     for its id fails here until its author says which of the two it is.
//   - On a database that stops before the two files and has rows, the upgrade
//     gives every row a GUID, keeps the old order in seq, does not touch the sync
//     stamp of a chat row, and gives a token its GUID and its lookup number.
//   - The columns are what a server of the previous release can insert around.

import (
	"context"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/migrate"
	migrations "github.com/elitea-ng/elitea-platform/services/elitea-main/migrations"
)

// internalRows are the tables with an integer id that are no object: a journal,
// a ledger that is sealed, a join row, a queue, a counter, a setting row. Their
// number stays a number, or they are handled by their parent.
var internalRows = map[string]string{
	"centry.audit_events":                                 "sealed ledger",
	"centry.notification_tombstones":                      "journal of deleted notifications",
	"centry.project_quota":                                "one counter row per project",
	"centry.schedule":                                     "internal schedule row",
	"centry.social_users":                                 "one profile row per person",
	"centry.statistic":                                    "one counter row per project",
	"centry.toolkit_deletions":                            "journal",
	"elitea_auth.admin_plan_slot_events":                  "log",
	"elitea_identity.secret_write_ledger":                 "sealed ledger",
	"elitea_runtime.agent_idle_compactions":               "runtime row keyed by an execution",
	"elitea_runtime.approval_ledger":                      "append-only ledger",
	"elitea_runtime.audit_chain_links":                    "sealed chain link",
	"elitea_runtime.audit_export_dead_letters":            "journal",
	"elitea_runtime.audit_export_expiry_losses":           "journal",
	"elitea_runtime.client_telemetry_recent":              "log",
	"elitea_runtime.conversation_attachment_cleanup":      "queue",
	"elitea_runtime.run_steps":                            "sealed ledger",
	"elitea_runtime.security_contact_mail_outbox":         "outbox",
	"elitea_runtime.security_signal_notification_cursor":  "singleton cursor",
	"elitea_runtime.security_signal_notification_digests": "internal digest row",
	"elitea_runtime.security_signal_response_cursor":      "singleton cursor",
	"elitea_runtime.security_signal_windows":              "internal coalescing window",
	"elitea_runtime.security_signals":                     "sealed ledger, its id outside is event_id",
	"elitea_runtime.tool_call_records":                    "log",
	"elitea_runtime.workspace_segments":                   "log",
	"gateway.guardrail_verdicts":                          "log",
	"gateway.llm_request_logs":                            "log",
	"gateway.metered_operation_prices":                    "price list row",
	"public.auth_core__project_role_permission":           "join row",
	"public.auth_core__project_user_role":                 "join row",
	"public.auth_core__role_permission":                   "join row",
	"public.auth_core__user_role":                         "join row",
	"project.application_variables":                       "a variable of an agent, read with it",
	"project.chat_canvas_version_authors":                 "join row",
	"project.chat_messages_attachment":                    "shares the primary key of its message item",
	"project.chat_messages_canvas":                        "shares the primary key of its message item",
	"project.chat_messages_context":                       "shares the primary key of its message item",
	"project.chat_messages_text":                          "shares the primary key of its message item",
	"project.chat_participant_mapping":                    "join row, has seq",
	"project.chat_selected_conversations":                 "one pin row per person",
	"project.chat_sync_tombstones":                        "journal",
	"project.entity_skill_mapping":                        "join row, has seq",
	"project.entity_tool_mapping":                         "join row, has seq",
	"project.index_meta":                                  "internal index record",
	"project.project_proactivity_settings":                "singleton setting",
}

type guidTable struct {
	schema, table string
	uuid          string // the column that holds the GUID: "uuid", or "guid" for the tokens
	typ           string
	notNull       bool
	hasDefault    bool
	unique        bool
	checked       bool // CHECK (uuid IS NOT NULL) in place of NOT NULL
	idType        string
	seq           bool
}

func readGUIDTables(t *testing.T, ctx context.Context, pool *pgxpool.Pool) map[string]guidTable {
	t.Helper()
	project, err := tenantschema.LegacyNameInt(1)
	require.NoError(t, err)
	rows, err := pool.Query(ctx, `
SELECT n.nspname, c.relname, format_type(a.atttypid, a.atttypmod),
       COALESCE(g.attname, ''), COALESCE(format_type(g.atttypid, g.atttypmod), ''),
       COALESCE(g.attnotnull, false), COALESCE(g.atthasdef, false),
       EXISTS (SELECT 1 FROM pg_index i
                WHERE i.indrelid = c.oid AND g.attnum IS NOT NULL AND i.indisunique AND i.indisvalid
                  AND i.indnkeyatts = 1 AND i.indpred IS NULL AND i.indkey[0] = g.attnum),
       EXISTS (SELECT 1 FROM pg_constraint k
                WHERE k.conrelid = c.oid AND k.contype = 'c' AND k.conname = c.relname || '_uuid_present'),
       EXISTS (SELECT 1 FROM pg_attribute s WHERE s.attrelid = c.oid AND s.attname = 'seq' AND NOT s.attisdropped)
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'id' AND a.attnum > 0 AND NOT a.attisdropped
LEFT JOIN pg_attribute g ON g.attrelid = c.oid AND NOT g.attisdropped AND g.attnum > 0
     AND g.attname = CASE WHEN c.relname = 'auth_core__token' THEN 'guid' ELSE 'uuid' END
WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
  AND n.nspname NOT LIKE 'pg\_%' AND n.nspname <> 'information_schema'
  AND a.atttypid = ANY (ARRAY['int2', 'int4', 'int8']::regtype[])
  AND EXISTS (SELECT 1 FROM pg_index p WHERE p.indrelid = c.oid AND p.indisprimary AND p.indkey[0] = a.attnum AND p.indnkeyatts = 1)`)
	require.NoError(t, err)
	defer rows.Close()
	tables := map[string]guidTable{}
	for rows.Next() {
		var g guidTable
		require.NoError(t, rows.Scan(&g.schema, &g.table, &g.idType, &g.uuid, &g.typ, &g.notNull, &g.hasDefault, &g.unique, &g.checked, &g.seq))
		key := g.schema + "." + g.table
		if g.schema == project {
			key = "project." + g.table
		}
		tables[key] = g
	}
	require.NoError(t, rows.Err())
	return tables
}

// complete reports whether a table has a GUID in every row and keeps it so.
func (g guidTable) complete() bool {
	return g.typ == "uuid" && g.hasDefault && g.unique && (g.notNull || g.checked)
}

func TestEveryTableWithANumberForItsIDHasAGUIDOrSaysItIsNoObject(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	var problems []string
	all := readGUIDTables(t, ctx, pool)
	for key, table := range all {
		reason, internal := internalRows[key]
		switch {
		case internal && table.uuid != "" && table.typ == "uuid":
			problems = append(problems, key+" is in internalRows ("+reason+") and has a uuid column: remove the line")
		case internal:
		case table.uuid == "":
			problems = append(problems, key+" has a number for its id and no uuid column: add it to the GUID lists of shared 0435 or tenant 0274, or to internalRows with the reason")
		case !table.complete():
			problems = append(problems, fmt.Sprintf("%s: its %s column is not complete (type %s, not null %t, default %t, unique %t, check %t)",
				key, table.uuid, table.typ, table.notNull, table.hasDefault, table.unique, table.checked))
		}
	}
	for key := range internalRows {
		if _, ok := all[key]; !ok {
			problems = append(problems, key+" is in internalRows and is no table with a number for its id: remove the line")
		}
	}
	sort.Strings(problems)
	require.Empty(t, problems)
}

// seqTables are the tables that are read in the order of their number.
var seqTables = []string{
	"public.auth_core__user", "public.auth_core__role", "public.auth_core__project_role", "public.auth_core__token",
	"elitea_auth.scim_clients", "elitea_auth.scim_group_bindings", "elitea_auth.admin_role_grants",
	"elitea_lifecycle.attestations", "elitea_lifecycle.application_releases", "elitea_lifecycle.version_revisions",
	"elitea_lifecycle.release_gates", "elitea_lifecycle.change_requests", "elitea_lifecycle.change_request_approvals",
	"elitea_lifecycle.agent_proposals", "elitea_lifecycle.agent_workforce_proposals",
	"elitea_lifecycle.agent_automatic_actions", "elitea_lifecycle.monitoring_consents",
	"elitea_marketplace.listings", "elitea_marketplace.listing_feedback",
	"elitea_mcp.registered_servers", "elitea_mcp.registered_tools",
	"elitea_runtime.agent_heartbeats", "elitea_runtime.execution_suspensions", "elitea_runtime.legal_holds",
	"elitea_runtime.security_signal_responses", "elitea_runtime.security_signal_reviews",
	"elitea_storage.buckets", "centry.connector_requests", "centry.project_group", "centry.social_pins",
	"centry.notifications",
	"project.chat_message_group", "project.chat_message_items", "project.chat_message_trace_step",
	"project.chat_participants", "project.chat_participant_mapping", "project.entity_tool_mapping",
	"project.entity_skill_mapping", "project.chat_canvas_versions", "project.chat_message_context_view_frames",
	"project.configuration", "project.eval_runs", "project.eval_case_runs", "project.eval_dataset_cases",
	"project.eval_results", "project.monitoring_runs", "project.agent_memory_entries",
	"project.personal_memory_entries", "project.delegation_grants",
}

func TestTheOrderedTablesHaveASeqThatIsNotAnID(t *testing.T) {
	pool := newMigratedPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tables := readGUIDTables(t, ctx, pool)
	for _, name := range seqTables {
		table, ok := tables[name]
		require.True(t, ok, name)
		require.True(t, table.seq, "%s has no seq", name)
		schema, rel := table.schema, table.table
		var typ, def, comment string
		var notNull, unique, generated bool
		require.NoError(t, pool.QueryRow(ctx, `
SELECT format_type(a.atttypid, a.atttypmod), a.attnotnull, COALESCE(pg_get_expr(d.adbin, d.adrelid), ''),
       a.attgenerated <> '', COALESCE(col_description(a.attrelid, a.attnum), ''),
       EXISTS (SELECT 1 FROM pg_index i WHERE i.indrelid = a.attrelid AND i.indisunique AND i.indisvalid
                 AND i.indnkeyatts = 1 AND i.indpred IS NULL AND i.indkey[0] = a.attnum)
FROM pg_attribute a LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
WHERE a.attrelid = ($1 || '.' || $2)::regclass AND a.attname = 'seq' AND NOT a.attisdropped`,
			quoteIdent(schema), quoteIdent(rel)).Scan(&typ, &notNull, &def, &generated, &comment, &unique), name)
		require.Equal(t, "bigint", typ, name)
		require.True(t, notNull, name)
		require.True(t, unique, name)
		require.False(t, generated, "%s: the expression of seq must be dropped", name)
		require.True(t, strings.HasPrefix(def, "nextval("), "%s: default %q", name, def)
		require.Contains(t, comment, "Internal order, not an id, never sent", name)
	}
}

func quoteIdent(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }

// upTo hides the files of the history that this change adds, so a test can
// write rows and then run them.
type upTo struct{ fs.FS }

func (u upTo) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(u.FS, name)
	if err != nil {
		return nil, err
	}
	kept := entries[:0:0]
	for _, entry := range entries {
		switch {
		case name == "shared" && entry.Name() >= "0435_":
		case name == "tenant" && entry.Name() >= "0274_":
		default:
			kept = append(kept, entry)
		}
	}
	return kept, nil
}

func TestTheUpgradeGivesEveryRowAGUIDAndKeepsTheOrder(t *testing.T) {
	pool := newMigratedPoolFrom(t, upTo{migrations.Files})
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	project, err := tenantschema.LegacyNameInt(1)
	require.NoError(t, err)
	exec := func(sql string, args ...any) {
		t.Helper()
		_, err := pool.Exec(ctx, sql, args...)
		require.NoError(t, err, sql)
	}
	exec(`INSERT INTO public.auth_core__user (email, name) VALUES ('a@example.test', 'A'), ('b@example.test', 'B')`)
	const pat = "6f1c2b8e-1111-4111-8111-aaaaaaaaaaaa"
	exec(`INSERT INTO public.auth_core__token (uuid, name) VALUES ($1, 'pat'), (NULL, 'native:anchor')`, pat)
	exec(fmt.Sprintf(`INSERT INTO %[1]s.tags (name) VALUES ('one'), ('two')`, project))
	exec(fmt.Sprintf(`INSERT INTO %[1]s.chat_conversations (name, author_id, created_at) VALUES ('c', 1, now() AT TIME ZONE 'UTC')`, project))
	exec(fmt.Sprintf(`INSERT INTO %[1]s.chat_participants (entity_name) VALUES ('user')`, project))
	exec(fmt.Sprintf(`INSERT INTO %[1]s.chat_message_group (conversation_id, author_participant_id, created_at)
		SELECT c.id, p.id, now() AT TIME ZONE 'UTC' FROM %[1]s.chat_conversations c, %[1]s.chat_participants p`, project))
	var syncBefore time.Time
	require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`SELECT sync_at FROM %s.chat_message_group`, project)).Scan(&syncBefore))
	var legacyIDs []int64
	rows, err := pool.Query(ctx, `SELECT id FROM public.auth_core__user ORDER BY id`)
	require.NoError(t, err)
	for rows.Next() {
		var id int64
		require.NoError(t, rows.Scan(&id))
		legacyIDs = append(legacyIDs, id)
	}
	rows.Close()
	require.GreaterOrEqual(t, len(legacyIDs), 2)

	// The second part of the history.
	require.NoError(t, runRestOfHistory(ctx, t, pool))

	// Every row has a GUID, once. The old order is in seq.
	var users, distinct, nulls, same int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*), count(DISTINCT uuid), count(*) FILTER (WHERE uuid IS NULL), count(*) FILTER (WHERE seq = id) FROM public.auth_core__user`).Scan(&users, &distinct, &nulls, &same))
	require.Equal(t, []int{len(legacyIDs), len(legacyIDs), 0, len(legacyIDs)}, []int{users, distinct, nulls, same})
	require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s.tags WHERE uuid IS NOT NULL`, project)).Scan(&same))
	require.Equal(t, 2, same)

	// A row that a server of the previous release inserts has a GUID and the next seq.
	exec(`INSERT INTO public.auth_core__user (email, name) VALUES ('c@example.test', 'C')`)
	var maxID, seq int64
	var guid *string
	require.NoError(t, pool.QueryRow(ctx, `SELECT id, seq, uuid::text FROM public.auth_core__user WHERE email = 'c@example.test'`).Scan(&maxID, &seq, &guid))
	require.NotNil(t, guid)
	require.Greater(t, seq, legacyIDs[len(legacyIDs)-1])

	// The sync stamp of a message is not touched by the upgrade.
	var syncAfter time.Time
	var groupSeq, groupID int64
	require.NoError(t, pool.QueryRow(ctx, fmt.Sprintf(`SELECT sync_at, seq, id FROM %s.chat_message_group`, project)).Scan(&syncAfter, &groupSeq, &groupID))
	require.True(t, syncBefore.Equal(syncAfter), "the upgrade stamped the message: %s then %s", syncBefore, syncAfter)
	require.Equal(t, groupID, groupSeq)

	// Tokens.
	type token struct {
		id, lookup int64
		uuid, guid *string
		name       string
	}
	read := func() map[string]token {
		out := map[string]token{}
		rows, err := pool.Query(ctx, `SELECT id, lookup_no, uuid, guid::text, name FROM public.auth_core__token`)
		require.NoError(t, err)
		defer rows.Close()
		for rows.Next() {
			var tk token
			require.NoError(t, rows.Scan(&tk.id, &tk.lookup, &tk.uuid, &tk.guid, &tk.name))
			out[tk.name] = tk
		}
		require.NoError(t, rows.Err())
		return out
	}
	tokens := read()
	require.Equal(t, pat, *tokens["pat"].guid, "a personal access token keeps the GUID its text column holds")
	require.Nil(t, tokens["native:anchor"].uuid, "the text column of an anchor row stays NULL")
	require.NotNil(t, tokens["native:anchor"].guid)
	for _, tk := range tokens {
		require.Equal(t, tk.id, tk.lookup, "the lookup number is the old id")
	}
	exec(`INSERT INTO public.auth_core__token (uuid, name) VALUES ('6f1c2b8e-2222-4222-8222-bbbbbbbbbbbb', 'later')`)
	exec(`INSERT INTO public.auth_core__token (uuid, name) VALUES (NULL, 'later-anchor')`)
	tokens = read()
	require.Equal(t, "6f1c2b8e-2222-4222-8222-bbbbbbbbbbbb", *tokens["later"].guid)
	require.NotNil(t, tokens["later-anchor"].guid)
	require.Equal(t, tokens["later"].id, tokens["later"].lookup, "a token of the previous release keeps lookup_no equal to id")
	require.Equal(t, tokens["later-anchor"].id, tokens["later-anchor"].lookup)

	// Running the files again changes nothing.
	require.NoError(t, runRestOfHistory(ctx, t, pool))
}

// runRestOfHistory applies the whole corpus to a database that stopped before
// the new files. The ledger knows what ran, so only the new files run.
func runRestOfHistory(ctx context.Context, t *testing.T, pool *pgxpool.Pool) error {
	t.Helper()
	runner := migrate.New(pool, migrations.Files)
	if err := runner.ApplyShared(ctx); err != nil {
		return err
	}
	return runner.ApplyTenantProject(ctx, "1")
}
