package guidswitch

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/libs/go/tenantschema"
)

// projectTitlePrefixes are the settings of a project that the server finds by a
// title that holds the project: "project_icon_<project>" is the icon, and
// "project_context_<project>" is the context text. Both sit in the table
// configuration of the project, and both are read by this exact title.
var projectTitlePrefixes = []string{"project_icon_", "project_context_"}

// ProjectTitlesStep writes the GUID of the project into these two titles in
// place of its number. Without it the icon and the context of every project
// stay under a title that no reader asks for, and the project looks empty.
//
// It runs after the rename of the schemas, while the map of numbers to GUIDs
// exists. The GUID is the lower-case text with hyphens, the same form that the
// server writes. A second run finds no title with a number and changes nothing.
type ProjectTitlesStep struct{}

// Name implements Step.
func (ProjectTitlesStep) Name() string { return "project-titles" }

// Units implements Step: one unit for each project.
func (ProjectTitlesStep) Units(ctx context.Context, env *Env) ([]Unit, error) {
	// The map lists the projects: the old schemas are renamed by now, so a list
	// of the schemas that exist under the old name would be empty.
	rows, err := env.Pool.Query(ctx, `SELECT old_id FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = old_id ORDER BY old_id`)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the map: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return nil, err
	}
	var units []Unit
	for _, n := range projects {
		units = append(units, Unit{Key: projectKey(n), Group: groupProject, Run: func(ctx context.Context, tx pgx.Tx) (map[string]any, error) {
			return renameProjectTitles(ctx, tx, n)
		}})
	}
	return units, nil
}

func renameProjectTitles(ctx context.Context, tx pgx.Tx, number int64) (map[string]any, error) {
	var guid string
	if err := tx.QueryRow(ctx, `SELECT guid::text FROM elitea_switch.guid_map WHERE kind = 'project' AND project_id = $1 AND old_id = $1`, number).Scan(&guid); err != nil {
		return nil, fmt.Errorf("the GUID of project %d: %w", number, err)
	}
	name, err := tenantschema.GUIDName(guid)
	if err != nil {
		return nil, err
	}
	table := pgx.Identifier{name, "configuration"}.Sanitize()
	if exists, err := tableExists(ctx, tx, table); err != nil || !exists {
		return map[string]any{"renamed": 0}, err
	}
	var renamed int64
	for _, prefix := range projectTitlePrefixes {
		tag, err := tx.Exec(ctx, fmt.Sprintf(`UPDATE %s SET elitea_title = $1 WHERE elitea_title = $2`, table), prefix+guid, fmt.Sprintf("%s%d", prefix, number))
		if err != nil {
			return nil, fmt.Errorf("rename the %s title of project %d: %w", prefix, number, err)
		}
		renamed += tag.RowsAffected()
	}
	return map[string]any{"renamed": renamed}, nil
}
