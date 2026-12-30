package guidswitch

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// orphansStep removes the rows of the shared tables that name an object which is
// gone (on_deleted remove-row), together with the rows that belong to them.
//
// It runs before drop, while every foreign key is still in place: the keys say
// which rows belong to a row that goes. The record of a run that used a deleted
// agent, for example, names the stored definition of that agent, and the
// definition cannot go before the record. After drop some of these keys are
// missing, and the rows that they tie would stay behind and stop restore.
type orphansStep struct{}

func (orphansStep) Name() string { return "orphans" }

func removesRows(c *Column) bool {
	return c.Class == ClassScalar && !c.Own && c.OnDeleted == OnRemoveRow
}

func (orphansStep) Units(_ context.Context, env *Env) ([]Unit, error) {
	var units []Unit
	for _, t := range env.Plan.Shared {
		if !hasColumn(t, removesRows) {
			continue
		}
		// One after the other: a unit also removes rows of other shared tables.
		units = append(units, Unit{Key: "shared:" + t.Schema + "." + t.Name, Group: len(units), Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return removeOrphans(ctx, tx, t)
		}})
	}
	return units, nil
}

func removeOrphans(ctx context.Context, tx pgx.Tx, t *Table) (map[string]any, error) {
	detail := map[string]any{}
	qualified := t.Qualified(t.Schema)
	if exists, err := tableExists(ctx, tx, qualified); err != nil || !exists {
		return detail, err
	}
	sc := sqlCtx{shared: true}
	for _, c := range t.Columns {
		if !removesRows(c) {
			continue
		}
		var typeNow string
		var notNull bool
		err := tx.QueryRow(ctx, `SELECT COALESCE(max(format_type(atttypid, atttypmod)), ''), COALESCE(bool_or(attnotnull), false)
  FROM pg_attribute WHERE attrelid = $1::regclass AND attname = $2 AND NOT attisdropped`, qualified, c.Column).Scan(&typeNow, &notNull)
		if err != nil {
			return nil, fmt.Errorf("read the type of %s.%s: %w", qualified, c.Column, err)
		}
		if typeNow == "" || typeNow == convertedType(c.Type) {
			continue // convert names a missing column
		}
		removed, err := removeRows(ctx, tx, qualified, c.orphanSQL(sc, notNull))
		if err != nil {
			return nil, fmt.Errorf("remove the rows of %s whose %s names no object: %w", qualified, c.Column, err)
		}
		for table, n := range removed {
			key := c.Column + " rows removed"
			if table != qualified {
				key += " in " + table
			}
			detail[key] = n
		}
	}
	return detail, nil
}

// orphanSQL is the condition for a row whose number names no object.
func (c *Column) orphanSQL(sc sqlCtx, notNull bool) string {
	ident := pgx.Identifier{c.Column}.Sanitize()
	if c.Class == ClassArray {
		return fmt.Sprintf(`%[1]s IS NOT NULL AND EXISTS (SELECT 1 FROM unnest(%[1]s) AS element WHERE %[2]s IS NULL)`,
			ident, c.guidSQL(sc, "element"))
	}
	// 0 is "no object" (the platform, all versions): it becomes NULL and is not
	// a number without an object.
	cond := fmt.Sprintf(`%[1]s IS NOT NULL AND %[1]s <> 0 AND %[2]s IS NULL`, ident, c.guidSQL(sc, ident))
	if c.namesPeopleForGood(notNull) {
		cond += ` AND ` + deletedPersonSQL(ident) + ` IS NULL`
	}
	return cond
}

// removeRows deletes the rows of a shared table that meet the condition, and
// first the rows of other shared tables that would keep them. It returns the
// number of rows removed for each table.
func removeRows(ctx context.Context, tx pgx.Tx, qualified, cond string) (map[string]int64, error) {
	rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT ctid::text FROM %s WHERE %s`, qualified, cond))
	if err != nil {
		return nil, err
	}
	places, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	removed := map[string]int64{}
	if len(places) == 0 {
		return removed, nil
	}
	if err := removeDependents(ctx, tx, qualified, places, []string{qualified}, removed); err != nil {
		return nil, err
	}
	tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE %s`, qualified, cond))
	if err != nil {
		return nil, err
	}
	removed[qualified] += tag.RowsAffected()
	return removed, nil
}

// dependent is a foreign key of another shared table to a table.
type dependent struct {
	table         string
	columns, keys []string
	// owned: a column of the key cannot be NULL, so the row belongs to the row it
	// names and goes with it. Otherwise the row stays, and the reference is emptied.
	owned bool
}

