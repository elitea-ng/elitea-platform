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
// still hold numbers. The shared tables are one unit and each project is a unit of its
// own: one transaction over the tables of about 1,000 projects keeps more locks than
// max_locks_per_transaction gives.
func mapGoneParticipants(ctx context.Context, tx pgx.Tx, plan *Plan, projects []int64, shared bool) (map[string]any, error) {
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
		if !shared {
			break
		}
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

// rewriteSessionThreads changes the thread that an answer remembers in a chat with
// several agents, "<GUID of the chat>:<number of the participant>", to the form
// that a new turn writes ("<GUID of the chat>:<GUID of the participant>"). A
// regeneration goes on in the thread that its answer remembers, and it must be the
// thread of the next turn of the same agent. The sessions themselves are built
// again after the switch (agentstate.go).
func rewriteSessionThreads(ctx context.Context, tx pgx.Tx, schema string, project int64) (int64, error) {
	groups := pgx.Identifier{schema, "chat_message_group"}.Sanitize()
	var ready bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_attribute WHERE attrelid = to_regclass($1) AND attname = 'meta' AND NOT attisdropped)`, groups).Scan(&ready); err != nil || !ready {
		return 0, err
	}
	var changed int64
	err := withoutSyncTriggers(ctx, tx, groups, func() error {
		tag, err := tx.Exec(ctx, fmt.Sprintf(`
UPDATE %s AS message
   SET meta = jsonb_set(message.meta, '{thread_id}', to_jsonb(split_part(message.meta ->> 'thread_id', ':', 1) || ':' || known.guid::text))
  FROM elitea_switch.guid_map AS known
 WHERE message.meta ->> 'thread_id' ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}:[0-9]{1,18}$'
   AND known.kind = $1 AND known.project_id = $2
   AND known.old_id = CASE WHEN message.meta ->> 'thread_id' ~ ':[0-9]{1,18}$' THEN split_part(message.meta ->> 'thread_id', ':', 2)::bigint END`, groups), KindParticipant, project)
		changed = tag.RowsAffected()
		return err
	})
	if err != nil {
		return 0, fmt.Errorf("rewrite the session threads of %s: %w", groups, err)
	}
	return changed, nil
}
