package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// Check reads the database and the list and reports what would stop the
// switch, and how many numbers have no object. It changes nothing: the data
// is read in a read-only transaction.
func Check(ctx context.Context, pool *pgxpool.Pool, rawList []byte, rules Rules) (Report, error) {
	report, err := check(ctx, pool, rawList, rules, nil)
	return report, err
}

// liveRun makes Check lenient for the live database of an older release: a
// column whose query fails (a table or column that this release adds) does not
// end the check. It is guarded by a savepoint, and is NOT PROVEN when the column
// holds a value (see guardColumn). The check of the copy has none, and is strict.
type liveRun struct{ NotProven []string }

func check(ctx context.Context, pool *pgxpool.Pool, rawList []byte, rules Rules, live *liveRun) (Report, error) {
	entries, err := LoadList(rawList)
	if err != nil {
		return Report{}, err
	}
	if finished, err := Finished(ctx, pool); err != nil {
		return Report{}, err
	} else if finished {
		// The numbers are gone, so there is nothing to count. What is left to read is
		// the catalog and the places where a number could still be.
		problems, err := verifyFinished(ctx, pool, entries, rules)
		return Report{Finished: true, Problems: problems}, err
	}
	plan, report, err := BuildPlan(ctx, pool, entries, rules)
	if err != nil {
		return report, err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return report, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	projects, err := projectNumbers(ctx, tx)
	if err != nil {
		return report, err
	}
	add := func(c *Column, where string, n int64) {
		if n == 0 {
			return
		}
		// A rule that removes the row or empties the value is applied by the run and
		// counted; it does not stop it. A column whose rule is none has no way to
		// settle such a number, so the run would stop in the middle: it is a problem
		// of the check, found before anything is changed.
		report.Orphans = append(report.Orphans, Finding{Column: c.Key(), Problem: "numbers without an object, on_deleted=" + c.OnDeleted + where, Count: n})
		switch c.OnDeleted {
		case OnRemoveRow, OnSetEmpty, OnRemoveElement:
		default:
			report.Problems = append(report.Problems, Finding{Column: c.Key(), Problem: "numbers without an object, and the rule of the list (" + c.OnDeleted + ") cannot settle them: a person must decide what to do with these rows" + where, Count: n})
		}
	}
	for _, t := range plan.Shared {
		for _, c := range t.Columns {
			if !retypes(c) || c.Converted || c.Own || c.KindExpr != "" {
				continue
			}
			var n int64
			if err := guardColumn(ctx, tx, live, c, func(q pgx.Tx) (err error) { n, err = countSharedOrphans(ctx, q, t, c); return }, []string{t.Qualified("")}); err != nil {
				return report, fmt.Errorf("check %s: %w", c.Key(), err)
			}
			add(c, "", n)
		}
	}
	for _, t := range plan.Project {
		for _, c := range t.Columns {
			if !retypes(c) || c.Converted || c.Own || c.KindExpr != "" {
				continue
			}
			var total int64
			var targets []string
			for _, n := range projects {
				schema, err := projectSchema(n)
				if err != nil {
					return report, err
				}
				targets = append(targets, t.Qualified(schema))
			}
			err := guardColumn(ctx, tx, live, c, func(q pgx.Tx) error {
				total = 0
				for i, n := range projects {
					if exists, err := tableExists(ctx, q, targets[i]); err != nil {
						return err
					} else if !exists {
						continue
					}
					count, err := countOrphans(ctx, q, targets[i], c, n, "")
					if err != nil {
						return fmt.Errorf("in project %d: %w", n, err)
					}
					total += count
				}
				return nil
			}, targets)
			if err != nil {
				return report, fmt.Errorf("check %s: %w", c.Key(), err)
			}
			add(c, "", total)
		}
	}
	for _, p := range [][]*Table{plan.Shared, plan.Project} {
		for _, t := range p {
			for _, c := range t.Columns {
				if c.Class != ClassText || report.Projects == 0 {
					continue
				}
				if rules.Text[c.Key()] != nil || rules.TextScoped[c.Key()] != nil {
					continue
				}
				if c.Kind == KindUser {
					// A text of a user has the rewriter of "user:<n>" and of a bare number
					// by default (rewriteText); a name stays as it is.
					continue
				}
				var n int64
				if err := guardColumn(ctx, tx, live, c, func(q pgx.Tx) (err error) { n, err = countComposed(ctx, q, t, c, projects); return }, tablesOf(t, projects)); err != nil {
					return report, err
				}
				if n > 0 {
					report.Problems = append(report.Problems, Finding{Column: c.Key(), Problem: "text that holds more than a number, and Rules.Text has no rewriter", Count: n})
				}
			}
		}
	}
	sort.Slice(report.Orphans, func(i, j int) bool { return report.Orphans[i].Column < report.Orphans[j].Column })
	sort.Slice(report.Problems, func(i, j int) bool { return report.Problems[i].Column < report.Problems[j].Column })
	return report, nil
}

func countComposed(ctx context.Context, q pgx.Tx, t *Table, c *Column, projects []int64) (int64, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	where := fmt.Sprintf(`%[1]s IS NOT NULL AND %[1]s <> '' AND %[1]s !~ %[2]s AND %[1]s !~ %[3]s`, ident, digitsSQL, guidSQL)
	var targets []string
	if t.Scope == ScopeShared {
		targets = []string{t.Qualified("")}
	} else {
		for _, n := range projects {
			schema, err := projectSchema(n)
			if err != nil {
				return 0, err
			}
			targets = append(targets, t.Qualified(schema))
		}
	}
	var total int64
	for _, target := range targets {
		if exists, err := tableExists(ctx, q, target); err != nil {
			return 0, err
		} else if !exists {
			continue
		}
		var n int64
		if err := q.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s`, target, where)).Scan(&n); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// objectExists returns the SQL for "the object with this id exists", for the
// object table of the kind in the project n.
func objectExists(c *Column, n int64, id string) (string, error) {
	spec, ok := lookupKind(c.Kind)
	if !ok {
		return "", fmt.Errorf("no object table for the kind %q", c.Kind)
	}
	switch {
	case spec.Shared && spec.ProjectColumn != "":
		return fmt.Sprintf(`SELECT 1 FROM %s AS o WHERE o.id = %s AND o.%s = %d`, spec.Table, id, pgx.Identifier{spec.ProjectColumn}.Sanitize(), n), nil
	case spec.Shared:
		return fmt.Sprintf(`SELECT 1 FROM %s AS o WHERE o.id = %s`, spec.Table, id), nil
	}
	schema, err := tenantschema.LegacyNameInt(n)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`SELECT 1 FROM %s AS o WHERE o.id = %s`, pgx.Identifier{schema, spec.Table}.Sanitize(), id), nil
}

// countOrphans counts rows of target whose id names no object of the project n.
// extra narrows the rows (a project condition for a shared table).
func countOrphans(ctx context.Context, q pgx.Tx, target string, c *Column, n int64, extra string) (int64, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	var condition string
	if c.Class == ClassArray {
		exists, err := objectExists(c, n, "element")
		if err != nil {
			return 0, err
		}
		condition = fmt.Sprintf(`%[1]s IS NOT NULL AND EXISTS (SELECT 1 FROM unnest(%[1]s) AS element WHERE NOT EXISTS (%[2]s))`, ident, exists)
	} else {
		exists, err := objectExists(c, n, "t."+ident)
		if err != nil {
			return 0, err
		}
		condition = fmt.Sprintf(`t.%[1]s IS NOT NULL AND t.%[1]s <> 0 AND NOT EXISTS (%[2]s)`, ident, exists)
	}
	var count int64
	err := q.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s AS t WHERE %s%s`, target, condition, extra)).Scan(&count)
	return count, err
}

