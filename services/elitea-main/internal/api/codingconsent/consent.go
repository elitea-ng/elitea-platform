// Package codingconsent is what a person can grant, and is told, when a client
// asks to sign in for the project MCP server or the model endpoint (ADR-0064
// Amendment 2, A2.3, A2.4 and A2.8): the scopes with one plain line each, the
// paragraph and the lifetime of each resource, and for the model endpoint the
// choice of the project its calls are billed to. The administration endpoint
// keeps its own consent, text included; this one wraps it.
package codingconsent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/personalproject"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/codingclients"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// Consent adds the two coding resources to what a person can grant on
// the consent page (ADR-0064 A2.3, A2.4, A2.8): the scopes with `project.mcp.tools`
// and `llm.invoke` preselected and `project.mcp.agents` not, because running an
// agent can spend money and call external systems; the paragraph and the
// lifetime of each resource; and, for the model endpoint, the choice of the
// project its calls are billed to. Every other resource is the administration
// endpoint's, text included.
type Consent struct {
	admin nativeauth.ResourceConsent
	// db reads the projects of the person. Nil offers none, so the model
	// endpoint offers nothing to approve.
	db nativeauth.Querier
}

// New composes the consent of the three resources. A nil pool
// reads no projects, so the model endpoint then offers nothing to approve.
func New(admin nativeauth.ResourceConsent, pool *pgxpool.Pool) Consent {
	consent := Consent{admin: admin}
	if pool != nil {
		consent.db = pool
	}
	return consent
}

// codingProject is a project of the person as the page names it.
type codingProject struct {
	id       objectids.ProjectID
	name     string
	personal bool
}

// personalProjectLabel is how the page names the person's own project.
const personalProjectLabel = "Your personal project"

func (p codingProject) label() string {
	if p.personal {
		return personalProjectLabel
	}
	return p.name
}

