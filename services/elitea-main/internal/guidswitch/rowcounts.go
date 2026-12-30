package guidswitch

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
)

// RowCounts is the number of rows of each table, by "schema.table". The tables of
// all project schemas are one table, "p_*.table", because the schema is renamed
// from the number to the GUID.
type RowCounts map[string]int64

const projectSchemaPattern = `^p_([0-9]+|[0-9a-f]{32})$`

// tablesSQL lists the tables that the counts and the cascade closure read. The
// state of the switch and its mapping table are not data of the platform.
const tablesSQL = `
SELECT CASE WHEN n.nspname ~ '` + projectSchemaPattern + `' THEN 'p_*' ELSE n.nspname END, c.relname, n.nspname
  FROM pg_class AS c JOIN pg_namespace AS n ON n.oid = c.relnamespace
 WHERE c.relkind IN ('r', 'p') AND NOT c.relispartition
   AND n.nspname NOT LIKE 'pg\_%' AND n.nspname NOT IN ('information_schema', 'elitea_switch', '` + BaselineSchema + `')
   AND NOT (n.nspname = '` + MappingSchema + `' AND c.relname = '` + MappingTable + `')
 ORDER BY 1, 2, 3`

// CountRows counts the rows of every table, exactly. A project schema is read
// like the others and its count is added to "p_*.table".
func CountRows(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}) (RowCounts, error) {
	rows, err := db.Query(ctx, tablesSQL)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	type table struct{ group, name, schema string }
	tables, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (table, error) {
		var t table
		err := r.Scan(&t.group, &t.name, &t.schema)
		return t, err
	})
	if err != nil {
		return nil, err
	}
	counts := RowCounts{}
	for _, t := range tables {
		var n int64
		qualified := pgx.Identifier{t.schema, t.name}.Sanitize()
		if err := db.QueryRow(ctx, `SELECT count(*) FROM `+qualified).Scan(&n); err != nil {
			return nil, fmt.Errorf("count the rows of %s: %w", qualified, err)
		}
		counts[t.group+"."+t.name] += n
	}
	return counts, nil
}

// signalCounterTable is emptied by the run on purpose (its keys are digests of
// numbers, and they start again).
const signalCounterTable = "elitea_runtime.security_signal_counters"

// RowsThatMayShrink names the tables that lose rows in a correct run: the tables
// whose list entry says remove-row, every table that a foreign key with ON DELETE
// CASCADE ties to them (directly or through other tables), the shared tables whose
// rows belong to a row that the step orphans removes, and the counters and
// the cache index that the run empties. A row of any other table must not go.
func RowsThatMayShrink(ctx context.Context, db interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, rawList []byte) (map[string]bool, error) {
	entries, err := LoadList(rawList)
	if err != nil {
		return nil, err
	}
	may := map[string]bool{signalCounterTable: true, sandboxDependencyCacheTable: true}
	for _, e := range entries {
		if !e.Moves() || e.OnDeleted != OnRemoveRow || e.Scope == ScopeAgentState {
			continue
		}
		if e.Scope == ScopeShared {
			may[e.Table] = true
		} else {
			may["p_*."+e.Table] = true
		}
	}
	// parent -> children, by ON DELETE CASCADE.
	rows, err := db.Query(ctx, `
SELECT CASE WHEN pn.nspname ~ '`+projectSchemaPattern+`' THEN 'p_*' ELSE pn.nspname END || '.' || p.relname,
       CASE WHEN cn.nspname ~ '`+projectSchemaPattern+`' THEN 'p_*' ELSE cn.nspname END || '.' || c.relname
  FROM pg_constraint AS k
  JOIN pg_class AS p ON p.oid = k.confrelid JOIN pg_namespace AS pn ON pn.oid = p.relnamespace
  JOIN pg_class AS c ON c.oid = k.conrelid JOIN pg_namespace AS cn ON cn.oid = c.relnamespace
 WHERE k.contype = 'f' AND k.confdeltype = 'c'`)
	if err != nil {
		return nil, fmt.Errorf("read the cascades: %w", err)
	}
	children := map[string][]string{}
	for rows.Next() {
		var parent, child string
		if err := rows.Scan(&parent, &child); err != nil {
			rows.Close()
			return nil, err
		}
		children[parent] = append(children[parent], child)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = db.Query(ctx, `SELECT parent_schema || '.' || parent_table, child_schema || '.' || child_table FROM (`+dependentsSQL+`) AS d WHERE owned`)
	if err != nil {
		return nil, fmt.Errorf("read the keys between shared tables: %w", err)
	}
	for rows.Next() {
		var parent, child string
		if err := rows.Scan(&parent, &child); err != nil {
			rows.Close()
			return nil, err
		}
		children[parent] = append(children[parent], child)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	queue := make([]string, 0, len(may))
	for t := range may {
		queue = append(queue, t)
	}
	for len(queue) > 0 {
		t := queue[0]
		queue = queue[1:]
		for _, child := range children[t] {
			if !may[child] {
				may[child] = true
				queue = append(queue, child)
			}
		}
	}
	return may, nil
}

// CompareRowCounts says which tables lost rows that they may not lose. A table
// that gained rows is not a problem here: the migrations of a release add rows
// (grants, settings), and the run adds the closing events of the audit chains.
// A table that is gone is not one either: a migration may drop a table. The
// caller logs both.
func CompareRowCounts(before, after RowCounts, mayShrink map[string]bool) []string {
	var problems []string
	for key, was := range before {
		now, ok := after[key]
		if !ok || now >= was || mayShrink[key] {
			continue
		}
		problems = append(problems, fmt.Sprintf("%s had %d rows and has %d, and no rule of the list removes rows there", key, was, now))
	}
	sort.Strings(problems)
	return problems
}

// DescribeRowCounts is the one line for the log: the number of tables and rows.
func DescribeRowCounts(c RowCounts) string {
	var rows int64
	for _, n := range c {
		rows += n
	}
	return fmt.Sprintf("%d tables, %d rows", len(c), rows)
}

// RowCountDifferences lists, for the log, the tables whose count changed.
func RowCountDifferences(before, after RowCounts) []string {
	var out []string
	for key, was := range before {
		if now, ok := after[key]; !ok {
			out = append(out, fmt.Sprintf("%s: gone (had %d)", key, was))
		} else if now != was {
			out = append(out, fmt.Sprintf("%s: %d -> %d", key, was, now))
		}
	}
	for key, now := range after {
		if _, ok := before[key]; !ok && now > 0 {
			out = append(out, fmt.Sprintf("%s: new, %d rows", key, now))
		}
	}
	sort.Strings(out)
	return out
}
