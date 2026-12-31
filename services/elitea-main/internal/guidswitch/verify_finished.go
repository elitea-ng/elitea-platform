package guidswitch

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// verifyFinished reads a database on which the switch finished, and reports what
// is not as the switch leaves it. The check of a finished database used to say
// "finished" and stop; this one looks at the catalog and the data, in a
// read-only transaction:
//
//   - every listed column of a number type that moves has the type uuid, in the
//     shared tables and in every project schema;
//   - no project schema is still named by its number;
//   - no function or trigger still names a project schema by number or tests for
//     such a name;
//   - no number is left at a listed JSON path or in a listed text column of the
//     shared tables and of every project schema (the verify step of the run reads
//     every schema too);
//   - the template of a new project (BaselineSchema) exists and
//     create_tenant_schema copies it (tenant_baseline.go).
//
// A finding is a Problem of the report, so "ready" turns false and the command
// exits with 3.
func verifyFinished(ctx context.Context, pool *pgxpool.Pool, entries []Entry, rules Rules) ([]Finding, error) {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var problems []Finding

	// The types.
	var scopes, tables, columns, types []string
	for _, e := range entries {
		if !e.Moves() || e.Scope == ScopeAgentState || e.OnDeleted == OnKeepNumber {
			continue
		}
		if c := classOf(e); c != ClassScalar && c != ClassArray {
			continue
		}
		scopes, tables, columns, types = append(scopes, e.Scope), append(tables, e.Table), append(columns, e.Column), append(types, convertedType(e.Type))
	}
	rows, err := tx.Query(ctx, `
WITH want(scope, tbl, col, typ) AS (SELECT * FROM unnest($1::text[], $2::text[], $3::text[], $4::text[]))
SELECT want.scope, want.tbl, want.col, format_type(a.atttypid, a.atttypmod), count(*)
  FROM want
  JOIN pg_class AS c ON c.relkind IN ('r', 'p')
   AND c.relname = CASE want.scope WHEN 'shared' THEN split_part(want.tbl, '.', 2) ELSE want.tbl END
  JOIN pg_namespace AS n ON n.oid = c.relnamespace
   AND CASE want.scope WHEN 'shared' THEN n.nspname = split_part(want.tbl, '.', 1) ELSE n.nspname ~ '^p_[0-9a-f]{32}$' END
  JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attname = want.col AND NOT a.attisdropped
 WHERE format_type(a.atttypid, a.atttypmod) <> want.typ
 GROUP BY 1, 2, 3, 4`, scopes, tables, columns, types)
	if err != nil {
		return nil, fmt.Errorf("read the column types: %w", err)
	}
	for rows.Next() {
		var scope, table, column, have string
		var n int64
		if err := rows.Scan(&scope, &table, &column, &have, &n); err != nil {
			rows.Close()
			return nil, err
		}
		problems = append(problems, Finding{Column: scope + " " + table + "." + column, Problem: "the column has the type " + have + " and not a GUID type", Count: n})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// The schemas.
	rows, err = tx.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_[0-9]{1,18}$' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	numbered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, name := range first(numbered) {
		problems = append(problems, Finding{Column: "schema " + name, Problem: "a project schema is still named by its number"})
	}

	// The functions.
	left, err := functionsThatExpectDigits(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, name := range first(left) {
		problems = append(problems, Finding{Column: "function " + name, Problem: "the function names a project schema by its number or tests for such a name"})
	}

	// The template of a new project, and the function that copies it.
	baseline, err := baselineProblems(ctx, tx)
	if err != nil {
		return nil, err
	}
	problems = append(problems, baseline...)

	// The numbers left in JSON and text.
	samples, err := allProjectSchemas(ctx, tx)
	if err != nil {
		return nil, err
	}
	byTable := map[string]*Table{}
	for _, e := range entries {
		if !e.Moves() || e.Scope == ScopeAgentState || e.OnDeleted == OnKeepNumber {
			continue
		}
		class := classOf(e)
		if class != ClassJSON && class != ClassText {
			continue
		}
		c := &Column{Entry: e, Class: class}
		if e.Path != "" {
			c.Path, _ = ParsePath(e.Path)
		}
		if kind, err := kindOf(e, rules); err == nil {
			c.Kind, c.KindExpr = kind.name, kind.expr
		}
		key := e.Scope + " " + e.Table
		t := byTable[key]
		if t == nil {
			t = &Table{Scope: e.Scope, Name: e.Table}
			if e.Scope == ScopeShared {
				t.Schema, t.Name, _ = cutSchema(e.Table)
			}
			byTable[key] = t
		}
		t.Columns = append(t.Columns, c)
	}
	var shared, project []*Table
	for _, t := range byTable {
		if t.Scope == ScopeProject {
			project = append(project, t)
		} else {
			shared = append(shared, t)
		}
	}
	texts, err := verifySharedTables(ctx, tx, shared)
	if err != nil {
		return nil, err
	}
	// A project is a transaction of its own: one transaction over about 1,000
	// projects keeps more locks than max_locks_per_transaction gives.
	for _, schema := range samples {
		if err := readTx(ctx, pool, func(tx pgx.Tx) error {
			catalog, err := readCatalog(ctx, tx, schema, project)
			if err != nil {
				return err
			}
			for _, t := range project {
				texts = append(texts, verifyTable(ctx, tx, t, schema, catalog)...)
			}
			return nil
		}); err != nil {
			return nil, err
		}
	}
	sort.Strings(texts)
	for _, line := range first(texts) {
		problems = append(problems, Finding{Column: "data", Problem: line})
	}
	sort.SliceStable(problems, func(i, j int) bool { return problems[i].Column < problems[j].Column })
	return problems, nil
}

func cutSchema(qualified string) (schema, table string, ok bool) {
	for i := 0; i < len(qualified); i++ {
		if qualified[i] == '.' {
			return qualified[:i], qualified[i+1:], true
		}
	}
	return "", qualified, false
}

// allProjectSchemas lists every project schema that is named by a GUID. The
// check reads all of them: a number left in one project is as wrong as a number
// left in the first.
func allProjectSchemas(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
