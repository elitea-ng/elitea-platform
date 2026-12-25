package repos

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	dg "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/delegationgrant"
)

// DelegationCallees reads the grant set of an agent or pipeline version from
// the tenant schema: the toolkit rows bound to the version
// (entity_tool_mapping, entity_type 'agent' for both kinds), less the nested
// applications, which are edges of their own.
type DelegationCallees struct {
	pool    *pgxpool.Pool
	classes interface {
		AgentDataClasses(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]string, error)
	}
}

// NewDelegationCallees builds the reader. classes reads the data classes an
// agent declares on its registry row (WorkerEgressSources satisfies it).
func NewDelegationCallees(pool *pgxpool.Pool, classes interface {
	AgentDataClasses(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) ([]string, error)
}) (*DelegationCallees, error) {
	if pool == nil || classes == nil {
		return nil, errors.New("delegation callees: a pool and a data class reader are required")
	}
	return &DelegationCallees{pool: pool, classes: classes}, nil
}

// ApplicationName is the name of an agent or pipeline of the project, or
// dg.ErrCalleeNotFound.
func (r *DelegationCallees) ApplicationName(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID) (string, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return "", err
	}
	var name string
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`SELECT name FROM %s.applications WHERE id = $1 AND COALESCE(meta->>'system', '') = ''`, schema), applicationID).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", dg.ErrCalleeNotFound
	}
	if err != nil {
		return "", fmt.Errorf("delegation callee: read the application: %w", err)
	}
	return name, nil
}

// Snapshot reads the grant set the version holds now.
func (r *DelegationCallees) Snapshot(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, versionID objectids.ApplicationVersionID) (dg.Callee, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return dg.Callee{}, err
	}
	snapshot := dg.Callee{ApplicationID: applicationID, VersionID: versionID}
	err = r.pool.QueryRow(ctx, fmt.Sprintf(`
SELECT application.name
FROM %s.applications AS application
JOIN %s.application_versions AS version ON version.application_id = application.id
WHERE application.id = $1 AND version.id = $2
  AND COALESCE(application.meta->>'system', '') = ''`, schema, schema), applicationID, versionID).Scan(&snapshot.Name)
	if errors.Is(err, pgx.ErrNoRows) {
		return dg.Callee{}, dg.ErrCalleeNotFound
	}
	if err != nil {
		return dg.Callee{}, fmt.Errorf("delegation callee: read the version: %w", err)
	}
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT tool.id, tool.type, tool.settings
FROM %s.entity_tool_mapping AS mapping
JOIN %s.elitea_tools AS tool ON tool.id = mapping.tool_id
WHERE mapping.entity_version_id = $1 AND mapping.entity_type = 'agent'
ORDER BY tool.created_at, tool.id`, schema, schema), versionID)
	if err != nil {
		return dg.Callee{}, fmt.Errorf("delegation callee: read the toolkits: %w", err)
	}
	defer rows.Close()
	var tools []dg.Tool
	for rows.Next() {
		var (
			id       objectids.ToolkitID
			toolType string
			settings []byte
		)
		if err := rows.Scan(&id, &toolType, &settings); err != nil {
			return dg.Callee{}, fmt.Errorf("delegation callee: scan a toolkit: %w", err)
		}
		tool := dg.Tool{ID: id, Type: toolType}
		if len(settings) > 0 {
			if err := json.Unmarshal(settings, &tool.Settings); err != nil {
				tool.Settings = nil // a malformed settings document holds no tool, no credential and no host
			}
		}
		tools = append(tools, tool)
	}
	if err := rows.Err(); err != nil {
		return dg.Callee{}, fmt.Errorf("delegation callee: read the toolkits: %w", err)
	}
	classes, err := r.classes.AgentDataClasses(ctx, projectID, applicationID)
	if err != nil {
		return dg.Callee{}, err
	}
	snapshot.Set = dg.FromTools(tools, classes)
	return snapshot, nil
}

// AttachedVersions lists the versions of the callee that the caller's versions
// attach as a tool (the `application` toolkit rows of the caller, whose
// settings name the callee and the version it runs). These are the versions a
// run of the caller can reach, so they are what a drift check reads. It is
// empty when the caller attaches the callee through no tool row (an edge
// proposed through the API for a pipeline node).
func (r *DelegationCallees) AttachedVersions(ctx context.Context, projectID objectids.ProjectID, callerID, calleeID objectids.ApplicationID) ([]objectids.ApplicationVersionID, error) {
	schema, err := tenantSchema(projectID.String())
	if err != nil {
		return nil, err
	}
	// Oldest first: the drift check lets the newest of equally wide versions
	// decide, and a GUID carries no time, so the version's own time orders them.
	rows, err := r.pool.Query(ctx, fmt.Sprintf(`
SELECT DISTINCT (%[1]s)::uuid AS callee_version, callee_row.created_at
FROM %[2]s.entity_tool_mapping AS mapping
JOIN %[2]s.elitea_tools AS tool ON tool.id = mapping.tool_id
JOIN %[2]s.application_versions AS caller_version ON caller_version.id = mapping.entity_version_id
LEFT JOIN %[2]s.application_versions AS callee_row ON callee_row.id = CASE WHEN (%[1]s) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' THEN (%[1]s)::uuid END
WHERE mapping.entity_type = 'agent' AND tool.type = 'application'
  AND caller_version.application_id = $1 AND tool.settings ->> 'application_id' = $2
  AND (%[1]s) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
ORDER BY callee_row.created_at NULLS FIRST, callee_version`, ApplicationToolSettingsVersionSQL, schema),
		callerID, calleeID.String())
	if err != nil {
		return nil, fmt.Errorf("delegation callee: read the attached versions: %w", err)
	}
	defer rows.Close()
	var versions []objectids.ApplicationVersionID
	for rows.Next() {
		var version objectids.ApplicationVersionID
		var createdAt *time.Time
		if err := rows.Scan(&version, &createdAt); err != nil {
			return nil, err
		}
		versions = append(versions, version)
	}
	return versions, rows.Err()
}
