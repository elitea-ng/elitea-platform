package guidswitch

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

const (
	groupShared  = 0
	groupProject = 1
)

func projectKey(n int64) string { return fmt.Sprintf("project:%d", n) }

func tableExists(ctx context.Context, tx rowQuerier, qualified string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, qualified).Scan(&exists)
	return exists, err
}

func projectSchema(n int64) (string, error) { return tenantschema.LegacyNameInt(n) }

/* ── map ───────────────────────────────────────────────────────────────── */

type mapStep struct{}

func (mapStep) Name() string { return "map" }

func (mapStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := projectNumbers(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	units := []Unit{{Key: "shared", Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return mapShared(ctx, tx, env.Plan)
	}}}
	for _, n := range projects {
		units = append(units, Unit{Key: projectKey(n), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return mapProject(ctx, tx, env.Plan, n)
		}})
	}
	// The versions of the listings need the twins of every project in the map.
	units = append(units, Unit{Key: "marketplace", Group: groupProject + 1, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return mapMarketplace(ctx, tx, env.Options.PublicProject)
	}})
	units = append(units, Unit{Key: "participants that are gone", Group: groupProject + 1, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return mapGoneParticipants(ctx, tx, env.Plan, nil, true)
	}})
	for _, n := range projects {
		units = append(units, Unit{Key: "participants that are gone:" + projectKey(n), Group: groupProject + 1, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return mapGoneParticipants(ctx, tx, env.Plan, []int64{n}, false)
		}})
	}
	return units, nil
}

func mapShared(ctx context.Context, tx pgx.Tx, plan *Plan) (map[string]any, error) {
	detail := map[string]any{}
	for _, k := range kindTable {
		if !k.Shared || !k.InMap || k.Parent != "" {
			continue
		}
		if k.Optional {
			if exists, err := tableExists(ctx, tx, k.Table); err != nil {
				return nil, err
			} else if !exists {
				continue
			}
		}
		// The project of the row: the number itself for a project, the project
		// column of a shared table of a kind that has projects, else 0.
		projectExpr := "0"
		switch {
		case k.SelfScoped:
			projectExpr = "id"
		case k.ProjectColumn != "":
			projectExpr = pgx.Identifier{k.ProjectColumn}.Sanitize()
		}
		// A GUID that another object has already is an error, not a row to leave out:
		// every column that names this row would lose it without a word.
		tag, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid) SELECT $1, %s, id, %s FROM %s ON CONFLICT (kind, project_id, old_id) DO NOTHING`, projectExpr, pgx.Identifier{guidColumnOf(k.Name)}.Sanitize(), k.Table), k.Name)
		if err != nil {
			return nil, fmt.Errorf("map the kind %s: %w", k.Name, err)
		}
		// The detail keeps the names of the first switch: "projects" and "agent_team".
		name := k.Name
		if k.SelfScoped {
			name = "projects"
		}
		detail[name] = tag.RowsAffected()
	}
	if err := mapDeletedPeople(ctx, tx, plan.Shared, "", detail); err != nil {
		return nil, err
	}
	deleted, err := mapDeletedNotifications(ctx, tx)
	if err != nil {
		return nil, err
	}
	if deleted > 0 {
		detail["deleted notifications"] = deleted
	}
	// The project of the rows that have no project column, read now, while no
	// column is converted.
	for _, via := range distinctVias(plan) {
		if exists, err := tableExists(ctx, tx, via.Table); err != nil {
			return nil, err
		} else if !exists {
			continue
		}
		tag, err := tx.Exec(ctx, `
INSERT INTO elitea_switch.scope_snapshot (name, k, project)
SELECT $1, k, project
  FROM (SELECT k::text, project::bigint FROM (`+via.Snapshot+`) AS snapshot(k, project)) AS rows
 WHERE k IS NOT NULL AND project IS NOT NULL
ON CONFLICT DO NOTHING`, via.Name)
		if err != nil {
			return nil, fmt.Errorf("read the projects of %s: %w", via.Name, err)
		}
		detail["scope "+via.Name] = tag.RowsAffected()
	}
	return detail, nil
}

// distinctVias lists the snapshots that the columns of the plan need, once each.
func distinctVias(plan *Plan) []ScopeVia {
	byName := map[string]ScopeVia{}
	for _, t := range plan.Shared {
		for _, c := range t.Columns {
			if c.ScopeVia != nil {
				byName[c.ScopeVia.Name] = *c.ScopeVia
			}
		}
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]ScopeVia, 0, len(names))
	for _, name := range names {
		out = append(out, byName[name])
	}
	return out
}

func mapProject(ctx context.Context, tx pgx.Tx, plan *Plan, n int64) (map[string]any, error) {
	schema, err := projectSchema(n)
	if err != nil {
		return nil, err
	}
	detail := map[string]any{}
	for _, k := range kindTable {
		if !k.Shared && !k.InMap && k.Parent == "" && k.KeepSeq {
			if err := numberRows(ctx, tx, k, schema); err != nil {
				return nil, fmt.Errorf("number the rows of %s of project %d: %w", k.Table, n, err)
			}
		}
		if k.Shared || !k.InMap || k.Parent != "" {
			continue
		}
		table, kind := k.Table, k.Name
		qualified := pgx.Identifier{schema, table}.Sanitize()
		if exists, err := tableExists(ctx, tx, qualified); err != nil {
			return nil, err
		} else if !exists {
			continue
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid) SELECT $1, $2, id, uuid FROM %s ON CONFLICT DO NOTHING`, qualified), kind, n)
		if err != nil {
			return nil, fmt.Errorf("map %s of project %d: %w", table, n, err)
		}
		detail[kind] = tag.RowsAffected()
	}
	deleted, err := mapDeletedChats(ctx, tx, schema, n)
	if err != nil {
		return nil, err
	}
	if deleted > 0 {
		detail["deleted chats"] = deleted
	}
	if err := mapDeletedEvaluationObjects(ctx, tx, schema, n, detail); err != nil {
		return nil, err
	}
	if err := mapDeletedPeople(ctx, tx, plan.Project, schema, detail); err != nil {
		return nil, err
	}
	return detail, nil
}

