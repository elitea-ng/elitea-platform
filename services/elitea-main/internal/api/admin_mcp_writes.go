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
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/tenantschema"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/mcpregistry"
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
	// See routerGetter: the route context of POST /mcp/admin must not be reused.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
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
	err := f.pool.QueryRow(ctx, `SELECT id FROM centry.project WHERE name = $1 ORDER BY id LIMIT 1`, name).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return objectids.ProjectID{}, false, nil
	}
	return id, err == nil, err
}

// RoleNames: the roles a project has, or for the zero id the roles a new
// project is given when it is provisioned (the default-mode roles of the
// platform and the system role).
func (f planFacts) RoleNames(ctx context.Context, project objectids.ProjectID) ([]string, error) {
	var (
		rows pgx.Rows
		err  error
	)
	if project.IsZero() {
		rows, err = f.pool.Query(ctx, `SELECT name FROM public.auth_core__role WHERE mode = 'default' ORDER BY name`)
	} else {
		rows, err = f.pool.Query(ctx, `SELECT name FROM public.auth_core__project_role WHERE project_id = $1 ORDER BY name`, project.String())
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		names = append(names, name)
	}
	if project.IsZero() && !slices.Contains(names, "system") {
		names = append(names, "system")
	}
	return names, rows.Err()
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

func (f planFacts) ProjectExists(ctx context.Context, project objectids.ProjectID) (bool, error) {
	var exists bool
	err := f.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM centry.project WHERE id = $1)`, project.String()).Scan(&exists)
	return exists, err
}

func (f planFacts) Server(ctx context.Context, key string) (adminmcp.ServerState, bool, error) {
	entry, err := f.servers.Lookup(ctx, key)
	if errors.Is(err, mcpregistry.ErrPrebuiltNotFound) {
		return adminmcp.ServerState{}, false, nil
	}
	if err != nil {
		return adminmcp.ServerState{}, false, err
	}
	return adminmcp.ServerState{DisplayName: entry.DisplayName, URL: entry.ServerURL, Enabled: entry.Enabled}, true, nil
}

func (f planFacts) ConnectorRequest(ctx context.Context, id objectids.ObjectID) (string, string, bool, error) {
	var (
		state   string
		changed time.Time
	)
	err := f.pool.QueryRow(ctx, `SELECT state, updated_at FROM centry.connector_requests WHERE id = $1`, id.String()).Scan(&state, &changed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", "", false, nil
	}
	return state, changed.UTC().Format(time.RFC3339Nano), err == nil, err
}

func (f planFacts) schema() (string, error) {
	schema := tenantschema.QuoteOrInvalid(apimw.PublicProjectID().String())
	if schema == "" {
		return "", errors.New("admin mcp: the public project has no schema")
	}
	return schema, nil
}

func (f planFacts) ProviderID(ctx context.Context, title string) (string, bool, error) {
	schema, err := f.schema()
	if err != nil {
		return "", false, err
	}
	var id string
	err = f.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT id::text FROM %s.configuration WHERE section = 'ai_credentials' AND shared = true AND elitea_title = $1 ORDER BY seq LIMIT 1`, schema),
		title).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return id, err == nil, err
}

func (f planFacts) ModelTaken(ctx context.Context, title string) (bool, error) {
	schema, err := f.schema()
	if err != nil {
		return false, err
	}
	var taken bool
	err = f.pool.QueryRow(ctx, fmt.Sprintf(
		`SELECT EXISTS (SELECT 1 FROM %s.configuration WHERE section <> 'ai_credentials' AND shared = true AND elitea_title = $1)`, schema),
		title).Scan(&taken)
	return taken, err
}

func (f planFacts) ModelPrice(ctx context.Context, provider, model string) (string, error) {
	var in, out *string
	err := f.pool.QueryRow(ctx, `
SELECT input_cost_per_1m_tokens::text, output_cost_per_1m_tokens::text
  FROM gateway.gateway_models WHERE provider = $1 AND model_name = $2`, provider, model).Scan(&in, &out)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s/%s", deref(in), deref(out)), nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
