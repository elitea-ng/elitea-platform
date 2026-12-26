package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// liveDummyGUID answers every number of a dry run: only the form of a value is
// asked there, not the object. Each number gets its own answer, as the map gives
// it, because a document whose keys are ids must not collide on one.
func liveDummyGUID(number int64) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", number%1_000_000_000_000)
}

// CheckLive says what would stop the conversion, from the data of the database
// that still serves. It is read-only, it needs none of the helper tables of the
// switch and no table that this release adds, and it never prints a value: a
// problem names the column, the form and a count.
//
// It asks what only the data can answer, and the converted copy would answer a
// few minutes later, after the platform stopped:
//
//   - a text column that holds a key with an id and no rewriter in the rules;
//   - a number without an object in a column whose rule cannot settle it;
//   - a text key, or a JSON value at a listed path, in a form that the rewriter
//     of the column does not read (the rewriter runs on every distinct value, with
//     an answer for every number);
//   - a tenant migration that is neither the current nor a released text.
//
// What the schema of this release changes (a column that a migration adds, a
// type that it changes) cannot be known before the migrations run, and is left
// to the preflight on the copy.
func CheckLive(ctx context.Context, pool *pgxpool.Pool, rawList []byte, rules Rules, canon CanonicalRow) ([]string, error) {
	entries, err := LoadList(rawList)
	if err != nil {
		return nil, err
	}
	var problems []string
	report, err := Check(ctx, pool, rawList, rules)
	if err != nil {
		return nil, fmt.Errorf("check the numbers: %w", err)
	}
	for _, p := range report.Problems {
		if strings.HasPrefix(p.Problem, "text that holds more than a number") || strings.HasPrefix(p.Problem, "numbers without an object, and the rule") {
			problems = append(problems, fmt.Sprintf("%s: %s (%d rows)", p.Column, p.Problem, p.Count))
		}
	}
	plan, _, err := BuildPlan(ctx, pool, entries, rules)
	if err != nil {
		return nil, fmt.Errorf("read the plan: %w", err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	projects, err := projectNumbers(ctx, tx)
	if err != nil {
		return nil, err
	}
	dry := func(c *Column, qualified string, shared bool) error {
		var found []string
		var err error
		switch c.Class {
		case ClassText:
			found, err = dryRunText(ctx, tx, rules, c, qualified)
		case ClassJSON:
			found, err = dryRunJSON(ctx, tx, c, qualified)
		}
		problems = append(problems, found...)
		return err
	}
	for _, t := range plan.Shared {
		for _, c := range t.Columns {
			if !c.Present || c.Converted || c.Defer != "" {
				continue
			}
			if exists, err := tableExists(ctx, tx, t.Qualified("")); err != nil {
				return nil, err
			} else if !exists {
				continue
			}
			if err := dry(c, t.Qualified(""), true); err != nil {
				return nil, fmt.Errorf("read %s: %w", c.Key(), err)
			}
		}
	}
	for _, t := range plan.Project {
		for _, c := range t.Columns {
			if !c.Present || c.Converted || c.Defer != "" {
				continue
			}
			var merged []string
			for _, n := range projects {
				schema, err := projectSchema(n)
				if err != nil {
					return nil, err
				}
				qualified := t.Qualified(schema)
				if exists, err := tableExists(ctx, tx, qualified); err != nil {
					return nil, err
				} else if !exists {
					continue
				}
				var found []string
				switch c.Class {
				case ClassText:
					found, err = dryRunText(ctx, tx, rules, c, qualified)
				case ClassJSON:
					found, err = dryRunJSON(ctx, tx, c, qualified)
				}
				if err != nil {
					return nil, fmt.Errorf("read %s: %w", c.Key(), err)
				}
				merged = append(merged, found...)
			}
			problems = append(problems, uniqueSorted(merged)...)
		}
	}
	if exists, err := tableExists(ctx, tx, "elitea_runtime.schema_migrations"); err != nil {
		return nil, err
	} else if exists {
		ledger, err := CheckTenantLedgers(ctx, tx, canon)
		if err != nil {
			return nil, err
		}
		problems = append(problems, ledger...)
	}
	return uniqueSorted(problems), nil
}

func uniqueSorted(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

// liveShapeLimit bounds the distinct values that a dry run reads from one column.
const liveShapeLimit = 100000

// dryRunText runs the rewriter of a text column on the distinct values that are
// neither a number nor a GUID.
func dryRunText(ctx context.Context, tx pgx.Tx, rules Rules, c *Column, qualified string) ([]string, error) {
	rewrite := rules.Text[c.Key()]
	scoped := rules.TextScoped[c.Key()]
	if rewrite == nil && scoped == nil && c.Kind == KindUser {
		rewrite = PrefixedIDRewriter("user:", KindUser)
	}
	if rewrite == nil && scoped == nil {
		return nil, nil // the check of the columns without a rewriter says it
	}
	ident := pgx.Identifier{c.Column}.Sanitize()
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT DISTINCT %[1]s FROM %[2]s WHERE %[1]s IS NOT NULL AND %[1]s <> '' AND %[1]s !~ %[3]s AND %[1]s !~ %[4]s LIMIT %[5]d`,
		ident, qualified, digitsSQL, guidSQL, liveShapeLimit))
	if err != nil {
		return nil, err
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	found := func(kind string, project, number int64) (string, bool, error) {
		return liveDummyGUID(number), true, nil
	}
	var bad int
	for _, value := range values {
		var err error
		if scoped != nil {
			_, err = scoped(value, 1, true, found)
		} else {
			_, err = rewrite(value, found)
		}
		if err != nil {
			bad++
		}
	}
	if bad == 0 {
		return nil, nil
	}
	return []string{fmt.Sprintf("%s: %d distinct value(s) in a form that its rewriter does not read", c.Key(), bad)}, nil
}

// dryRunJSON runs the rewriter of a JSON path on every row that has a value there.
func dryRunJSON(ctx context.Context, tx pgx.Tx, c *Column, qualified string) ([]string, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	filter, args := ` WHERE `+ident+` IS NOT NULL`, []any{}
	if c.Path.Key != "" {
		filter += ` AND "key" = $1`
		args = append(args, c.Path.Key)
	}
	kind := "NULL::text"
	if c.KindExpr != "" {
		kind = "(" + c.KindExpr + ")::text"
	}
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT %s::text, %s FROM %s%s`, ident, kind, qualified, filter), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var bad, read int
	for rows.Next() {
		var doc string
		var rowKind *string
		if err := rows.Scan(&doc, &rowKind); err != nil {
			return nil, err
		}
		if c.KindExpr != "" && rowKind == nil {
			continue
		}
		read++
		w := &rewriter{path: c.Path, inner: c.Inner, onDelete: c.OnDeleted, where: c.Key(),
			resolve: func(number int64) (string, bool, error) { return liveDummyGUID(number), true, nil }}
		if _, _, err := w.rewrite([]byte(doc)); err != nil && errors.Is(err, ErrShape) {
			bad++
		} else if err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if bad == 0 {
		return nil, nil
	}
	return []string{fmt.Sprintf("%s: %d value(s) in a form that the rewriter of the path does not read", c.Key(), bad)}, nil
}