/* ── the units of the later steps ──────────────────────────────────────── */

// tableUnits makes one unit for each shared table that has columns for the
// filter, and one for each project.
func tableUnits(ctx context.Context, env *Env, want func(*Column) bool,
	shared func(ctx context.Context, tx pgx.Tx, t *Table) (map[string]any, error),
	project func(ctx context.Context, tx pgx.Tx, n int64, schema string, tables []*Table) (map[string]any, error)) ([]Unit, error) {
	var units []Unit
	// Each shared table is a group of its own: the units run one after the other,
	// because they drop and add foreign keys that other shared tables hold.
	group := 0
	for _, t := range env.Plan.Shared {
		if !hasColumn(t, want) {
			continue
		}
		units = append(units, Unit{Key: "shared:" + t.Schema + "." + t.Name, Group: group, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return shared(ctx, tx, t)
		}})
		group++
	}
	var tables []*Table
	for _, t := range env.Plan.Project {
		if hasColumn(t, want) {
			tables = append(tables, t)
		}
	}
	if len(tables) == 0 {
		return units, nil
	}
	projects, err := projectNumbers(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		units = append(units, Unit{Key: projectKey(n), Group: group, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return project(ctx, tx, n, schema, tables)
		}})
	}
	return units, nil
}

func hasColumn(t *Table, want func(*Column) bool) bool {
	for _, c := range t.Columns {
		if want(c) {
			return true
		}
	}
	return false
}

func retypes(c *Column) bool { return c.Class == ClassScalar || c.Class == ClassArray }

// holdsDefinitions says that the checks, keys, indexes and views on the column are
// taken away before it changes and put back after. A column whose type changes
// has them, and so has a text column that gets a GUID where it held a number: a
// check that tests for digits would refuse the new value.
func holdsDefinitions(c *Column) bool { return retypes(c) || c.Class == ClassText }

/* ── drop ──────────────────────────────────────────────────────────────── */

type dropStep struct{}

func (dropStep) Name() string { return "drop" }

func (dropStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	return tableUnits(ctx, env, holdsDefinitions,
		func(ctx context.Context, tx pgx.Tx, t *Table) (map[string]any, error) {
			return dropTable(ctx, tx, t.Schema, t)
		},
		func(ctx context.Context, tx pgx.Tx, n int64, schema string, tables []*Table) (map[string]any, error) {
			total := 0
			for _, t := range tables {
				d, err := dropTable(ctx, tx, schema, t)
				if err != nil {
					return nil, err
				}
				total += d["dropped"].(int)
			}
			return map[string]any{"dropped": total}, nil
		})
}

