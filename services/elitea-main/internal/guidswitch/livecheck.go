package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
func CheckLive(ctx context.Context, pool *pgxpool.Pool, rawList []byte, rules Rules, canon CanonicalRow, limit time.Duration) (LiveResult, error) {
	var result LiveResult
	entries, err := LoadList(rawList)
	if err != nil {
		return result, err
	}
	var live liveRun
	report, err := check(ctx, pool, rawList, rules, &live)
	if err != nil {
		return result, fmt.Errorf("check the numbers: %w", err)
	}
	result.NotProven = append(result.NotProven, live.NotProven...)
	for _, p := range report.Problems {
		if strings.HasPrefix(p.Problem, "text that holds more than a number") || strings.HasPrefix(p.Problem, "numbers without an object, and the rule") {
			result.Problems = append(result.Problems, fmt.Sprintf("%s: %s (%d rows)", p.Column, p.Problem, p.Count))
		}
	}
	plan, _, err := BuildPlan(ctx, pool, entries, rules)
	if err != nil {
		return result, fmt.Errorf("read the plan: %w", err)
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return result, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	projects, err := projectNumbers(ctx, tx)
	if err != nil {
		return result, err
	}

	// The scan of the data has its own time limit. A column that it did not reach
	// is NOT PROVEN, and the result says so: silence would read as "fine".
	scanCtx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type target struct {
		c         *Column
		qualified []string // one table, or one per project
	}
	var targets []target
	for _, t := range plan.Shared {
		for _, c := range t.Columns {
			if c.Present && !c.Converted && c.Defer == "" && (c.Class == ClassText || c.Class == ClassJSON) {
				targets = append(targets, target{c, []string{t.Qualified("")}})
			}
		}
	}
	for _, t := range plan.Project {
		for _, c := range t.Columns {
			if !c.Present || c.Converted || c.Defer != "" || (c.Class != ClassText && c.Class != ClassJSON) {
				continue
			}
			var all []string
			for _, n := range projects {
				schema, err := projectSchema(n)
				if err != nil {
					return result, err
				}
				all = append(all, t.Qualified(schema))
			}
			targets = append(targets, target{c, all})
		}
	}
	var found []string
	touched := 0
	unread := func(c *Column) {
		result.NotProven = append(result.NotProven, c.Key()+": not read completely, the time limit of the scan ("+limit.String()+") was reached")
	}
	for i, tg := range targets {
		if scanCtx.Err() != nil {
			for _, rest := range targets[i:] {
				result.NotProven = append(result.NotProven, rest.c.Key()+": not read, the time limit of the scan ("+limit.String()+") was reached")
			}
			break
		}
		for _, qualified := range tg.qualified {
			// A transaction holds every lock it took: a new one for each batch of tables,
			// or the scan of about 1,000 projects runs out of locks (see readTx in check.go).
			if touched++; touched%checkBatch == 0 {
				next, err := pool.BeginTx(scanCtx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
				if err != nil {
					if scanCtx.Err() != nil {
						unread(tg.c)
						break
					}
					return result, err
				}
				_ = tx.Rollback(context.WithoutCancel(ctx))
				tx = next
			}
			if exists, err := tableExists(scanCtx, tx, qualified); err != nil {
				if scanCtx.Err() != nil {
					unread(tg.c)
					break
				}
				return result, err
			} else if !exists {
				continue
			}
			var more []string
			var capped bool
			// One failing column is NOT PROVEN, and the scan goes on: the query runs
			// under a savepoint, because a failed statement aborts the transaction.
			sub, err := tx.Begin(scanCtx)
			if err != nil {
				if scanCtx.Err() != nil {
					unread(tg.c)
					break
				}
				return result, err
			}
			switch tg.c.Class {
			case ClassText:
				more, capped, err = dryRunText(scanCtx, sub, rules, tg.c, qualified)
			case ClassJSON:
				more, err = dryRunJSON(scanCtx, sub, tg.c, qualified)
			}
			if err != nil {
				_ = sub.Rollback(context.WithoutCancel(ctx))
				if scanCtx.Err() != nil {
					result.NotProven = append(result.NotProven, tg.c.Key()+": not read completely, the time limit of the scan ("+limit.String()+") was reached")
					break
				}
				var pgErr *pgconn.PgError
				if errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "42703") {
					continue // the table or column is of a newer release: it holds nothing yet
				}
				result.NotProven = append(result.NotProven, tg.c.Key()+": not read ("+shortPgReason(err)+")")
				continue
			}
			_ = sub.Commit(scanCtx)
			if capped {
				result.NotProven = append(result.NotProven, fmt.Sprintf("%s: only the first %d distinct values of a table were read", tg.c.Key(), liveShapeLimit))
			}
			found = append(found, more...)
		}
	}
	result.Problems = append(result.Problems, uniqueSorted(found)...)
	if exists, err := tableExists(ctx, tx, "elitea_runtime.schema_migrations"); err != nil {
		return result, err
	} else if exists {
		if sub, err := tx.Begin(ctx); err != nil {
			return result, err
		} else if ledger, err := CheckTenantLedgers(ctx, sub, canon); err != nil {
			_ = sub.Rollback(context.WithoutCancel(ctx))
			result.NotProven = append(result.NotProven, "tenant migration history: not read ("+shortPgReason(err)+")")
		} else {
			_ = sub.Commit(ctx)
			result.Problems = append(result.Problems, ledger...)
		}
	}
	result.Problems = uniqueSorted(result.Problems)
	result.NotProven = uniqueSorted(result.NotProven)
	return result, nil
}

// LiveResult is what CheckLive found. Problems stop the upgrade. NotProven are the
// places the check could not read completely (a time limit, a cap on the values);
// nothing is refused for them, and the caller must show them where an operator
// reads them.
type LiveResult struct {
	Problems  []string
	NotProven []string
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
func dryRunText(ctx context.Context, tx pgx.Tx, rules Rules, c *Column, qualified string) ([]string, bool, error) {
	rewrite := rules.Text[c.Key()]
	scoped := rules.TextScoped[c.Key()]
	if rewrite == nil && scoped == nil && c.Kind == KindUser {
		rewrite = PrefixedIDRewriter("user:", KindUser)
	}
	if rewrite == nil && scoped == nil {
		return nil, false, nil // the check of the columns without a rewriter says it
	}
	ident := pgx.Identifier{c.Column}.Sanitize()
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT DISTINCT %[1]s FROM %[2]s WHERE %[1]s IS NOT NULL AND %[1]s <> '' AND %[1]s !~ %[3]s AND %[1]s !~ %[4]s LIMIT %[5]d`,
		ident, qualified, digitsSQL, guidSQL, liveShapeLimit))
	if err != nil {
		return nil, false, err
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, false, err
	}
	answer := func(kind string, project, number int64) (string, bool, error) {
		return liveDummyGUID(number), true, nil
	}
	var bad int
	for _, value := range values {
		var err error
		if scoped != nil {
			_, err = scoped(value, 1, true, answer)
		} else {
			_, err = rewrite(value, answer)
		}
		if err != nil {
			bad++
		}
	}
	capped := len(values) >= liveShapeLimit
	if bad == 0 {
		return nil, capped, nil
	}
	return []string{fmt.Sprintf("%s: %d distinct value(s) in a form that its rewriter does not read", c.Key(), bad)}, capped, nil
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
