// Package vectorguids adds the GUIDs of the project and of the owner object to
// every point of the vector store (ADR-0068, issue 4472). It prepares the
// switch to GUIDs: the switch then filters on `project_guid`, `toolkit_guid` and
// `agent_guid`, and moves nothing.
//
// # What a point holds, and why
//
// A point's payload holds the project's NUMBER (`project_id`). Its namespace is
// a UUID that is a hash of numbers (toolkit index: the registry's index id;
// Inventory, agent memory: UUIDv5 of "<project>/<toolkit or agent>"; DeepWiki:
// UUIDv5 of "<project>/<wiki>"). A memory point holds its toolkit's number
// (`toolkit_id`). So the owner of a point is found from its namespace, and the
// namespace is found in this database, never in the payload alone:
//
//	toolkit_index  elitea_runtime.index_registry (index_id -> toolkit) -> toolkit GUID
//	inventory      the toolkits of the project, whose graph namespace is computed -> toolkit GUID
//	memory         the toolkit number in the payload, checked against the project's toolkits -> toolkit GUID
//	agent_memory   the agents of the project, whose memory namespace is computed -> agent GUID
//	deepwiki       none: a wiki is not an object that moves to a GUID
//
// An owner that does not exist gets no GUID. Its points hold the project's GUID
// only, and the status counts them.
//
// # Who asks
//
// elitea-vector asks Resolver (over TokenIntrospectionService) for the GUIDs of
// every new point's namespace, and Job reads the same answers for the points
// that were written before, or by a server of the previous release.
package vectorguids

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	vectorv1 "github.com/elitea-ng/elitea-platform/libs/proto/gen/go/elitea/vector/v1"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/vectorclient"
)

// OwnerKind says which GUID a source's points carry beside the project's.
type OwnerKind int

const (
	// NoOwner: the points belong to the project alone (DeepWiki).
	NoOwner OwnerKind = iota
	// ToolkitOwner: toolkit_guid.
	ToolkitOwner
	// AgentOwner: agent_guid.
	AgentOwner
)

// OwnerOf says which owner object a source's points have.
func OwnerOf(source vectorv1.Source) OwnerKind {
	switch source {
	case vectorv1.Source_SOURCE_TOOLKIT_INDEX, vectorv1.Source_SOURCE_INVENTORY, vectorv1.Source_SOURCE_MEMORY:
		return ToolkitOwner
	case vectorv1.Source_SOURCE_AGENT_MEMORY:
		return AgentOwner
	}
	return NoOwner
}

// Resolver answers GUIDs from the platform database.
type Resolver struct {
	pool *pgxpool.Pool
}

// NewResolver reads from pool, which sees the shared schemas and the project
// schemas.
func NewResolver(pool *pgxpool.Pool) *Resolver { return &Resolver{pool: pool} }

// Project is what one project's namespaces are resolved against. It reads each
// table once and remembers it until Refresh: a toolkit or agent created later
// is not seen before then. It is not safe for concurrent use.
type Project struct {
	r        *Resolver
	ID       objectids.ProjectID
	GUID     string
	toolkits map[objectids.ToolkitID]string // toolkit number -> GUID
	agents   map[objectids.ApplicationID]string
	// namespaces maps a namespace to its toolkit or agent number.
	inventory map[string]objectids.ToolkitID
	agentMem  map[string]objectids.ApplicationID
	registry  map[string]objectids.ToolkitID // index id -> toolkit number
}

// Project reads the project's GUID. ok is false when the project does not
// exist.
func (r *Resolver) Project(ctx context.Context, projectID objectids.ProjectID) (p *Project, ok bool, err error) {
	if projectID <= 0 {
		return nil, false, nil
	}
	var guid uuid.UUID
	err = r.pool.QueryRow(ctx, `SELECT uuid FROM centry.project WHERE id = $1`, projectID.Int64()).Scan(&guid)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("vector guids: read the project %d: %w", projectID, err)
	}
	return &Project{r: r, ID: projectID, GUID: guid.String()}, true, nil
}

// Refresh forgets what was read, so the next question reads the database again.
func (p *Project) Refresh() {
	p.toolkits, p.agents = nil, nil
	p.inventory, p.agentMem, p.registry = nil, nil, nil
}

// Resolve answers the GUIDs for the points of one namespace (or, for memory,
// one toolkit number). Either may be empty: the project when it does not exist,
// the owner when there is none or it does not exist.
func (r *Resolver) Resolve(ctx context.Context, projectID objectids.ProjectID, source vectorv1.Source, namespaceID string, toolkitID objectids.ToolkitID) (projectGUID, ownerGUID string, err error) {
	project, ok, err := r.Project(ctx, projectID)
	if err != nil || !ok {
		return "", "", err
	}
	owner, err := project.Owner(ctx, source, namespaceID, toolkitID)
	if err != nil {
		return "", "", err
	}
	return project.GUID, owner, nil
}

