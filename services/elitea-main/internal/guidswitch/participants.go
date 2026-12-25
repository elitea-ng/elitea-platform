package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// mapGoneParticipants gives a GUID to every participant that a column still
// names and that has no row: the columns of runs, floor turns and context views
// have no foreign key. The rows depend on each other (the target of a routed local
// turn is one of the targets of its list, by position), so a number that names
// nothing becomes a GUID that names nothing, the same one everywhere, and no row or
// element is lost. It runs after the map of every project, while all columns
// still hold numbers.
func mapGoneParticipants(ctx context.Context, tx pgx.Tx, plan *Plan, projects []int64) (map[string]any, error) {
	var total int64
	add := func(t *Table, sc sqlCtx) error {
		qualified := t.Qualified(sc.schema)
		if exists, err := tableExists(ctx, tx, qualified); err != nil || !exists {
			return err
		}
		for _, c := range t.Columns {
			if c.Kind != KindParticipant || c.Own || c.Converted {
				continue
			}
			ident := pgx.Identifier{c.Column}.Sanitize()
			number, from := ident+"::bigint", ""
			switch c.Class {
			case ClassArray:
				number, from = "element::bigint", fmt.Sprintf(" CROSS JOIN LATERAL unnest(%s) AS element", ident)
			case ClassJSON:
				from = fmt.Sprintf(` CROSS JOIN LATERAL jsonb_path_query(%s, %s::jsonpath) AS found`, ident, quoteLiteral(c.Path.SQL()))
				number = `(found #>> '{}')::bigint`
			}
			tag, err := tx.Exec(ctx, fmt.Sprintf(`
INSERT INTO elitea_switch.guid_map (kind, project_id, old_id, guid)
SELECT $1, named.project, named.old_id, gen_random_uuid()
  FROM (SELECT DISTINCT (%s)::bigint AS project, %s AS old_id FROM %s%s) AS named
 WHERE named.project IS NOT NULL AND named.old_id > 0
   AND EXISTS (SELECT 1 FROM elitea_switch.guid_map AS p WHERE p.kind = 'project' AND p.project_id = named.project AND p.old_id = named.project)
ON CONFLICT (kind, project_id, old_id) DO NOTHING`, c.scopeSQL(sc, ident), number, qualified, from), KindParticipant)
			if err != nil {
				return fmt.Errorf("map the participants that are gone of %s: %w", c.Key(), err)
			}
			total += tag.RowsAffected()
		}
		return nil
	}
	for _, t := range plan.Shared {
		if err := add(t, sqlCtx{schema: t.Schema, shared: true}); err != nil {
			return nil, err
		}
	}
	for _, n := range projects {
		schema, err := projectSchema(n)
		if err != nil {
			return nil, err
		}
		for _, t := range plan.Project {
			if err := add(t, sqlCtx{project: n, schema: schema}); err != nil {
				return nil, err
			}
		}
	}
	return map[string]any{"participants that are gone": total}, nil
}
