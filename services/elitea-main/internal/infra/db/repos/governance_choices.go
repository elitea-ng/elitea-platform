package repos

// The pickers of the governance pages of the admin console (issue 4133): the
// projects, agents, versions and toolkits an operator chooses by name instead
// of typing an id. Every read is one bounded page, ordered by name, searched by
// a part of the name, and returns an id, a name and one short word. It never
// reads a setting, a credential reference or a definition: elitea_tools.settings
// is not a column of any query here.

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/agentidentity"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
)

// GovernanceChoices reads the choices.
type GovernanceChoices struct{ pool *pgxpool.Pool }

// NewGovernanceChoices returns the reader.
func NewGovernanceChoices(pool *pgxpool.Pool) (*GovernanceChoices, error) {
	if pool == nil {
		return nil, errors.New("governance choices: a pool is required")
	}
	return &GovernanceChoices{pool: pool}, nil
}

// likePattern is the ILIKE pattern of a part of a name: the characters that
// mean something to LIKE are escaped, so a search for "50%" finds "50%".
func likePattern(query string) string {
	query = strings.TrimSpace(query)
	if query == "" {
		return "%"
	}
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(query) + "%"
}

// clampPage keeps a page inside its bounds.
func clampPage(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = agentidentity.DefaultChoiceLimit
	}
	return min(limit, agentidentity.MaxChoiceLimit), max(offset, 0)
}

// page runs a query that ends in `LIMIT $n OFFSET $m` with one row more than
// asked for, and reports whether that extra row came.
func (g *GovernanceChoices) page(ctx context.Context, sql string, limit, offset int, args ...any) (agentidentity.ChoicePage, error) {
	limit, offset = clampPage(limit, offset)
	rows, err := g.pool.Query(ctx, sql, append(args, limit+1, offset)...)
	if err != nil {
		if undefinedTable(err) {
			return agentidentity.ChoicePage{Rows: []agentidentity.Choice{}}, nil
		}
		return agentidentity.ChoicePage{}, err
	}
	defer rows.Close()
	out := agentidentity.ChoicePage{Rows: []agentidentity.Choice{}}
	for rows.Next() {
		var choice agentidentity.Choice
		if err := rows.Scan(&choice.ID, &choice.Name, &choice.Detail); err != nil {
			return agentidentity.ChoicePage{}, err
		}
		out.Rows = append(out.Rows, choice)
	}
	if err := rows.Err(); err != nil {
		return agentidentity.ChoicePage{}, err
	}
	if len(out.Rows) > limit {
		out.Rows, out.HasMore = out.Rows[:limit], true
	}
	return out, nil
}

// Projects lists the projects whose name holds the text, leaving out a project
// whose creation did not finish (create_success is not set).
//
// Like the other choices it is an admin read: it is NOT narrowed by the folder
// a project or an agent sits in. The governance pages are for the people who
// administer the platform, who may name any project, and a folder is a view
// preference of the people who work in one project, not a grant.
func (g *GovernanceChoices) Projects(ctx context.Context, query string, limit, offset int) (agentidentity.ChoicePage, error) {
	return g.page(ctx, `
SELECT p.id::text, COALESCE(p.name, ''), ''
FROM centry.project AS p
WHERE COALESCE(p.name, '') ILIKE $1
  -- A project whose creation did not finish (create_success is set last) has
  -- nothing to grant on, and the pickers below would find nothing in it.
  AND p.create_success IS TRUE
ORDER BY p.name, p.id
LIMIT $2 OFFSET $3`, limit, offset, likePattern(query))
}

func schemaOf(projectID objectids.ProjectID) (string, error) {
	if !projectID.Valid() {
		return "", errors.New("governance choices: not a project")
	}
	return tenantschema.Quote(projectID.String())
}

// Agents lists the agents of one project (never the system ones) whose name
// holds the text. A project without a schema has none.
func (g *GovernanceChoices) Agents(ctx context.Context, projectID objectids.ProjectID, query string, limit, offset int) (agentidentity.ChoicePage, error) {
	schema, err := schemaOf(projectID)
	if err != nil {
		return agentidentity.ChoicePage{Rows: []agentidentity.Choice{}}, nil
	}
	return g.page(ctx, fmt.Sprintf(`
SELECT a.id::text, COALESCE(a.name, ''), ''
FROM %s.applications AS a
WHERE %s AND COALESCE(a.name, '') ILIKE $1
ORDER BY a.name, a.id
LIMIT $2 OFFSET $3`, schema, NotSystemApplicationSQL("a")), limit, offset, likePattern(query))
}

// Versions lists the versions of one agent of one project, newest first, whose
// name holds the text. A system agent has none here, as it is not among the
// Agents. Detail is the status. An agent of another project has no
// versions here: the application id is matched inside this project's schema.
func (g *GovernanceChoices) Versions(ctx context.Context, projectID objectids.ProjectID, applicationID objectids.ApplicationID, query string, limit, offset int) (agentidentity.ChoicePage, error) {
	schema, err := schemaOf(projectID)
	if err != nil || !applicationID.Valid() {
		return agentidentity.ChoicePage{Rows: []agentidentity.Choice{}}, nil
	}
	return g.page(ctx, fmt.Sprintf(`
SELECT v.id::text, COALESCE(v.name, ''), COALESCE(v.status, '')
FROM %[1]s.application_versions AS v
WHERE v.application_id = $2 AND COALESCE(v.name, '') ILIKE $1
  AND EXISTS (SELECT 1 FROM %[1]s.applications AS a WHERE a.id = v.application_id AND %[2]s)
ORDER BY v.created_at DESC, v.id
LIMIT $3 OFFSET $4`, schema, NotSystemApplicationSQL("a")), limit, offset, likePattern(query), applicationID)
}

// Toolkits lists the toolkits of one project whose name holds the text. Detail
// is the toolkit type. The settings of a toolkit, where a credential may be
// named, are not read.
func (g *GovernanceChoices) Toolkits(ctx context.Context, projectID objectids.ProjectID, query string, limit, offset int) (agentidentity.ChoicePage, error) {
	schema, err := schemaOf(projectID)
	if err != nil {
		return agentidentity.ChoicePage{Rows: []agentidentity.Choice{}}, nil
	}
	return g.page(ctx, fmt.Sprintf(`
SELECT t.id::text, COALESCE(t.name, ''), COALESCE(t.type, '')
FROM %s.elitea_tools AS t
WHERE COALESCE(t.name, '') ILIKE $1
ORDER BY t.name, t.id
LIMIT $2 OFFSET $3`, schema), limit, offset, likePattern(query))
}
