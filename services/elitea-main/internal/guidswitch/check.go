package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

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
	var projects []int64
	if err := readTx(ctx, pool, func(tx pgx.Tx) (err error) { projects, err = projectNumbers(ctx, tx); return }); err != nil {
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
			failed, err := guardColumn(ctx, pool, live, c, func(ctx context.Context) (err error) { n, err = countSharedOrphans(ctx, pool, t, c); return }, []string{t.Qualified("")})
			if err != nil {
				return report, fmt.Errorf("check %s: %w", c.Key(), err)
			}
			if !failed {
				add(c, "", n)
			}
		}
	}
	// The tables of the project schemas that exist, read once: one catalog query
	// instead of one question per table and project.
	have, err := projectTablesPresent(ctx, pool, plan, projects)
	if err != nil {
		return report, err
	}
	totals, err := countProjectOrphans(ctx, pool, plan, projects, have, live)
	if err != nil {
		return report, err
	}
	for _, t := range plan.Project {
		for _, c := range t.Columns {
			if total, ok := totals[c]; ok {
				add(c, "", total)
			}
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
				failed, err := guardColumn(ctx, pool, live, c, func(ctx context.Context) (err error) { n, err = countComposed(ctx, pool, t, c, projects, have); return }, tablesOf(t, projects))
				if err != nil {
					return report, err
				}
				if !failed && n > 0 {
					report.Problems = append(report.Problems, Finding{Column: c.Key(), Problem: "text that holds more than a number, and Rules.Text has no rewriter", Count: n})
				}
			}
		}
	}
	sort.Slice(report.Orphans, func(i, j int) bool { return report.Orphans[i].Column < report.Orphans[j].Column })
	sort.Slice(report.Problems, func(i, j int) bool { return report.Problems[i].Column < report.Problems[j].Column })
	return report, nil
}

// The check reads in short transactions, never in one for the whole database. A
// transaction keeps every lock it took until it ends, and a database of about
// 1,000 projects has about 200 tables in each: one transaction over all of them
// asks for more locks than max_locks_per_transaction gives (64 by default, shared
// by all connections), and stops with "out of shared memory". Each question that
// can reach many tables is a transaction of its own, over at most checkBatch
// projects.
const checkBatch = 100

// readTx runs fn in a read-only transaction and ends it.
func readTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	return fn(tx)
}

