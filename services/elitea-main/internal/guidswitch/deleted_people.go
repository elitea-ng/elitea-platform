package guidswitch

import (
	"context"
	"fmt"
	"regexp"

	"github.com/jackc/pgx/v5"
)

// kindDeletedUser is the kind in the map of a person who is gone and whom a row
// must still name. It is apart from KindUser, so a column that can be empty
// still becomes empty for such a person.
const kindDeletedUser = "deleted_user"

// namesPeopleForGood says that a column names a person and has no way to say
// "nobody": it cannot be NULL. If a check of the table also refuses the number
// 0, the empty GUID is refused too, and the upgrade would stop at the row.
func (c *Column) namesPeopleForGood(notNull bool) bool {
	return notNull && c.Class == ClassScalar && c.Kind == KindUser && c.OnDeleted == OnSetEmpty
}

// deletedPersonSQL is the GUID of a person who is gone, or NULL.
func deletedPersonSQL(ident string) string {
	return fmt.Sprintf(`elitea_switch.guid_of('%s', 0::bigint, %s)`, kindDeletedUser, ident)
}

// tiedSQL and tied say the same of the definition of a check: it asks whether
// the column is filled, and compares that with other columns. "Either both the
// time and the person of the resume are there, or neither is" is such a check.
// A number that names no object, and the number 0 (the platform did it), are
// values for this check. If they became NULL, the row would break it, and
// restore would stop. So a filled column stays filled (keepsFilled).
const tiedSQL = `(pg_get_constraintdef(k.oid) ~ ('\m' || a.attname || ' IS NOT NULL\M')
  OR pg_get_constraintdef(k.oid) ~ ('\m' || a.attname || ' IS NULL\)+ = ')
  OR pg_get_constraintdef(k.oid) ~ (' = \(+' || a.attname || ' IS NULL\M'))`

func tied(definition, column string) bool {
	name := regexp.QuoteMeta(column)
	return regexp.MustCompile(`\b` + name + ` IS NOT NULL\b|\b` + name + ` IS NULL\)+ = | = \(+` + name + ` IS NULL\b`).MatchString(definition)
}

// savedChecks reads the checks of a table that the drop step took away.
func savedChecks(ctx context.Context, tx pgx.Tx, schema, table string) ([]string, error) {
	rows, err := tx.Query(ctx, `SELECT ddl FROM elitea_switch.saved WHERE kind = 'check' AND schema_name = $1 AND table_name = $2`, schema, table)
	if err != nil {
		return nil, fmt.Errorf("read the checks of %s.%s: %w", schema, table, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// keepsFilled says that the column can be NULL, but a check ties it to others.
func (c *Column) keepsFilled(notNull bool, checks []string) bool {
	if notNull || c.Class != ClassScalar || c.OnDeleted != OnSetEmpty {
		return false
	}
	for _, check := range checks {
		if tied(check, c.Column) {
			return true
		}
	}
	return false
}

// goneSQL is the GUID for a number that names no object in a column that stays
// filled. A person has the GUID of the map. Another object gets one that is made
// from its kind, project and number: it names nothing, as the number did, and
// two rows that named the same object still do.
func (c *Column) goneSQL(sc sqlCtx, ident string) string {
	if c.Kind == KindUser {
		return deletedPersonSQL(ident)
	}
	return fmt.Sprintf(`(CASE WHEN %[1]s <> 0 THEN md5(format('gone:%%s:%%s:%%s', %[2]s, %[3]s, %[1]s))::uuid END)`, ident, c.kindSQL(), c.scopeSQL(sc, ident))
}

// mapDeletedPeople (the map step) gives one GUID to every person who is gone and
// whom a column names that is NOT NULL and has the check "the id is positive", or
// that a check ties to other columns.
// The row keeps who did it as a name that belongs to nobody, and the old number
// is in the map.
func mapDeletedPeople(ctx context.Context, tx pgx.Tx, tables []*Table, schema string, detail map[string]any) error {
	var total int64
	for _, t := range tables {
		qualified := t.Qualified(schema)
		if exists, err := tableExists(ctx, tx, qualified); err != nil {
			return err
		} else if !exists {
			continue
		}
		for _, c := range t.Columns {
			if !c.namesPeopleForGood(true) {
				continue
			}
			var named bool
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_attribute AS a
                 JOIN pg_constraint AS k ON k.conrelid = a.attrelid AND k.contype = 'c' AND a.attnum = ANY (k.conkey)
                WHERE a.attrelid = $1::regclass AND a.attname = $2 AND NOT a.attisdropped
                  AND a.atttypid IN ('integer'::regtype, 'bigint'::regtype)
                  AND CASE WHEN a.attnotnull THEN pg_get_constraintdef(k.oid) ~ ('\m' || a.attname || ' > 0\M') ELSE `+tiedSQL+` END)`, qualified, c.Column).Scan(&named); err != nil {
				return fmt.Errorf("read the checks of %s.%s: %w", qualified, c.Column, err)
			}
			if !named {
				continue
			}
			ident := pgx.Identifier{c.Column}.Sanitize()
			tag, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT $1, 0, number, gen_random_uuid()
  FROM (SELECT DISTINCT %[1]s::bigint FROM %[2]s) AS named(number)
 WHERE number > 0 AND elitea_switch.guid_of('%[3]s', 0::bigint, number) IS NULL
ON CONFLICT (kind, project_id, old_id) DO NOTHING`, ident, qualified, KindUser), kindDeletedUser)
			if err != nil {
				return fmt.Errorf("map the deleted people that %s.%s names: %w", qualified, c.Column, err)
			}
			total += tag.RowsAffected()
		}
	}
	if total > 0 {
		detail["deleted people"] = total
	}
	return nil
}
