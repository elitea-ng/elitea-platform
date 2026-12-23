package guidswitch

import (
	"context"
	"errors"
	"fmt"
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

func tableExists(ctx context.Context, tx pgx.Tx, qualified string) (bool, error) {
	var exists bool
	err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, qualified).Scan(&exists)
	return exists, err
}

func projectSchema(n int64) (string, error) { return tenantschema.NameInt(n) }

/* ── map ───────────────────────────────────────────────────────────────── */

type mapStep struct{}

func (mapStep) Name() string { return "map" }

func (mapStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := projectNumbers(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	units := []Unit{{Key: "shared", Group: groupShared, Run: mapShared}}
	for _, n := range projects {
		units = append(units, Unit{Key: projectKey(n), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return mapProject(ctx, tx, n)
		}})
	}
	return units, nil
}

func mapShared(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
	detail := map[string]any{}
	tag, err := tx.Exec(ctx, `INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid) SELECT 'project', id, id, uuid FROM centry.project ON CONFLICT DO NOTHING`)
	if err != nil {
		return nil, fmt.Errorf("map the projects: %w", err)
	}
	detail["projects"] = tag.RowsAffected()
	if exists, err := tableExists(ctx, tx, sharedTeamTable); err != nil {
		return nil, err
	} else if exists {
		tag, err = tx.Exec(ctx, `INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid) SELECT 'agent_team', project_id, id, uuid FROM elitea_chat.agent_teams ON CONFLICT DO NOTHING`)
		if err != nil {
			return nil, fmt.Errorf("map the teams: %w", err)
		}
		detail["agent_team"] = tag.RowsAffected()
	}
	return detail, nil
}

func mapProject(ctx context.Context, tx pgx.Tx, n int64) (map[string]any, error) {
	schema, err := projectSchema(n)
	if err != nil {
		return nil, err
	}
	detail := map[string]any{}
	for table, kind := range tenantObjectTables {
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

/* ── drop ──────────────────────────────────────────────────────────────── */

type dropStep struct{}

func (dropStep) Name() string { return "drop" }

func (dropStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	return tableUnits(ctx, env, retypes,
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
	for _, c := range t.Columns {
		if retypes(c) {
			names = append(names, c.Column)
		}
	}
	n, err := captureAndDrop(ctx, tx, schema, t.Name, names)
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
		return restoreScope(ctx, tx, env, `NOT (`+tenantschema.SQLIsSchema("schema_name")+`)`, nil)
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
			from, err := tenantschema.QuoteInt(n)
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