func dropTable(ctx context.Context, tx pgx.Tx, schema string, t *Table) (map[string]any, error) {
	if exists, err := tableExists(ctx, tx, t.Qualified(schema)); err != nil || !exists {
		return map[string]any{"dropped": 0}, err
	}
	var names []string
	ownGUID := ""
	for _, c := range t.Columns {
		if holdsDefinitions(c) {
			names = append(names, c.Column)
		}
		if c.Own {
			ownGUID = guidColumnOf(c.Kind)
		}
	}
	n, err := captureAndDrop(ctx, tx, schema, t.Name, names, ownGUID)
	return map[string]any{"dropped": n}, err
}

/* ── restore ───────────────────────────────────────────────────────────── */

type restoreStep struct{}

func (restoreStep) Name() string { return "restore" }

func (restoreStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	// Three groups: the shared definitions, then each project's own, then the
	// foreign keys from a project to a shared table. The last ones take a lock on
	// the shared table, so they run one after the other.
	units := []Unit{{Key: "shared", Group: 0, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
		return restoreScope(ctx, tx, env, `NOT (`+tenantschema.SQLIsAnySchema("schema_name")+`)`, nil)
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
		units = append(units, Unit{Key: projectKey(n), Group: 1, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return restoreScope(ctx, tx, env, `schema_name = $1 AND NOT cross_schema`, []any{schema})
		}})
		units = append(units, Unit{Key: "cross:" + projectKey(n), Group: 2 + int(n), Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return restoreScope(ctx, tx, env, `schema_name = $1 AND cross_schema`, []any{schema})
		}})
	}
	return units, nil
}

// notRestorable are the errors of a definition that computes with digits.
var notRestorable = map[string]bool{
	"42883": true, // undefined function or operator
	"42804": true, // datatype mismatch
	"42725": true, // ambiguous function
	"42846": true, // cannot coerce
	"42P17": true, // invalid object definition
}

func restoreScope(ctx context.Context, tx pgx.Tx, env *Env, where string, args []any) (map[string]any, error) {
	rows, err := tx.Query(ctx, `SELECT id, kind, schema_name, table_name, name, ddl FROM elitea_switch.saved
 WHERE restored_at IS NULL AND `+where+` ORDER BY rank, id`, args...)
	if err != nil {
		return nil, err
	}
	type item struct {
		id                             int64
		kind, schema, table, name, ddl string
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (item, error) {
		var i item
		err := row.Scan(&i.id, &i.kind, &i.schema, &i.table, &i.name, &i.ddl)
		return i, err
	})
	if err != nil {
		return nil, err
	}
	restored, unrestorable := 0, 0
	for _, i := range items {
		ddl := i.ddl
		if replacement, ok := env.Options.Replacements[i.kind+":"+i.table+":"+i.name]; ok {
			ddl = strings.ReplaceAll(replacement, "{schema}", pgx.Identifier{i.schema}.Sanitize())
		}
		if _, err := tx.Exec(ctx, "SAVEPOINT restore_one"); err != nil {
			return nil, err
		}
		_, err := tx.Exec(ctx, ddl)
		var pgErr *pgconn.PgError
		if err != nil && i.kind == "check" && errors.As(err, &pgErr) && notRestorable[pgErr.Code] {
			if _, ok := env.Options.Replacements[i.kind+":"+i.table+":"+i.name]; !ok {
				// A check that says "the id is positive" has a GUID counterpart:
				// "the id is not the empty GUID".
				if _, rerr := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT restore_one"); rerr != nil {
					return nil, rerr
				}
				if rewritten, changed, rerr := positiveChecks(ctx, tx, i.schema, i.table, ddl); rerr != nil {
					return nil, rerr
				} else if changed {
					ddl = rewritten
					_, err = tx.Exec(ctx, ddl)
				}
			}
		}
		switch {
		case err == nil:
			if _, err := tx.Exec(ctx, "RELEASE SAVEPOINT restore_one"); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `UPDATE elitea_switch.saved SET restored_at = clock_timestamp(), error = NULL WHERE id = $1`, i.id); err != nil {
				return nil, err
			}
			restored++
		case i.kind != "fk" && errors.As(err, &pgErr) && notRestorable[pgErr.Code]:
			if _, err := tx.Exec(ctx, "ROLLBACK TO SAVEPOINT restore_one"); err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, `UPDATE elitea_switch.saved SET error = $2 WHERE id = $1`, i.id, pgErr.Message); err != nil {
				return nil, err
			}
			unrestorable++
		default:
			return nil, fmt.Errorf("create %s %s again: %w", i.kind, i.name, err)
		}
	}
	return map[string]any{"restored": restored, "needs_new_definition": unrestorable}, nil
}