func countSharedOrphans(ctx context.Context, q pgx.Tx, t *Table, c *Column) (int64, error) {
	target := t.Qualified("")
	if c.isGlobalKind() {
		return countOrphans(ctx, q, target, c, 0, "")
	}
	scope := c.checkScope()
	ident := pgx.Identifier{c.Column}.Sanitize()
	rows, err := q.Query(ctx, fmt.Sprintf(`SELECT DISTINCT (%s)::bigint FROM %s WHERE %s IS NOT NULL`, scope, target, ident))
	if err != nil {
		return 0, err
	}
	scopes, err := pgx.CollectRows(rows, pgx.RowTo[*int64])
	if err != nil {
		return 0, err
	}
	var total int64
	for _, s := range scopes {
		if s == nil {
			var n int64
			if err := q.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s IS NOT NULL AND (%s) IS NULL`, target, ident, scope)).Scan(&n); err != nil {
				return 0, err
			}
			total += n
			continue
		}
		schema, err := tenantschema.LegacyNameInt(*s)
		if err != nil {
			continue
		}
		if exists, err := tableExists(ctx, q, schema+".applications"); err != nil {
			return 0, err
		} else if !exists && !c.inSharedTable() {
			// No such project: every number with this project is an orphan.
			var n int64
			if err := q.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM %s WHERE %s IS NOT NULL AND (%s) = $1`, target, ident, scope), *s).Scan(&n); err != nil {
				return 0, err
			}
			total += n
			continue
		}
		n, err := countOrphans(ctx, q, target, c, *s, fmt.Sprintf(` AND (%s) = %d`, scope, *s))
		if err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// checkScope is the project of a row as a read-only query can ask it. A rule of
