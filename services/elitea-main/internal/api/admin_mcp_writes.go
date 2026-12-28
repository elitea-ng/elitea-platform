package api

// The writes and the stored facts of the plan tools that go through the
// console's own routes (ADR-0064 decision 5; stories M1.6 to M1.8, issues 3825
// to 3827): plan_onboard_team, plan_toolkit_access and plan_add_llm_provider.
//
// A step calls the console's route in this process, as the person, through the
// finished router (routerCaller), the way a read tool calls a GET. Every gate
// of the route runs. The step runner has admitted the step already and writes
// its audit row, so the Audit middleware leaves the in-process request out.
//
// The facts are rows of the platform's own database that a plan's state hash
// covers. Planning reads these and nothing else: no call leaves the process. No
// query here reads a secret: the vault, a client secret or the data of a
// credential row are not columns of any of them.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/assistantproject"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/identityproviders"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/scimdirectory"
)

var errRouteNotDeclared = errors.New("admin mcp: the route is not one that a write tool declares")

// routerCaller makes the declared writes through the finished router.
type routerCaller struct {
	root    http.Handler
	allowed map[string]bool
}

func newRouterCaller(root http.Handler) routerCaller {
	allowed := map[string]bool{}
	for _, decl := range adminmcp.WriteDecls() {
		for _, entry := range decl.Entries {
			allowed[entry.Method+" "+entry.Pattern] = true
		}
	}
	return routerCaller{root: root, allowed: allowed}
}

// Call serves one declared write.
func (c routerCaller) Call(ctx context.Context, call adminmcp.RouteCall) (adminmcp.Reply, error) {
	if !c.allowed[call.Method+" "+call.Route] || c.root == nil {
		return adminmcp.Reply{}, errRouteNotDeclared
	}
	target, escaped := call.Route, call.Route
	for name, value := range call.Path {
		target = strings.ReplaceAll(target, "{"+name+"}", value)
		escaped = strings.ReplaceAll(escaped, "{"+name+"}", url.PathEscape(value))
	}
	if strings.ContainsAny(escaped, "{}") {
		return adminmcp.Reply{}, errRouteNotDeclared
	}
	address := url.URL{Path: target, RawPath: escaped}
	// See routerGetter: the route context of POST /mcp/console must not be reused.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	if call.SignedInRecently {
		// The step runner admitted the step with the recent sign-in check of the
		// person's console request; see auth.ContextWithInProcessSignIn.
		ctx = auth.ContextWithInProcessSignIn(ctx)
	}
	var body *bytes.Reader
	if call.Body != nil {
		body = bytes.NewReader(call.Body)
	} else {
		body = bytes.NewReader(nil)
	}
	request, err := http.NewRequestWithContext(auth.ContextWithInProcessPrincipal(ctx, call.User), call.Method, address.String(), body)
	if err != nil {
		return adminmcp.Reply{}, err
	}
	request.Header.Set("Accept", "application/json")
	if call.Body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	// The reason the step runner admitted the step with, for the rule of the
	// action table that asks for one (the body of these routes is not a form).
	if call.Reason.Code != "" {
		request.Header.Set(adminaccess.ReasonCodeHeader, call.Reason.Code)
		request.Header.Set(adminaccess.ReasonHeader, url.PathEscape(call.Reason.Text))
	}
	request.RemoteAddr = "127.0.0.1:0"
	recorder := &boundedRecorder{header: http.Header{}, status: http.StatusOK}
	c.root.ServeHTTP(recorder, request)
	if recorder.over {
		return adminmcp.Reply{}, errReadTooLarge
	}
	return adminmcp.Reply{Status: recorder.status, Body: recorder.body}, nil
}

// planFacts reads the rows the three tools' state hashes cover.
type planFacts struct {
	pool    *pgxpool.Pool
	servers *mcpregistry.PrebuiltStore
}

func newPlanFacts(pool *pgxpool.Pool) planFacts {
	return planFacts{pool: pool, servers: mcpregistry.NewPrebuiltStore(pool)}
}