// projectTablesPresent lists "schema.table" of the project tables of the plan that
// exist in the schema of a project, in one query.
func projectTablesPresent(ctx context.Context, pool *pgxpool.Pool, plan *Plan, projects []int64) (map[string]bool, error) {
	var tables, schemas []string
	for _, t := range plan.Project {
		tables = append(tables, t.Name)
	}
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		schemas = append(schemas, schema)
	}
	have := map[string]bool{}
	err := readTx(ctx, pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT n.nspname, c.relname
  FROM pg_namespace AS n
  JOIN pg_class AS c ON c.relnamespace = n.oid AND c.relkind IN ('r', 'p', 'v', 'm', 'f')
 WHERE n.nspname = ANY ($1::text[]) AND c.relname = ANY ($2::text[])`, schemas, tables)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var schema, table string
			if err := rows.Scan(&schema, &table); err != nil {
				return err
			}
			have[schema+"."+table] = true
		}
		return rows.Err()
	})
	return have, err
}

// projectTarget is the qualified name of a table of a project, as projectTablesPresent
// lists it.
func projectTarget(t *Table, schema string) string { return schema + "." + t.Name }

// countProjectOrphans counts, for each column of the project tables, the numbers
// without an object over all projects. A project is one transaction and one
// statement for all its columns, so the round trips are the number of projects
// and not the number of projects times the number of columns. A column that fails
// is asked alone, to name it: strictly that is the error of the check, live the
// column is NOT PROVEN when it holds a value (see guardColumn).
func countProjectOrphans(ctx context.Context, pool *pgxpool.Pool, plan *Plan, projects []int64, have map[string]bool, live *liveRun) (map[*Column]int64, error) {
	type item struct {
		t *Table
		c *Column
	}
	var items []item
	for _, t := range plan.Project {
		for _, c := range t.Columns {
			if retypes(c) && !c.Converted && !c.Own && c.KindExpr == "" {
				items = append(items, item{t, c})
			}
		}
	}
	totals := make(map[*Column]int64, len(items))
	failed := map[*Column]bool{}
	for _, it := range items {
		totals[it.c] = 0
	}
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		var batch []item
		var queries []string
		for _, it := range items {
			if failed[it.c] || !have[projectTarget(it.t, schema)] {
				continue
			}
			q, err := orphanQuery(it.t.Qualified(schema), it.c, n, "")
			if err != nil {
				return nil, fmt.Errorf("check %s: in project %d: %w", it.c.Key(), n, err)
			}
			batch = append(batch, it)
			queries = append(queries, "("+q+")")
		}
		if len(batch) == 0 {
			continue
		}
		counts := make([]int64, len(batch))
		dest := make([]any, len(batch))
		for i := range counts {
			dest[i] = &counts[i]
		}
		err = readTx(ctx, pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, "SELECT "+strings.Join(queries, ", ")).Scan(dest...)
		})
		if err == nil {
			for i, it := range batch {
				totals[it.c] += counts[i]
			}
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// One of the columns failed. Ask each alone, in this project.
		for _, it := range batch {
			var count int64
			err := readTx(ctx, pool, func(tx pgx.Tx) (err error) {
				count, err = countOrphans(ctx, tx, it.t.Qualified(schema), it.c, n, "")
				return
			})
			if err == nil {
				totals[it.c] += count
				continue
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if live == nil {
				return nil, fmt.Errorf("check %s: in project %d: %w", it.c.Key(), n, err)
			}
			failed[it.c] = true
			var targets []string
			for _, p := range projects {
				if s, err := projectSchema(p); err == nil {
					targets = append(targets, it.t.Qualified(s))
				}
			}
			live.recordFailure(ctx, pool, it.c, err, targets)
		}
	}
	for c := range failed {
		delete(totals, c)
	}
	return totals, nil
}

func countComposed(ctx context.Context, pool *pgxpool.Pool, t *Table, c *Column, projects []int64, have map[string]bool) (int64, error) {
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
			if have[projectTarget(t, schema)] {
				targets = append(targets, t.Qualified(schema))
			}
		}
	}
	var total int64
	for start := 0; start < len(targets); start += checkBatch {
		chunk := targets[start:min(start+checkBatch, len(targets))]
		parts := make([]string, 0, len(chunk))
		for _, target := range chunk {
			parts = append(parts, fmt.Sprintf(`SELECT count(*) AS n FROM %s WHERE %s`, target, where))
		}
		var n int64
		err := readTx(ctx, pool, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT COALESCE(sum(n), 0)::bigint FROM (`+strings.Join(parts, " UNION ALL ")+`) AS counted`).Scan(&n)
		})
		if err != nil {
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

// orphanQuery is the query that counts the rows of target whose id names no
// object of the project n. extra narrows the rows (a project condition for a
// shared table). The object table of a project is read by its primary key.
func orphanQuery(target string, c *Column, n int64, extra string) (string, error) {
	ident := pgx.Identifier{c.Column}.Sanitize()
	var condition string
	if c.Class == ClassArray {
		exists, err := objectExists(c, n, "element")
		if err != nil {
			return "", err
		}
		condition = fmt.Sprintf(`%[1]s IS NOT NULL AND EXISTS (SELECT 1 FROM unnest(%[1]s) AS element WHERE NOT EXISTS (%[2]s))`, ident, exists)
	} else {
		exists, err := objectExists(c, n, "t."+ident)
		if err != nil {
			return "", err
		}
		condition = fmt.Sprintf(`t.%[1]s IS NOT NULL AND t.%[1]s <> 0 AND NOT EXISTS (%[2]s)`, ident, exists)
	}
	return fmt.Sprintf(`SELECT count(*) FROM %s AS t WHERE %s%s`, target, condition, extra), nil
}

// countOrphans counts rows of target whose id names no object of the project n.
func countOrphans(ctx context.Context, q pgx.Tx, target string, c *Column, n int64, extra string) (int64, error) {
	query, err := orphanQuery(target, c, n, extra)
	if err != nil {
		return 0, err
	}
	var count int64
	err = q.QueryRow(ctx, query).Scan(&count)
	return count, err
}

// scopedRows is the rows of a shared table with the project of each: v is the
// value of the column, p its project (NULL when the row has none), rid the row.
// The project is worked out once for the whole table. A ScopeVia column joins
// the snapshot query as a hash join; the conversion keeps the same snapshot in a
// table with an index (steps.go), and a check that reads the query once per row
// is quadratic in the rows (a database with 50,000 runs and 1,000 projects did
// not finish in ten minutes).
func (c *Column) scopedRows(target string) string {
	ident := pgx.Identifier{c.Column}.Sanitize()
	switch {
	case c.ScopeExpr != "":
		return fmt.Sprintf(`SELECT t.%[1]s AS v, ((%[2]s))::bigint AS p, t.ctid AS rid FROM %[3]s AS t WHERE t.%[1]s IS NOT NULL`, ident, c.ScopeExpr, target)
	case c.ScopeVia != nil:
		// The first row of a key, as the snapshot table keeps it (ON CONFLICT DO NOTHING).
		return fmt.Sprintf(`SELECT t.%[1]s AS v, s.sp AS p, t.ctid AS rid FROM %[2]s AS t
  LEFT JOIN (SELECT DISTINCT ON (k) k AS sk, project AS sp FROM (SELECT k::text AS k, project::bigint AS project FROM (%[3]s) AS snapshot(k, project)) AS listed
              WHERE k IS NOT NULL AND project IS NOT NULL ORDER BY k) AS s ON s.sk = (%[4]s)::text
 WHERE t.%[1]s IS NOT NULL`, ident, target, c.ScopeVia.Snapshot, c.ScopeVia.Key)
	}
	return fmt.Sprintf(`SELECT t.%[1]s AS v, (t.%[2]s)::bigint AS p, t.ctid AS rid FROM %[3]s AS t WHERE t.%[1]s IS NOT NULL`, ident, pgx.Identifier{c.ScopeCol}.Sanitize(), target)
}

// objectRelation is the objects of the kind that a project in scopes can name,
// as (p, id): one table for a kind that lives in a shared table, one table of
// each project otherwise. joinOn is the condition that ties a row to them.
func objectRelation(c *Column, scopes []int64) (relation, joinOn string, err error) {
	spec, ok := lookupKind(c.Kind)
	if !ok {
		return "", "", fmt.Errorf("no object table for the kind %q", c.Kind)
	}
	switch {
	case spec.Shared && spec.ProjectColumn != "":
		return fmt.Sprintf(`SELECT o.%s::bigint AS p, o.id FROM %s AS o`, pgx.Identifier{spec.ProjectColumn}.Sanitize(), spec.Table), `o.p = r.p AND o.id = r.v`, nil
	case spec.Shared:
		return fmt.Sprintf(`SELECT o.id FROM %s AS o`, spec.Table), `o.id = r.v`, nil
	}
	parts := make([]string, 0, len(scopes))
	for _, n := range scopes {
		schema, err := tenantschema.LegacyNameInt(n)
		if err != nil {
			return "", "", err
		}
		parts = append(parts, fmt.Sprintf(`SELECT %d::bigint AS p, o.id FROM %s AS o`, n, pgx.Identifier{schema, spec.Table}.Sanitize()))
	}
	return strings.Join(parts, " UNION ALL "), `o.p = r.p AND o.id = r.v`, nil
}

// countSharedOrphans counts the rows of a shared table whose id names no object,
// in the project that the row belongs to. Its cost is the rows of the table and
// the rows of the object tables, each read a few times, and the number of
// projects only through the size of the statements.
func countSharedOrphans(ctx context.Context, pool *pgxpool.Pool, t *Table, c *Column) (int64, error) {
	target := t.Qualified("")
	if c.isGlobalKind() {
		var n int64
		err := readTx(ctx, pool, func(q pgx.Tx) (err error) { n, err = countOrphans(ctx, q, target, c, 0, ""); return })
		return n, err
	}
	rows := c.scopedRows(target)
	var scopes []*int64
	err := readTx(ctx, pool, func(q pgx.Tx) error {
		r, err := q.Query(ctx, fmt.Sprintf(`SELECT DISTINCT p FROM (%s) AS r`, rows))
		if err != nil {
			return err
		}
		scopes, err = pgx.CollectRows(r, pgx.RowTo[*int64])
		return err
	})
	if err != nil {
		return 0, err
	}
	var total int64
	var named []int64 // projects that have a name of a schema
	var noProject bool
	for _, s := range scopes {
		if s == nil {
			noProject = true
		} else if _, err := tenantschema.LegacyNameInt(*s); err == nil {
			named = append(named, *s)
		}
	}
	if noProject {
		// A row without a project keeps the number: it names no object.
		var n int64
		if err := readTx(ctx, pool, func(q pgx.Tx) error {
			return q.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM (%s) AS r WHERE r.p IS NULL`, rows)).Scan(&n)
		}); err != nil {
			return 0, err
		}
		total += n
	}
	if len(named) == 0 {
		return total, nil
	}
	sort.Slice(named, func(i, j int) bool { return named[i] < named[j] })
	if !c.inSharedTable() {
		// No such project: every number with this project is an orphan.
		missing, err := missingProjects(ctx, pool, named)
		if err != nil {
			return 0, err
		}
		if len(missing) > 0 {
			var n int64
			if err := readTx(ctx, pool, func(q pgx.Tx) error {
				return q.QueryRow(ctx, fmt.Sprintf(`SELECT count(*) FROM (%s) AS r WHERE r.p = ANY ($1::bigint[])`, rows), missing).Scan(&n)
			}); err != nil {
				return 0, err
			}
			total += n
		}
		named = subtract(named, missing)
	}
	step := checkBatch
	if spec, ok := lookupKind(c.Kind); ok && spec.Shared {
		step = len(named) // one table, whatever the projects
	}
	for start := 0; start < len(named); start += max(step, 1) {
		chunk := named[start:min(start+max(step, 1), len(named))]
		relation, joinOn, err := objectRelation(c, chunk)
		if err != nil {
			return 0, err
		}
		var query string
		if c.Class == ClassArray {
			query = fmt.Sprintf(`SELECT count(DISTINCT r.rid) FROM (%s) AS r CROSS JOIN LATERAL unnest(r.v) AS e(el)
 WHERE r.p = ANY ($1::bigint[]) AND NOT EXISTS (SELECT 1 FROM (%s) AS o WHERE %s)`, rows, relation, strings.ReplaceAll(joinOn, "r.v", "e.el"))
		} else {
			query = fmt.Sprintf(`SELECT count(*) FROM (%s) AS r
 WHERE r.p = ANY ($1::bigint[]) AND r.v <> 0 AND NOT EXISTS (SELECT 1 FROM (%s) AS o WHERE %s)`, rows, relation, joinOn)
		}
		var n int64
		if err := readTx(ctx, pool, func(q pgx.Tx) error { return q.QueryRow(ctx, query, chunk).Scan(&n) }); err != nil {
			return 0, err
		}
		total += n
	}
	return total, nil
}

// missingProjects lists the projects of scopes that have no schema with the
// table of the agents (the test that the check always made).
func missingProjects(ctx context.Context, pool *pgxpool.Pool, scopes []int64) ([]int64, error) {
	names := make([]string, len(scopes))
	for i, s := range scopes {
		name, err := tenantschema.LegacyNameInt(s)
		if err != nil {
			return nil, err
		}
		names[i] = name
	}
	var present []string
	err := readTx(ctx, pool, func(q pgx.Tx) error {
		rows, err := q.Query(ctx, `SELECT s FROM unnest($1::text[]) AS s WHERE to_regclass(s || '.applications') IS NOT NULL`, names)
		if err != nil {
			return err
		}
		present, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	if err != nil {
		return nil, err
	}
	have := map[string]bool{}
	for _, p := range present {
		have[p] = true
	}
	var missing []int64
	for i, s := range scopes {
		if !have[names[i]] {
			missing = append(missing, s)
		}
	}
	return missing, nil
}

// subtract is the numbers of all that are not in drop. Both are sorted.
func subtract(all, drop []int64) []int64 {
	gone := make(map[int64]bool, len(drop))
	for _, d := range drop {
		gone[d] = true
	}
	var out []int64
	for _, a := range all {
		if !gone[a] {
			out = append(out, a)
		}
	}
	return out
}

// inSharedTable says that the objects of the kind are in a shared table, so a
// project without a schema does not make their numbers orphans.
func (c *Column) inSharedTable() bool {
	k, ok := lookupKind(c.Kind)
	return ok && k.Shared
}

// guardColumn runs one column's questions. Strict (live == nil): the error ends
// the check. Live: a failure is looked at in the running database itself: no
// value in the column (or no such column or table) is fine and says nothing; a
// value in it makes the column NOT PROVEN for this release, never a refusal,
// since a later migration can create the table the numbers refer to and fill it.
// failed says that the column was not proven, and its count must not be used.
// targets are the tables of the column (nil: use none, so a failure stays NOT
// PROVEN).
func guardColumn(ctx context.Context, pool *pgxpool.Pool, live *liveRun, c *Column, fn func(context.Context) error, targets []string) (failed bool, err error) {
	runErr := fn(ctx)
	if runErr == nil {
		return false, nil
	}
	if live == nil {
		return true, runErr
	}
	if ctx.Err() != nil {
		return true, ctx.Err()
	}
	live.recordFailure(ctx, pool, c, runErr, targets)
	return true, nil
}

// recordFailure says in NotProven that a column could not be read, when it holds
// a value.
func (l *liveRun) recordFailure(ctx context.Context, pool *pgxpool.Pool, c *Column, runErr error, targets []string) {
	if holdsValue(ctx, pool, c, targets) {
		l.NotProven = append(l.NotProven, fmt.Sprintf("%s: not checked, a table or column that this release adds is not in the running database yet, and the column holds values (%s)", c.Key(), shortPgReason(runErr)))
	}
}

// holdsValue says whether the column has a non-null, non-zero value in any of the
// tables. A table or column that is not there holds none. Any failure of the
// question is answered "yes": it must not hide a value.
func holdsValue(ctx context.Context, pool *pgxpool.Pool, c *Column, tables []string) bool {
	if len(tables) == 0 {
		return true
	}
	for start := 0; start < len(tables); start += checkBatch {
		chunk := tables[start:min(start+checkBatch, len(tables))]
		has := true
		if err := readTx(ctx, pool, func(tx pgx.Tx) error {
			has = holdsValueIn(ctx, tx, c, chunk)
			return nil
		}); err != nil {
			return true
		}
		if has {
			return true
		}
	}
	return false
}

func holdsValueIn(ctx context.Context, tx pgx.Tx, c *Column, tables []string) bool {
	ident := pgx.Identifier{c.Column}.Sanitize()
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
