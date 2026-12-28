package api

// The router's own GET for the grouped read tools of the administration MCP
// endpoint (ADR-0064 decision 3; story M0.6, issue 3815).
//
// A read tool does not query the data. It asks THIS router for the GET route of
// its view, in the same process, as the person: the route's own middleware
// (authentication, the gates, the maintenance window, the client version), its
// own permission check and its own handler answer. So a view can never show
// what the console would refuse, and there is no second query path to keep in
// step.
//
// The request carries the person as an in-process principal
// (auth.ContextWithInProcessPrincipal): the Auth middleware serves it without
// a credential, and the Audit middleware leaves it out, because the step
// runner writes the one audit row of the call.

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/agenticadmin/reads"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/adminmcp"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
)

// maxInProcessBody is the most a route may answer to a read tool. A route that
// answers more fails the read: the page is the bound, not this.
const maxInProcessBody = 4 << 20

var (
	errRouteNotInCatalogue = errors.New("admin mcp: the route is not in the read catalogue")
	errReadTooLarge        = errors.New("admin mcp: the route answered more than a read may hold")
)

// routerGetter makes the catalogue's GETs through the finished router.
type routerGetter struct {
	root      http.Handler
	catalogue *reads.Catalogue
}

// Get asks the router for the GET of a catalogue route.
func (g routerGetter) Get(
	ctx context.Context, user auth.User, route string, path map[string]string, query url.Values,
) (adminmcp.Reply, error) {
	// Fail closed: a route that the catalogue does not list is not reachable,
	// whatever called.
	if _, listed := g.catalogue.Route(route); !listed || g.root == nil {
		return adminmcp.Reply{}, errRouteNotInCatalogue
	}
	// The decoded path and its one escaped form: the URL escapes nothing twice.
	target, escaped := route, route
	for name, value := range path {
		target = strings.ReplaceAll(target, "{"+name+"}", value)
		escaped = strings.ReplaceAll(escaped, "{"+name+"}", url.PathEscape(value))
	}
	if strings.ContainsAny(escaped, "{}") {
		return adminmcp.Reply{}, errRouteNotInCatalogue
	}
	address := url.URL{Path: target, RawPath: escaped, RawQuery: query.Encode()}
	// The context of the call holds the route context of POST /mcp/console. A
	// router that finds one serves the request with it, so the GET would be
	// matched as a POST: it starts a route context of its own.
	ctx = context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	request, err := http.NewRequestWithContext(auth.ContextWithInProcessPrincipal(ctx, user), http.MethodGet, address.String(), nil)
	if err != nil {
		return adminmcp.Reply{}, err
	}
	request.Header.Set("Accept", "application/json")
	request.RemoteAddr = "127.0.0.1:0"
	recorder := &boundedRecorder{header: http.Header{}, status: http.StatusOK}
	g.root.ServeHTTP(recorder, request)
	if recorder.over {
		return adminmcp.Reply{}, errReadTooLarge
	}
	return adminmcp.Reply{Status: recorder.status, Body: recorder.body}, nil
}

// boundedRecorder keeps the status and the body of an answer, up to a bound.
type boundedRecorder struct {
	header http.Header
	status int
	wrote  bool
	body   []byte
	over   bool
}

func (r *boundedRecorder) Header() http.Header { return r.header }

func (r *boundedRecorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
}

func (r *boundedRecorder) Write(p []byte) (int, error) {
	r.wrote = true
	if len(r.body)+len(p) > maxInProcessBody {
		r.over = true
		return 0, errReadTooLarge
	}
	r.body = append(r.body, p...)
	return len(p), nil
}