// dependentsSQL reads the foreign keys from one shared table to another. A key
// with ON DELETE SET NULL or SET DEFAULT settles itself. A key with CASCADE is
// here because the rows that it removes can be held by a third table. The rows
// of a project's own tables are never removed by this.
const dependentsSQL = `
SELECT cn.nspname AS child_schema, c.relname AS child_table, pn.nspname AS parent_schema, p.relname AS parent_table,
       ARRAY(SELECT quote_ident(a.attname) FROM unnest(k.conkey) WITH ORDINALITY AS x(n, o) JOIN pg_attribute AS a ON a.attrelid = k.conrelid AND a.attnum = x.n ORDER BY x.o) AS child_columns,
       ARRAY(SELECT quote_ident(a.attname) FROM unnest(k.confkey) WITH ORDINALITY AS x(n, o) JOIN pg_attribute AS a ON a.attrelid = k.confrelid AND a.attnum = x.n ORDER BY x.o) AS parent_columns,
       EXISTS (SELECT 1 FROM pg_attribute AS a WHERE a.attrelid = k.conrelid AND a.attnum = ANY (k.conkey) AND a.attnotnull) AS owned
  FROM pg_constraint AS k
  JOIN pg_class AS c ON c.oid = k.conrelid JOIN pg_namespace AS cn ON cn.oid = c.relnamespace
  JOIN pg_class AS p ON p.oid = k.confrelid JOIN pg_namespace AS pn ON pn.oid = p.relnamespace
 WHERE k.contype = 'f' AND k.confdeltype IN ('a', 'r', 'c') AND k.conrelid <> k.confrelid
   AND c.relkind = 'r' AND p.relkind = 'r'
   AND cn.nspname !~ '` + projectSchemaPattern + `' AND pn.nspname !~ '` + projectSchemaPattern + `'`

func dependentsOf(ctx context.Context, tx pgx.Tx, qualified string) ([]dependent, error) {
	rows, err := tx.Query(ctx, `SELECT child_schema, child_table, child_columns, parent_columns, owned FROM (`+dependentsSQL+` AND k.confrelid = $1::regclass) AS d ORDER BY 1, 2, 3`, qualified)
	if err != nil {
		return nil, fmt.Errorf("read the keys to %s: %w", qualified, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (dependent, error) {
		var d dependent
		var schema, table string
		err := row.Scan(&schema, &table, &d.columns, &d.keys, &d.owned)
		d.table = pgx.Identifier{schema, table}.Sanitize()
		return d, err
	})
}

// removeDependents settles the rows that name the given rows of a table. The
// places are the ctids of these rows: nobody else writes during the window, and
// a row keeps its ctid until it is changed.
func removeDependents(ctx context.Context, tx pgx.Tx, qualified string, places, path []string, removed map[string]int64) error {
	dependents, err := dependentsOf(ctx, tx, qualified)
	if err != nil {
		return err
	}
	for _, d := range dependents {
		if slices.Contains(path, d.table) {
			continue
		}
		on := make([]string, len(d.columns))
		for i := range d.columns {
			on[i] = fmt.Sprintf("held.%s = gone.%s", d.columns[i], d.keys[i])
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`SELECT DISTINCT held.ctid::text FROM %s AS held JOIN %s AS gone ON %s WHERE gone.ctid = ANY ($1::text[]::tid[])`,
			d.table, qualified, strings.Join(on, " AND ")), places)
		if err != nil {
			return fmt.Errorf("find the rows of %s: %w", d.table, err)
		}
		held, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("find the rows of %s: %w", d.table, err)
		}
		if len(held) == 0 {
			continue
		}
		if !d.owned {
			if _, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET %s = NULL WHERE ctid = ANY ($1::text[]::tid[])`,
				d.table, strings.Join(d.columns, " = NULL, ")), held); err != nil {
				return fmt.Errorf("empty the reference in %s: %w", d.table, err)
			}
			continue
		}
		if err := removeDependents(ctx, tx, d.table, held, append(slices.Clone(path), d.table), removed); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, fmt.Sprintf(`DELETE FROM %s WHERE ctid = ANY ($1::text[]::tid[])`, d.table), held)
		if err != nil {
			return fmt.Errorf("remove the rows of %s: %w", d.table, err)
		}
		removed[d.table] += tag.RowsAffected()
	}
	return nil
}