// Owner answers the GUID of the toolkit or agent that owns the points of a
// namespace, or "" when there is none.
func (p *Project) Owner(ctx context.Context, source vectorv1.Source, namespaceID string, toolkitID objectids.ToolkitID) (string, error) {
	switch source {
	case vectorv1.Source_SOURCE_MEMORY:
		// The payload names the toolkit by its number; the project's own
		// toolkits decide whether that number is one.
		if toolkitID <= 0 {
			return "", nil
		}
		return p.toolkit(ctx, toolkitID)
	case vectorv1.Source_SOURCE_TOOLKIT_INDEX:
		if _, err := uuid.Parse(namespaceID); err != nil {
			return "", nil
		}
		if p.registry == nil {
			p.registry = map[string]objectids.ToolkitID{}
		}
		toolkitID, known := p.registry[namespaceID]
		if !known {
			err := p.r.pool.QueryRow(ctx, `
SELECT toolkit_id FROM elitea_runtime.index_registry WHERE project_id = $1 AND index_id = $2::uuid`,
				p.ID.Int64(), namespaceID).Scan(&toolkitID)
			if errors.Is(err, pgx.ErrNoRows) {
				toolkitID = 0
			} else if err != nil {
				return "", fmt.Errorf("vector guids: read the index %s: %w", namespaceID, err)
			}
			if toolkitID > 0 {
				// Only a found index is remembered: one that is registered
				// a moment later is found by the next question.
				p.registry[namespaceID] = toolkitID
			}
		}
		if toolkitID <= 0 {
			return "", nil
		}
		return p.toolkit(ctx, toolkitID)
	case vectorv1.Source_SOURCE_INVENTORY:
		if err := p.loadToolkits(ctx); err != nil {
			return "", err
		}
		if p.inventory == nil {
			p.inventory = make(map[string]objectids.ToolkitID, len(p.toolkits))
			for id := range p.toolkits {
				p.inventory[vectorclient.InventoryGraphNamespace(p.ID, id)] = id
			}
		}
		return p.toolkits[p.inventory[namespaceID]], nil
	case vectorv1.Source_SOURCE_AGENT_MEMORY:
		if err := p.loadAgents(ctx); err != nil {
			return "", err
		}
		if p.agentMem == nil {
			p.agentMem = make(map[string]objectids.ApplicationID, len(p.agents))
			for id := range p.agents {
				p.agentMem[vectorclient.AgentMemoryNamespace(p.ID, id)] = id
			}
		}
		return p.agents[p.agentMem[namespaceID]], nil
	}
	return "", nil
}

func (p *Project) toolkit(ctx context.Context, id objectids.ToolkitID) (string, error) {
	if err := p.loadToolkits(ctx); err != nil {
		return "", err
	}
	return p.toolkits[id], nil
}

func (p *Project) loadToolkits(ctx context.Context) error {
	if p.toolkits != nil {
		return nil
	}
	var err error
	p.toolkits, err = guidsOf[objectids.ToolkitID](ctx, p.r, p.ID, "elitea_tools")
	return err
}

func (p *Project) loadAgents(ctx context.Context) error {
	if p.agents != nil {
		return nil
	}
	var err error
	p.agents, err = guidsOf[objectids.ApplicationID](ctx, p.r, p.ID, "applications")
	return err
}

// guidsOf reads the number and the GUID of every row of one object table of the
// project. A project whose schema or table does not exist has no objects.
func guidsOf[ID ~int64](ctx context.Context, r *Resolver, projectID objectids.ProjectID, table string) (map[ID]string, error) {
	schema, err := tenantschema.QuoteInt(projectID.Int64())
	if err != nil {
		return nil, fmt.Errorf("vector guids: %w", err)
	}
	// The table is one of two constants above.
	rows, err := r.pool.Query(ctx, `SELECT id::bigint, uuid::text FROM `+schema+`.`+table)
	if err != nil {
		if isMissing(err) {
			return map[ID]string{}, nil
		}
		return nil, fmt.Errorf("vector guids: read %s of project %d: %w", table, projectID, err)
	}
	out := map[ID]string{}
	for rows.Next() {
		var id int64
		var guid string
		if err := rows.Scan(&id, &guid); err != nil {
			rows.Close()
			return nil, fmt.Errorf("vector guids: read %s of project %d: %w", table, projectID, err)
		}
		out[ID(id)] = guid
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("vector guids: read %s of project %d: %w", table, projectID, err)
	}
	return out, nil
}

// isMissing reports a schema or table that does not exist.
func isMissing(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && (pgErr.Code == "42P01" || pgErr.Code == "3F000")
}
