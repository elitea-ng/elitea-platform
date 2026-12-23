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
//     shared tables, and of up to five project schemas spread over the list (the
//     same reading as the verify step of the run, which reads one).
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
	rows, err = tx.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_[0-9]+$' ORDER BY 1`)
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

	// The numbers left in JSON and text.
	samples, err := sampleSchemas(ctx, tx)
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
	var texts []string
	for _, t := range byTable {
		if t.Scope != ScopeProject {
			texts = append(texts, verifyTable(ctx, tx, t, t.Schema)...)
			continue
		}
		for _, schema := range samples {
			texts = append(texts, verifyTable(ctx, tx, t, schema)...)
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

// sampleSchemas picks up to five project schemas, spread over the list: the
// first, the last and three in between. The data scan reads these; the types and
// the catalog are read in all of them.
func sampleSchemas(ctx context.Context, tx pgx.Tx) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT nspname FROM pg_namespace WHERE nspname ~ '^p_[0-9a-f]{32}$' ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(all) <= 5 {
		return all, err
	}
	var out []string
	for i := 0; i < 5; i++ {
		out = append(out, all[i*(len(all)-1)/4])
	}
	return out, nil
}
