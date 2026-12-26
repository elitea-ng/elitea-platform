package toolkittargetreport

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// statementTimeout bounds each query of the report in the database, so a slow
// table ends the one read and not the request.
const statementTimeout = "8s"

// Postgres is the Source over the platform database. It reads only: every
// query runs in a read-only transaction with a statement timeout.
type Postgres struct{ Pool *pgxpool.Pool }

var _ Source = Postgres{}

// read runs fn in a read-only transaction with a statement timeout.
func (p Postgres) read(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := p.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SET LOCAL statement_timeout = '`+statementTimeout+`'`); err != nil {
		return err
	}
	return fn(tx)
}

func (p Postgres) projects(ctx context.Context) ([]string, error) {
	var ids []string
	err := p.read(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT id::text FROM centry.project ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	return ids, nil
}

// Toolkits reads the toolkit rows of the families with targets that hold no
// non-empty list, in each project. Only the id, the name, the type and the
// allowed_targets value are read: the settings can hold references to
// credentials, and the report does not need them. A project whose schema or
// table cannot be read is skipped and named, so one broken project does not
// stop the report.
func (p Postgres) Toolkits(ctx context.Context) (ToolkitList, error) {
	projects, err := p.projects(ctx)
	if err != nil {
		return ToolkitList{}, err
	}
	var list ToolkitList
	for _, project := range projects {
		room := MaxToolkits + 1 - len(list.Toolkits)
		if room <= 0 {
			list.Capped = true
			break
		}
		found, err := p.projectToolkits(ctx, project, room)
		if err != nil {
			if ctx.Err() != nil {
				return ToolkitList{}, ctx.Err()
			}
			list.SkippedProjects = append(list.SkippedProjects, project)
			continue
		}
		list.Toolkits = append(list.Toolkits, found...)
	}
	if len(list.Toolkits) > MaxToolkits {
		list.Toolkits, list.Capped = list.Toolkits[:MaxToolkits], true
	}
	return list, nil
}

func (p Postgres) projectToolkits(ctx context.Context, project string, limit int) ([]Toolkit, error) {
	name, err := tenantschema.Name(project)
	if err != nil {
		return nil, err
	}
	schema, err := tenantschema.Quote(project)
	if err != nil {
		return nil, err
	}
	var out []Toolkit
	err = p.read(ctx, func(tx pgx.Tx) error {
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass(quote_ident($1) || '.elitea_tools') IS NOT NULL`, name).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := tx.Query(ctx, fmt.Sprintf(`
SELECT id::text, COALESCE(name, ''), type, COALESCE((settings::jsonb -> 'allowed_targets')::text, 'null')
  FROM %s.elitea_tools
 WHERE type = ANY($1)
   AND NOT COALESCE(jsonb_typeof(settings::jsonb -> 'allowed_targets') = 'array'
                    AND jsonb_array_length(settings::jsonb -> 'allowed_targets') > 0, false)
 ORDER BY id
 LIMIT $2`, schema), toolkittargets.Types(), limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			toolkit := Toolkit{ProjectID: project}
			var raw string
			if err := rows.Scan(&toolkit.ID, &toolkit.Name, &toolkit.Type, &raw); err != nil {
				return err
			}
			var value any
			// A value that is not JSON has no list.
			_ = json.Unmarshal([]byte(raw), &value)
			toolkit.Settings = map[string]any{toolkittargets.SettingKey: value}
			out = append(out, toolkit)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func toolkitIDs(keys []Key) []string {
	seen := make(map[string]bool, len(keys))
	out := make([]string, 0, len(keys))
	for _, key := range keys {
		if !seen[key.ToolkitID] {
			seen[key.ToolkitID] = true
			out = append(out, key.ToolkitID)
		}
	}
	return out
}

// Calls counts the tool_call step records of the given toolkits since a time.
// A step written after the switch to GUIDs names the project in project_guid
// and the toolkit by its GUID; an older step keeps the number in both, and is
// counted under that number, so it matches no toolkit of today.
func (p Postgres) Calls(ctx context.Context, since time.Time, keys []Key) (map[Key]Calls, error) {
	out := map[Key]Calls{}
	err := p.read(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT COALESCE(project_guid::text, project_id::text), toolkit_id, count(*), max(started_at)
  FROM elitea_runtime.run_steps
 WHERE kind = 'tool_call' AND toolkit_id = ANY($2) AND started_at >= $1
 GROUP BY 1, toolkit_id`, since, toolkitIDs(keys))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key Key
			var calls Calls
			if err := rows.Scan(&key.ProjectID, &key.ToolkitID, &calls.Count, &calls.LastCall); err != nil {
				return err
			}
			out[key] = calls
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("count tool calls: %w", err)
	}
	return out, nil
}

// IndexTargets lists the targets stored with the indexes of the given
// toolkits that changed since a time. An index that no run has stored a target
// for is not listed.
func (p Postgres) IndexTargets(ctx context.Context, since time.Time, keys []Key) (map[Key][]Target, error) {
	out := map[Key][]Target{}
	err := p.read(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
SELECT project_id::text, toolkit_id::text, target, COALESCE(target_branch, ''), max(updated_at)
  FROM elitea_runtime.index_registry
 WHERE deleted_at IS NULL AND target IS NOT NULL AND updated_at >= $1 AND toolkit_id = ANY($2::uuid[])
 GROUP BY project_id::text, toolkit_id::text, target, COALESCE(target_branch, '')`, since, toolkitIDs(keys))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var key Key
			target := Target{Source: SourceIndexRegistry}
			if err := rows.Scan(&key.ProjectID, &key.ToolkitID, &target.Value, &target.Branch, &target.LastSeen); err != nil {
				return err
			}
			target.LastSeen = target.LastSeen.UTC()
			out[key] = append(out[key], target)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("read index targets: %w", err)
	}
	return out, nil
}
