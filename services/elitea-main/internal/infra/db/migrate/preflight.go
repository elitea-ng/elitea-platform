package migrate

// The -all-tenants preflight.
//
// It lives here, and not in cmd/elitea-migrate, so that a test can prove the
// database a delete leaves behind still passes it. Issue #374 is exactly that
// dependency: a project delete that dropped the tenant schema before the
// project row left a create-successful project with no schema, this preflight
// refused to run, and the refusal stopped migration for EVERY tenant in the
// deployment rather than for the one project. The preflight is therefore part
// of the delete path's contract, and a copy of its query in a test would stop
// discriminating the day the real one changed.

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// Queryer is the read side of a pool or a transaction.
type Queryer interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// TenantProject is one create-successful project and whether its schema is
// there. Key is the id of the project as text: its number before the switch to
// GUIDs (ADR-0068), its GUID after it.
type TenantProject struct {
	Key          string
	SchemaExists bool
}

// TenantProjects returns the project keys -all-tenants must migrate: the number
// of each project on a database that still has numbers, the GUID on a database
// that the switch command converted. Pass a key to Runner.ApplyTenantProject.
//
// It reports an error, and no keys, when any create-successful project has no
// tenant schema. Migration then stops for the whole deployment, which is why
// the delete path must never produce that state.
func TenantProjects(ctx context.Context, queryer Queryer) ([]string, error) {
	// The id is read as text, so the one query serves a bigint and a uuid column.
	keys, err := readStrings(ctx, queryer, `SELECT project.id::text FROM centry.project AS project WHERE project.create_success = TRUE ORDER BY project.id`)
	if err != nil {
		return nil, fmt.Errorf("preflight tenant projects: %w", err)
	}
	// The schema names that exist are read apart, and the name of each project is
	// built by tenantschema, so no code here knows how a name looks.
	names, err := readStrings(ctx, queryer, `SELECT nspname::text FROM pg_catalog.pg_namespace WHERE `+tenantschema.SQLIsAnySchema("nspname"))
	if err != nil {
		return nil, fmt.Errorf("preflight tenant schemas: %w", err)
	}
	present := make(map[string]bool, len(names))
	for _, name := range names {
		present[name] = true
	}
	projects := make([]TenantProject, 0, len(keys))
	for _, key := range keys {
		name, err := tenantschema.NameOfKey(key)
		if err != nil {
			return nil, fmt.Errorf("preflight tenant projects: project %q: %w", key, err)
		}
		projects = append(projects, TenantProject{Key: key, SchemaExists: present[name]})
	}
	return validateTenantProjects(projects)
}

func readStrings(ctx context.Context, queryer Queryer, sql string) ([]string, error) {
	rows, err := queryer.Query(ctx, sql)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var value string
		if err := rows.Scan(&value); err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}

// validateTenantProjects is the decision the preflight makes, separated from
// the read so a unit test can pin it without a database.
func validateTenantProjects(projects []TenantProject) ([]string, error) {
	keys := make([]string, 0, len(projects))
	missingSchemas := make([]string, 0)
	for _, project := range projects {
		keys = append(keys, project.Key)
		if !project.SchemaExists {
			missingSchemas = append(missingSchemas, project.Key)
		}
	}
	if len(missingSchemas) != 0 {
		shown := missingSchemas
		if len(shown) > 20 {
			shown = shown[:20]
		}
		return nil, fmt.Errorf(
			"preflight found %d create-successful projects without tenant schemas (first IDs: %v)",
			len(missingSchemas),
			shown,
		)
	}
	return keys, nil
}