// projectsOf lists the projects the person belongs to and may bill: provisioned
// and not suspended, as the edge reads them at every call. The personal
// project comes first, then the others by name. A project is the personal one
// only when it has the personal name AND the person owns it: a project that
// somebody else made with that name is shown under its own name. Capped, so a person who belongs
// to very many projects still gets a page.
func projectsOf(ctx context.Context, db nativeauth.Querier, userID int64) ([]codingProject, error) {
	rows, err := db.Query(ctx, `
		SELECT DISTINCT project.id, project.name, (project.name = $2 AND project.owner_id = $1)
		FROM public.auth_core__project_user_role AS assignment
		JOIN centry.project AS project ON project.id = assignment.project_id
		WHERE assignment.user_id = $1 AND project.suspended IS FALSE AND project.create_success IS TRUE
		ORDER BY 3 DESC, 2, 1
		LIMIT 200`, userID, personalproject.NamePrefix+strconv.FormatInt(userID, 10))
	if err != nil {
		return nil, fmt.Errorf("read the projects of the person: %w", err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (codingProject, error) {
		var project codingProject
		err := row.Scan(&project.id, &project.name, &project.personal)
		return project, err
	})
}

// liveLifetimes are the lifetimes a session made now would carry: the idle time
// and the cap are the coding_clients section's, read at this consent.
func liveLifetimes(ctx context.Context, resource nativeauth.Resource) nativeauth.ResourceLifetimes {
	lifetimes := resource.Lifetimes
	if set, ok := (codingclients.LifetimeSource{}).ResourceLifetimes(ctx, nil, resource.Kind); ok {
		lifetimes.Idle, lifetimes.Session = set.Idle, set.Session
	}
	return lifetimes
}

// lifetimeSentence says how long a session of a resource lasts.
func lifetimeSentence(lifetimes nativeauth.ResourceLifetimes) string {
	return "This session stays signed in for up to " + days(lifetimes.Session) + " of use, and ends after " +
		days(lifetimes.Idle) + " without use. You can end it at any time in Settings, under Devices."
}

func days(d time.Duration) string {
	n := int(d / (24 * time.Hour))
	if n == 1 {
		return "1 day"
	}
	return strconv.Itoa(n) + " days"
}

func codingScopeOffer(kind nativeauth.ResourceKind) nativeauth.ResourceOffer {
	switch kind {
	case nativeauth.ResourceProjectMCP:
		return nativeauth.ResourceOffer{Title: "this project's tools and agents", Scopes: []nativeauth.ScopeOffer{
			{Name: nativeauth.ScopeProjectMCPTools, Group: "Project", Label: "List and call the tools your role allows", Preselected: true},
			{Name: nativeauth.ScopeProjectMCPAgents, Group: "Project", Label: "Run agents and pipelines tagged for MCP"},
		}}
	case nativeauth.ResourceModel:
		return nativeauth.ResourceOffer{Title: "the model endpoint", Scopes: []nativeauth.ScopeOffer{
			{Name: nativeauth.ScopeModelInvoke, Group: "Models", Label: "Use the models your project may use, within its budget", Preselected: true},
		}}
	}
	return nativeauth.ResourceOffer{}
}

func isCodingScope(scope string) bool {
	return scope == nativeauth.ScopeProjectMCPTools || scope == nativeauth.ScopeProjectMCPAgents ||
		scope == nativeauth.ScopeModelInvoke
}

// KnownScope implements nativeauth.ResourceConsent.
func (c Consent) KnownScope(scope string) bool {
	return isCodingScope(scope) || c.admin.KnownScope(scope)
}

// Class implements nativeauth.ResourceConsent. A coding scope acts for the
// person and spends, so it is the wider class.
func (c Consent) Class(scopes []string) string {
	if slices.ContainsFunc(scopes, isCodingScope) {
		return adminmcp.ScopeClassWrite
	}
	return c.admin.Class(scopes)
}

// Offer implements nativeauth.ResourceConsent.
func (c Consent) Offer(ctx context.Context, resource nativeauth.Resource, person auth.User) (nativeauth.ResourceOffer, error) {
	switch resource.Kind {
	case nativeauth.ResourceProjectMCP:
		return c.projectMCPOffer(ctx, resource)
	case nativeauth.ResourceModel:
		return c.modelOffer(ctx, resource, person)
	}
	return c.admin.Offer(ctx, resource, person)
}

func (c Consent) projectMCPOffer(ctx context.Context, resource nativeauth.Resource) (nativeauth.ResourceOffer, error) {
	offer := codingScopeOffer(resource.Kind)
	name := "project " + resource.ProjectID.String()
	if c.db != nil {
		var projectName string
		err := c.db.QueryRow(ctx, `SELECT name FROM centry.project WHERE id = $1`, resource.ProjectID).Scan(&projectName)
		switch {
		case err == nil:
			name = "project " + projectName
		case !errors.Is(err, pgx.ErrNoRows):
			return nativeauth.ResourceOffer{}, fmt.Errorf("read the project name: %w", err)
		}
	}
	offer.Title = "the tools and agents of " + name
	offer.Paragraph = "It asks to use the tools and agents of " + name + " in your name. It can list and call what " +
		"your role in that project allows, never more, and it cannot reach another project."
	offer.Lifetime = lifetimeSentence(liveLifetimes(ctx, resource))
	return offer, nil
}

func (c Consent) modelOffer(ctx context.Context, resource nativeauth.Resource, person auth.User) (nativeauth.ResourceOffer, error) {
	offer := codingScopeOffer(resource.Kind)
	offer.Paragraph = "It asks to use the model endpoint in your name. Its calls are billed to the project you choose " +
		"below, within that project's budget and the models it grants, unless a call names another project that you belong to."
	offer.Lifetime = lifetimeSentence(liveLifetimes(ctx, resource))
	owner, ok := person.OwningUserID()
	if !ok || c.db == nil {
		return nativeauth.ResourceOffer{}, nativeauth.ErrInvalidTarget
	}
	projects, err := projectsOf(ctx, c.db, owner)
	if err != nil {
		return nativeauth.ResourceOffer{}, err
	}
	if len(projects) == 0 {
		// Nothing to bill: no scope is offered, so nothing can be approved.
		return nativeauth.ResourceOffer{
			Title:   offer.Title,
			Nothing: "You do not belong to a project that can be billed, so there is nothing to approve. Ask a project administrator to add you to one.",
		}, nil
	}
	choice := &nativeauth.ProjectChoice{Label: "Bill the model calls to"}
	for _, project := range projects {
		choice.Options = append(choice.Options, nativeauth.ProjectOption{ID: project.id, Name: project.label()})
	}
	offer.Projects = choice
	return offer, nil
}