func (f planFacts) ProjectByName(ctx context.Context, name string) (objectids.ProjectID, bool, error) {
	var id objectids.ProjectID
	err := f.pool.QueryRow(ctx, `SELECT id FROM centry.project AS p WHERE p.name = $1 AND `+assistantproject.NotHidden("p.id")+` ORDER BY id LIMIT 1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ProjectID{}, false, nil
	}
	return id, err == nil, err
}

// ProjectName is the name of a project, to show beside its id.
func (f planFacts) ProjectName(ctx context.Context, project objectids.ProjectID) (string, bool, error) {
	var name string
	err := f.pool.QueryRow(ctx, `SELECT name FROM centry.project WHERE id = $1`, project.String()).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

// Roles are the roles of a project with the permissions each holds, or for the
// zero id the roles a new project is given when it is provisioned: the
// default-mode roles of the platform.
func (f planFacts) Roles(ctx context.Context, project objectids.ProjectID) ([]adminmcp.RoleInfo, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if project.IsZero() {
		rows, err = f.pool.Query(ctx, `
SELECT r.name, COALESCE(p.permission, '')
  FROM public.auth_core__role AS r
  LEFT JOIN public.auth_core__role_permission AS p ON p.role_id = r.id
 WHERE r.mode = 'default'
 ORDER BY r.name, p.permission`)
	} else {
		rows, err = f.pool.Query(ctx, `
SELECT r.name, COALESCE(p.permission, '')
  FROM public.auth_core__project_role AS r
  LEFT JOIN public.auth_core__project_role_permission AS p ON p.project_id = r.project_id AND p.role_id = r.id
 WHERE r.project_id = $1
 ORDER BY r.name, p.permission`, project.String())
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var roles []adminmcp.RoleInfo
	for rows.Next() {
		var name, permission string
		if err := rows.Scan(&name, &permission); err != nil {
			return nil, err
		}
		if len(roles) == 0 || roles[len(roles)-1].Name != name {
			roles = append(roles, adminmcp.RoleInfo{Name: name})
		}
		if permission != "" {
			last := &roles[len(roles)-1]
			last.Permissions = append(last.Permissions, permission)
		}
	}
	return roles, rows.Err()
}

func (f planFacts) Members(ctx context.Context, project objectids.ProjectID, emails []string) ([]string, error) {
	rows, err := f.pool.Query(ctx, `
SELECT DISTINCT lower(u.email)
  FROM public.auth_core__project_user_role AS m
  JOIN public.auth_core__user AS u ON u.id = m.user_id
 WHERE m.project_id = $1 AND lower(u.email) = ANY($2::text[])`, project.String(), emails)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var joined []string
	for rows.Next() {
		var email string
		if err := rows.Scan(&email); err != nil {
			return nil, err
		}
		joined = append(joined, email)
	}
	return joined, rows.Err()
}

func (f planFacts) ToolkitPolicy(ctx context.Context, toolkitType string) (string, error) {
	var availability string
	err := f.pool.QueryRow(ctx, `SELECT availability FROM centry.toolkit_type_policy WHERE toolkit_type = $1`, toolkitType).Scan(&availability)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return availability, err
}

func (f planFacts) ToolkitGrant(ctx context.Context, toolkitType string, project objectids.ProjectID) (string, error) {
	var availability string
	err := f.pool.QueryRow(ctx,
		`SELECT availability FROM centry.toolkit_type_project_grant WHERE toolkit_type = $1 AND project_id = $2`,
		toolkitType, project.String()).Scan(&availability)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return availability, err
}

func (f planFacts) Server(ctx context.Context, key string) (mcpregistry.PrebuiltServer, bool, error) {
	entry, err := f.servers.Lookup(ctx, key)
	if errors.Is(err, mcpregistry.ErrPrebuiltNotFound) {
		return mcpregistry.PrebuiltServer{}, false, nil
	}
	return entry, err == nil, err
}

func (f planFacts) ConnectorRequest(ctx context.Context, id objectids.ObjectID) (adminmcp.ConnectorState, bool, error) {
	var (
		state   adminmcp.ConnectorState
		changed time.Time
	)
	err := f.pool.QueryRow(ctx, `
SELECT state, updated_at, target_kind, target, toolkit_type, platform_wide, project_ids::text[], egress_hosts
  FROM centry.connector_requests WHERE id = $1`, id.String()).Scan(
		&state.State, &changed, &state.Kind, &state.Target, &state.ToolkitType, &state.PlatformWide, &state.ProjectIDs, &state.EgressHosts)
	if errors.Is(err, pgx.ErrNoRows) {
		return adminmcp.ConnectorState{}, false, nil
	}
	state.Changed = changed.UTC().Format(time.RFC3339Nano)
	return state, err == nil, err
}

// IdentityProviders are the stored identity providers. No secret is read: the row
// holds the name of a sealed value, not the value.
func (f planFacts) IdentityProviders(ctx context.Context) ([]identityproviders.Provider, error) {
	return identityproviders.NewStore(f.pool).List(ctx)
}

// GroupBinding is the stored binding of a group name. The members of the group
// are not read: a push changes them all the time and no step depends on them.
func (f planFacts) GroupBinding(ctx context.Context, name string) (scimdirectory.Group, bool, error) {
	var group scimdirectory.Group
	err := f.pool.QueryRow(ctx, `
SELECT binding.id, binding.display_name,
       COALESCE(binding.project_id, '00000000-0000-0000-0000-000000000000'::uuid), binding.role_name, binding.mode,
       COALESCE(project.name, '')
  FROM elitea_auth.scim_group_bindings AS binding
  LEFT JOIN centry.project AS project ON project.id = binding.project_id
 WHERE lower(binding.display_name) = lower($1)`, name).Scan(
		&group.ID, &group.DisplayName, &group.ProjectID, &group.RoleName, &group.Mode, &group.ProjectName)
	if errors.Is(err, pgx.ErrNoRows) {
		return scimdirectory.Group{}, false, nil
	}
	return group, err == nil, err
}

func (f planFacts) ProjectRoleNames(ctx context.Context, project objectids.ProjectID) ([]string, error) {
	return scimdirectory.NewStore(f.pool).ProjectRoleNames(ctx, project)
}

func (f planFacts) BindableAdministrationRole(ctx context.Context, name string) (bool, error) {
	options, err := scimdirectory.AdministrationRoleOptions(ctx, f.pool)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(options, func(option scimdirectory.AdministrationRoleOption) bool {
		return option.Name == name && option.Bindable
	}), nil
}

func (f planFacts) schema() (string, error) {
	schema := tenantschema.QuoteOrInvalid(apimw.PublicProjectID().String())
	if schema == "" {
		return "", errors.New("admin mcp: the public project has no schema")
	}
	return schema, nil
}

func (f planFacts) ProviderOf(ctx context.Context, title string) (adminmcp.ProviderRow, bool, error) {
	schema, err := f.schema()
	if err != nil {
		return adminmcp.ProviderRow{}, false, err
	}
	var row adminmcp.ProviderRow
	err = f.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT id::text, COALESCE(data->>'type', type, ''), COALESCE(data->>'api_base', '')
		   FROM %s.configuration WHERE section = 'ai_credentials' AND shared = true AND elitea_title = $1 ORDER BY seq LIMIT 1`, schema),
		title).Scan(&row.ID, &row.Type, &row.APIBase)
	if errors.Is(err, pgx.ErrNoRows) {
		return adminmcp.ProviderRow{}, false, nil
	}
	return row, err == nil, err
}