// ScopeVia reads its snapshot query directly, because the check runs before the
// helper tables exist.
func (c *Column) checkScope() string {
	switch {
	case c.ScopeExpr != "":
		return c.ScopeExpr
	case c.ScopeVia != nil:
		return fmt.Sprintf("SELECT s.project FROM (SELECT k::text, project::bigint FROM (%s) AS snapshot(k, project)) AS s WHERE s.k = (%s)::text", c.ScopeVia.Snapshot, c.ScopeVia.Key)
	}
	return pgx.Identifier{c.ScopeCol}.Sanitize()
}

// inSharedTable says that the objects of the kind are in a shared table, so a
// project without a schema does not make their numbers orphans.
func (c *Column) inSharedTable() bool {
	k, ok := lookupKind(c.Kind)
	return ok && k.Shared
}

// guardColumn runs one column's query. Strict (live == nil): the error ends the
// check. Live: the query runs under a savepoint, and when it fails the column is
// looked at in the running database itself: no value in it (or no such column or
// table) is fine and says nothing; a value in it makes the column NOT PROVEN for
// this release, never a refusal, since a later migration can create the table the
// numbers refer to and fill it. targets are the tables of the column when it is
// not the table of the plan's own table list (nil: use none, so a failure stays
// NOT PROVEN).
func guardColumn(ctx context.Context, tx pgx.Tx, live *liveRun, c *Column, fn func(pgx.Tx) error, targets []string) error {
	if live == nil {
		return fn(tx)
	}
	sub, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	runErr := fn(sub)
	if runErr == nil {
		return sub.Commit(ctx)
	}
	_ = sub.Rollback(context.WithoutCancel(ctx))
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if holdsValue(ctx, tx, c, targets) {
		live.NotProven = append(live.NotProven, fmt.Sprintf("%s: not checked, a table or column that this release adds is not in the running database yet, and the column holds values (%s)", c.Key(), shortPgReason(runErr)))
	}
	return nil
}

// holdsValue says whether the column has a non-null, non-zero value in any of the
// tables. A table or column that is not there holds none. Any failure of the
// question is answered "yes": it must not hide a value.
func holdsValue(ctx context.Context, tx pgx.Tx, c *Column, tables []string) bool {
	ident := pgx.Identifier{c.Column}.Sanitize()
	if len(tables) == 0 {
		return true
	}
	for _, table := range tables {
		sub, err := tx.Begin(ctx)
		if err != nil {
			return true
		}
		if exists, err := tableExists(ctx, sub, table); err != nil {
			_ = sub.Rollback(context.WithoutCancel(ctx))
			return true
		} else if !exists {
			_ = sub.Commit(ctx)
			continue
		}
		var has bool
		var query string
		switch c.Class {
		case ClassArray:
			query = fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE %s IS NOT NULL AND cardinality(%s) > 0)`, table, ident, ident)
		case ClassText:
			query = fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE %s IS NOT NULL AND %s::text <> '')`, table, ident, ident)
		case ClassJSON:
			query = fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE %s IS NOT NULL)`, table, ident)
		default:
			query = fmt.Sprintf(`SELECT EXISTS (SELECT 1 FROM %s WHERE %s IS NOT NULL AND %s::text NOT IN ('0', ''))`, table, ident, ident)
		}
		err = sub.QueryRow(ctx, query).Scan(&has)
		if err != nil {
			_ = sub.Rollback(context.WithoutCancel(ctx))
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42703" {
				continue // the column is not in this release: it holds nothing
			}
			return true
		}
		_ = sub.Commit(ctx)
		if has {
			return true
		}
	}
	return false
}

// shortPgReason names the cause of a failed query without any value: the message
// of the database error (a relation or a column) or the Go error.
func shortPgReason(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Message
	}
	return err.Error()
}

// tablesOf lists the tables of a plan table: the shared one, or one per project.
func tablesOf(t *Table, projects []int64) []string {
	if t.Scope == ScopeShared {
		return []string{t.Qualified("")}
	}
	var out []string
	for _, n := range projects {
		if schema, err := projectSchema(n); err == nil {
			out = append(out, t.Qualified(schema))
		}
	}
	return out
}
