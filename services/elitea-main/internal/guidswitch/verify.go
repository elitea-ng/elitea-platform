package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// ErrNotRestored stops the run before the schemas are renamed: a saved
// definition could not come back and no replacement was given.
var ErrNotRestored = errors.New("guidswitch: a definition that was dropped for the conversion is not back")

// ErrWrongType stops the run: a listed column does not have its new type.
var ErrWrongType = errors.New("guidswitch: a listed column does not have its new type")

type verifyStep struct{}

func (verifyStep) Name() string { return "verify" }

// Units: the saved definitions and the shared tables are one unit, each project is
// one unit of its own. A transaction keeps every lock it took until it ends, and a
// database with about 1,000 projects has about 200 tables in each: one transaction
// over all of them asks for more locks than max_locks_per_transaction gives. A
// unit that finds a problem fails and is not recorded, so a resumed run asks it
// again.
func (verifyStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	units := []Unit{{Key: "all", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return verifyShared(ctx, tx, env)
	}}}
	projects, err := projectNumbers(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		units = append(units, Unit{Key: projectKey(n), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return nil, verifyProject(ctx, tx, env, schema)
		}})
	}
	return units, nil
}

const maxProblems = 25

func verifyShared(ctx context.Context, tx pgx.Tx, env *Env) (map[string]any, error) {
	rows, err := tx.Query(ctx, `SELECT kind || ' ' || schema_name || '.' || name || ': ' || COALESCE(error, 'not restored') FROM elitea_switch.saved WHERE restored_at IS NULL ORDER BY id`)
	if err != nil {
		return nil, err
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(left) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrNotRestored, strings.Join(first(left), "; "))
	}
	projects, err := projectNumbers(ctx, tx)
	if err != nil {
		return nil, err
	}
	problems, err := verifySharedTables(ctx, tx, env.Plan.Shared)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrNumberLeft, strings.Join(first(problems), "; "))
	}
	return map[string]any{"projects": len(projects)}, nil
}

func verifyProject(ctx context.Context, tx pgx.Tx, env *Env, schema string) error {
	catalog, err := readCatalog(ctx, tx, schema, env.Plan.Project)
	if err != nil {
		return err
	}
	var problems []string
	for _, t := range env.Plan.Project {
		problems = append(problems, verifyTable(ctx, tx, t, schema, catalog)...)
	}
	if len(problems) > 0 {
		return fmt.Errorf("%w: %s", ErrNumberLeft, strings.Join(first(problems), "; "))
	}
	return nil
}

// verifySharedTables verifies tables that are not of a project, each in its own
// schema, in the order of the list.
func verifySharedTables(ctx context.Context, tx pgx.Tx, tables []*Table) ([]string, error) {
	bySchema := map[string][]*Table{}
	for _, t := range tables {
		bySchema[t.Schema] = append(bySchema[t.Schema], t)
	}
	catalogs := map[string]tableCatalog{}
	for schema, list := range bySchema {
		catalog, err := readCatalog(ctx, tx, schema, list)
		if err != nil {
			return nil, err
		}
		catalogs[schema] = catalog
	}
	var problems []string
	for _, t := range tables {
		problems = append(problems, verifyTable(ctx, tx, t, t.Schema, catalogs[t.Schema])...)
	}
	return problems, nil
}

// tableCatalog is the tables of one schema that exist, and the type of each of
// their columns, read with one query.
type tableCatalog struct {
	tables map[string]bool
	types  map[string]string // "table.column"
}

func readCatalog(ctx context.Context, tx pgx.Tx, schema string, tables []*Table) (tableCatalog, error) {
	names := make([]string, len(tables))
	for i, t := range tables {
		names[i] = t.Name
	}
	rows, err := tx.Query(ctx, `
SELECT c.relname, a.attname, format_type(a.atttypid, a.atttypmod)
  FROM pg_namespace AS n
  JOIN pg_class AS c ON c.relnamespace = n.oid AND c.relname = ANY ($2::text[]) AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
  JOIN pg_attribute AS a ON a.attrelid = c.oid AND a.attnum > 0 AND NOT a.attisdropped
 WHERE n.nspname = $1`, schema, names)
	if err != nil {
		return tableCatalog{}, err
	}
	defer rows.Close()
	catalog := tableCatalog{tables: map[string]bool{}, types: map[string]string{}}
	for rows.Next() {
		var table, column, typ string
		if err := rows.Scan(&table, &column, &typ); err != nil {
			return tableCatalog{}, err
		}
		catalog.tables[table] = true
		catalog.types[table+"."+column] = typ
	}
	return catalog, rows.Err()
}

