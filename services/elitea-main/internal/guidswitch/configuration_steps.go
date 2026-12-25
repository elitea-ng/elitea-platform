package guidswitch

// The steps of the kinds of story #4681 that the core cannot do. The open changes
// of configurations have their own file (configuration_events_step.go).
//
//   - actionRulesStep (Options.Before) removes an HTTP or a database rule whose
//     configuration does not exist any more. The number that is left names no
//     object. An empty configuration means "no credential" for an HTTP rule, so
//     the rule must not get one: it would then send its request without the
//     credential it was made for. Such a rule cannot run today either. The rows of
//     its own history go with it (foreign key), and that is why the rule is removed
//     before the switch takes the foreign keys away.
//   - agentMemoryVectorsStep (Options.After) puts every active memory entry of
//     every agent in the journal of the vectors. The key of a vector is the id of
//     the entry, so the vectors of the numbers cannot be found again. Search by
//     words answers until the reconciler has written the new vectors.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type actionRulesStep struct{}

// Name implements Step.
func (actionRulesStep) Name() string { return "action-rules" }

// Units implements Step: one unit for each table of rules.
func (actionRulesStep) Units(context.Context, *Env) ([]Unit, error) {
	var units []Unit
	for _, table := range []string{"elitea_runtime.http_action_rules", "elitea_runtime.db_action_rules"} {
		units = append(units, Unit{Key: table, Group: groupShared, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return removeRulesWithoutConfiguration(ctx, tx, table)
		}})
	}
	return units, nil
}

func removeRulesWithoutConfiguration(ctx context.Context, tx pgx.Tx, table string) (map[string]any, error) {
	detail := map[string]any{"rules removed (the configuration is gone)": int64(0)}
	exists, err := tableExists(ctx, tx, table)
	if err != nil || !exists {
		return detail, err
	}
	rows, err := tx.Query(ctx, `SELECT DISTINCT project_id FROM `+table+` WHERE configuration_id <> 0 ORDER BY project_id`)
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read the projects of %s: %w", table, err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, fmt.Errorf("guidswitch: read the projects of %s: %w", table, err)
	}
	var removed int64
	for _, project := range projects {
		schema, err := projectSchema(project)
		if err != nil {
			return nil, err
		}
		configurations := pgx.Identifier{schema, "configuration"}.Sanitize()
		if exists, err := tableExists(ctx, tx, configurations); err != nil {
			return nil, err
		} else if !exists {
			// A project without a schema: its rows go with the project.
			continue
		}
		tag, err := tx.Exec(ctx, `DELETE FROM `+table+` AS rule
 WHERE rule.project_id = $1 AND rule.configuration_id <> 0
   AND NOT EXISTS (SELECT 1 FROM `+configurations+` AS configuration WHERE configuration.id = rule.configuration_id)`, project)
		if err != nil {
			return nil, fmt.Errorf("guidswitch: remove the rules of %s without a configuration: %w", table, err)
		}
		removed += tag.RowsAffected()
	}
	detail["rules removed (the configuration is gone)"] = removed
	return detail, nil
}

const agentMemoryJournal = "centry.agent_memory_vector_journal"

type agentMemoryVectorsStep struct{}

// Name implements Step.
func (agentMemoryVectorsStep) Name() string { return "agent-memory-vectors" }

// Units implements Step: one unit for each project.
func (agentMemoryVectorsStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	projects, err := renamedProjects(ctx, env.Pool)
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, p := range projects {
		units = append(units, Unit{Key: projectKey(p.number), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			entries := pgx.Identifier{p.schema, "agent_memory_entries"}.Sanitize()
			for _, table := range []string{agentMemoryJournal, entries} {
				if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
					return map[string]any{"entries": 0}, err
				}
			}
			tag, err := tx.Exec(ctx, `
INSERT INTO `+agentMemoryJournal+` (project_id, entry_id, application_id)
SELECT map.guid, entry.id, entry.application_id
  FROM `+entries+` AS entry, elitea_switch.guid_map AS map
 WHERE map.kind = 'project' AND map.old_id = $1 AND entry.status = 'active' AND entry.kind <> 'cursor'
ON CONFLICT (project_id, entry_id) DO NOTHING`, p.number)
			if err != nil {
				return nil, fmt.Errorf("guidswitch: queue the vectors of the agent memory of project %d: %w", p.number, err)
			}
			return map[string]any{"entries": tag.RowsAffected()}, nil
		}})
	}
	return units, nil
}