func (f planFacts) ModelOf(ctx context.Context, title string) (adminmcp.ModelRow, bool, error) {
	schema, err := f.schema()
	if err != nil {
		return adminmcp.ModelRow{}, false, err
	}
	var row adminmcp.ModelRow
	err = f.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT COALESCE(data->>'name', ''), COALESCE(data->'ai_credentials'->>'elitea_title', '')
		   FROM %s.configuration WHERE section <> 'ai_credentials' AND shared = true AND elitea_title = $1 ORDER BY seq LIMIT 1`, schema),
		title).Scan(&row.Name, &row.Provider)
	if errors.Is(err, pgx.ErrNoRows) {
		return adminmcp.ModelRow{}, false, nil
	}
	return row, err == nil, err
}

func (f planFacts) ModelPrice(ctx context.Context, provider, model string) (adminmcp.PriceRow, error) {
	var (
		row     adminmcp.PriceRow
		columns [6]*string
	)
	err := f.pool.QueryRow(ctx, `
SELECT input_cost_per_1m_tokens::text, output_cost_per_1m_tokens::text,
       input_cost_per_1m_seconds::text, output_cost_per_1m_seconds::text,
       input_cost_per_1m_characters::text, output_cost_per_1m_characters::text, price_overridden
  FROM gateway.gateway_models WHERE provider = $1 AND model_name = $2`, provider, model).Scan(
		&columns[0], &columns[1], &columns[2], &columns[3], &columns[4], &columns[5], &row.Overridden)
	if errors.Is(err, pgx.ErrNoRows) {
		return adminmcp.PriceRow{}, nil
	}
	if err != nil {
		return adminmcp.PriceRow{}, err
	}
	row.Found = true
	for i, value := range columns {
		if value != nil {
			row.Columns[i] = *value
		}
	}
	return row, nil
}
