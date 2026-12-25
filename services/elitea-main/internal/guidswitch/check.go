package guidswitch

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// Check reads the database and the list and reports what would stop the
// switch, and how many numbers have no object. It changes nothing: the data
// is read in a read-only transaction.
func Check(ctx context.Context, pool *pgxpool.Pool, rawList []byte, rules Rules) (Report, error) {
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
			n, err := countSharedOrphans(ctx, tx, t, c)
			if err != nil {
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
			for _, n := range projects {
				schema, err := projectSchema(n)
				if err != nil {
					return report, err
				}
				if exists, err := tableExists(ctx, tx, t.Qualified(schema)); err != nil {
					return report, err
				} else if !exists {
					continue
				}
				count, err := countOrphans(ctx, tx, t.Qualified(schema), c, n, "")
				if err != nil {
					return report, fmt.Errorf("check %s in project %d: %w", c.Key(), n, err)
				}
				total += count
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
				n, err := countComposed(ctx, tx, t, c, projects)
				if err != nil {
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
