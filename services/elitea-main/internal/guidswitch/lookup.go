package guidswitch

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// The kinds that are not in the map (epic #4672, story #4679).
//
// A chat message, a message item, a trace step, a canvas version and a context
// frame are too many for the map of old numbers and for the CSV file, and
// nothing outside the database quotes their numbers. A column that refers to one
// of them is converted through the table of the object itself: the row whose
// number it holds has the GUID.
//
//   - The step "map" sees that seq holds the number of every row (KeepSeq) and
//     has its index. The primary key is dropped later, the index of seq is not.
//   - Before the table of the object is converted, the row has the GUID in uuid.
//   - After it, the row has the GUID in id.
//
// So the tables of a project may be converted in any order. A column that refers
// to its own table (the message that a message answers) cannot read that table
// while ALTER TABLE rewrites it: the pairs that it needs are copied to a table of
// this unit first, and dropped with it.
//
// ALTER COLUMN TYPE allows no join, so the lookup is a function, one index probe
// for each row, and no row is held in the memory of the command.

// unmappedKind gives the kind of a column whose objects are not in the map.
func (c *Column) unmappedKind() (KindSpec, bool) {
	if c.Kind == "" || c.KindExpr != "" {
		return KindSpec{}, false
	}
	k, ok := lookupKind(c.Kind)
	return k, ok && !k.InMap && k.Parent == ""
}

func unitLookupName(kind string, project int64) string {
	return pgx.Identifier{"elitea_switch", fmt.Sprintf("guid_of_%s_%d", kind, project)}.Sanitize()
}

func unitPairsName(kind string, project int64) string {
	return pgx.Identifier{"elitea_switch", fmt.Sprintf("pairs_of_%s_%d", kind, project)}.Sanitize()
}

// guidSQL is the SQL for the GUID of the number that the expression old holds.
func (c *Column) guidSQL(sc sqlCtx, old string) string {
	if k, ok := c.unmappedKind(); ok {
		if sc.shared {
			return fmt.Sprintf(`elitea_switch.guid_in_table(%s, '%s', '%s', %s)`, c.scopeSQL(sc, old), k.Table, guidColumnOf(k.Name), old)
		}
		return fmt.Sprintf(`%s(%s)`, unitLookupName(k.Name, sc.project), old)
	}
	return fmt.Sprintf(`elitea_switch.guid_of(%s, %s, %s)`, c.kindSQL(), c.scopeSQL(sc, old), old)
}

// guidsSQL is guidSQL for a column that holds a list of numbers. The order of the
// list stays, and a number that names no object is not in the result.
func (c *Column) guidsSQL(sc sqlCtx, old string) string {
	if k, ok := c.unmappedKind(); ok {
		scope, table := fmt.Sprintf("%d", sc.project), k.Table
		if sc.shared {
			scope = c.scopeSQL(sc, "0::bigint")
		}
		return fmt.Sprintf(`elitea_switch.guids_in_table(%s, '%s', '%s', %s)`, scope, table, guidColumnOf(k.Name), old)
	}
	// A list of projects: guids_of reads the project of each element from the
	// element itself.
	return fmt.Sprintf(`elitea_switch.guids_of(%s, %s, %s)`, c.kindSQL(), c.scopeSQL(sc, "0::bigint"), old)
}