func first(s []string) []string {
	if len(s) > maxProblems {
		return append(s[:maxProblems:maxProblems], fmt.Sprintf("and %d more", len(s)-maxProblems))
	}
	return s
}

// verifyTable reads PostgreSQL's own opinion: the type of each column, and
// jsonpath over each JSON path, which is a second reading of the path.
func verifyTable(ctx context.Context, tx pgx.Tx, t *Table, schema string, catalog tableCatalog) []string {
	qualified := t.Qualified(schema)
	var problems []string
	if !catalog.tables[t.Name] {
		return nil
	}
	for _, c := range t.Columns {
		ident := pgx.Identifier{c.Column}.Sanitize()
		switch c.Class {
		case ClassScalar, ClassArray:
			typ, ok := catalog.types[t.Name+"."+c.Column]
			if !ok {
				problems = append(problems, fmt.Sprintf("%s.%s: %v", qualified, c.Column, pgx.ErrNoRows))
			} else if typ != convertedType(c.Type) {
				problems = append(problems, fmt.Sprintf("%s.%s has the type %s (%v)", qualified, c.Column, typ, ErrWrongType))
			}
		case ClassJSON:
			query := fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s IS NOT NULL AND jsonb_path_exists(%s, $1::jsonpath)`, qualified, ident, ident)
			args := []any{c.Path.SQL()}
			if c.Path.Key != "" {
				query += ` AND "key" = $2`
				args = append(args, c.Path.Key)
			}
			if c.KindExpr != "" {
				query += ` AND ` + c.kindSQL() + ` IS NOT NULL`
			}
			var n int64
			if err := tx.QueryRow(ctx, query, args...).Scan(&n); err != nil {
				problems = append(problems, fmt.Sprintf("%s.%s %s: %v", qualified, c.Column, c.Path, err))
			} else if n > 0 && !KeepsNumberInPlace(c.Entry) {
				problems = append(problems, fmt.Sprintf("%s.%s %s: a number is left in %d rows", qualified, c.Column, c.Path, n))
			}
		case ClassText:
			var n int64
			guard := ""
			if c.KindExpr != "" {
				guard = ` AND ` + c.kindSQL() + ` IS NOT NULL`
			}
			condition := fmt.Sprintf(`%s ~ %s%s`, ident, digitsSQL, guard)
			if extra := textNumberForm(c, ident); extra != "" {
				condition = "(" + condition + ") OR " + extra
			}
			if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s`, qualified, condition)).Scan(&n); err != nil {
				problems = append(problems, fmt.Sprintf("%s.%s: %v", qualified, c.Column, err))
			} else if n > 0 {
				problems = append(problems, fmt.Sprintf("%s.%s: a number is left in %d rows", qualified, c.Column, n))
			}
		}
	}
	return problems
}

// budgetScopeKey is the list key of the member scope of the budget ledger.
const budgetScopeKey = "shared gateway.llm_budget_accumulators.scope_id"

// textNumberForm is the SQL condition for a number that hides in a text that is
// not a plain number: a person after its prefix ("user:7" in a column of the
// text forms of a user), or the user part of a member scope of the budget ledger
// ("<project>:7"). It is empty for a column that has no such form.
func textNumberForm(c *Column, ident string) string {
	switch {
	case c.Kind == KindUser:
		return ident + ` ~ '(^|[^0-9a-zA-Z])user:[0-9]{1,19}($|[^0-9a-fA-F-])'`
	case c.Key() == budgetScopeKey:
		return ident + ` ~ ':[0-9]{1,19}$'`
	}
	return ""
}