/* ── rename ────────────────────────────────────────────────────────────── */

type renameStep struct{}

func (renameStep) Name() string { return "rename" }

func (renameStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := projectNumbers(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, n := range projects {
		units = append(units, Unit{Key: projectKey(n), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			var guid string
			if err := tx.QueryRow(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = $1 AND old_id = $1`, n).Scan(&guid); err != nil {
				return nil, fmt.Errorf("the GUID of project %d: %w", n, err)
			}
			to, err := tenantschema.GUIDName(guid)
			if err != nil {
				return nil, err
			}
			from, err := tenantschema.LegacyQuoteInt(n)
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(ctx, fmt.Sprintf(`ALTER SCHEMA %s RENAME TO %s`, from, pgx.Identifier{to}.Sanitize())); err != nil {
				return nil, err
			}
			return map[string]any{"schema": to}, nil
		}})
	}
	return units, nil
}

// nilGUID is what the number 0 becomes where the column cannot hold NULL: "no
// object" (the definitions of a run that names no agent, the platform).
const nilGUID = `'00000000-0000-0000-0000-000000000000'::uuid`

var comparisonWithNumber = regexp.MustCompile(`\b([a-z_][a-z0-9_]*) *(>=|<=|<>|!=|>|<|=) *(-?[0-9]+)\b`)

// positiveChecks rewrites the comparisons of a check definition that name a
// column that is a GUID now and a whole number: "the id is positive" becomes
// "the id is not the empty GUID", a bound that no GUID can break (an upper limit,
// "not negative") becomes true, and "is 0" becomes "is the empty GUID" (the
// column cannot be NULL) or "is NULL" (it can). A check passes a NULL, and so
// do the new forms. Anything else is left, so a check that computes with
// digits in another way still stops the run and needs a replacement from
// Options.Replacements.
func positiveChecks(ctx context.Context, tx pgx.Tx, schema, table, ddl string) (string, bool, error) {
	rows, err := tx.Query(ctx, `SELECT attname, attnotnull FROM pg_attribute WHERE attrelid = $1::regclass AND atttypid = 'uuid'::regtype AND NOT attisdropped`,
		pgx.Identifier{schema, table}.Sanitize())
	if err != nil {
		return "", false, err
	}
	notNull := map[string]bool{}
	for rows.Next() {
		var name string
		var flag bool
		if err := rows.Scan(&name, &flag); err != nil {
			rows.Close()
			return "", false, err
		}
		notNull[name] = flag
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	out := rewriteComparisons(ddl, notNull)
	return out, out != ddl, nil
}

// rewriteComparisons is the text part of positiveChecks. notNull has the uuid
// columns of the table, and whether each is NOT NULL.
func rewriteComparisons(ddl string, notNull map[string]bool) string {
	return comparisonWithNumber.ReplaceAllStringFunc(ddl, func(match string) string {
		parts := comparisonWithNumber.FindStringSubmatch(match)
		column, op, number := parts[1], parts[2], parts[3]
		flag, isGUID := notNull[column]
		if !isGUID {
			return match
		}
		const always = "(%[1]s IS NULL OR %[1]s IS NOT NULL)"
		switch {
		case (op == ">" && number == "0") || (op == ">=" && number == "1") || ((op == "<>" || op == "!=") && number == "0"):
			return column + " <> " + nilGUID
		case op == "=" && number == "0" && flag:
			return column + " = " + nilGUID
		case op == "=" && number == "0":
			return column + " IS NULL"
		case (op == "<=" && number == "0") || (op == "<" && number == "1"):
			// "not an object" as a limit: no GUID is the empty one, or the value is empty.
			if flag {
				return column + " = " + nilGUID
			}
			return column + " IS NULL"
		case op == ">=" && number == "0":
			return fmt.Sprintf(always, column)
		case (op == "<=" || op == "<") && isUpperBound(number):
			return fmt.Sprintf(always, column)
		}
		return match
	})
}

// isUpperBound says that a number is a limit on the size of an id (a bound such
// as 2147483647), and not a small number that means "no object".
func isUpperBound(number string) bool {
	n, err := strconv.ParseInt(number, 10, 64)
	return err == nil && n >= 1<<20
}