// prepareLookups makes the lookup functions that the columns of a project table
// need, and returns the statements that take them away when the table is done.
func prepareLookups(ctx context.Context, tx pgx.Tx, t *Table, sc sqlCtx) ([]string, error) {
	if sc.shared {
		return nil, nil
	}
	var drop []string
	columns := map[string][]string{}
	kinds := map[string]KindSpec{}
	var order []string
	for _, c := range t.Columns {
		k, ok := c.unmappedKind()
		if !ok || c.Own || c.Class != ClassScalar {
			continue
		}
		if _, seen := kinds[k.Name]; !seen {
			order = append(order, k.Name)
		}
		kinds[k.Name] = k
		columns[k.Name] = append(columns[k.Name], c.Column)
	}
	for _, name := range order {
		k := kinds[name]
		source := pgx.Identifier{sc.schema, k.Table}.Sanitize()
		function := unitLookupName(name, sc.project)
		guid := pgx.Identifier{guidColumnOf(name)}.Sanitize()
		if exists, err := tableExists(ctx, tx, source); err != nil {
			return nil, err
		} else if !exists {
			// No table of the objects: every number names nothing.
			if _, err := tx.Exec(ctx, fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s(old bigint) RETURNS uuid LANGUAGE sql IMMUTABLE AS 'SELECT NULL::uuid'`, function)); err != nil {
				return nil, err
			}
			drop = append(drop, `DROP FUNCTION `+function+`(bigint)`)
			continue
		}
		converted, err := idIsGUID(ctx, tx, source)
		if err != nil {
			return nil, err
		}
		body := fmt.Sprintf(`SELECT %s FROM %s WHERE seq = $1`, guid, source)
		if converted {
			body = fmt.Sprintf(`SELECT id FROM %s WHERE seq = $1`, source)
		}
		if k.Table == t.Name && !converted {
			pairs := unitPairsName(name, sc.project)
			var refers []string
			for _, column := range columns[name] {
				refers = append(refers, fmt.Sprintf(`SELECT %s::bigint AS old_id FROM %s WHERE %[1]s IS NOT NULL`, pgx.Identifier{column}.Sanitize(), source))
			}
			for _, statement := range []string{
				`DROP TABLE IF EXISTS ` + pairs,
				fmt.Sprintf(`CREATE UNLOGGED TABLE %s AS SELECT o.seq AS old_id, o.%s AS guid FROM %s AS o WHERE o.seq IN (SELECT old_id FROM (%s) AS r)`,
					pairs, guid, source, strings.Join(refers, " UNION ")),
				`ALTER TABLE ` + pairs + ` ADD PRIMARY KEY (old_id)`,
				`ANALYZE ` + pairs,
			} {
				if _, err := tx.Exec(ctx, statement); err != nil {
					return nil, fmt.Errorf("copy the numbers that %s refers to: %w", source, err)
				}
			}
			body = fmt.Sprintf(`SELECT guid FROM %s WHERE old_id = $1`, pairs)
			drop = append(drop, `DROP TABLE `+pairs)
		}
		if _, err := tx.Exec(ctx, fmt.Sprintf(`CREATE OR REPLACE FUNCTION %s(old bigint) RETURNS uuid LANGUAGE sql STABLE PARALLEL SAFE AS $lookup$ %s $lookup$`, function, body)); err != nil {
			return nil, fmt.Errorf("make the lookup of %s: %w", name, err)
		}
		drop = append(drop, `DROP FUNCTION `+function+`(bigint)`)
	}
	return drop, nil
}

// numberRows makes seq the number of every row of a kind that is not in the map,
// with an index, before anything looks a row up by it.
func numberRows(ctx context.Context, tx pgx.Tx, k KindSpec, schema string) error {
	qualified := pgx.Identifier{schema, k.Table}.Sanitize()
	if exists, err := tableExists(ctx, tx, qualified); err != nil || !exists {
		return err
	}
	if converted, err := idIsGUID(ctx, tx, qualified); err != nil || converted {
		return err
	}
	if err := keepSeq(ctx, tx, qualified, "id"); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s (seq)`, pgx.Identifier{k.Table + "_seq_key"}.Sanitize(), qualified))
	return err
}

// idIsGUID says that the id column of a table is a uuid already.
func idIsGUID(ctx context.Context, tx pgx.Tx, qualified string) (bool, error) {
	var converted bool
	err := tx.QueryRow(ctx, `SELECT atttypid = 'uuid'::regtype FROM pg_attribute WHERE attrelid = $1::regclass AND attname = 'id' AND NOT attisdropped`, qualified).Scan(&converted)
	return converted, err
}

// lookupDDL holds the lookups of a shared table: each row names its own project,
// so the table of the object is found by the row. Few rows use it (the links of
// shared chats).
const lookupDDL = `
CREATE OR REPLACE FUNCTION elitea_switch.guid_in_table(project bigint, tbl text, guid_column text, old bigint) RETURNS uuid
LANGUAGE plpgsql STABLE AS $lookup$
DECLARE
    rel  regclass := to_regclass(format('%I.%I', 'p_' || project, tbl));
    guid uuid;
    col  text := guid_column;
BEGIN
    IF rel IS NULL OR old IS NULL THEN
        RETURN NULL;
    END IF;
    IF (SELECT atttypid = 'uuid'::regtype FROM pg_attribute WHERE attrelid = rel AND attname = 'id' AND NOT attisdropped) THEN
        col := 'id';
    END IF;
    EXECUTE format('SELECT %I FROM %s WHERE seq = $1', col, rel) INTO guid USING old;
    RETURN guid;
END
$lookup$;
CREATE OR REPLACE FUNCTION elitea_switch.guids_in_table(project bigint, tbl text, guid_column text, old bigint[]) RETURNS uuid[]
LANGUAGE sql STABLE AS $lookup$
    SELECT CASE WHEN $4 IS NULL THEN NULL ELSE COALESCE(
        (SELECT array_agg(found.guid ORDER BY found.ord)
           FROM (SELECT u.ord, elitea_switch.guid_in_table($1, $2, $3, u.old_id) AS guid FROM unnest($4) WITH ORDINALITY AS u(old_id, ord)) AS found
          WHERE found.guid IS NOT NULL), '{}'::uuid[]) END
$lookup$;
`
