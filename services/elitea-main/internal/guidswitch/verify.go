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

func (verifyStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	return []Unit{{Key: "all", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return verify(ctx, tx, env)
	}}}, nil
}

const maxProblems = 25

func verify(ctx context.Context, tx pgx.Tx, env *Env) (map[string]any, error) {
	var problems []string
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
	for _, t := range env.Plan.Shared {
		problems = append(problems, verifyTable(ctx, tx, t, t.Schema)...)
	}
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		for _, t := range env.Plan.Project {
			problems = append(problems, verifyTable(ctx, tx, t, schema)...)
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("%w: %s", ErrNumberLeft, strings.Join(first(problems), "; "))
	}
	return map[string]any{"projects": len(projects)}, nil
}

func first(s []string) []string {
	if len(s) > maxProblems {
		return append(s[:maxProblems:maxProblems], fmt.Sprintf("and %d more", len(s)-maxProblems))
	}
	return s
}

// verifyTable reads PostgreSQL's own opinion: the type of each column, and
// jsonpath over each JSON path, which is a second reading of the path.
func verifyTable(ctx context.Context, tx pgx.Tx, t *Table, schema string) []string {
	qualified := t.Qualified(schema)
	var problems []string
	if exists, err := tableExists(ctx, tx, qualified); err != nil {
		return []string{err.Error()}
	} else if !exists {
		return nil
	}
	for _, c := range t.Columns {
		ident := pgx.Identifier{c.Column}.Sanitize()
		switch c.Class {
		case ClassScalar, ClassArray:
			var typ string
			if err := tx.QueryRow(ctx, `SELECT format_type(atttypid, atttypmod) FROM pg_attribute WHERE attrelid = $1::regclass AND attname = $2`, qualified, c.Column).Scan(&typ); err != nil {
				problems = append(problems, fmt.Sprintf("%s.%s: %v", qualified, c.Column, err))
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
			} else if n > 0 {
				problems = append(problems, fmt.Sprintf("%s.%s %s: a number is left in %d rows", qualified, c.Column, c.Path, n))
			}
		case ClassText:
			var n int64
			guard := ""
			if c.KindExpr != "" {
				guard = ` AND ` + c.kindSQL() + ` IS NOT NULL`
			}
			if err := tx.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s ~ %s%s`, qualified, ident, digitsSQL, guard)).Scan(&n); err != nil {
				problems = append(problems, fmt.Sprintf("%s.%s: %v", qualified, c.Column, err))
			} else if n > 0 {
				problems = append(problems, fmt.Sprintf("%s.%s: a number is left in %d rows", qualified, c.Column, n))
			}
		}
	}
	return problems
}
