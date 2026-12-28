package guidswitch

// The agent-state database after the switch (ADR-0068, stories 21 and 14).
//
// The agent worker keeps its own database, with its own URL. Its tables carry
// the project of a row three ways: resource_project_id and projection_project_id
// (INTEGER, the sessions and the checkpoints), project_id (INTEGER, the
// sandbox tables) and tenant_id (TEXT, the project number as text, in all of
// them). A project with a GUID cannot write a row there until the columns are
// GUIDs, so the switch changes them.
//
//   - The sessions (seven tables) are deleted first: the next turn builds the
//     session again from the chat messages, and their definition digests are
//     computed over numbers. The types of their columns are then changed on
//     empty tables.
//   - The sandbox tables (five tables: jobs, dispatches, compiled snapshots, run
//     failure details, skill outputs) hold receipts that the supervisor still
//     needs to stop and clean up a job. They are converted in place: tenant_id
//     becomes the GUID as text and project_id becomes a uuid. A row of a project
//     that no longer exists is removed, as the list says (on_deleted).
//
// One transaction does all of it, so a stop leaves the database wholly old or
// wholly new, and a run that goes on finds nothing left to change.
//
// The definitions that name a changed column are written out and dropped
// first (foreign keys and checks, and indexes with a predicate), and come back
// after the type change, as the core does for the main database. A check that
// says "the id is positive" comes back as "the id is not the empty GUID".
//
// The Go readers that still bind a project number to these columns (they fail
// with a type error after the switch, and build tenant_id from the number) are
// named in the report of the switch: repos/sandbox_run_state_retention.go
// (PurgeSettledRuns) and repos/compiled_snapshots.go (Scope.ProjectID and
// Scope.TenantID). They belong to #4468 and #4477, with the Rust readers.
//
// A fresh install ends in the same state. The upgrade runs the agent-state
// history and then this conversion in place on the empty database, so the
// columns are GUIDs after the first start. The history itself keeps the number
// types until the stories that change the Rust code which reads these columns
// (#4468 and #4477) land, because a migration cannot say "uuid" before that
// code binds a GUID. The comparison with a fresh install (Compare) accepts both
// forms of these columns for that reason.

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// agentStateSchema is the schema of every table of the agent-state database.
const agentStateSchema = "elitea_runtime"

// sandboxTables are the tables of the agent-state database that are not
// sessions. Each has tenant_id and project_id.
var sandboxTables = []string{
	"sandbox_jobs", "sandbox_dispatches", "rust_compiled_snapshots",
	"sandbox_run_failure_details", "sandbox_skill_outputs",
}

// agentProjectColumns are the integer columns that become uuid.
var agentProjectColumns = []string{"resource_project_id", "projection_project_id", "project_id"}

// agentStateTables lists every table of the agent-state database that the
// switch changes.
func agentStateTables() []string {
	return append(append([]string{}, sessionTables...), sandboxTables...)
}

const agentIdentifierPattern = `\m(?:resource_project_id|projection_project_id|project_id)\M`

type agentDefinition struct {
	rank        int // 1 check, 2 foreign key, 3 index
	table, name string
	ddl         string // creates it again
	dropSQL     string
}

