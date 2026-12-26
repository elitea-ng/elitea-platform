package toolkittargetreport

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/toolkittargets"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Postgres is the Source over the platform database. It is read only.
type Postgres struct{ Pool *pgxpool.Pool }

var _ Source = Postgres{}

func (p Postgres) projects(ctx context.Context) ([]string, error) {
	rows, err := p.Pool.Query(ctx, `SELECT id::text FROM centry.project ORDER BY id`)
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("list projects: %w", err)
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// Toolkits reads the toolkit rows of the families with targets in each project.
func (p Postgres) Toolkits(ctx context.Context) ([]Toolkit, error) {
	projects, err := p.projects(ctx)
	if err != nil {
		return nil, err
	}
	var out []Toolkit
	for _, project := range projects {
		name, err := tenantschema.Name(project)
		if err != nil {
			continue
		}
		var exists bool
		if err := p.Pool.QueryRow(ctx, `SELECT to_regclass(quote_ident($1) || '.elitea_tools') IS NOT NULL`, name).Scan(&exists); err != nil {
			return nil, fmt.Errorf("project %s: %w", project, err)
		}
		if !exists {
			continue
		}
		schema, err := tenantschema.Quote(project)
		if err != nil {
			continue
		}
		rows, err := p.Pool.Query(ctx, fmt.Sprintf(
			`SELECT id::text, COALESCE(name, ''), type, COALESCE(settings::text, '{}') FROM %s.elitea_tools WHERE type = ANY($1) ORDER BY id`, schema),
			toolkittargets.Types())
		if err != nil {
			return nil, fmt.Errorf("project %s: %w", project, err)
		}
		for rows.Next() {
			toolkit := Toolkit{ProjectID: project}
			var raw string
			if err := rows.Scan(&toolkit.ID, &toolkit.Name, &toolkit.Type, &raw); err != nil {
				rows.Close()
				return nil, fmt.Errorf("project %s: %w", project, err)
			}
			// A row whose settings are not an object has no list.
			_ = json.Unmarshal([]byte(raw), &toolkit.Settings)
			out = append(out, toolkit)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, fmt.Errorf("project %s: %w", project, err)
		}
	}
	return out, nil
}

// Calls counts the tool_call step records of each toolkit since a time. A step
// written after the switch to GUIDs names the project in project_guid and the
// toolkit by its GUID; an older step keeps the number in both, and is counted
// under that number, so it matches no toolkit of today.
func (p Postgres) Calls(ctx context.Context, since time.Time) (map[Key]Calls, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT COALESCE(project_guid::text, project_id::text), toolkit_id, count(*), max(started_at)
  FROM elitea_runtime.run_steps
 WHERE kind = 'tool_call' AND toolkit_id <> '' AND started_at >= $1
 GROUP BY 1, toolkit_id`, since)
	if err != nil {
		return nil, fmt.Errorf("count tool calls: %w", err)
	}
	defer rows.Close()
	out := map[Key]Calls{}
	for rows.Next() {
		var key Key
		var calls Calls
		if err := rows.Scan(&key.ProjectID, &key.ToolkitID, &calls.Count, &calls.LastCall); err != nil {
			return nil, fmt.Errorf("count tool calls: %w", err)
		}
		out[key] = calls
	}
	return out, rows.Err()
}

// IndexTargets lists the targets stored with the indexes that changed since a
// time. An index that no run has stored a target for is not listed.
func (p Postgres) IndexTargets(ctx context.Context, since time.Time) (map[Key][]Target, error) {
	rows, err := p.Pool.Query(ctx, `
SELECT project_id::text, toolkit_id::text, target, COALESCE(target_branch, ''), max(updated_at)
  FROM elitea_runtime.index_registry
 WHERE deleted_at IS NULL AND target IS NOT NULL AND updated_at >= $1
 GROUP BY project_id::text, toolkit_id::text, target, COALESCE(target_branch, '')`, since)
	if err != nil {
		return nil, fmt.Errorf("read index targets: %w", err)
	}
	defer rows.Close()
	out := map[Key][]Target{}
	for rows.Next() {
		var key Key
		target := Target{Source: SourceIndexRegistry}
		if err := rows.Scan(&key.ProjectID, &key.ToolkitID, &target.Value, &target.Branch, &target.LastSeen); err != nil {
			return nil, fmt.Errorf("read index targets: %w", err)
		}
		target.LastSeen = target.LastSeen.UTC()
		out[key] = append(out[key], target)
	}
	return out, rows.Err()
}
