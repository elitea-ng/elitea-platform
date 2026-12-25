package guidswitch

import (
	"context"
	"fmt"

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

// mapDeletedPeople (the map step) gives one GUID to every person who is gone and
// whom a column names that is NOT NULL and has the check "the id is positive".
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
			var positive bool
			if err := tx.QueryRow(ctx, `
SELECT EXISTS (SELECT 1 FROM pg_attribute AS a
                 JOIN pg_constraint AS k ON k.conrelid = a.attrelid AND k.contype = 'c' AND a.attnum = ANY (k.conkey)
                WHERE a.attrelid = $1::regclass AND a.attname = $2 AND a.attnotnull AND NOT a.attisdropped
                  AND a.atttypid IN ('integer'::regtype, 'bigint'::regtype)
                  AND pg_get_constraintdef(k.oid) ~ ('\m' || a.attname || ' > 0\M'))`, qualified, c.Column).Scan(&positive); err != nil {
				return fmt.Errorf("read the checks of %s.%s: %w", qualified, c.Column, err)
			}
			if !positive {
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