// convertAgentState changes the project columns of the agent-state database to
// GUIDs. ids maps the number of each project to its GUID. It returns the counts
// for the detail of the unit. A database whose columns are GUIDs already is
// left alone.
func convertAgentState(ctx context.Context, pool *pgxpool.Pool, ids map[int64]string) (map[string]any, error) {
	detail := map[string]any{}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SET LOCAL lock_timeout = '"+lockTimeoutSQL+"'"); err != nil {
			return err
		}
		var present []string
		for _, table := range agentStateTables() {
			if exists, err := tableExists(ctx, tx, pgx.Identifier{agentStateSchema, table}.Sanitize()); err != nil {
				return err
			} else if exists {
				present = append(present, table)
			}
		}
		numeric, err := integerColumns(ctx, tx, present)
		if err != nil {
			return err
		}
		if len(numeric) == 0 {
			detail["converted"] = 0
			// No integer column is left; a column of another numeric type would
			// still be wrong, so the claimed columns are checked here too.
			return verifyClaimedColumns(ctx, tx, present)
		}
		qualified := make([]string, 0, len(present))
		for _, table := range present {
			qualified = append(qualified, pgx.Identifier{agentStateSchema, table}.Sanitize())
		}
		if _, err := tx.Exec(ctx, `LOCK TABLE `+strings.Join(qualified, ", ")+` IN ACCESS EXCLUSIVE MODE`); err != nil {
			return fmt.Errorf("lock the tables of the agent-state database: %w", err)
		}
		saved, err := captureAgentDefinitions(ctx, tx, present)
		if err != nil {
			return err
		}
		for _, d := range saved {
			if _, err := tx.Exec(ctx, d.dropSQL); err != nil {
				return fmt.Errorf("drop %s of %s: %w", d.name, d.table, err)
			}
		}
		if err := loadProjectMap(ctx, tx, ids); err != nil {
			return err
		}
		for _, table := range present {
			// A table whose project_id is a GUID already has no number to look up.
			if !slices.Contains(sandboxTables, table) || !slices.Contains(numeric[table], "project_id") {
				continue
			}
			counts, err := convertSandboxRows(ctx, tx, table)
			if err != nil {
				return err
			}
			for k, v := range counts {
				detail[table+" "+k] = v
			}
		}
		for _, table := range present {
			columns := numeric[table]
			if len(columns) == 0 {
				continue
			}
			var alters []string
			for _, column := range columns {
				ident := pgx.Identifier{column}.Sanitize()
				alters = append(alters, fmt.Sprintf(`ALTER COLUMN %[1]s TYPE uuid USING pg_temp.guid_switch_project(%[1]s)`, ident))
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER TABLE %s %s`, pgx.Identifier{agentStateSchema, table}.Sanitize(), strings.Join(alters, ", "))); err != nil {
				return fmt.Errorf("change the types of %s: %w", table, err)
			}
			detail[table+" columns"] = len(columns)
		}
		if err := restoreAgentDefinitions(ctx, tx, saved); err != nil {
			return err
		}
		if err := verifyAgentState(ctx, tx, present); err != nil {
			return err
		}
		// The connection goes back to the pool: the function must not stay on it.
		_, err = tx.Exec(ctx, `DROP FUNCTION pg_temp.guid_switch_project(bigint)`)
		return err
	})
	return detail, err
}

// integerColumns lists, for each table, the project columns that are still
// integers.
func integerColumns(ctx context.Context, tx pgx.Tx, tables []string) (map[string][]string, error) {
	rows, err := tx.Query(ctx, `
SELECT c.relname, a.attname
  FROM pg_attribute a
  JOIN pg_class c ON c.oid = a.attrelid
 WHERE c.relnamespace = $1::regnamespace AND c.relname = ANY($2) AND a.attname = ANY($3)
   AND a.atttypid = 'int4'::regtype AND NOT a.attisdropped
 ORDER BY c.relname, a.attnum`, agentStateSchema, tables, agentProjectColumns)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var table, column string
		if err := rows.Scan(&table, &column); err != nil {
			return nil, err
		}
		out[table] = append(out[table], column)
	}
	return out, rows.Err()
}

// captureAgentDefinitions reads the foreign keys and checks that name a project
// column (on either side), and the indexes with a predicate or an expression
// over one. Plain indexes, primary keys and unique keys are rebuilt by the
// change of type itself.
func captureAgentDefinitions(ctx context.Context, tx pgx.Tx, tables []string) ([]agentDefinition, error) {
	var out []agentDefinition
	rows, err := tx.Query(ctx, `
SELECT rel.relname, c.conname, c.contype::text, pg_get_constraintdef(c.oid)
  FROM pg_constraint c
  JOIN pg_class rel ON rel.oid = c.conrelid
 WHERE c.contype IN ('f', 'c') AND rel.relnamespace = $1::regnamespace AND rel.relname = ANY($2)
   AND (c.conkey && ARRAY(SELECT attnum FROM pg_attribute WHERE attrelid = c.conrelid AND attname = ANY($3) AND NOT attisdropped)
     OR (c.contype = 'f' AND c.confkey && ARRAY(SELECT attnum FROM pg_attribute WHERE attrelid = c.confrelid AND attname = ANY($3) AND NOT attisdropped)))
 ORDER BY c.contype DESC, rel.relname, c.conname`, agentStateSchema, tables, agentProjectColumns)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var table, name, kind, def string
		if err := rows.Scan(&table, &name, &kind, &def); err != nil {
			rows.Close()
			return nil, err
		}
		on := pgx.Identifier{agentStateSchema, table}.Sanitize()
		d := agentDefinition{rank: 1, table: table, name: name,
			ddl:     fmt.Sprintf("ALTER TABLE %s ADD CONSTRAINT %s %s", on, pgx.Identifier{name}.Sanitize(), def),
			dropSQL: fmt.Sprintf("ALTER TABLE %s DROP CONSTRAINT %s", on, pgx.Identifier{name}.Sanitize())}
		if kind == "f" {
			d.rank = 2
		}
		out = append(out, d)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = tx.Query(ctx, `
SELECT t.relname, i.relname, pg_get_indexdef(ix.indexrelid)
  FROM pg_index ix
  JOIN pg_class i ON i.oid = ix.indexrelid
  JOIN pg_class t ON t.oid = ix.indrelid
 WHERE t.relnamespace = $1::regnamespace AND t.relname = ANY($2) AND NOT ix.indisprimary
   AND NOT EXISTS (SELECT 1 FROM pg_constraint c WHERE c.conindid = ix.indexrelid)
   AND (ix.indpred IS NOT NULL OR ix.indexprs IS NOT NULL)
   AND pg_get_indexdef(ix.indexrelid) ~ $3
 ORDER BY t.relname, i.relname`, agentStateSchema, tables, agentIdentifierPattern)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var table, name, def string
		if err := rows.Scan(&table, &name, &def); err != nil {
			rows.Close()
			return nil, err
		}
		out = append(out, agentDefinition{rank: 3, table: table, name: name, ddl: def,
			dropSQL: "DROP INDEX " + pgx.Identifier{agentStateSchema, name}.Sanitize()})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// Foreign keys leave first (rank 2 before 1 for the drop), then checks and indexes.
	sort.SliceStable(out, func(i, j int) bool { return dropOrder(out[i].rank) < dropOrder(out[j].rank) })
	return out, nil
}

func dropOrder(rank int) int {
	if rank == 2 {
		return 0
	}
	return rank
}

// restoreAgentDefinitions creates the saved definitions again: checks, then
// indexes, then foreign keys. A comparison of an id with a number is written
// for GUIDs first.
func restoreAgentDefinitions(ctx context.Context, tx pgx.Tx, saved []agentDefinition) error {
	ordered := append([]agentDefinition{}, saved...)
	sort.SliceStable(ordered, func(i, j int) bool { return restoreOrder(ordered[i].rank) < restoreOrder(ordered[j].rank) })
	for _, d := range ordered {
		ddl, _, err := positiveChecks(ctx, tx, agentStateSchema, d.table, d.ddl)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, ddl); err != nil {
			return fmt.Errorf("create %s of %s again: %w", d.name, d.table, err)
		}
	}
	return nil
}

func restoreOrder(rank int) int {
	switch rank {
	case 2:
		return 3
	case 3:
		return 2
	}
	return rank
}

// loadProjectMap makes the temporary map of numbers to GUIDs, and the function
// that the change of type reads it with (ALTER COLUMN TYPE allows no subquery).
func loadProjectMap(ctx context.Context, tx pgx.Tx, ids map[int64]string) error {
	if _, err := tx.Exec(ctx, `CREATE TEMP TABLE guid_switch_projects (old_id bigint PRIMARY KEY, guid uuid NOT NULL) ON COMMIT DROP`); err != nil {
		return err
	}
	var numbers []int64
	var guids []uuid.UUID
	for number, text := range ids {
		parsed, err := uuid.Parse(text)
		if err != nil {
			return fmt.Errorf("the GUID of project %d is not a GUID: %w", number, err)
		}
		numbers = append(numbers, number)
		guids = append(guids, parsed)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO pg_temp.guid_switch_projects SELECT * FROM unnest($1::bigint[], $2::uuid[])`, numbers, guids); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `
CREATE OR REPLACE FUNCTION pg_temp.guid_switch_project(bigint) RETURNS uuid LANGUAGE sql STABLE
AS $$ SELECT guid FROM pg_temp.guid_switch_projects WHERE old_id = $1 $$`)
	return err
}

// convertSandboxRows removes the rows of a project that does not exist and
// writes the GUID, as text, into tenant_id. It runs before the type of
// project_id changes, while the number is still there to look up.
func convertSandboxRows(ctx context.Context, tx pgx.Tx, table string) (map[string]int64, error) {
	qualified := pgx.Identifier{agentStateSchema, table}.Sanitize()
	counts := map[string]int64{}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE project_id NOT IN (SELECT old_id FROM pg_temp.guid_switch_projects)`, qualified))
	if err != nil {
		return nil, fmt.Errorf("remove the rows of deleted projects from %s: %w", table, err)
	}
	counts["rows of deleted projects removed"] = tag.RowsAffected()
	tag, err = tx.Exec(ctx, fmt.Sprintf(`UPDATE %s AS t SET tenant_id = m.guid::text FROM pg_temp.guid_switch_projects AS m WHERE m.old_id = t.project_id`, qualified))
	if err != nil {
		return nil, fmt.Errorf("write the GUID into tenant_id of %s: %w", table, err)
	}
	counts["rows converted"] = tag.RowsAffected()
	return counts, nil
}

// verifyAgentState says that no project column is an integer any more and that
// every tenant_id of a sandbox table is a GUID.
func verifyAgentState(ctx context.Context, tx pgx.Tx, tables []string) error {
	left, err := integerColumns(ctx, tx, tables)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		return fmt.Errorf("guidswitch: project columns of the agent-state database are still integers: %v", left)
	}
	if err := verifyClaimedColumns(ctx, tx, tables); err != nil {
		return err
	}
	for _, table := range tables {
		if !slices.Contains(sandboxTables, table) {
			continue
		}
		var bad int64
		if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE tenant_id <> project_id::text`, pgx.Identifier{agentStateSchema, table}.Sanitize())).Scan(&bad); err != nil {
			return err
		}
		if bad > 0 {
			return fmt.Errorf("guidswitch: %d rows of %s name another project in tenant_id than in project_id", bad, table)
		}
	}
	return nil
}
