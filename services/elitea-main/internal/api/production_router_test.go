package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/elitea-ng/elitea-platform/libs/go/objectids"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/adminaccess"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware/authtest"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/oapiserver"
	agentexecutionapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/agentexecution"
	applicationskillsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/applicationskills"
	v2auth "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/auth"
	configurationapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/configurations"
	v2convs "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/conversations"
	indexingapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indexing"
	indextypesapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/indextypes"
	notificationsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/notifications"
	projectinfoapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projectinfo"
	v2projects "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/projects"
	promptcontextreadsapi "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/promptcontextreads"
	v2security "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/security"
	v2social "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/social"
	v2telemetry "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/telemetry"
	socialapp "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/application/social"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/db/sqlcgen"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/domain/applications"
	dbrepos "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/infra/db/repos"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/securitysignal/posture"
)

// reviewedRoutesRouter exercises mountReviewedProductionRoutes in isolation,
// the same way newProductionRouter's single call site does (#243 removed the
// only other call site, which ran through a standalone router that was dead
// in every real deployment; see NewRouter's doc comment). Building just the
// reviewed surface, without the broader legacy-parity registrations
// newProductionRouter also carries, keeps these tests focused on
// mountReviewedProductionRoutes' own per-field gating rather than on
// route-tree interactions with the rest of the router.
func reviewedRoutesRouter(cfg RouterConfig) chi.Router {
	r := chi.NewRouter()
	mountReviewedProductionRoutes(r, cfg, nil)
	return r
}

func TestProductionRouterMountsAllCurrentAgentExecutionPaths(t *testing.T) {
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentAgentStart: handler})

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodPost, "/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", http.StatusNoContent},
		{http.MethodPost, "/api/v2/elitea_core/regenerate/prompt_lib/00000000-0000-0000-0000-000000000002/message", http.StatusNoContent},
		{http.MethodPost, "/api/v2/elitea_core/continue_predict/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", http.StatusNoContent},
		{http.MethodGet, "/api/v2/elitea_core/continue_predict/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", http.StatusMethodNotAllowed},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%q", response.Code, test.want, response.Body.String())
			}
		})
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	response := httptest.NewRecorder()
	uncomposed.ServeHTTP(
		response,
		httptest.NewRequest(
			http.MethodPost,
			strings.NewReplacer(
				"{projectID}", "2",
				"{conversationID}", "conversation",
			).Replace(agentexecutionapi.CurrentContinuationPath),
			nil,
		),
	)
	if response.Code != http.StatusNotFound {
		t.Fatalf("uncomposed continuation status=%d", response.Code)
	}
}

func TestProductionRouterMountsCurrentAgentCancelOnlyWhenComposed(t *testing.T) {
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	path := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000002/10000000-0000-4000-8000-000000000051"
	for _, test := range []struct {
		name   string
		router http.Handler
		method string
		want   int
	}{
		{name: "delete", router: reviewedRoutesRouter(RouterConfig{CurrentAgentCancel: handler}), method: http.MethodDelete, want: http.StatusNoContent},
		{name: "wrong method", router: reviewedRoutesRouter(RouterConfig{CurrentAgentCancel: handler}), method: http.MethodGet, want: http.StatusMethodNotAllowed},
		{name: "uncomposed", router: reviewedRoutesRouter(RouterConfig{}), method: http.MethodDelete, want: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.router.ServeHTTP(response, httptest.NewRequest(test.method, path, nil))
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%q", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestProductionRouterMountsCurrentAgentSteeringOnlyWhenComposed(t *testing.T) {
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusTeapot)
	})
	queue := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000002/10000000-0000-4000-8000-000000000051/steering"
	item := queue + "/10000000-0000-4000-8000-000000000052"
	composed := reviewedRoutesRouter(RouterConfig{CurrentAgentSteering: handler})
	// A composed cancel route must not make the steering paths reachable.
	uncomposed := reviewedRoutesRouter(RouterConfig{CurrentAgentCancel: handler})
	for _, test := range []struct {
		name   string
		router http.Handler
		method string
		path   string
		want   int
	}{
		{name: "queue", router: composed, method: http.MethodPost, path: queue, want: http.StatusTeapot},
		{name: "list", router: composed, method: http.MethodGet, path: queue, want: http.StatusTeapot},
		{name: "edit", router: composed, method: http.MethodPatch, path: item, want: http.StatusTeapot},
		{name: "remove", router: composed, method: http.MethodDelete, path: item, want: http.StatusTeapot},
		{name: "queue wrong method", router: composed, method: http.MethodPut, path: queue, want: http.StatusMethodNotAllowed},
		{name: "uncomposed queue", router: uncomposed, method: http.MethodPost, path: queue, want: http.StatusNotFound},
		{name: "uncomposed item", router: uncomposed, method: http.MethodDelete, path: item, want: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%q", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestProductionRouterMountsExecutionInterruptsOnlyWhenComposed(t *testing.T) {
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusTeapot)
	})
	list := "/api/v2/elitea_core/task/prompt_lib/00000000-0000-0000-0000-000000000002/10000000-0000-4000-8000-000000000051/interrupts"
	decide := list + "/node-1/decision"
	composed := reviewedRoutesRouter(RouterConfig{CurrentExecutionInterrupts: handler})
	// A composed cancel route must not make the interrupt paths reachable.
	uncomposed := reviewedRoutesRouter(RouterConfig{CurrentAgentCancel: handler})
	for _, test := range []struct {
		name   string
		router http.Handler
		method string
		path   string
		want   int
	}{
		{name: "list", router: composed, method: http.MethodGet, path: list, want: http.StatusTeapot},
		{name: "decide", router: composed, method: http.MethodPost, path: decide, want: http.StatusTeapot},
		{name: "list wrong method", router: composed, method: http.MethodPost, path: list, want: http.StatusMethodNotAllowed},
		{name: "decide wrong method", router: composed, method: http.MethodGet, path: decide, want: http.StatusMethodNotAllowed},
		{name: "list uncomposed", router: uncomposed, method: http.MethodGet, path: list, want: http.StatusNotFound},
		{name: "decide uncomposed", router: uncomposed, method: http.MethodPost, path: decide, want: http.StatusNotFound},
		{name: "list empty config", router: reviewedRoutesRouter(RouterConfig{}), method: http.MethodGet, path: list, want: http.StatusNotFound},
		{name: "decide empty config", router: reviewedRoutesRouter(RouterConfig{}), method: http.MethodPost, path: decide, want: http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%q", response.Code, test.want, response.Body.String())
			}
		})
	}
}

func TestProductionRouterMountsCurrentApplicationTaskOnlyWhenComposed(t *testing.T) {
	// Both verbs ride ONE handler, so a mount that registered only the DELETE —
	// the shape the legacy SPA's dead mutation would still have exercised —
	// would leave the poll answering 405 while the stop worked, and nothing
	// else in this suite would notice.
	handler := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusTeapot)
	})
	path := "/api/v2/elitea_core/application_task/prompt_lib/00000000-0000-0000-0000-000000000002/10000000-0000-4000-8000-000000000051"
	for _, test := range []struct {
		name   string
		router http.Handler
		method string
		want   int
	}{
		{
			name:   "status",
			router: reviewedRoutesRouter(RouterConfig{CurrentApplicationTask: handler}),
			method: http.MethodGet,
			want:   http.StatusTeapot,
		},
		{
			name:   "cancel",
			router: reviewedRoutesRouter(RouterConfig{CurrentApplicationTask: handler}),
			method: http.MethodDelete,
			want:   http.StatusTeapot,
		},
		{
			name:   "wrong method",
			router: reviewedRoutesRouter(RouterConfig{CurrentApplicationTask: handler}),
			method: http.MethodPost,
			want:   http.StatusMethodNotAllowed,
		},
		{
			name:   "uncomposed status",
			router: reviewedRoutesRouter(RouterConfig{}),
			method: http.MethodGet,
			want:   http.StatusNotFound,
		},
		{
			name:   "uncomposed cancel",
			router: reviewedRoutesRouter(RouterConfig{}),
			method: http.MethodDelete,
			want:   http.StatusNotFound,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			test.router.ServeHTTP(response, httptest.NewRequest(test.method, path, nil))
			if response.Code != test.want {
				t.Fatalf("status=%d want=%d body=%q", response.Code, test.want, response.Body.String())
			}
		})
	}
}

type productionChatConfigReader struct{}

func (productionChatConfigReader) GetCurrentChatConfig(context.Context, objectids.ProjectID) (promptcontextreadsapi.CurrentChatConfig, error) {
	return promptcontextreadsapi.CurrentChatConfig{
		ChatMaxUploadCount:       "10",
		ChatMaxUploadSizeMB:      "150",
		ChatMaxFileUploadSizeMB:  "150",
		ChatMaxImageUploadCount:  "10",
		ChatMaxImageUploadSizeMB: "3",
	}, nil
}

type productionProjectContextReader struct{}

func (productionProjectContextReader) GetCurrentProjectContext(context.Context, objectids.ProjectID) (promptcontextreadsapi.CurrentProjectContext, error) {
	return promptcontextreadsapi.CurrentProjectContext{Content: "", Enabled: true}, nil
}

type productionPromptContextPermissionResolver struct{}

func (productionPromptContextPermissionResolver) ResolvePermissions(
	context.Context,
	auth.User,
	string,
	string,
) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{
		UserID: objectids.UserIDFromTestNumber(11),
		Permissions: []string{
			promptcontextreadsapi.CurrentChatConfigPermission,
			promptcontextreadsapi.CurrentProjectContextPermission,
		},
	}, nil
}

func TestProductionRouterMountsOnlyCurrentPromptContextGETs(t *testing.T) {
	routes, err := promptcontextreadsapi.NewCurrentRoutes(
		productionChatConfigReader{},
		productionProjectContextReader{},
		middleware.AuthConfig{
			PrincipalValidator: productionProjectPrincipalValidator{},
			FormSessions:       authtest.FormSessions{},
		},
		productionPromptContextPermissionResolver{},
	)
	if err != nil {
		t.Fatal(err)
	}
	// mountReviewedProductionRoutes registers only the chat-config GET for
	// CurrentPromptContextReads. The current project-context GET/PUT/DELETE is owned
	// unconditionally by newProductionRouter's broad coreHandler.ProjectContext
	// registration at the same literal path
	// (promptcontextreadsapi.CurrentProjectContextPath) even when
	// CurrentPromptContextReads is composed — see
	// internal/api/v2/promptcontextreads/CURRENT_PARITY_EVIDENCE.md and
	// mountReviewedProductionRoutes' doc comment — so asserting its behavior
	// belongs with the broad router's own tests, not this reviewed-surface
	// unit test.
	router := reviewedRoutesRouter(RouterConfig{CurrentPromptContextReads: routes})
	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/api/v2/elitea_core/chat_config/prompt_lib/00000000-0000-0000-0000-000000000007", http.StatusOK},
		{http.MethodGet, "/api/v2/elitea_core/chat_config/default/7", http.StatusNotFound},
	} {
		request := httptest.NewRequest(test.method, test.path, nil)
		request.RemoteAddr = "10.0.0.8:43120"
		authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != test.want {
			t.Fatalf("%s %s status=%d want=%d body=%q", test.method, test.path, response.Code, test.want, response.Body.String())
		}
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	for _, path := range []string{
		"/api/v2/elitea_core/chat_config/prompt_lib/00000000-0000-0000-0000-000000000007",
	} {
		response := httptest.NewRecorder()
		uncomposed.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusNotFound {
			t.Fatalf("uncomposed %s status=%d", path, response.Code)
		}
	}
}

func TestProductionAuthRoutesRequireTheFormRoutes(t *testing.T) {
	if _, err := NewProductionAuthRoutes(nil); !errors.Is(err, ErrInvalidProductionAuthRoutes) {
		t.Fatalf("error = %v, want %v", err, ErrInvalidProductionAuthRoutes)
	}
}

func TestProductionRouterMountsOnlyReviewedAuthEdges(t *testing.T) {
	browser := chi.NewRouter()
	browser.Get("/login", func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	browser.Post("/form/authorize", func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	authRoutes, err := NewProductionAuthRoutes(browser)
	if err != nil {
		t.Fatal(err)
	}
	router := NewRouter(RouterConfig{ProductionAuth: authRoutes})

	for _, route := range []struct {
		method string
		path   string
		want   int
	}{
		// The Form router is served under /auth with the prefix stripped
		// (auth_paths.go). The old prefix is not mounted, and neither the
		// forward-auth check nor the edge's /internal/auth/main exists any
		// more (#1359).
		{http.MethodGet, "/auth/login", http.StatusNoContent},
		{http.MethodPost, "/auth/form/authorize", http.StatusNoContent},
		{http.MethodPost, "/auth/auth_form/authorize", http.StatusNotFound},
		{http.MethodGet, "/forward-" + "auth/login", http.StatusNotFound},
		{http.MethodGet, "/internal/auth/main", http.StatusNotFound},
		{http.MethodGet, "/auth/check", http.StatusNotFound},
		{http.MethodGet, "/auth/info", http.StatusNotFound},
		{http.MethodPost, "/internal/auth/main", http.StatusNotFound},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(route.method, route.path, nil))
			if recorder.Code != route.want {
				t.Fatalf("status = %d, want %d", recorder.Code, route.want)
			}
		})
	}
}

func TestCompatibilityRouterRetainsReviewedProductionAuthEdges(t *testing.T) {
	browser := chi.NewRouter()
	browser.Get("/login", func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	agentStart := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-Reviewed-Agent-Route", "true")
		writer.WriteHeader(http.StatusAccepted)
	})
	authRoutes, err := NewProductionAuthRoutes(browser)
	if err != nil {
		t.Fatal(err)
	}

	// AppsRepo is one of the broad compatibility repositories, and it forces
	// the compatibility router until that API has moved to production routes.
	router := NewRouter(RouterConfig{
		ProductionAuth:    authRoutes,
		CurrentAgentStart: agentStart,
		AppsRepo:          struct{ applications.Repository }{},
	})

	for _, route := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/auth/login", http.StatusNoContent},
		{http.MethodGet, "/internal/auth/main", http.StatusNotFound},
		{http.MethodPost, "/internal/auth/main", http.StatusNotFound},
		{http.MethodPost, "/api/v2/elitea_core/messages/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", http.StatusAccepted},
		{http.MethodPost, "/api/v2/elitea_core/regenerate/prompt_lib/00000000-0000-0000-0000-000000000002/message", http.StatusAccepted},
		{http.MethodPost, "/api/v2/elitea_core/continue_predict/prompt_lib/00000000-0000-0000-0000-000000000002/conversation", http.StatusAccepted},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(route.method, route.path, nil))
			if recorder.Code != route.want {
				t.Fatalf("status = %d, want %d", recorder.Code, route.want)
			}
			if route.want == http.StatusAccepted && recorder.Header().Get("X-Reviewed-Agent-Route") != "true" {
				t.Fatal("request did not reach the reviewed current-agent route")
			}
		})
	}
}

type productionProjectStore struct{}

func (productionProjectStore) ListCurrentUserProjects(
	context.Context,
	sqlcgen.ListCurrentUserProjectsParams,
) ([]sqlcgen.ListCurrentUserProjectsRow, error) {
	return []sqlcgen.ListCurrentUserProjectsRow{}, nil
}

type productionProjectPrincipalValidator struct{}

func (productionProjectPrincipalValidator) ValidatePrincipal(_ context.Context, user auth.User) (auth.User, error) {
	return user, nil
}

type productionProjectPermissionResolver struct{}

func (productionProjectPermissionResolver) ResolvePermissions(
	context.Context,
	auth.User,
	string,
	string,
) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{}, nil
}

func (productionProjectPermissionResolver) ResolveMembershipPermissions(
	context.Context,
	auth.User,
	string,
) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{}, nil
}

func TestProductionRouterMountsOnlyExactCurrentProjectListPath(t *testing.T) {
	projectList, err := v2projects.NewCurrentProjectListRoute(
		productionProjectStore{},
		middleware.AuthConfig{
			PrincipalValidator: productionProjectPrincipalValidator{},
			FormSessions:       authtest.FormSessions{},
		},
		productionProjectPermissionResolver{},
	)
	if err != nil {
		t.Fatal(err)
	}
	router := reviewedRoutesRouter(RouterConfig{CurrentProjectList: projectList})

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{method: http.MethodGet, path: v2projects.CurrentProjectListPath, want: http.StatusUnauthorized},
		{method: http.MethodPost, path: v2projects.CurrentProjectListPath, want: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/projects/project/default", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/api/v2/projects/project/prompt_lib", want: http.StatusNotFound},
		// The list names no project: an id after it is no route.
		{method: http.MethodGet, path: "/api/v2/projects/project/default/00000000-0000-0000-0000-000000000002", want: http.StatusNotFound},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
}

type productionSocialAuthorsReader struct {
	calls int
}

func (reader *productionSocialAuthorsReader) ListCurrentProjectAuthors(context.Context, objectids.ProjectID) ([]socialapp.CurrentAuthor, error) {
	reader.calls++
	return []socialapp.CurrentAuthor{}, nil
}

type productionSocialAuthorsPermissionResolver struct{}

func (productionSocialAuthorsPermissionResolver) ResolvePermissions(
	context.Context,
	auth.User,
	string,
	string,
) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{
		UserID:      objectids.UserIDFromTestNumber(41),
		Permissions: []string{v2social.CurrentAuthorsPermission},
	}, nil
}

func TestProductionRouterMountsOnlyExactCurrentSocialAuthorsPaths(t *testing.T) {
	reader := &productionSocialAuthorsReader{}
	authors, err := v2social.NewCurrentAuthorsRoute(
		reader,
		middleware.AuthConfig{
			PrincipalValidator: productionProjectPrincipalValidator{},
			FormSessions:       authtest.FormSessions{},
		},
		productionSocialAuthorsPermissionResolver{},
	)
	if err != nil {
		t.Fatal(err)
	}
	router := reviewedRoutesRouter(RouterConfig{CurrentSocialAuthors: authors})

	for _, target := range []string{
		"/api/v2/social/authors/00000000-0000-0000-0000-000000000007",
		"/api/v2/social/authors/default/00000000-0000-0000-0000-000000000007?limit=5&sort_by=name",
	} {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.RemoteAddr = "10.0.0.8:43120"
		authtest.SignIn(request, "00000000-0000-0000-0000-000000000041")
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, request)
		if recorder.Code != http.StatusOK || recorder.Body.String() != "[]\n" {
			t.Fatalf("GET %s status=%d body=%q", target, recorder.Code, recorder.Body.String())
		}
	}
	if reader.calls != 2 {
		t.Fatalf("reader calls=%d want=2", reader.calls)
	}

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{method: http.MethodPost, path: "/api/v2/social/authors/00000000-0000-0000-0000-000000000007", want: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/api/v2/social/authors/console/00000000-0000-0000-0000-000000000007", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/api/v2/social/authors/00000000-0000-0000-0000-000000000007/extra", want: http.StatusNotFound},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
		if recorder.Code != test.want {
			t.Fatalf("%s %s status=%d want=%d", test.method, test.path, recorder.Code, test.want)
		}
	}

	unmounted := reviewedRoutesRouter(RouterConfig{})
	recorder := httptest.NewRecorder()
	unmounted.ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodGet, "/api/v2/social/authors/00000000-0000-0000-0000-000000000007", nil),
	)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("uncomposed status=%d", recorder.Code)
	}
}

type productionProjectInfoReader struct {
	calls     int
	projectID objectids.ProjectID
}

func (reader *productionProjectInfoReader) GetCurrentProjectInfo(_ context.Context, projectID objectids.ProjectID) (projectinfoapi.CurrentProjectInfo, error) {
	reader.calls++
	reader.projectID = projectID
	return projectinfoapi.CurrentProjectInfo{
		TeammatesCount: 2,
		IconMeta:       []byte(`{"url":"/project-icons/seven.svg"}`),
	}, nil
}

type productionProjectInfoPermissionResolver struct{}

func (productionProjectInfoPermissionResolver) ResolvePermissions(
	_ context.Context,
	user auth.User,
	mode string,
	projectID string,
) (auth.PermissionResolution, error) {
	if user.UserID != "00000000-0000-0000-0000-000000000011" || mode != projectinfoapi.CurrentProjectInfoMode ||
		projectID != "00000000-0000-0000-0000-000000000007" {
		return auth.PermissionResolution{}, errors.New("unexpected project-info authorization input")
	}
	return auth.PermissionResolution{
		UserID:      objectids.UserIDFromTestNumber(11),
		Permissions: []string{projectinfoapi.CurrentProjectInfoPermission},
	}, nil
}

func TestProductionRouterMountsOnlyExactCurrentProjectInfoPathWhenComposed(t *testing.T) {
	reader := &productionProjectInfoReader{}
	projectInfo, err := projectinfoapi.NewCurrentProjectInfoRoute(
		reader,
		middleware.AuthConfig{
			PrincipalValidator: productionProjectPrincipalValidator{},
			FormSessions:       authtest.FormSessions{},
		},
		productionProjectInfoPermissionResolver{},
	)
	if err != nil {
		t.Fatal(err)
	}
	router := reviewedRoutesRouter(RouterConfig{CurrentProjectInfo: projectInfo})

	for _, test := range []struct {
		method        string
		path          string
		authenticated bool
		want          int
	}{
		{
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/project_info/prompt_lib/00000000-0000-0000-0000-000000000007/project-info",
			authenticated: true,
			want:          http.StatusOK,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/project_info/prompt_lib/00000000-0000-0000-0000-000000000007/project-info",
			want:   http.StatusUnauthorized,
		},
		{
			method: http.MethodPut,
			path:   "/api/v2/elitea_core/project_info/prompt_lib/00000000-0000-0000-0000-000000000007/project-info",
			want:   http.StatusMethodNotAllowed,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/project_info/default/7/project-info",
			want:   http.StatusNotFound,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/project_info/prompt_lib/00000000-0000-0000-0000-000000000007/project-info/extra",
			want:   http.StatusNotFound,
		},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(test.method, test.path, nil)
			if test.authenticated {
				authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
			}
			router.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf(
					"status = %d, want %d; body=%s",
					recorder.Code,
					test.want,
					recorder.Body.String(),
				)
			}
			if test.want == http.StatusOK &&
				recorder.Body.String() !=
					"{\"teammates_count\":2,\"icon_meta\":{\"url\":\"/project-icons/seven.svg\"}}\n" {
				t.Fatalf("successful body=%q", recorder.Body.String())
			}
		})
	}
	if reader.calls != 1 || reader.projectID != testProject7 {
		t.Fatalf("reader calls=%d project=%s", reader.calls, reader.projectID)
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	recorder := httptest.NewRecorder()
	uncomposed.ServeHTTP(
		recorder,
		httptest.NewRequest(
			http.MethodGet,
			"/api/v2/elitea_core/project_info/prompt_lib/00000000-0000-0000-0000-000000000007/project-info",
			nil,
		),
	)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("uncomposed project-info status=%d", recorder.Code)
	}
}

type productionIndexTypesReader struct {
	calls     int
	projectID objectids.ProjectID
}

func (reader *productionIndexTypesReader) GetCurrentIndexTypes(_ context.Context, projectID objectids.ProjectID) (indextypesapi.CurrentIndexTypes, error) {
	reader.calls++
	reader.projectID = projectID
	return indextypesapi.CurrentIndexTypes{
		DocumentTypes: map[string]string{".txt": "text/plain"},
		ImageTypes:    map[string]string{".png": "image/png"},
		CodeTypes:     map[string]string{".go": "text/x-go"},
	}, nil
}

type productionIndexTypesPermissionResolver struct{}

func (productionIndexTypesPermissionResolver) ResolvePermissions(
	_ context.Context,
	user auth.User,
	mode string,
	projectID string,
) (auth.PermissionResolution, error) {
	if user.UserID != "00000000-0000-0000-0000-000000000011" || mode != indextypesapi.CurrentIndexTypesMode ||
		projectID != "00000000-0000-0000-0000-000000000007" {
		return auth.PermissionResolution{}, errors.New("unexpected index-types authorization input")
	}
	return auth.PermissionResolution{
		UserID:      objectids.UserIDFromTestNumber(11),
		Permissions: []string{indextypesapi.CurrentIndexTypesPermission},
	}, nil
}

func TestProductionRouterMountsOnlyExactCurrentIndexTypesPathWhenComposed(t *testing.T) {
	reader := &productionIndexTypesReader{}
	indexTypes, err := indextypesapi.NewCurrentIndexTypesRoute(
		reader,
		middleware.AuthConfig{
			PrincipalValidator: productionProjectPrincipalValidator{},
			FormSessions:       authtest.FormSessions{},
		},
		productionIndexTypesPermissionResolver{},
	)
	if err != nil {
		t.Fatal(err)
	}
	router := reviewedRoutesRouter(RouterConfig{CurrentIndexTypes: indexTypes})

	for _, test := range []struct {
		method        string
		path          string
		authenticated bool
		want          int
	}{
		{
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/index_types/prompt_lib/00000000-0000-0000-0000-000000000007",
			authenticated: true,
			want:          http.StatusOK,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/index_types/prompt_lib/00000000-0000-0000-0000-000000000007",
			want:   http.StatusUnauthorized,
		},
		{
			method: http.MethodPost,
			path:   "/api/v2/elitea_core/index_types/prompt_lib/00000000-0000-0000-0000-000000000007",
			want:   http.StatusMethodNotAllowed,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/index_types/default/7",
			want:   http.StatusNotFound,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/index_types/prompt_lib/00000000-0000-0000-0000-000000000007/extra",
			want:   http.StatusNotFound,
		},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(test.method, test.path, nil)
			if test.authenticated {
				authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
			}
			router.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf(
					"status = %d, want %d; body=%s",
					recorder.Code,
					test.want,
					recorder.Body.String(),
				)
			}
			// One body, both key sets (#394): the published
			// DocumentLoadersResponse keys the generated apps/elitea-web
			// client reads, beside the legacy maps apps/elitea-ui reads. Each
			// item lists the extensions of the map its `type` names, so the
			// two halves cannot disagree.
			if test.want == http.StatusOK &&
				recorder.Body.String() !=
					"{\"items\":["+
						"{\"type\":\"document_types\",\"name\":\"Document types\","+
						"\"description\":\"File extensions the indexer loads as documents.\","+
						"\"supported_extensions\":[\".txt\"]},"+
						"{\"type\":\"image_types\",\"name\":\"Image types\","+
						"\"description\":\"File extensions the indexer loads as images.\","+
						"\"supported_extensions\":[\".png\"]},"+
						"{\"type\":\"code_types\",\"name\":\"Code types\","+
						"\"description\":\"File extensions the indexer loads as plain-text code.\","+
						"\"supported_extensions\":[\".go\"]}"+
						"],\"total\":3,"+
						"\"document_types\":{\".txt\":\"text/plain\"},"+
						"\"image_types\":{\".png\":\"image/png\"},"+
						"\"code_types\":{\".go\":\"text/x-go\"}}\n" {
				t.Fatalf("successful body=%q", recorder.Body.String())
			}
		})
	}
	if reader.calls != 1 || reader.projectID != testProject7 {
		t.Fatalf("reader calls=%d project=%s", reader.calls, reader.projectID)
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	recorder := httptest.NewRecorder()
	uncomposed.ServeHTTP(
		recorder,
		httptest.NewRequest(
			http.MethodGet,
			"/api/v2/elitea_core/index_types/prompt_lib/00000000-0000-0000-0000-000000000007",
			nil,
		),
	)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("uncomposed index-types status=%d", recorder.Code)
	}
}

type productionApplicationSkillsReader struct {
	calls        int
	projectID    objectids.ProjectID
	appVersionID objectids.ApplicationVersionID
}

func (reader *productionApplicationSkillsReader) ListCurrentApplicationSkills(_ context.Context, projectID objectids.ProjectID, appVersionID objectids.ApplicationVersionID) ([]applicationskillsapi.CurrentApplicationSkill, error) {
	reader.calls++
	reader.projectID = projectID
	reader.appVersionID = appVersionID
	return []applicationskillsapi.CurrentApplicationSkill{
		{
			Name:           "deploy",
			Description:    "Deploy safely",
			SkillID:        objectids.SkillIDFromTestNumber(17),
			VersionID:      new(objectids.SkillVersionIDFromTestNumber(19)),
			VersionName:    "release",
			VersionMissing: false,
		},
	}, nil
}

type productionApplicationSkillsPermissionResolver struct{}

func (productionApplicationSkillsPermissionResolver) ResolvePermissions(
	_ context.Context,
	user auth.User,
	mode string,
	projectID string,
) (auth.PermissionResolution, error) {
	if user.UserID != "00000000-0000-0000-0000-000000000011" ||
		mode != applicationskillsapi.CurrentApplicationSkillsMode ||
		projectID != "00000000-0000-0000-0000-000000000007" {
		return auth.PermissionResolution{}, errors.New(
			"unexpected application-skills authorization input",
		)
	}
	return auth.PermissionResolution{
		UserID: objectids.UserIDFromTestNumber(11),
		Permissions: []string{
			applicationskillsapi.CurrentApplicationSkillsPermission,
		},
	}, nil
}

func TestProductionRouterMountsOnlyExactCurrentApplicationSkillsPathWhenComposed(
	t *testing.T,
) {
	reader := &productionApplicationSkillsReader{}
	route, err := applicationskillsapi.NewCurrentApplicationSkillsRoute(
		reader,
		middleware.AuthConfig{
			PrincipalValidator: productionProjectPrincipalValidator{},
			FormSessions:       authtest.FormSessions{},
		},
		productionApplicationSkillsPermissionResolver{},
	)
	if err != nil {
		t.Fatal(err)
	}
	router := reviewedRoutesRouter(RouterConfig{CurrentApplicationSkills: route})

	for _, test := range []struct {
		method        string
		path          string
		authenticated bool
		want          int
		wantBody      string
	}{
		{
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/00000000-0000-0000-0000-000000000031",
			authenticated: true,
			want:          http.StatusOK,
			// One body, both clients (#395): `items` is the published
			// SkillsList contract apps/elitea-web reads, `skills` and
			// `max_skills` are the legacy keys apps/elitea-ui reads. Issue 3895:
			// a reader that did not read the frontmatter gives `user_invocable`
			// true in `items` only.
			wantBody: fmt.Sprintf("{\"items\":[{\"id\":\"%[1]s\",\"project_id\":\"%[3]s\",\"name\":\"deploy\","+
				"\"description\":\"Deploy safely\",\"type\":\"skill\",\"is_default\":false,"+
				"\"user_invocable\":true,"+
				"\"created_at\":\"0001-01-01T00:00:00Z\",\"updated_at\":\"0001-01-01T00:00:00Z\"}],"+
				"\"total\":1,\"page\":1,\"page_size\":1,\"total_pages\":1,"+
				"\"skills\":[{\"name\":\"deploy\",\"description\":\"Deploy safely\",\"skill_id\":\"%[1]s\","+
				"\"version_id\":\"%[2]s\",\"version_name\":\"release\",\"version_missing\":false,"+
				"\"icon_meta\":null}],\"max_skills\":50}\n",
				objectids.SkillIDFromTestNumber(17), objectids.SkillVersionIDFromTestNumber(19), testProject7),
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/31",
			want:   http.StatusUnauthorized,
		},
		{
			method: http.MethodPost,
			path:   "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/31",
			want:   http.StatusMethodNotAllowed,
		},
		{
			method: http.MethodGet,
			// A version that is not a GUID reads as a version nobody has (ADR-0068).
			path:          "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/not-an-id",
			authenticated: true,
			want:          http.StatusOK,
			wantBody:      "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/0",
			authenticated: true,
			want:          http.StatusOK,
			wantBody:      "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			method:        http.MethodGet,
			path:          "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/9999999999999999999999999999999999999999",
			authenticated: true,
			want:          http.StatusOK,
			wantBody:      "{\"items\":[],\"total\":0,\"page\":1,\"page_size\":0,\"total_pages\":0,\"skills\":[],\"max_skills\":50}\n",
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/application_skills/default/7/31",
			want:   http.StatusNotFound,
		},
		{
			method: http.MethodGet,
			path:   "/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/31/extra",
			want:   http.StatusNotFound,
		},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(test.method, test.path, nil)
			if test.authenticated {
				authtest.SignIn(request, "00000000-0000-0000-0000-000000000011")
			}
			router.ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf(
					"status = %d, want %d; body=%s",
					recorder.Code,
					test.want,
					recorder.Body.String(),
				)
			}
			if test.wantBody != "" && recorder.Body.String() != test.wantBody {
				t.Fatalf(
					"body=%q want=%q",
					recorder.Body.String(),
					test.wantBody,
				)
			}
		})
	}
	if reader.calls != 1 || reader.projectID != testProject7 || reader.appVersionID != objectids.ApplicationVersionIDFromTestNumber(31) {
		t.Fatalf(
			"reader calls=%d project=%s app_version=%s",
			reader.calls,
			reader.projectID,
			reader.appVersionID,
		)
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	recorder := httptest.NewRecorder()
	uncomposed.ServeHTTP(
		recorder,
		httptest.NewRequest(
			http.MethodGet,
			"/api/v2/elitea_core/application_skills/prompt_lib/00000000-0000-0000-0000-000000000007/31",
			nil,
		),
	)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("uncomposed application-skills status=%d", recorder.Code)
	}
}

func TestProductionRouterMountsOnlyExactCurrentIndexStartPathWhenComposed(t *testing.T) {
	calls := 0
	indexStart := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		if projectID := chi.URLParam(request, "projectID"); projectID != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("projectID = %q, want 7", projectID)
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentIndexStart: indexStart})

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{method: http.MethodPost, path: "/api/v2/elitea_core/test_toolkit_tool/prompt_lib/00000000-0000-0000-0000-000000000007?await_response=false", want: http.StatusNoContent},
		{method: http.MethodGet, path: "/api/v2/elitea_core/test_toolkit_tool/prompt_lib/00000000-0000-0000-0000-000000000007", want: http.StatusMethodNotAllowed},
		{method: http.MethodPost, path: "/api/v2/elitea_core/test_toolkit_tool/prompt_lib/00000000-0000-0000-0000-000000000007/extra", want: http.StatusNotFound},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("index start calls = %d, want 1", calls)
	}
	if indexingapi.CurrentIndexStartPath != "/api/v2/elitea_core/test_toolkit_tool/prompt_lib/{projectID}" {
		t.Fatalf("current index path drifted: %s", indexingapi.CurrentIndexStartPath)
	}
}

func TestProductionRouterMountsOnlyExactCurrentIndexCancelPathWhenComposed(t *testing.T) {
	calls := 0
	indexCancel := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		for parameter, want := range map[string]string{
			"projectID": "00000000-0000-0000-0000-000000000007",
			"toolkitID": "9",
			"indexName": "docs",
			"taskID":    "0123456789abcdef0123456789abcdef",
		} {
			if got := chi.URLParam(request, parameter); got != want {
				t.Fatalf("%s = %q, want %q", parameter, got, want)
			}
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentIndexCancel: indexCancel})

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{
			method: http.MethodDelete,
			path:   "/api/v2/elitea_core/index_cancel/prompt_lib/00000000-0000-0000-0000-000000000007/9/docs/0123456789abcdef0123456789abcdef",
			want:   http.StatusNoContent,
		},
		{
			method: http.MethodPost,
			path:   "/api/v2/elitea_core/index_cancel/prompt_lib/00000000-0000-0000-0000-000000000007/9/docs/0123456789abcdef0123456789abcdef",
			want:   http.StatusMethodNotAllowed,
		},
		{
			method: http.MethodDelete,
			path:   "/api/v2/elitea_core/index_cancel/prompt_lib/00000000-0000-0000-0000-000000000007/9/docs/0123456789abcdef0123456789abcdef/extra",
			want:   http.StatusNotFound,
		},
	} {
		t.Run(test.method+" "+test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(test.method, test.path, nil))
			if recorder.Code != test.want {
				t.Fatalf("status = %d, want %d; body=%s", recorder.Code, test.want, recorder.Body.String())
			}
		})
	}
	if calls != 1 {
		t.Fatalf("index cancel calls = %d, want 1", calls)
	}
	if indexingapi.CurrentIndexCancelPath != "/api/v2/elitea_core/index_cancel/prompt_lib/{projectID}/{toolkitID}/{indexName}/{taskID}" {
		t.Fatalf("current index cancel path drifted: %s", indexingapi.CurrentIndexCancelPath)
	}
}

func TestProductionRouterMountsCurrentModelAndExternalIndexMetaPaths(t *testing.T) {
	modelCalls := 0
	modelDefaultCalls := 0
	indexMetaCalls := 0
	router := reviewedRoutesRouter(RouterConfig{
		CurrentModelCatalog: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			modelCalls++
			if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" {
				t.Fatalf("model project id = %q", chi.URLParam(request, "projectID"))
			}
			writer.WriteHeader(http.StatusNoContent)
		}),
		CurrentModelDefault: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			modelDefaultCalls++
			if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" {
				t.Fatalf("model-default project id = %q", chi.URLParam(request, "projectID"))
			}
			writer.WriteHeader(http.StatusNoContent)
		}),
		CurrentIndexMeta: http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			indexMetaCalls++
			if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" || chi.URLParam(request, "toolkitID") != "9" {
				t.Fatalf("index meta params project=%q toolkit=%q", chi.URLParam(request, "projectID"), chi.URLParam(request, "toolkitID"))
			}
			writer.WriteHeader(http.StatusNoContent)
		}),
	})

	for _, target := range []string{
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007?section=embedding&include_shared=true",
		"/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9",
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodGet, target, nil)))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("GET %s status=%d body=%s", target, recorder.Code, recorder.Body.String())
		}
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v2/configurations/models/00000000-0000-0000-0000-000000000007", strings.NewReader(`{"name":"gpt","target_project_id":7}`)))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("POST model default status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if modelCalls != 1 || modelDefaultCalls != 1 || indexMetaCalls != 1 {
		t.Fatalf("model calls=%d model-default calls=%d index-meta calls=%d", modelCalls, modelDefaultCalls, indexMetaCalls)
	}

	unmounted := reviewedRoutesRouter(RouterConfig{})
	for _, target := range []string{
		"/api/v2/configurations/models/00000000-0000-0000-0000-000000000007",
		"/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9",
	} {
		recorder := httptest.NewRecorder()
		unmounted.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("uncomposed GET %s status=%d", target, recorder.Code)
		}
	}
	recorder = httptest.NewRecorder()
	unmounted.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/api/v2/configurations/models/00000000-0000-0000-0000-000000000007", nil))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("uncomposed POST model-default status=%d", recorder.Code)
	}
}

func TestProductionRouterKeepsUncomposedIndexDeleteScheduleAndSearchSourceOnly(t *testing.T) {
	calls := 0
	current := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls++
	})
	router := reviewedRoutesRouter(RouterConfig{
		CurrentIndexStart:  current,
		CurrentIndexCancel: current,
		CurrentIndexMeta:   current,
	})

	for _, test := range []struct {
		name   string
		method string
		path   string
	}{
		{
			name:   "delete",
			method: indexingapi.SourceOnlyIndexDeleteMethod,
			path:   "/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
		{
			name:   "schedule",
			method: indexingapi.SourceOnlyIndexScheduleMethod,
			path:   "/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
		{
			name:   "schedule delete",
			method: indexingapi.SourceOnlyIndexScheduleDeleteMethod,
			path:   "/api/v2/elitea_core/index_schedule/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
		{
			name:   "search",
			method: indexingapi.SourceOnlyIndexSearchMethod,
			path:   "/api/v2/elitea_core/search_options/prompt_lib/00000000-0000-0000-0000-000000000007?entities%5B%5D=toolkit",
		},
	} {
		test := test
		t.Run(test.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			router.ServeHTTP(
				response,
				httptest.NewRequest(test.method, test.path, nil),
			)
			if response.Code != http.StatusNotFound {
				t.Fatalf(
					"%s %s status=%d want=%d body=%s",
					test.method,
					test.path,
					response.Code,
					http.StatusNotFound,
					response.Body.String(),
				)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("source-only index routes reached mounted handlers %d times", calls)
	}
}

func TestProductionRouterMountsCurrentIndexScheduleCRUDOnlyWhenComposed(
	t *testing.T,
) {
	calls := make(map[string]int)
	handler := func(name string) http.Handler {
		return http.HandlerFunc(
			func(writer http.ResponseWriter, request *http.Request) {
				calls[name]++
				if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" ||
					chi.URLParam(request, "toolkitID") != "9" ||
					chi.URLParam(request, "indexMetaID") != "meta-1" {
					t.Fatalf(
						"%s params project=%q toolkit=%q index=%q",
						name,
						chi.URLParam(request, "projectID"),
						chi.URLParam(request, "toolkitID"),
						chi.URLParam(request, "indexMetaID"),
					)
				}
				writer.WriteHeader(http.StatusNoContent)
			},
		)
	}
	router := reviewedRoutesRouter(RouterConfig{
		CurrentIndexScheduleUpdate: handler("update"),
		CurrentIndexScheduleDelete: handler("delete"),
	})
	for _, test := range []struct {
		name   string
		method string
		path   string
	}{
		{
			name:   "update",
			method: http.MethodPatch,
			path:   "/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
		{
			name:   "delete",
			method: http.MethodDelete,
			path:   "/api/v2/elitea_core/index_schedule/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(
			response,
			httptest.NewRequest(test.method, test.path, nil),
		)
		if response.Code != http.StatusNoContent || calls[test.name] != 1 {
			t.Fatalf(
				"%s status=%d calls=%d body=%s",
				test.name,
				response.Code,
				calls[test.name],
				response.Body.String(),
			)
		}
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	for _, test := range []struct {
		method string
		path   string
	}{
		{
			method: http.MethodPatch,
			path:   "/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
		{
			method: http.MethodDelete,
			path:   "/api/v2/elitea_core/index_schedule/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1",
		},
	} {
		response := httptest.NewRecorder()
		uncomposed.ServeHTTP(
			response,
			httptest.NewRequest(test.method, test.path, nil),
		)
		if response.Code != http.StatusNotFound {
			t.Fatalf(
				"uncomposed %s %s status=%d",
				test.method,
				test.path,
				response.Code,
			)
		}
	}
}

func TestProductionRouterMountsOnlyCurrentNotificationEventsGETWhenComposed(
	t *testing.T,
) {
	target := strings.Replace(
		notificationsapi.CurrentNotificationEventsPath,
		"{projectID}",
		"00000000-0000-0000-0000-000000000007",
		1,
	)
	calls := 0
	events := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("projectID = %q, want 7", chi.URLParam(request, "projectID"))
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentNotificationEvents: events})

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, target, http.StatusNoContent},
		{http.MethodPost, target, http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/v2/notifications/events/default/7", http.StatusNotFound},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.want {
			t.Fatalf(
				"%s %s status=%d want=%d body=%s",
				test.method,
				test.path,
				response.Code,
				test.want,
				response.Body.String(),
			)
		}
	}
	if calls != 1 {
		t.Fatalf("notification events handler calls = %d, want 1", calls)
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	response := httptest.NewRecorder()
	uncomposed.ServeHTTP(
		response,
		httptest.NewRequest(http.MethodGet, target, nil),
	)
	if response.Code != http.StatusNotFound {
		t.Fatalf("uncomposed status=%d want=%d", response.Code, http.StatusNotFound)
	}
}

func TestProductionRouterMountsOnlyCurrentNotificationAPIMethodsWhenComposed(t *testing.T) {
	calls := 0
	notifications := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("projectID = %q, want 7", chi.URLParam(request, "projectID"))
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentNotifications: notifications})

	tests := []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodGet, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", http.StatusNoContent},
		{http.MethodPut, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", http.StatusNoContent},
		{http.MethodDelete, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", http.StatusNoContent},
		{http.MethodGet, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000007/15", http.StatusNoContent},
		{http.MethodPut, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000007/15", http.StatusNoContent},
		{http.MethodDelete, "/api/v2/notifications/notification/prompt_lib/00000000-0000-0000-0000-000000000007/15", http.StatusNoContent},
		{http.MethodPost, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/v2/notifications/notification/default/7/15", http.StatusNotFound},
	}
	for _, test := range tests {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.want {
			t.Fatalf("%s %s status=%d want=%d body=%s", test.method, test.path, response.Code, test.want, response.Body.String())
		}
	}
	if calls != 6 {
		t.Fatalf("notification API handler calls = %d, want 6", calls)
	}

	uncomposed := reviewedRoutesRouter(RouterConfig{})
	response := httptest.NewRecorder()
	uncomposed.ServeHTTP(response, httptest.NewRequest(
		http.MethodGet, "/api/v2/notifications/notifications/prompt_lib/00000000-0000-0000-0000-000000000007", nil,
	))
	if response.Code != http.StatusNotFound {
		t.Fatalf("uncomposed status=%d want=%d", response.Code, http.StatusNotFound)
	}
}

func TestProductionRouterMountsCurrentIndexMetaDeleteOnlyWhenComposed(t *testing.T) {
	const target = "/api/v2/elitea_core/index_meta/prompt_lib/00000000-0000-0000-0000-000000000007/9/meta-1"
	calls := 0
	router := reviewedRoutesRouter(RouterConfig{
		CurrentIndexMetaDelete: http.HandlerFunc(
			func(writer http.ResponseWriter, request *http.Request) {
				calls++
				if request.Method != http.MethodDelete ||
					chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" ||
					chi.URLParam(request, "toolkitID") != "9" ||
					chi.URLParam(request, "indexMetaID") != "meta-1" {
					t.Fatalf(
						"method=%s project=%q toolkit=%q index_meta=%q",
						request.Method,
						chi.URLParam(request, "projectID"),
						chi.URLParam(request, "toolkitID"),
						chi.URLParam(request, "indexMetaID"),
					)
				}
				writer.WriteHeader(http.StatusNoContent)
			},
		),
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(
		response,
		httptest.NewRequest(http.MethodDelete, target, nil),
	)
	if response.Code != http.StatusNoContent || calls != 1 {
		t.Fatalf("status=%d calls=%d body=%s", response.Code, calls, response.Body.String())
	}

	unmounted := httptest.NewRecorder()
	reviewedRoutesRouter(RouterConfig{}).ServeHTTP(
		unmounted,
		httptest.NewRequest(http.MethodDelete, target, nil),
	)
	if unmounted.Code != http.StatusNotFound {
		t.Fatalf("unmounted status=%d body=%s", unmounted.Code, unmounted.Body.String())
	}
}

func TestProductionRouterMountsOnlyCurrentConfigurationReadMethods(t *testing.T) {
	calls := 0
	reader := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentConfigurationRead: reader})
	for _, target := range []string{
		"/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007?include_shared=true",
		"/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11",
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodGet, target, nil)))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("GET %s status=%d body=%s", target, recorder.Code, recorder.Body.String())
		}
	}
	for _, target := range []string{
		"/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007",
		"/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11",
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, target, nil))
		if recorder.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s status=%d body=%s", target, recorder.Code, recorder.Body.String())
		}
	}
	if calls != 2 {
		t.Fatalf("read calls=%d", calls)
	}
}

func TestProductionRouterMountsOnlyCurrentConfigurationTypesMethod(t *testing.T) {
	calls := 0
	types := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		if chi.URLParam(request, "projectID") != "00000000-0000-0000-0000-000000000007" {
			t.Fatalf("projectID=%q", chi.URLParam(request, "projectID"))
		}
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentConfigurationTypes: types})

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(
		http.MethodGet,
		"/api/v2/configurations/types/00000000-0000-0000-0000-000000000007?section=credentials",
		nil,
	))
	if response.Code != http.StatusNoContent || calls != 1 {
		t.Fatalf("GET status=%d calls=%d body=%s", response.Code, calls, response.Body.String())
	}

	for _, test := range []struct {
		method string
		path   string
		want   int
	}{
		{method: http.MethodPost, path: "/api/v2/configurations/types/00000000-0000-0000-0000-000000000007", want: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/api/v2/configurations/types/00000000-0000-0000-0000-000000000007/extra", want: http.StatusNotFound},
	} {
		response = httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(test.method, test.path, nil))
		if response.Code != test.want {
			t.Fatalf("%s %s status=%d, want %d", test.method, test.path, response.Code, test.want)
		}
	}

	unmounted := reviewedRoutesRouter(RouterConfig{})
	response = httptest.NewRecorder()
	unmounted.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2/configurations/types/00000000-0000-0000-0000-000000000007", nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("uncomposed status=%d", response.Code)
	}
}

func TestProductionRouterMountsOnlyCurrentConfigurationMutationMethods(t *testing.T) {
	calls := make(map[string]int)
	mutation := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls[request.Method+" "+request.URL.Path]++
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentConfigurationMutation: mutation})
	for _, target := range []struct {
		method string
		path   string
	}{
		{method: http.MethodPost, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007"},
		{method: http.MethodPut, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11"},
		{method: http.MethodDelete, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11"},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(target.method, target.path, nil))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("%s %s status=%d body=%s", target.method, target.path, recorder.Code, recorder.Body.String())
		}
		if calls[target.method+" "+target.path] != 1 {
			t.Fatalf("%s %s calls=%d", target.method, target.path, calls[target.method+" "+target.path])
		}
	}

	for _, target := range []struct {
		method string
		path   string
		want   int
	}{
		{method: http.MethodGet, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007", want: http.StatusMethodNotAllowed},
		{method: http.MethodPatch, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11", want: http.StatusMethodNotAllowed},
		{method: http.MethodPost, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11", want: http.StatusMethodNotAllowed},
		{method: http.MethodPost, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007/extra", want: http.StatusNotFound},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(target.method, target.path, nil))
		if recorder.Code != target.want {
			t.Fatalf("%s %s status=%d, want %d", target.method, target.path, recorder.Code, target.want)
		}
	}
}

func TestProductionRouterComposesConfigurationReadAndMutationOnSameCurrentPaths(t *testing.T) {
	reader := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusOK)
	})
	mutation := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.WriteHeader(http.StatusNoContent)
	})
	router := NewRouter(RouterConfig{
		CurrentConfigurationRead:     reader,
		CurrentConfigurationMutation: mutation,
	})
	for _, target := range []struct {
		method string
		path   string
		want   int
	}{
		{method: http.MethodGet, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007", want: http.StatusOK},
		{method: http.MethodGet, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11", want: http.StatusOK},
		{method: http.MethodPost, path: "/api/v2/configurations/configurations/00000000-0000-0000-0000-000000000007", want: http.StatusNoContent},
		{method: http.MethodPut, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11", want: http.StatusNoContent},
		{method: http.MethodDelete, path: "/api/v2/configurations/configuration/00000000-0000-0000-0000-000000000007/11", want: http.StatusNoContent},
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, httptest.NewRequest(target.method, target.path, nil))
		if recorder.Code != target.want {
			t.Fatalf("%s %s status=%d, want %d", target.method, target.path, recorder.Code, target.want)
		}
	}
}

func TestProductionRouterMountsCurrentAvailableAliasesAsGetOnly(t *testing.T) {
	calls := 0
	available := http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls++
		writer.WriteHeader(http.StatusNoContent)
	})
	router := reviewedRoutesRouter(RouterConfig{CurrentConfigurationAvailable: available})
	for _, target := range []string{
		configurationapi.CurrentAvailablePath,
		configurationapi.CurrentAvailableSlashPath,
		"/api/v2/configurations/available/7?section=credentials",
	} {
		recorder := httptest.NewRecorder()
		router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodGet, target, nil)))
		if recorder.Code != http.StatusNoContent {
			t.Fatalf("GET %s status=%d body=%s", target, recorder.Code, recorder.Body.String())
		}
	}
	if calls != 3 {
		t.Fatalf("available calls=%d", calls)
	}

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, configurationapi.CurrentAvailableSlashPath, nil))
	if recorder.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST available status=%d", recorder.Code)
	}
}

// The /llm routing contract after the LiteLLM removal.
//
// This replaces TestProductionRouterMountsCurrentLLMFacadeWithoutStrippingContractPath,
// which pinned the opposite contract: a bare RouterConfig carrying only a
// CurrentLLMFacade served /llm from that facade. There is no facade and no
// last-resort arm any more — the Bifrost gateway is the only backend.
//
// Issue #463 changed HOW the uncomposed state answers, not WHAT it serves. The
// path is now registered and answers 503 llm_gateway_not_configured. So the
// discriminating signal can no longer be "no /llm pattern exists": it is the
// not-configured code in the body, which no real backend would ever produce.
// A reintroduced fallback turns this test from that code into a served
// response, exactly as the 404 assertion used to.
func TestProductionRouterLLMRouteHasNoLastResortBackend(t *testing.T) {
	recorder := httptest.NewRecorder()
	NewRouter(RouterConfig{}).ServeHTTP(
		recorder,
		httptest.NewRequest(http.MethodPost, "/llm/v1/chat/completions", strings.NewReader(`{"model":"gpt-4o"}`)),
	)
	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("uncomposed /llm status=%d body=%s (want 503: no backend is composed)", recorder.Code, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), LLMNotConfiguredCode) {
		t.Fatalf("uncomposed /llm body=%s — want the %s code, which proves nothing served the request", recorder.Body.String(), LLMNotConfiguredCode)
	}

	// With the gateway composed the pattern appears, so the assertion above is
	// reading a real registration and not a router that never mounts /llm.
	withGateway := routePatterns(t, NewRouter(RouterConfig{GatewayProxy: http.NotFoundHandler()}))
	mounted := false
	for _, pattern := range withGateway {
		if strings.Contains(pattern, "/llm") {
			mounted = true
		}
	}
	if !mounted {
		t.Fatalf("GatewayProxy composed but no /llm pattern registered; patterns=%v", withGateway)
	}
}

func TestProductionRouterMatchesMainComposedRouteSurface(t *testing.T) {
	// Pins #243's core invariant: cmd/elitea-main/main.go always sets
	// AppsRepo, ConvsRepo, SkillsRepo, FoldersRepo, MemoriesRepo (#870),
	// TagsRepo, AnalyticsRepo, and WebhookRepo, so
	// prototypeCompatibilityRequested(cfg) was always
	// true in every real deployment and the "reviewed production router"
	// top-level branch NewRouter used to build inline was unreachable dead
	// code. This test builds a RouterConfig with exactly those fields — the
	// minimal shape main.go always produces — and asserts the route table is
	// byte-identical to a snapshot taken from the pre-#243 code with the same
	// config. Any diff here means the cleanup changed what a real deployment
	// serves.
	//
	// Uses oapiserver.CollectRoutes/RouteSet.Patterns() — the same
	// chi.Walk-plus-compat-shim-exclusion machinery internal/api/oapiserver
	// already built for spec-conformance testing — rather than a second,
	// independent chi.Walk, so this snapshot and that suite agree on what
	// counts as router plumbing (doubled /api/v2 prefix rewrite, the /llm
	// reverse proxy, static icon file servers) versus real API surface.
	pool := &pgxpool.Pool{}
	cfg := RouterConfig{
		Pool:              pool,
		AppsRepo:          dbrepos.NewApplicationsRepo(pool),
		ConvsRepo:         dbrepos.NewConversationsRepo(pool),
		SkillsRepo:        dbrepos.NewSkillsRepo(pool),
		FoldersRepo:       dbrepos.NewFoldersRepo(pool),
		EntityFoldersRepo: dbrepos.NewEntityFoldersRepo(pool),
		// main.go sets both too (skills epic 2169): the skills pinned to a
		// conversation and a project's trust in foreign skill text.
		ConversationSkillsRepo:  dbrepos.NewConversationSkillsRepo(pool),
		DiscoveryClearancesRepo: dbrepos.NewDiscoveryClearanceList(pool),
		SkillTrustRepo:          dbrepos.NewSkillTrustRepo(pool),
		MemoriesRepo:            dbrepos.NewMemoriesRepo(pool),
		TagsRepo:                dbrepos.NewTagsRepo(pool),
		AnalyticsRepo:           dbrepos.NewAnalyticsRepo(pool),
		WebhookRepo:             dbrepos.NewWebhooksRepo(pool),
		// main.go sets both of these too (share a conversation by link). They
		// contribute five patterns: three owner-facing ones inside
		// /api/v2/elitea_core, and TWO ANONYMOUS ones that appear in this list
		// without any auth-group ancestor. That is the point of pinning them
		// here — if a later change moves shared_chat_view under the Auth group,
		// or moves anything else out of it, this snapshot is what says so.
		SharedChatStore:      dbrepos.NewSharedChatLinksRepo(pool),
		SharedChatTranscript: dbrepos.NewSharedChatLinksRepo(pool),
		// main.go builds the native authorization server whenever a pool
		// exists (ADR-0025 WP2): five root routes that answer 404 until a
		// client is registered, and the three admin registry routes.
		NativeClients: nativeauth.NewRegistry(nil, pool),
		NativeStore:   nativeauth.NewStore(pool, nativeauth.Config{}),
	}
	router := NewRouter(cfg)

	routeSet, err := oapiserver.CollectRoutes(router)
	if err != nil {
		t.Fatal(err)
	}
	got := routeSet.Patterns()
	// The break-glass operator commands (ADR-0059 R2.13, R2.6a: end, issue,
	// list, revoke) run in the workload and are reachable over no route: the
	// snapshot below is unchanged by them, and no pattern names them. The one
	// exception is the console's READ of the list, metadata only (R2.17):
	// issue and revoke never get a route.
	for _, pattern := range got {
		if pattern == "GET /api/v2/console/access/sealed_credentials" {
			continue
		}
		lower := strings.ToLower(pattern)
		if strings.Contains(lower, "break-glass") || strings.Contains(lower, "break_glass") ||
			strings.Contains(lower, "sealed_credential") {
			t.Errorf("%s exposes a break-glass operator command over HTTP", pattern)
		}
	}

	want := []string{
		"CONNECT /mcp/console",
		"DELETE /api/v2/artifacts/bucket_permissions/{projectID}",
		"DELETE /api/v2/artifacts/buckets/{projectID}/{bucket}",
		"DELETE /api/v2/artifacts/objects/{projectID}/{bucket}/*",
		"DELETE /api/v2/auth/native/devices/{deviceID}",
		"DELETE /api/v2/auth/token/{tokenID}",
		"DELETE /api/v2/configurations/configuration/{mode}/{projectID}/{configID}",
		"DELETE /api/v2/configurations/configuration/{projectID}/{configID}",
		"DELETE /api/v2/console/assistant/panels/{panelID}",
		"DELETE /api/v2/console/audit_export/sinks/{sink_id}",
		"DELETE /api/v2/console/branding/console",
		"DELETE /api/v2/console/gateway/default_model/",
		"DELETE /api/v2/console/gateway/governance/{id}",
		"DELETE /api/v2/console/gateway/models/{id}",
		"DELETE /api/v2/console/gateway/platform_models/{configID}",
		"DELETE /api/v2/console/gateway/providers/{configID}",
		"DELETE /api/v2/console/identity_providers/console/{key}",
		"DELETE /api/v2/console/mcp_prebuilt_servers/console/{key}",
		"DELETE /api/v2/console/moderation_status/{mode}/{projectID}/{entityID}",
		"DELETE /api/v2/console/modes/console",
		"DELETE /api/v2/console/native_clients/console/{clientID}",
		"DELETE /api/v2/console/native_devices/console/{deviceID}",
		"DELETE /api/v2/console/plans/{planID}/slots/{step}",
		"DELETE /api/v2/console/roles/{scope}/{mode}",
		"DELETE /api/v2/console/scim_clients/console/{id}",
		"DELETE /api/v2/console/scim_group_bindings/console/{id}",
		"DELETE /api/v2/console/security_signal_routes/{route_id}",
		"DELETE /api/v2/console/toolkit_types/console/{type}/projects/{projectID}",
		"DELETE /api/v2/console/users/console/{projectID}",
		"DELETE /api/v2/console/users/{mode}/{projectID}",
		"DELETE /api/v2/console/web-providers/{provider}",
		"DELETE /api/v2/context_manager/summary/{projectID}/{conversationID}/{summaryID}",
		"DELETE /api/v2/elitea_core/agent_memory/prompt_lib/{projectID}/{applicationID}",
		"DELETE /api/v2/elitea_core/agent_memory/prompt_lib/{projectID}/{applicationID}/{entryID}",
		"DELETE /api/v2/elitea_core/agent_team/prompt_lib/{projectID}/{teamID}",
		"DELETE /api/v2/elitea_core/application/prompt_lib/{projectID}/{applicationID}",
		"DELETE /api/v2/elitea_core/attachments/prompt_lib/{projectID}/{conversationID}",
		"DELETE /api/v2/elitea_core/attachments/prompt_lib/{projectID}/{conversationID}/{name}",
		"DELETE /api/v2/elitea_core/chat_templates/prompt_lib/{projectID}/templates/{templateID}",
		"DELETE /api/v2/elitea_core/conversation/prompt_lib/{projectID}/{conversationID}",
		"DELETE /api/v2/elitea_core/conversation_archive/prompt_lib/{projectID}/{conversationID}",
		"DELETE /api/v2/elitea_core/conversation_discovery_clearance/prompt_lib/{projectID}/{conversationID}/{clearanceID}",
		"DELETE /api/v2/elitea_core/conversation_skill/prompt_lib/{projectID}/{conversationID}/{pinID}",
		"DELETE /api/v2/elitea_core/delegation_grant/prompt_lib/{projectID}/{applicationID}/{grantID}",
		"DELETE /api/v2/elitea_core/entity_folders/prompt_lib/{projectID}/{kind}/{folderID}",
		"DELETE /api/v2/elitea_core/folder/prompt_lib/{projectID}/{folderID}",
		"DELETE /api/v2/elitea_core/index_cancel/prompt_lib/{projectID}/{toolkitID}/{indexName}/{taskID}",
		"DELETE /api/v2/elitea_core/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}",
		"DELETE /api/v2/elitea_core/memories/prompt_lib/{projectID}",
		"DELETE /api/v2/elitea_core/memory/prompt_lib/{projectID}/{memoryID}",
		"DELETE /api/v2/elitea_core/message/prompt_lib/{projectID}/{messageID}",
		"DELETE /api/v2/elitea_core/message_feedback/prompt_lib/{projectID}/{messageID}",
		"DELETE /api/v2/elitea_core/messages/prompt_lib/{projectID}/{conversationID}",
		"DELETE /api/v2/elitea_core/participant/prompt_lib/{projectID}/{conversationID}/{participantID}",
		"DELETE /api/v2/elitea_core/pin/prompt_lib/{projectID}/{entityType}/{entityID}",
		"DELETE /api/v2/elitea_core/project_budget/console/{projectID}/budget",
		"DELETE /api/v2/elitea_core/project_context/prompt_lib/{projectID}/project-context",
		"DELETE /api/v2/elitea_core/project_icon/prompt_lib/{projectID}/{name}",
		"DELETE /api/v2/elitea_core/register_descriptor/{projectID}",
		"DELETE /api/v2/elitea_core/select_conversation/prompt_lib/{projectID}",
		"DELETE /api/v2/elitea_core/shared_chat_link/prompt_lib/{projectID}/{conversationID}/{linkID}",
		"DELETE /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}",
		"DELETE /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}/{versionID}",
		"DELETE /api/v2/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*",
		"DELETE /api/v2/elitea_core/skill_trust/prompt_lib/{projectID}/{skillID}",
		"DELETE /api/v2/elitea_core/tags/prompt_lib/{projectID}/{tagID}",
		"DELETE /api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}",
		"DELETE /api/v2/elitea_core/upload_icon/prompt_lib/{projectID}/{name}",
		"DELETE /api/v2/elitea_core/upload_skill_icon/prompt_lib/{projectID}/{name}",
		"DELETE /api/v2/elitea_core/user_budget/console/{projectID}/user_budget/{userID}",
		"DELETE /api/v2/elitea_core/version/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"DELETE /api/v2/notifications/notification/prompt_lib/{projectID}/{notificationID}",
		"DELETE /api/v2/notifications/notifications/prompt_lib/{projectID}",
		"DELETE /api/v2/projects/group/prompt_lib/{projectID}/{groupID}",
		"DELETE /api/v2/projects/project/{mode}/{projectID}",
		"DELETE /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}",
		"DELETE /api/v2/scim/v2/Groups/{id}",
		"DELETE /api/v2/scim/v2/Users/{id}",
		"DELETE /api/v2/secrets/secret/console/{name}",
		"DELETE /api/v2/secrets/secret/default/{projectID}/{name}",
		"DELETE /api/v2/social/like/prompt_lib/{projectID}/application/{applicationID}",
		"DELETE /api/v2/social/like/prompt_lib/{projectID}/{entityType}/{entityID}",
		"DELETE /api/v2/social/pin/prompt_lib/{projectID}/{entityType}/{entityID}",
		"DELETE /api/v2/webhooks/prompt_lib/{projectID}/{webhookID}",
		"DELETE /artifacts/s3/{bucket}/*",
		"DELETE /mcp/console",
		"GET /.well-known/elitea-client",
		"GET /.well-known/oauth-authorization-server",
		"GET /.well-known/oauth-protected-resource/app/{projectID}/mcp",
		"GET /.well-known/oauth-protected-resource/llm",
		"GET /.well-known/oauth-protected-resource/mcp/console",
		"GET /api/docs",
		"GET /api/docs/app.js",
		"GET /api/openapi.json",
		"GET /api/openapi.yaml",
		"GET /api/v2/agent_media/{projectID}/{file}",
		"GET /api/v2/artifacts/artifact/default/{projectID}/{bucket}/*",
		"GET /api/v2/artifacts/bucket_permissions/{projectID}",
		"GET /api/v2/artifacts/buckets/{projectID}",
		"GET /api/v2/artifacts/buckets/{projectID}/{bucket}",
		"GET /api/v2/artifacts/objects/{projectID}/{bucket}",
		"GET /api/v2/artifacts/objects/{projectID}/{bucket}/*",
		"GET /api/v2/auth/native/authorize",
		"GET /api/v2/auth/native/authorize/continue",
		"GET /api/v2/auth/native/devices",
		"GET /api/v2/auth/native/devices/{deviceID}/assembler_key",
		"GET /api/v2/auth/permissions/console",
		"GET /api/v2/auth/permissions/prompt_lib/{projectID}",
		"GET /api/v2/auth/token/",
		"GET /api/v2/auth/token/admin_scopes",
		"GET /api/v2/auth/token/{tokenID}",
		"GET /api/v2/branding/assets/{kind}/{file}",
		"GET /api/v2/branding/bootstrap.js",
		"GET /api/v2/branding/pack.json",
		"GET /api/v2/configurations/available/",
		"GET /api/v2/configurations/configuration/{mode}/{projectID}/{configID}",
		"GET /api/v2/configurations/configuration/{projectID}/{configID}",
		"GET /api/v2/configurations/configurations/{mode}/{projectID}",
		"GET /api/v2/configurations/configurations/{projectID}",
		"GET /api/v2/configurations/models/{mode}/{projectID}",
		"GET /api/v2/configurations/models/{projectID}",
		"GET /api/v2/configurations/tts_voices/{mode}/{projectID}",
		"GET /api/v2/configurations/tts_voices/{projectID}",
		"GET /api/v2/configurations/types/{mode}/{projectID}",
		"GET /api/v2/configurations/types/{projectID}",
		"GET /api/v2/console/access/elevations",
		"GET /api/v2/console/access/elevations/mine",
		"GET /api/v2/console/access/elevations/pending",
		"GET /api/v2/console/access/elevations/{elevationID}/review",
		"GET /api/v2/console/access/history",
		"GET /api/v2/console/access/legacy_permissions",
		"GET /api/v2/console/access/posture",
		"GET /api/v2/console/access/reverts",
		"GET /api/v2/console/access/role-definitions",
		"GET /api/v2/console/access/role-definitions/compare",
		"GET /api/v2/console/access/roles",
		"GET /api/v2/console/access/roles/{user_id}/suggestion",
		"GET /api/v2/console/access/sealed_credentials",
		"GET /api/v2/console/access/tokens",
		"GET /api/v2/console/agent_registry",
		"GET /api/v2/console/audit/event_types",
		"GET /api/v2/console/audit_export/chain_state",
		"GET /api/v2/console/audit_export/settings",
		"GET /api/v2/console/audit_export/sinks",
		"GET /api/v2/console/audit_export/sinks/{sink_id}",
		"GET /api/v2/console/auth_users/{mode}",
		"GET /api/v2/console/background_jobs/console",
		"GET /api/v2/console/branding/console",
		"GET /api/v2/console/branding/package/console",
		"GET /api/v2/console/branding/package/console/versions",
		"GET /api/v2/console/capabilities",
		"GET /api/v2/console/capabilities/items/{item_id}",
		"GET /api/v2/console/connector_inventory",
		"GET /api/v2/console/connector_requests",
		"GET /api/v2/console/connector_requests/{requestID}",
		"GET /api/v2/console/credential_inventory",
		"GET /api/v2/console/delegation_review",
		"GET /api/v2/console/email/console",
		"GET /api/v2/console/entitlements",
		"GET /api/v2/console/entitlements/access_review",
		"GET /api/v2/console/execution_suspensions",
		"GET /api/v2/console/gateway/*/budget-alerts",
		"GET /api/v2/console/gateway/default_model/",
		"GET /api/v2/console/gateway/governance",
		"GET /api/v2/console/gateway/logs",
		"GET /api/v2/console/gateway/metered-prices",
		"GET /api/v2/console/gateway/models",
		"GET /api/v2/console/gateway/platform_models/",
		"GET /api/v2/console/gateway/platform_models/{configID}/default_usage",
		"GET /api/v2/console/gateway/providers/",
		"GET /api/v2/console/gateway/status",
		"GET /api/v2/console/gateway/usage",
		"GET /api/v2/console/identity_providers/console",
		"GET /api/v2/console/maintenance/{mode}",
		"GET /api/v2/console/mcp_prebuilt_servers/console",
		"GET /api/v2/console/microsoft_oauth_apps",
		"GET /api/v2/console/moderation_status/project_requests/mine",
		"GET /api/v2/console/moderation_status/{mode}/{projectID}/{entityID}",
		"GET /api/v2/console/moderation_statuses/console",
		"GET /api/v2/console/modes/console",
		"GET /api/v2/console/native_clients/console",
		"GET /api/v2/console/native_devices/console",
		"GET /api/v2/console/permission_trimming",
		"GET /api/v2/console/permissions/{scope}/{mode}",
		"GET /api/v2/console/plans/{planID}",
		"GET /api/v2/console/plans/{planID}/slots/{step}",
		"GET /api/v2/console/platform_routines/console",
		"GET /api/v2/console/plugin_config_schemas/{mode}",
		"GET /api/v2/console/plugin_config_suggestions/{mode}/{key}",
		"GET /api/v2/console/plugin_config_values/console/{plugin}",
		"GET /api/v2/console/plugin_config_values/prompt_lib/resources",
		"GET /api/v2/console/project_cloud_executor/console/{projectID}",
		"GET /api/v2/console/projects/{mode}",
		"GET /api/v2/console/roles/console/{projectID}",
		"GET /api/v2/console/roles/{mode}/{projectID}",
		"GET /api/v2/console/scim_clients/console",
		"GET /api/v2/console/scim_group_bindings/console",
		"GET /api/v2/console/scim_group_bindings/console/administration_roles",
		"GET /api/v2/console/scim_group_bindings/console/project_roles/{projectID}",
		"GET /api/v2/console/security_signal_responses",
		"GET /api/v2/console/security_signal_routes",
		"GET /api/v2/console/security_signal_routes/{route_id}",
		"GET /api/v2/console/security_signal_rules",
		"GET /api/v2/console/security_signals",
		"GET /api/v2/console/security_signals/aggregates",
		"GET /api/v2/console/security_signals/client_health",
		"GET /api/v2/console/security_signals/posture",
		"GET /api/v2/console/security_signals/references/{reference}",
		"GET /api/v2/console/security_signals/stream",
		"GET /api/v2/console/security_signals/{signal_id}",
		"GET /api/v2/console/system_info/prompt_lib",
		"GET /api/v2/console/system_info/{mode}",
		"GET /api/v2/console/toolkit_target_report",
		"GET /api/v2/console/toolkit_types/console",
		"GET /api/v2/console/user_project_permissions/console",
		"GET /api/v2/console/users/console/{projectID}",
		"GET /api/v2/console/users/{mode}/{projectID}",
		"GET /api/v2/console/web-providers/",
		"GET /api/v2/console/worker_egress/hosts",
		"GET /api/v2/context_manager/analytics/{projectID}/{conversationID}",
		"GET /api/v2/context_manager/summaries/{projectID}/{conversationID}",
		"GET /api/v2/dbactions/prompt_lib/{projectID}/rule-names",
		"GET /api/v2/dbactions/prompt_lib/{projectID}/rules",
		"GET /api/v2/dbactions/prompt_lib/{projectID}/rules/{ruleID}",
		"GET /api/v2/elitea_core/agent_attestations/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/agent_categories/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/agent_heartbeat/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/agent_heartbeat_project/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/agent_heartbeats/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/agent_memory/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/agent_memory/prompt_lib/{projectID}/{applicationID}/{entryID}",
		"GET /api/v2/elitea_core/agent_proposals/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/agent_proposals/prompt_lib/{projectID}/{proposalID}",
		"GET /api/v2/elitea_core/agent_registry/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/agent_schema/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/agent_team/prompt_lib/{projectID}/{teamID}",
		"GET /api/v2/elitea_core/agent_teams/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/agents/{applicationID}",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/agents/{applicationID}/impact",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/agents/{applicationID}/scorecards",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/automatic_actions",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/policy",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals",
		"GET /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}",
		"GET /api/v2/elitea_core/agents_with_skill/prompt_lib/{projectID}/{skillID}",
		"GET /api/v2/elitea_core/analytics/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_agent_detail/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_agents/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_costs/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_execution/prompt_lib/{projectID}/{executionID}",
		"GET /api/v2/elitea_core/analytics_tool_detail/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_tools/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_user_detail/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/analytics_users/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/application/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/application_relation/prompt_lib/{projectID}/{appID}/{versionID}",
		"GET /api/v2/elitea_core/application_releases/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/application_releases/prompt_lib/{projectID}/{applicationID}/{releaseID}",
		"GET /api/v2/elitea_core/applications/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/attachments/prompt_lib/{projectID}/{conversationID}/{name}",
		"GET /api/v2/elitea_core/audit/{mode}",
		"GET /api/v2/elitea_core/audit_chain_verify/console",
		"GET /api/v2/elitea_core/audit_export/console",
		"GET /api/v2/elitea_core/audit_heatmap/{mode}",
		"GET /api/v2/elitea_core/audit_trace_heatmap/{mode}",
		"GET /api/v2/elitea_core/audit_traces/{mode}",
		"GET /api/v2/elitea_core/author/prompt_lib/{authorID}",
		"GET /api/v2/elitea_core/canvas/prompt_lib/{projectID}/{canvasID}",
		"GET /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}/{changeRequestID}",
		"GET /api/v2/elitea_core/chat_templates/prompt_lib/{projectID}/templates",
		"GET /api/v2/elitea_core/check_version_in_use/prompt_lib/{projectID}/{appID}/{versionID}",
		"GET /api/v2/elitea_core/connector_catalogue/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/connector_requests/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/connector_requests/prompt_lib/{projectID}/{requestID}",
		"GET /api/v2/elitea_core/console/console",
		"GET /api/v2/elitea_core/context_analytics/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/context_strategy/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversation/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversation_discovery_clearances/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversation_export/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversation_runs/prompt_lib/{projectID}/{conversationUUID}",
		"GET /api/v2/elitea_core/conversation_skills/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/conversations/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/default_icons/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/default_version/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/delegation_grant/prompt_lib/{projectID}/{applicationID}/{grantID}",
		"GET /api/v2/elitea_core/delegation_grants/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/delegation_preview/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/entity_folders/prompt_lib/{projectID}/{kind}",
		"GET /api/v2/elitea_core/eval_run_analytics/prompt_lib/{projectID}/{runID}",
		"GET /api/v2/elitea_core/execution_suspensions/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/export_import/prompt_lib/{projectID}/{entityID}",
		"GET /api/v2/elitea_core/export_toolkit/prompt_lib/{projectID}/{toolkitID}",
		"GET /api/v2/elitea_core/feedbacks/default/{projectID}",
		"GET /api/v2/elitea_core/folder/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/folder/prompt_lib/{projectID}/{folderID}",
		"GET /api/v2/elitea_core/guardrail_notices/prompt_lib/{projectID}/{runID}",
		"GET /api/v2/elitea_core/index_meta/prompt_lib/{projectID}/{toolkitID}",
		"GET /api/v2/elitea_core/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}",
		"GET /api/v2/elitea_core/internal_mcp_pat_status/prompt_lib/{projectID}/{toolkitType}",
		"GET /api/v2/elitea_core/marketplace_bindings/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/marketplace_feedback/prompt_lib/{projectID}/{listingID}",
		"GET /api/v2/elitea_core/marketplace_listing/prompt_lib/{projectID}/{listingID}",
		"GET /api/v2/elitea_core/marketplace_listings/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/marketplace_origin/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/marketplace_upgrade/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/marketplace_upstream/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/memories/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/message/prompt_lib/{projectID}/{messageID}",
		"GET /api/v2/elitea_core/message_context_view/prompt_lib/{projectID}/{messageID}",
		"GET /api/v2/elitea_core/message_feedback/prompt_lib/{projectID}/{messageID}",
		"GET /api/v2/elitea_core/message_trace/prompt_lib/{projectID}/{stepID}",
		"GET /api/v2/elitea_core/message_traces/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/messages/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/participant_candidates/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/permission_trimming/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/permissions/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/pipeline_schema/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/platform_settings/prompt_lib",
		"GET /api/v2/elitea_core/platform_settings/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/project_budget/console/{projectID}/budget",
		"GET /api/v2/elitea_core/project_budget/prompt_lib/{projectID}/budget",
		"GET /api/v2/elitea_core/project_budgets/console",
		"GET /api/v2/elitea_core/project_chat_discovery/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/project_cloud_executor/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/project_context/prompt_lib/{projectID}/project-context",
		"GET /api/v2/elitea_core/project_icon/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/project_info/prompt_lib/{projectID}/project-info",
		"GET /api/v2/elitea_core/project_user_activity/{mode}",
		"GET /api/v2/elitea_core/public_application/prompt_lib/{applicationID}",
		"GET /api/v2/elitea_core/public_application/prompt_lib/{applicationID}/{versionName}",
		"GET /api/v2/elitea_core/public_applications/prompt_lib",
		"GET /api/v2/elitea_core/public_applications/prompt_lib/",
		"GET /api/v2/elitea_core/public_skill/prompt_lib/{skillID}",
		"GET /api/v2/elitea_core/public_skill/prompt_lib/{skillID}/{versionName}",
		"GET /api/v2/elitea_core/public_skills/prompt_lib",
		"GET /api/v2/elitea_core/public_skills/prompt_lib/",
		"GET /api/v2/elitea_core/publish_validate/prompt_lib/{projectID}/{versionID}",
		"GET /api/v2/elitea_core/published_agents/console",
		"GET /api/v2/elitea_core/recommendations/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/release_gate_suites/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/release_gates/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/release_gates/prompt_lib/{projectID}/{applicationID}/{gateID}",
		"GET /api/v2/elitea_core/roles/{mode}/{projectID}",
		"GET /api/v2/elitea_core/run_caps/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/run_caps/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/elitea_core/run_steps/prompt_lib/{projectID}/{runID}",
		"GET /api/v2/elitea_core/run_steps/prompt_lib/{projectID}/{runID}/verify",
		"GET /api/v2/elitea_core/run_steps/prompt_lib/{projectID}/{runID}/{stepID}/{side}",
		"GET /api/v2/elitea_core/runtime_capabilities",
		"GET /api/v2/elitea_core/search_options/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/security_content/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}/aggregates",
		"GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}/references/{reference}",
		"GET /api/v2/elitea_core/security_signals/prompt_lib/{projectID}/{signal_id}",
		"GET /api/v2/elitea_core/shared_chat_links/prompt_lib/{projectID}/{conversationID}",
		"GET /api/v2/elitea_core/shared_chat_view/prompt_lib/{token}",
		"GET /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}",
		"GET /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}/{versionID}",
		"GET /api/v2/elitea_core/skill_categories/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/skill_export/{mode}/{projectID}/{skillID}",
		"GET /api/v2/elitea_core/skill_export/{mode}/{projectID}/{skillID}/{versionID}",
		"GET /api/v2/elitea_core/skill_export_fork/prompt_lib/{projectID}/{skillID}",
		"GET /api/v2/elitea_core/skill_export_fork/prompt_lib/{projectID}/{skillID}/{versionID}",
		"GET /api/v2/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*",
		"GET /api/v2/elitea_core/skill_files/{mode}/{projectID}/{skillID}/{versionID}",
		"GET /api/v2/elitea_core/skill_trust/prompt_lib/{projectID}/{skillID}",
		"GET /api/v2/elitea_core/skills/{mode}/{projectID}",
		"GET /api/v2/elitea_core/tags/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/test_tool/prompt_lib/{projectID}/{toolID}/{executionID}",
		"GET /api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}",
		"GET /api/v2/elitea_core/toolkit_available_tools/prompt_lib/{projectID}/{toolkitID}",
		"GET /api/v2/elitea_core/toolkit_types/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/toolkit_validator/prompt_lib/{projectID}/{toolkitID}",
		"GET /api/v2/elitea_core/toolkits/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/tools/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/tools_list/default/{projectID}",
		"GET /api/v2/elitea_core/tools_list/{projectID}",
		"GET /api/v2/elitea_core/trending_authors/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/upload_icon/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/upload_skill_icon/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/usage/prompt_lib/{projectID}/usage",
		"GET /api/v2/elitea_core/user_activity_summary/console",
		"GET /api/v2/elitea_core/user_budget/console/{projectID}/user_budget/{userID}",
		"GET /api/v2/elitea_core/user_budget/prompt_lib/{projectID}/user_budget/{userID}",
		"GET /api/v2/elitea_core/user_budgets/console/{projectID}",
		"GET /api/v2/elitea_core/user_budgets/prompt_lib/{projectID}",
		"GET /api/v2/elitea_core/users/{mode}/{projectID}",
		"GET /api/v2/elitea_core/version/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"GET /api/v2/elitea_core/version_revisions/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"GET /api/v2/elitea_core/version_validator/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"GET /api/v2/elitea_core/versions/prompt_lib/{projectID}/{applicationID}",
		"GET /api/v2/httpactions/prompt_lib/{projectID}/rule-names",
		"GET /api/v2/httpactions/prompt_lib/{projectID}/rules",
		"GET /api/v2/httpactions/prompt_lib/{projectID}/rules/{ruleID}",
		"GET /api/v2/microsoft_login:callback",
		"GET /api/v2/microsoft_oauth_apps/{projectID}",
		"GET /api/v2/notifications/notifications/prompt_lib/{projectID}",
		"GET /api/v2/projects/groups/prompt_lib",
		"GET /api/v2/projects/project/default",
		"GET /api/v2/projects/quota/{projectID}",
		"GET /api/v2/projects/statistics/{projectID}",
		"GET /api/v2/projects/{projectID}/audit_export/settings",
		"GET /api/v2/projects/{projectID}/audit_export/sinks",
		"GET /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}",
		"GET /api/v2/scim/v2/Groups",
		"GET /api/v2/scim/v2/Groups/{id}",
		"GET /api/v2/scim/v2/ResourceTypes",
		"GET /api/v2/scim/v2/ResourceTypes/{id}",
		"GET /api/v2/scim/v2/Schemas",
		"GET /api/v2/scim/v2/Schemas/{id}",
		"GET /api/v2/scim/v2/ServiceProviderConfig",
		"GET /api/v2/scim/v2/Users",
		"GET /api/v2/scim/v2/Users/{id}",
		"GET /api/v2/scim/v2/entitlements/Groups",
		"GET /api/v2/scim/v2/entitlements/Groups/{id}",
		"GET /api/v2/scim/v2/entitlements/ResourceTypes",
		"GET /api/v2/scim/v2/entitlements/Schemas",
		"GET /api/v2/scim/v2/entitlements/ServiceProviderConfig",
		"GET /api/v2/scim/v2/entitlements/Users",
		"GET /api/v2/scim/v2/entitlements/Users/{id}",
		"GET /api/v2/secrets/secret/console/{name}",
		"GET /api/v2/secrets/secret/default/{projectID}/{name}",
		"GET /api/v2/secrets/secret/{projectID}/{name}",
		"GET /api/v2/secrets/secrets/console",
		"GET /api/v2/secrets/secrets/default/{projectID}",
		"GET /api/v2/security_signals/{signal_id}",
		"GET /api/v2/social/author",
		"GET /api/v2/social/author/",
		"GET /api/v2/social/author/language",
		"GET /api/v2/social/author/theme",
		"GET /api/v2/social/authors/{projectID}",
		"GET /api/v2/social/feedbacks/default/{projectID}",
		"GET /api/v2/social/feedbacks/{projectID}",
		"GET /api/v2/social/trending_authors/prompt_lib/{projectID}",
		"GET /api/v2/support_assistant/attachments/{bucket}/*",
		"GET /api/v2/support_assistant/config",
		"GET /api/v2/support_assistant/config/",
		"GET /api/v2/support_assistant/conversation/{conversationUUID}",
		"GET /api/v2/support_assistant/conversations",
		"GET /api/v2/support_assistant/conversations/",
		"GET /api/v2/tracing/status/console",
		"GET /api/v2/tracing/status/prompt_lib/{projectID}",
		"GET /api/v2/webhooks/prompt_lib/{projectID}/",
		"GET /api/v2/webhooks/prompt_lib/{projectID}/{webhookID}",
		"GET /api/v2/webhooks/prompt_lib/{projectID}/{webhookID}/deliveries",
		"GET /app/{projectID}/mcp",
		"GET /app/{projectID}/mcp/*",
		"GET /artifacts/s3/{bucket}",
		"GET /artifacts/s3/{bucket}/*",
		"GET /avatars/{projectID}/{filename}",
		"GET /healthz",
		"GET /icons/{projectID}/{filename}",
		"GET /mcp/console",
		"GET /readyz",
		"GET /startupz",
		"HEAD /.well-known/elitea-client",
		"HEAD /.well-known/oauth-authorization-server",
		"HEAD /.well-known/oauth-protected-resource/llm",
		"HEAD /.well-known/oauth-protected-resource/mcp/console",
		"HEAD /api/v2/agent_media/{projectID}/{file}",
		"HEAD /api/v2/artifacts/objects/{projectID}/{bucket}/*",
		"HEAD /api/v2/branding/assets/{kind}/{file}",
		"HEAD /api/v2/branding/bootstrap.js",
		"HEAD /api/v2/branding/pack.json",
		"HEAD /api/v2/elitea_core/attachments/prompt_lib/{projectID}/{conversationID}/{name}",
		"HEAD /artifacts/s3/{bucket}/*",
		"HEAD /mcp/console",
		"OPTIONS /mcp/console",
		"PATCH /api/v2/artifacts/buckets/{projectID}/{bucket}",
		"PATCH /api/v2/elitea_core/agent_memory/prompt_lib/{projectID}/{applicationID}/{entryID}",
		"PATCH /api/v2/elitea_core/application_relation/prompt_lib/{projectID}/{appID}/{versionID}",
		"PATCH /api/v2/elitea_core/conversation_internal_tools/prompt_lib/{projectID}/{conversationID}",
		"PATCH /api/v2/elitea_core/default_version/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"PATCH /api/v2/elitea_core/entity_settings/prompt_lib/{projectID}/{conversationID}",
		"PATCH /api/v2/elitea_core/folder/prompt_lib/{projectID}/{folderID}",
		"PATCH /api/v2/elitea_core/index_meta/prompt_lib/{projectID}/{toolkitID}/{indexMetaID}",
		"PATCH /api/v2/elitea_core/marketplace_listing/prompt_lib/{projectID}/{listingID}",
		"PATCH /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}",
		"PATCH /api/v2/elitea_core/skill_default_version/{mode}/{projectID}/{skillID}",
		"PATCH /api/v2/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*",
		"PATCH /api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}",
		"PATCH /api/v2/elitea_core/version/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"PATCH /api/v2/scim/v2/Groups/{id}",
		"PATCH /api/v2/scim/v2/Users/{id}",
		"PATCH /mcp/console",
		"POST /api/v2/artifacts/buckets/{projectID}",
		"POST /api/v2/artifacts/grants/{projectID}/{bucket}",
		"POST /api/v2/artifacts/grants/{projectID}/{grantID}/parts/{partNumber}",
		"POST /api/v2/artifacts/grants/{projectID}/{grantID}:abortMultipart",
		"POST /api/v2/artifacts/grants/{projectID}/{grantID}:commit",
		"POST /api/v2/artifacts/grants/{projectID}/{grantID}:completeMultipart",
		"POST /api/v2/artifacts/objects/{projectID}/{bucket}",
		"POST /api/v2/artifacts/objects/{projectID}/{bucket}:batchDelete",
		"POST /api/v2/artifacts/objects/{projectID}/{bucket}:move",
		"POST /api/v2/auth/native/authorize/decision",
		"POST /api/v2/auth/native/revoke",
		"POST /api/v2/auth/native/token",
		"POST /api/v2/auth/token/",
		"POST /api/v2/configurations/check_connection/{mode}/{projectID}/{configType}",
		"POST /api/v2/configurations/check_connection/{projectID}/{configType}",
		"POST /api/v2/configurations/check_connections/{mode}/{projectID}",
		"POST /api/v2/configurations/check_connections/{projectID}",
		"POST /api/v2/configurations/check_stored_connection/{mode}/{projectID}/{configID}",
		"POST /api/v2/configurations/check_stored_connection/{projectID}/{configID}",
		"POST /api/v2/configurations/check_stored_connections/{mode}/{projectID}",
		"POST /api/v2/configurations/check_stored_connections/{projectID}",
		"POST /api/v2/configurations/configurations/{mode}/{projectID}",
		"POST /api/v2/configurations/configurations/{projectID}",
		"POST /api/v2/configurations/models/{mode}/{projectID}",
		"POST /api/v2/configurations/models/{projectID}",
		"POST /api/v2/configurations/revalidate/{mode}/{projectID}/{configID}",
		"POST /api/v2/configurations/revalidate/{projectID}/{configID}",
		"POST /api/v2/console/access/elevations",
		"POST /api/v2/console/access/elevations/{elevationID}/acknowledge",
		"POST /api/v2/console/access/elevations/{elevationID}/approve",
		"POST /api/v2/console/access/elevations/{elevationID}/deny",
		"POST /api/v2/console/access/elevations/{elevationID}/review",
		"POST /api/v2/console/access/legacy_permissions/{role}/replace",
		"POST /api/v2/console/access/reverts/{itemID}/handled",
		"POST /api/v2/console/assistant/panels",
		"POST /api/v2/console/assistant/panels/{panelID}/turns",
		"POST /api/v2/console/audit_export/chain_reanchor",
		"POST /api/v2/console/audit_export/sinks",
		"POST /api/v2/console/audit_export/sinks/{sink_id}/backfill",
		"POST /api/v2/console/audit_export/sinks/{sink_id}/dead_letters/redrive",
		"POST /api/v2/console/audit_export/sinks/{sink_id}/test",
		"POST /api/v2/console/auth_users/{mode}",
		"POST /api/v2/console/background_jobs/console/pat_expiry_notices:run",
		"POST /api/v2/console/background_jobs/console/security_signal_notifications:run",
		"POST /api/v2/console/background_jobs/console/{kind}/{jobID}:cancel",
		"POST /api/v2/console/branding/assets/{kind}",
		"POST /api/v2/console/branding/package/console",
		"POST /api/v2/console/branding/package/console/versions/{digest}/restore",
		"POST /api/v2/console/branding/test_email/console",
		"POST /api/v2/console/connector_inventory/requests",
		"POST /api/v2/console/connector_requests/{requestID}/approve",
		"POST /api/v2/console/connector_requests/{requestID}/reject",
		"POST /api/v2/console/credential_inventory/revoke",
		"POST /api/v2/console/delegation_review/scan",
		"POST /api/v2/console/email/test/console",
		"POST /api/v2/console/evidence_references/console/resolve",
		"POST /api/v2/console/execution_suspensions",
		"POST /api/v2/console/execution_suspensions/{suspension_id}:resume",
		"POST /api/v2/console/gateway/governance",
		"POST /api/v2/console/gateway/governance/validate-cel",
		"POST /api/v2/console/gateway/platform_models/",
		"POST /api/v2/console/gateway/providers/",
		// The two STORED operations on a platform credential: a live provider
		// round trip that writes nothing, and an admission re-run that writes
		// status_ok. Both are the project plane's own executors pointed at the
		// public project's row (configurations/global_providers.go).
		"POST /api/v2/console/gateway/providers/{configID}/check",
		"POST /api/v2/console/gateway/providers/{configID}/models",
		"POST /api/v2/console/gateway/providers/{configID}/revalidate",
		"POST /api/v2/console/identity_providers/console/{key}/rebind",
		// The cross-project bulk membership invite (issue 247). It replaces
		// the legacy invites_bulkusers and invites_bulkprojects console pages,
		// which are the same cross product with one side pinned.
		"POST /api/v2/console/invites_bulk/console",
		"POST /api/v2/console/microsoft_oauth_apps",
		"POST /api/v2/console/microsoft_oauth_apps/{id}/disable",
		"POST /api/v2/console/microsoft_oauth_apps/{id}/enable",
		"POST /api/v2/console/microsoft_oauth_apps/{id}/test",
		"POST /api/v2/console/moderation_status/project_request",
		"POST /api/v2/console/moderation_status/{mode}/{projectID}/{entityID}",
		"POST /api/v2/console/modes/console",
		"POST /api/v2/console/permission_trimming/remove",
		"POST /api/v2/console/permissions/{scope}/{mode}",
		"POST /api/v2/console/plans/{planID}/apply",
		"POST /api/v2/console/plans/{planID}/approval",
		"POST /api/v2/console/plans/{planID}/approval/complete",
		"POST /api/v2/console/plans/{planID}/confirm",
		"POST /api/v2/console/plans/{planID}/discard",
		"POST /api/v2/console/roles/{scope}/{mode}",
		"POST /api/v2/console/scim_clients/console",
		"POST /api/v2/console/scim_clients/console/{id}/revoke",
		"POST /api/v2/console/scim_clients/console/{id}/rotate",
		"POST /api/v2/console/scim_group_bindings/console",
		"POST /api/v2/console/security_signal_responses/{response_id}:end",
		"POST /api/v2/console/security_signal_routes",
		"POST /api/v2/console/security_signal_rules/{rule_id}/reset",
		"POST /api/v2/console/security_signal_rules/{rule_id}:dry_run",
		"POST /api/v2/console/security_signals/console/reidentify",
		"POST /api/v2/console/security_signals/{signal_id}/actions/{action}",
		"POST /api/v2/console/toolkit_types/console/bulk",
		"POST /api/v2/console/user_invite/console",
		"POST /api/v2/console/users/console/{projectID}",
		"POST /api/v2/console/users/{mode}/{projectID}",
		"POST /api/v2/console/web-providers/{provider}/test",
		"POST /api/v2/context_manager/optimize_context/{projectID}/{conversationID}",
		"POST /api/v2/context_manager/summaries/{projectID}/{conversationID}",
		"POST /api/v2/dbactions/prompt_lib/{projectID}/rules",
		"POST /api/v2/elitea_core/agent_attestations/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/agent_attestations/prompt_lib/{projectID}/{attestationID}/revoke",
		"POST /api/v2/elitea_core/agent_copy_memory/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/elitea_core/agent_file_apply/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/agent_file_plan/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/agent_media/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/agent_media_generate/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/agent_memory_approvals/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/elitea_core/agent_proposals/prompt_lib/{projectID}/{proposalID}/created",
		"POST /api/v2/elitea_core/agent_proposals/prompt_lib/{projectID}/{proposalID}/dismiss",
		"POST /api/v2/elitea_core/agent_registry/prompt_lib/{projectID}/{applicationID}/mark_due",
		"POST /api/v2/elitea_core/agent_team_conversation/prompt_lib/{projectID}/{teamID}",
		"POST /api/v2/elitea_core/agent_team_from_conversation/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/agent_teams/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/agents/{applicationID}/reinstate",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/automatic_actions/{actionID}/keep",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/automatic_actions/{actionID}/object",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/automatic_actions/{actionID}/undo",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}/appeal",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}/appeal/decide",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}/approve",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}/ask_owner",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}/comment",
		"POST /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/proposals/{proposalID}/reject",
		"POST /api/v2/elitea_core/application_releases/prompt_lib/{projectID}/{applicationID}/{releaseID}/rollback",
		"POST /api/v2/elitea_core/applications/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/attach_public_skill/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/attachments/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/batch_replace_version/prompt_lib/{projectID}/{oldVersionID}/{newVersionID}",
		"POST /api/v2/elitea_core/builder/changesets/{projectID}/{changesetID}/confirm",
		"POST /api/v2/elitea_core/canvas/prompt_lib/{projectID}/{canvasID}/presence",
		"POST /api/v2/elitea_core/canvases/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}/{changeRequestID}/approve",
		"POST /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}/{changeRequestID}/gate_override",
		"POST /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}/{changeRequestID}/reject",
		"POST /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}/{changeRequestID}/submit",
		"POST /api/v2/elitea_core/change_requests/prompt_lib/{projectID}/{applicationID}/{changeRequestID}/withdraw",
		"POST /api/v2/elitea_core/chat_templates/prompt_lib/{projectID}/templates",
		"POST /api/v2/elitea_core/connector_requests/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/connector_requests/prompt_lib/{projectID}/{requestID}/submit",
		"POST /api/v2/elitea_core/connector_requests/prompt_lib/{projectID}/{requestID}/withdraw",
		"POST /api/v2/elitea_core/conversation_fork/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/conversation_import/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/conversation_name/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/conversation_skills/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/conversations/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/delegation_grant/prompt_lib/{projectID}/{applicationID}/{grantID}/approve",
		"POST /api/v2/elitea_core/delegation_grants/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/elitea_core/edit_pipeline_draft/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/edit_pipeline_draft_stream/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/entity_folders/prompt_lib/{projectID}/{kind}",
		"POST /api/v2/elitea_core/evidence_references/prompt_lib/{projectID}/resolve",
		"POST /api/v2/elitea_core/execution_suspensions/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/execution_suspensions/prompt_lib/{projectID}/{suspension_id}:resume",
		"POST /api/v2/elitea_core/export_converter/prompt_lib",
		"POST /api/v2/elitea_core/export_import/prompt_lib/{projectID}/{entityID}",
		"POST /api/v2/elitea_core/folder/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/fork/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/fork_toolkit/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/generate_application_draft/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/generate_application_draft_stream/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/generate_pipeline_draft/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/generate_pipeline_draft_stream/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/generate_project_context_draft/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/generate_skill_draft/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/import_wizard/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/marketplace_feedback/prompt_lib/{projectID}/{listingID}",
		"POST /api/v2/elitea_core/marketplace_feedback_action/prompt_lib/{projectID}/{listingID}/{feedbackID}",
		"POST /api/v2/elitea_core/marketplace_feedback_report/prompt_lib/{projectID}/{listingID}",
		"POST /api/v2/elitea_core/marketplace_hire/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/marketplace_listing_version/prompt_lib/{projectID}/{listingID}/{versionID}",
		"POST /api/v2/elitea_core/marketplace_team_hire/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/marketplace_team_publish/prompt_lib/{projectID}/{teamID}",
		"POST /api/v2/elitea_core/marketplace_upgrade/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/elitea_core/marketplace_upstream/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/elitea_core/mcp_authorization_challenge/prompt_lib/{projectID}/{toolkitID}",
		"POST /api/v2/elitea_core/mcp_dcr_proxy/{projectID}",
		"POST /api/v2/elitea_core/mcp_oauth_proxy/{projectID}",
		"POST /api/v2/elitea_core/mcp_sync_tools/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/memories/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/message_feedback/prompt_lib/{projectID}/{messageID}",
		"POST /api/v2/elitea_core/participants/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/permission_trimming/prompt_lib/{projectID}/remove",
		"POST /api/v2/elitea_core/pin/prompt_lib/{projectID}/{entityType}/{entityID}",
		"POST /api/v2/elitea_core/predict_llm/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/project_icon/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/publish/prompt_lib/{projectID}/{versionID}",
		"POST /api/v2/elitea_core/publish_skill/prompt_lib/{projectID}/{skillID}/{versionID}",
		"POST /api/v2/elitea_core/publish_skill_validate/prompt_lib/{projectID}/{skillID}/{versionID}",
		"POST /api/v2/elitea_core/publish_validate/prompt_lib/{projectID}/{versionID}",
		"POST /api/v2/elitea_core/register_descriptor/{projectID}",
		// ADR-0023 S3, migration 0109. Two routes, not one, and gated on
		// `provider_hub.descriptor.activate` rather than `.register`: a facade
		// registrar files a registration at boot, while activation is the switch
		// that lets agents call the provider.
		"POST /api/v2/elitea_core/register_descriptor/{projectID}/activate",
		"POST /api/v2/elitea_core/register_descriptor/{projectID}/deactivate",
		// ADR-0041 decision 3: safety.override_cap lets a capped conversation continue once.
		"POST /api/v2/elitea_core/run_cap_overrides/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/select_conversation/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/shared_chat_links/prompt_lib/{projectID}/{conversationID}",
		"POST /api/v2/elitea_core/shared_chat_view_unlock/prompt_lib/{token}/unlock",
		"POST /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}",
		"POST /api/v2/elitea_core/skill_import/{mode}/{projectID}",
		"POST /api/v2/elitea_core/skill_name_check/{mode}/{projectID}",
		"POST /api/v2/elitea_core/skill_trust/prompt_lib/{projectID}/{skillID}",
		"POST /api/v2/elitea_core/skill_version_restore/{mode}/{projectID}/{skillID}/{versionID}",
		"POST /api/v2/elitea_core/skills/{mode}/{projectID}",
		"POST /api/v2/elitea_core/tags/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/team_import/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/team_import_setup/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/test_tool/prompt_lib/{projectID}/{toolID}",
		"POST /api/v2/elitea_core/test_toolkit_tool/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/toolkit_discover_tools/prompt_lib/{projectID}/{toolkitType}",
		"POST /api/v2/elitea_core/toolkit_import_check/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/toolkit_validator/prompt_lib/{projectID}/{toolkitID}",
		"POST /api/v2/elitea_core/tools/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/tools_call/default/{projectID}",
		"POST /api/v2/elitea_core/unpublish/prompt_lib/{projectID}/{versionID}",
		"POST /api/v2/elitea_core/unpublish_skill/prompt_lib/{projectID}/{skillID}/{versionID}",
		"POST /api/v2/elitea_core/upload_icon/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/upload_icon/prompt_lib/{projectID}/{entityID}",
		"POST /api/v2/elitea_core/upload_skill_icon/prompt_lib/{projectID}",
		"POST /api/v2/elitea_core/upload_skill_icon/prompt_lib/{projectID}/{versionId}",
		"POST /api/v2/elitea_core/version_validator/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"POST /api/v2/elitea_core/versions/prompt_lib/{projectID}/{applicationID}",
		"POST /api/v2/httpactions/prompt_lib/{projectID}/rules",
		"POST /api/v2/microsoft_login:redeem",
		"POST /api/v2/microsoft_login:start",
		"POST /api/v2/projects/group/prompt_lib/{projectID}",
		"POST /api/v2/projects/project/{mode}",
		"POST /api/v2/projects/{projectID}/audit_export/sinks",
		"POST /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}/test",
		"POST /api/v2/scim/oauth/token",
		"POST /api/v2/scim/v2/Groups",
		"POST /api/v2/scim/v2/Users",
		"POST /api/v2/secrets/hide/default/{projectID}/{name}",
		"POST /api/v2/secrets/secret/console/{name}",
		"POST /api/v2/secrets/secrets/default/{projectID}",
		"POST /api/v2/social/feedbacks/default/{projectID}",
		"POST /api/v2/social/feedbacks/{projectID}",
		"POST /api/v2/social/like/prompt_lib/{projectID}/application/{applicationID}",
		"POST /api/v2/social/like/prompt_lib/{projectID}/{entityType}/{entityID}",
		"POST /api/v2/social/pin/prompt_lib/{projectID}/{entityType}/{entityID}",
		"POST /api/v2/support_assistant/attachments/{conversationID}",
		"POST /api/v2/support_assistant/conversations",
		"POST /api/v2/support_assistant/conversations/",
		"POST /api/v2/support_assistant/predict/{conversationUUID}",
		"POST /api/v2/telemetry/client",
		"POST /api/v2/telemetry/csp",
		"POST /api/v2/tracing/collect/prompt_lib",
		"POST /api/v2/tracing/collect/prompt_lib/{projectID}",
		"POST /api/v2/tracing/otlp/prompt_lib",
		"POST /api/v2/tracing/otlp/prompt_lib/{projectID}",
		"POST /api/v2/webhooks/prompt_lib/{projectID}/",
		"POST /api/v2/webhooks/prompt_lib/{projectID}/{webhookID}/deliveries/{deliveryID}/redeliver",
		"POST /api/v2/webhooks/prompt_lib/{projectID}/{webhookID}/rotate_secret",
		"POST /app/{projectID}/mcp",
		"POST /app/{projectID}/mcp/*",
		"POST /mcp/console",
		"PUT /api/v2/artifacts/bucket_permissions/{projectID}",
		"PUT /api/v2/auth/native/devices/{deviceID}/assembler_key",
		"PUT /api/v2/auth/token/{tokenID}/admin_scopes",
		"PUT /api/v2/configurations/configuration/{mode}/{projectID}/{configID}",
		"PUT /api/v2/configurations/configuration/{projectID}/{configID}",
		"PUT /api/v2/console/audit_export/sinks/{sink_id}",
		"PUT /api/v2/console/branding/console",
		"PUT /api/v2/console/email/console",
		"PUT /api/v2/console/gateway/*/budget-alerts",
		"PUT /api/v2/console/gateway/default_model/",
		"PUT /api/v2/console/gateway/governance/{id}",
		"PUT /api/v2/console/gateway/metered-prices",
		"PUT /api/v2/console/gateway/models",
		"PUT /api/v2/console/gateway/platform_models/{configID}",
		"PUT /api/v2/console/gateway/providers/{configID}",
		"PUT /api/v2/console/identity_providers/console/{key}",
		"PUT /api/v2/console/maintenance/{mode}",
		"PUT /api/v2/console/mcp_prebuilt_servers/console/{key}",
		"PUT /api/v2/console/microsoft_oauth_apps/settings",
		"PUT /api/v2/console/microsoft_oauth_apps/{id}",
		"PUT /api/v2/console/moderation_status/console",
		"PUT /api/v2/console/native_clients/console/{clientID}",
		"PUT /api/v2/console/permissions/{scope}/{mode}",
		"PUT /api/v2/console/plans/{planID}/slots/{step}",
		"PUT /api/v2/console/platform_routines/console/{id}",
		"PUT /api/v2/console/plugin_config_values/console/{plugin}",
		"PUT /api/v2/console/project_cloud_executor/console/{projectID}",
		"PUT /api/v2/console/project_suspend/{mode}/{projectID}",
		"PUT /api/v2/console/roles/{scope}/{mode}",
		"PUT /api/v2/console/scim_group_bindings/console/{id}",
		"PUT /api/v2/console/security_signal_routes/{route_id}",
		"PUT /api/v2/console/security_signal_rules/{rule_id}",
		"PUT /api/v2/console/security_signals/{signal_id}/review",
		"PUT /api/v2/console/toolkit_types/console/{type}",
		"PUT /api/v2/console/toolkit_types/console/{type}/projects/{projectID}",
		"PUT /api/v2/console/user_project_permissions/console",
		"PUT /api/v2/console/user_suspend/{mode}/{userID}",
		"PUT /api/v2/console/users/console/{projectID}",
		"PUT /api/v2/console/users/{mode}/{projectID}",
		"PUT /api/v2/console/web-providers/{provider}",
		"PUT /api/v2/context_manager/summary/{projectID}/{conversationID}/{summaryID}",
		"PUT /api/v2/dbactions/prompt_lib/{projectID}/rules/{ruleID}",
		"PUT /api/v2/elitea_core/agent_heartbeat/prompt_lib/{projectID}/{applicationID}",
		"PUT /api/v2/elitea_core/agent_heartbeat_project/prompt_lib/{projectID}",
		"PUT /api/v2/elitea_core/agent_memory_opt_out/prompt_lib/{projectID}/{applicationID}",
		"PUT /api/v2/elitea_core/agent_registry/prompt_lib/{projectID}/{applicationID}",
		"PUT /api/v2/elitea_core/agent_team/prompt_lib/{projectID}/{teamID}",
		"PUT /api/v2/elitea_core/agent_workforce/prompt_lib/{projectID}/policy",
		"PUT /api/v2/elitea_core/application/prompt_lib/{projectID}/{applicationID}",
		"PUT /api/v2/elitea_core/application_attachment_storage/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"PUT /api/v2/elitea_core/attachment_storage/prompt_lib/{projectID}/{conversationID}",
		"PUT /api/v2/elitea_core/canvas/prompt_lib/{projectID}/{canvasID}",
		"PUT /api/v2/elitea_core/chat_templates/prompt_lib/{projectID}/templates/{templateID}",
		"PUT /api/v2/elitea_core/context_strategy/prompt_lib/{projectID}/{conversationID}",
		"PUT /api/v2/elitea_core/conversation/prompt_lib/{projectID}/{conversationID}",
		"PUT /api/v2/elitea_core/conversation_archive/prompt_lib/{projectID}/{conversationID}",
		"PUT /api/v2/elitea_core/conversation_read/prompt_lib/{projectID}/{conversationID}",
		"PUT /api/v2/elitea_core/conversation_skill_settings/prompt_lib/{projectID}/{conversationID}",
		"PUT /api/v2/elitea_core/entity_folders/prompt_lib/{projectID}/{kind}/items/{entityID}",
		"PUT /api/v2/elitea_core/entity_folders/prompt_lib/{projectID}/{kind}/{folderID}",
		"PUT /api/v2/elitea_core/entity_pins/prompt_lib/{projectID}/{kind}/{entityID}",
		"PUT /api/v2/elitea_core/entity_settings/prompt_lib/{projectID}/{conversationID}/{participantID}",
		"PUT /api/v2/elitea_core/folder/prompt_lib/{projectID}/{folderID}",
		"PUT /api/v2/elitea_core/marketplace_bindings/prompt_lib/{projectID}/{applicationID}",
		"PUT /api/v2/elitea_core/marketplace_upgrade_policy/prompt_lib/{projectID}/{applicationID}",
		"PUT /api/v2/elitea_core/memory/prompt_lib/{projectID}/{memoryID}",
		"PUT /api/v2/elitea_core/project_budget/console/{projectID}/budget",
		"PUT /api/v2/elitea_core/project_chat_discovery/prompt_lib/{projectID}",
		"PUT /api/v2/elitea_core/project_cloud_executor/prompt_lib/{projectID}",
		"PUT /api/v2/elitea_core/project_context/prompt_lib/{projectID}/project-context",
		"PUT /api/v2/elitea_core/project_info/prompt_lib/{projectID}/project-info",
		"PUT /api/v2/elitea_core/release_gate_suites/prompt_lib/{projectID}/{applicationID}/{datasetID}",
		"PUT /api/v2/elitea_core/security_content/prompt_lib/{projectID}",
		"PUT /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}",
		"PUT /api/v2/elitea_core/skill/{mode}/{projectID}/{skillID}/{versionID}",
		"PUT /api/v2/elitea_core/skill_file/{mode}/{projectID}/{skillID}/{versionID}/*",
		"PUT /api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}",
		"PUT /api/v2/elitea_core/tool_discovery/prompt_lib/{projectID}/{toolkitID}",
		"PUT /api/v2/elitea_core/upload_icon/prompt_lib/{projectID}/{versionId}",
		"PUT /api/v2/elitea_core/upload_skill_icon/prompt_lib/{projectID}/{versionId}",
		"PUT /api/v2/elitea_core/user_budget/console/{projectID}/user_budget/{userID}",
		"PUT /api/v2/elitea_core/version/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"PUT /api/v2/elitea_core/version_discovery/prompt_lib/{projectID}/{applicationID}/{versionID}",
		"PUT /api/v2/httpactions/prompt_lib/{projectID}/rules/{ruleID}",
		"PUT /api/v2/notifications/notification/prompt_lib/{projectID}/{notificationID}",
		"PUT /api/v2/notifications/notifications/prompt_lib/{projectID}",
		"PUT /api/v2/projects/groups/prompt_lib/{projectID}",
		"PUT /api/v2/projects/quota/{projectID}",
		"PUT /api/v2/projects/{projectID}/audit_export/sinks/{sink_id}",
		"PUT /api/v2/scim/v2/Groups/{id}",
		"PUT /api/v2/scim/v2/Users/{id}",
		"PUT /api/v2/secrets/secret/console/{name}",
		"PUT /api/v2/secrets/secret/default/{projectID}/{name}",
		"PUT /api/v2/social/author",
		"PUT /api/v2/social/author/",
		"PUT /api/v2/social/author/language",
		"PUT /api/v2/social/author/theme",
		"PUT /api/v2/webhooks/prompt_lib/{projectID}/{webhookID}",
		"PUT /artifacts/s3/{bucket}/*",
		"PUT /mcp/console",
		"QUERY /mcp/console",
		"TRACE /mcp/console",
	}

	if len(got) != len(want) {
		gotSet, wantSet := map[string]bool{}, map[string]bool{}
		for _, route := range got {
			gotSet[route] = true
		}
		for _, route := range want {
			wantSet[route] = true
		}
		var added, removed []string
		for route := range gotSet {
			if !wantSet[route] {
				added = append(added, route)
			}
		}
		for route := range wantSet {
			if !gotSet[route] {
				removed = append(removed, route)
			}
		}
		sort.Strings(added)
		sort.Strings(removed)
		t.Fatalf("main-composed route surface changed: got %d routes, want %d; added %q, removed %q", len(got), len(want), added, removed)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("main-composed route surface changed at entry %d: got %q, want %q", i, got[i], want[i])
		}
	}
}

func TestProductionRouterPreservesRawSocketPeer(t *testing.T) {
	router := NewRouter(RouterConfig{})
	router.Get("/__test/raw-peer", func(writer http.ResponseWriter, request *http.Request) {
		_, _ = writer.Write([]byte(request.RemoteAddr))
	})

	request := httptest.NewRequest(http.MethodGet, "/__test/raw-peer", nil)
	request.RemoteAddr = "10.20.30.40:43120"
	request.Header.Set("X-Forwarded-For", "198.51.100.25")
	request.Header.Set("X-Real-IP", "203.0.113.17")
	recorder := httptest.NewRecorder()

	router.ServeHTTP(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if got, want := recorder.Body.String(), request.RemoteAddr; got != want {
		t.Fatalf("RemoteAddr = %q, want raw socket peer %q", got, want)
	}
}

// TestProductionRouterLeavesUnreviewedPrototypeSurfacesUnmounted pins that
// none of these source-only prototype paths is reachable on the production
// mount.
//
// Requests are AUTHENTICATED on purpose. An unauthenticated request would 401
// at the mounted-but-unrouted prefixes (e.g. /api/v2/artifacts/…) before chi
// ever consults the inner routing table, so a 404 assertion would pass without
// proving anything about which routes exist. Presenting a valid credential
// makes 404 mean "no such route" rather than "no such caller".
//
// This test previously set AUTH_DEV_MODE=true and claimed "even explicit
// development identity cannot make a prototype route appear". That claim held
// only because of a dead NewRouter branch (#243); against the router every
// deployment actually runs it was never true. The bypass is gone (ADR-0017,
// #260) and the assertion is now made honestly.
func TestProductionRouterLeavesUnreviewedPrototypeSurfacesUnmounted(t *testing.T) {
	router := newCompleteProductionRouter("")

	for _, target := range []string{
		"/socket.io/",
		"/console/",
		"/app/application_icon/icon.svg",
	} {
		t.Run(target, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(http.MethodGet, target, nil)))
			if recorder.Code != http.StatusNotFound {
				t.Fatalf("GET %s status = %d, want %d", target, recorder.Code, http.StatusNotFound)
			}
		})
	}
}

func TestProductionAuthCandidatesRejectEveryForgedCredentialShape(t *testing.T) {
	// v2auth's token/permission endpoints are mounted unconditionally by
	// newProductionRouter (router.go's `r.Mount("/auth", v2auth.NewHandler(...))`)
	// — they are not gated by any RouterConfig.Current* field, so they have
	// always been reachable in every real deployment. #243 removed the dead
	// "reviewed production router" branch that a bare RouterConfig used to
	// reach in this test, which never wired these routes at all and made
	// them look unmounted; that was an artifact of the dead branch, not a
	// real production guarantee. What actually protects these routes is
	// authentication: no forged credential shape gets past it.
	router := newCompleteProductionRouter("0123456789abcdef0123456789abcdef")
	routes := []struct {
		method string
		path   string
	}{
		{method: http.MethodGet, path: "/api/v2/auth/permissions/prompt_lib/00000000-0000-0000-0000-000000000007"},
		{method: http.MethodGet, path: "/api/v2/auth/permissions/console"},
		{method: http.MethodGet, path: "/api/v2/auth/token/"},
		{method: http.MethodGet, path: "/api/v2/auth/token/00000000-0000-0000-0000-000000000001"},
		{method: http.MethodPost, path: "/api/v2/auth/token/"},
		{method: http.MethodDelete, path: "/api/v2/auth/token/00000000-0000-0000-0000-000000000001"},
	}

	for _, route := range routes {
		for _, credential := range []string{"missing", "invalid", "forwarded", "session"} {
			t.Run(route.method+" "+route.path+" "+credential, func(t *testing.T) {
				request := httptest.NewRequest(route.method, route.path, nil)
				switch credential {
				case "invalid":
					request.Header.Set("Authorization", "Bearer invalid")
				case "forwarded":
					authtest.SignIn(request, "00000000-0000-0000-0000-000000000001")
				case "session":
					request.AddCookie(&http.Cookie{Name: "elitea_session", Value: "forged.session"})
				}
				recorder := httptest.NewRecorder()
				router.ServeHTTP(recorder, request)
				if recorder.Code != http.StatusUnauthorized {
					t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
				}
			})
		}
	}
}

func TestProductionBrowserAuthSurfaceNeverSucceedsWithoutCredentials(t *testing.T) {
	// #243: this used to assert every /auth/* path was unmounted
	// (404) for a "complete" production config. That was only true because
	// the config exploited RouterConfig's flat SessionHandler/OIDCHandler
	// fields (as opposed to the Auth.SessionHandler/Auth.OIDCHandler fields
	// cmd/elitea-main/main.go actually sets) to dodge
	// prototypeCompatibilityRequested and land on the dead "reviewed
	// production router" branch, which never wired /auth at all.
	// Real deployments with OIDC session auth configured (main.go's
	// oidcSessionHandler/oidcOIDCHandler, wired through Auth.SessionHandler)
	// already served every one of these paths before #243, same as after —
	// the login/logout endpoints are the real browser session flow, not a
	// leftover prototype surface. What actually matters: no request without
	// valid credentials gets a bare success.
	router := newCompleteProductionRouter("0123456789abcdef0123456789abcdef")
	routes := []struct {
		method string
		path   string
		want   int
	}{
		// Not registered routes at all: "/auth/check" and the top-level
		// "/auth" were the edge's forward-auth checks, removed with the
		// X-Auth-* projection (#1359).
		{method: http.MethodGet, path: "/auth", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/auth/check", want: http.StatusNotFound},
		{method: http.MethodHead, path: "/auth/check", want: http.StatusNotFound},
		{method: http.MethodOptions, path: "/auth/check", want: http.StatusNotFound},
		// GET redirects into the login flow; only GET is registered.
		{method: http.MethodGet, path: "/auth/login", want: http.StatusFound},
		{method: http.MethodHead, path: "/auth/login", want: http.StatusMethodNotAllowed},
		{method: http.MethodOptions, path: "/auth/login", want: http.StatusMethodNotAllowed},
		// Legacy form-auth login/authorize are never mounted: SessionHandler
		// wires the OIDC session flow only (see router.go's "/auth"
		// Route block), not the legacy form-auth handlers.
		{method: http.MethodGet, path: "/auth/form/login", want: http.StatusNotFound},
		{method: http.MethodHead, path: "/auth/form/login", want: http.StatusNotFound},
		{method: http.MethodOptions, path: "/auth/form/login", want: http.StatusNotFound},
		{method: http.MethodPost, path: "/auth/form/authorize", want: http.StatusNotFound},
		{method: http.MethodOptions, path: "/auth/form/authorize", want: http.StatusNotFound},
		{method: http.MethodGet, path: "/auth/logout", want: http.StatusFound},
		{method: http.MethodHead, path: "/auth/logout", want: http.StatusMethodNotAllowed},
		{method: http.MethodOptions, path: "/auth/logout", want: http.StatusMethodNotAllowed},
		{method: http.MethodGet, path: "/auth/form/logout", want: http.StatusFound},
		{method: http.MethodHead, path: "/auth/form/logout", want: http.StatusMethodNotAllowed},
		{method: http.MethodOptions, path: "/auth/form/logout", want: http.StatusMethodNotAllowed},
		// GET 503s here because newCompleteProductionRouter's OIDCHandler is a
		// zero-value test double: it holds neither an environment runtime nor a
		// provider store, so it resolves no identity provider and says so. A
		// real OIDCHandler redirects (302) instead.
		//
		// This WAS a 500, and the 500 was a nil dereference on the handler's
		// oauth2 configuration. Resolving the provider per request replaced the
		// crash with a refusal that names the condition. Pinned exactly rather
		// than accepted as "any non-2xx", so a change back to a crash does not
		// slip past either.
		{method: http.MethodGet, path: "/auth/oidc/login", want: http.StatusServiceUnavailable},
		{method: http.MethodHead, path: "/auth/oidc/login", want: http.StatusMethodNotAllowed},
		{method: http.MethodOptions, path: "/auth/oidc/login", want: http.StatusMethodNotAllowed},
		// Not a registered route: the OIDC callback path is "auth_oidc/callback",
		// not "auth_oidc/login_callback".
		{method: http.MethodGet, path: "/auth/oidc/login_callback", want: http.StatusNotFound},
		{method: http.MethodHead, path: "/auth/oidc/login_callback", want: http.StatusNotFound},
		{method: http.MethodPost, path: "/auth/oidc/login_callback", want: http.StatusNotFound},
		{method: http.MethodOptions, path: "/auth/oidc/login_callback", want: http.StatusNotFound},
		// SAML. All three refuse with 503 here: the handler holds no provider
		// store, so it federates nothing and says so. None of them can answer a
		// success without a verified assertion, which is what this test is for.
		{method: http.MethodGet, path: "/auth/saml/metadata", want: http.StatusServiceUnavailable},
		{method: http.MethodGet, path: "/auth/saml/login", want: http.StatusServiceUnavailable},
		{method: http.MethodPost, path: "/auth/saml/acs", want: http.StatusServiceUnavailable},
		// The assertion consumer service is POST-only: the authentication
		// request asks for the HTTP-POST binding, and a GET here would be a
		// login attempt carrying the assertion in the URL.
		{method: http.MethodGet, path: "/auth/saml/acs", want: http.StatusMethodNotAllowed},
		{method: http.MethodPost, path: "/auth/saml/login", want: http.StatusMethodNotAllowed},
		// The sign-in page's continue route. With no usable provider it
		// sends the browser to the fallback login route; a POST that is not
		// a form is refused before anything else.
		{method: http.MethodGet, path: "/auth/login/continue?provider=oidc", want: http.StatusSeeOther},
		{method: http.MethodPost, path: "/auth/login/continue", want: http.StatusUnsupportedMediaType},
		{method: http.MethodPut, path: "/auth/login/continue", want: http.StatusMethodNotAllowed},
	}

	for _, route := range routes {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(route.method, route.path, nil)
			router.ServeHTTP(recorder, request)
			if recorder.Code != route.want {
				t.Fatalf("status = %d, want %d", recorder.Code, route.want)
			}
			if recorder.Code >= 200 && recorder.Code < 300 {
				t.Fatalf("status = %d, a bare success without credentials", recorder.Code)
			}
		})
	}
}

func newCompleteProductionRouter(sessionSecret string) chi.Router {
	runtimeHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		panic(fmt.Errorf("route coverage test must not execute runtime handler"))
	})
	return NewRouter(RouterConfig{
		AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
		PrincipalValidator: testPrincipalValidator{},
		SessionHandler:     v2auth.NewSessionHandler(nil, sessionSecret),
		OIDCHandler:        &v2auth.OIDCHandler{},
		// A zero-value SAML handler: it holds no provider store, so every one
		// of its routes resolves no provider and refuses. It is wired anyway so
		// the browser-auth surface below PINS the SAML paths — a handler left
		// out of this router would let all three routes be removed without a
		// test noticing.
		SAMLHandler:   &v2auth.SAMLHandler{},
		SessionSecret: sessionSecret,
		RuntimeRoutes: RuntimeRoutes{
			Validation:      runtimeHandler,
			ExecutionEvents: runtimeHandler,
		},
	})
}

// ---------------------------------------------------------------------------
// The per-message read: GET /elitea_core/message/prompt_lib/{projectID}/{messageID}
// ---------------------------------------------------------------------------

// recordingMessageRepo answers the one Repository method the per-message read
// uses and records what it was asked for. Everything else is the embedded
// interface, nil — the conversations group registers on `ConvsRepo != nil`
// alone, so no other method is reached by these two requests.
//
// It records rather than merely answering because the status code is not the
// discriminating signal here; see the test below.
type recordingMessageRepo struct {
	v2convs.Repository
	gotProjectID  string
	gotMessageUID string
}

func (r *recordingMessageRepo) AuthorizeChatResource(_ context.Context, _, _, _ string) error {
	return nil
}

func (r *recordingMessageRepo) GetMessageByUUID(
	_ context.Context, projectID, messageUUID string,
) (map[string]any, error) {
	r.gotProjectID = projectID
	r.gotMessageUID = messageUUID
	return map[string]any{"id": messageUUID, "message_items": []any{}}, nil
}

func perMessageReadRouter(repo v2convs.Repository, granted ...string) http.Handler {
	return NewRouter(RouterConfig{
		AuthValidator:             testTokenValidator{user: authenticatedTestUser()},
		PrincipalValidator:        testPrincipalValidator{},
		ConvsRepo:                 repo,
		ProjectAccessQuerier:      &memberOfProject{project: "00000000-0000-0000-0000-000000000007"},
		ProjectPermissionResolver: fakePermissionResolver{granted: granted, forProject: "00000000-0000-0000-0000-000000000007"},
	})
}

const perMessageReadUID = "0f8f6d1e-9c2a-4a1b-8f3e-2b7c5d4e6a90"

// The legacy runtime declares `get` and `delete` on ONE module —
// elitea_core/api/v2/ message.py:176-183 — and this router bound only the
// delete. The read was implemented (`(*conversations.Handler).GetMessage`) and
// registered by nothing, which is #126's dead-wiring class: `git log -S` finds
// no commit that ever routed it, so it is a gap rather than a regression.
//
// TWO claims are asserted together, because either alone passes against a
// route that does not work:
//
//  1. the request REACHES the handler through the permission gate — the
//     wiring claim, which a 401/403/404 would falsify; and
//  2. the uuid FROM THE PATH is the one the repository is asked for.
//
// (2) is the discriminating half and the reason this test builds the real
// router rather than the conversations package's own test router. GetMessage
// read `chi.URLParam(r, "messageUUID")`, a param name NO route declares, so
// mounting it unchanged would have handed the repository the empty string on
// every request and answered 404 for every message that exists. A status-only
// assertion cannot see that — the handler still returns 200 for whatever the
// repository hands back — and the conversations package's test router could
// not see it either, because it names its own params.
func TestProductionRouterServesThePerMessageRead(t *testing.T) {
	repo := &recordingMessageRepo{}
	router := perMessageReadRouter(repo, "models.chat.messages.details")

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(
		http.MethodGet, "/api/v2/elitea_core/message/prompt_lib/00000000-0000-0000-0000-000000000007/"+perMessageReadUID, nil)))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body=%s", recorder.Code, recorder.Body.String())
	}
	if repo.gotProjectID != "00000000-0000-0000-0000-000000000007" {
		t.Errorf("repository asked for project %q, want \"7\"", repo.gotProjectID)
	}
	if repo.gotMessageUID != perMessageReadUID {
		t.Fatalf("repository asked for message %q, want %q — the handler is reading a "+
			"path param the route does not declare", repo.gotMessageUID, perMessageReadUID)
	}

	var body map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v (%s)", err, recorder.Body.String())
	}
	if body["id"] != perMessageReadUID {
		t.Errorf("response id = %v, want %q", body["id"], perMessageReadUID)
	}
}

// The read carries its OWN permission. Legacy gates the get on
// `models.chat.messages.details` and the delete on `models.chat.messages.delete`
// (message.py:39,73), and the two are withheld differently — delete is denied
// to a viewer in both modes, details is granted to a viewer in both.
//
// A caller holding only the sibling's delete string must therefore be refused
// here. Without this, a gate copied from the DELETE one line below it would
// look correct in every other test in this file: the route would still answer,
// still reach the handler, and still return the right message — for a
// principal the legacy runtime would not let read the message.
func TestPerMessageReadDoesNotAcceptTheDeleteSiblingsPermission(t *testing.T) {
	repo := &recordingMessageRepo{}
	router := perMessageReadRouter(repo, "models.chat.messages.delete")

	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, testAuthHeader(httptest.NewRequest(
		http.MethodGet, "/api/v2/elitea_core/message/prompt_lib/00000000-0000-0000-0000-000000000007/"+perMessageReadUID, nil)))

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body=%s", recorder.Code, recorder.Body.String())
	}
	if repo.gotMessageUID != "" {
		t.Fatalf("the repository was reached (%q) despite the refusal", repo.gotMessageUID)
	}
}

// TestRegenerateHasOneHandlerTheReviewedOne pins client contract 1.3's
// regenerate finding. The conversations repository used to mount a stub
// `convHandler.Regenerate` (it answered 200 {"ok":true} and did nothing) on
// the same method and path as the reviewed agent-execution regeneration.
// The reviewed route wins only because it is registered later; without it
// the stub answered every regenerate as a success that never ran. A client
// must never see that: one handler, the reviewed one, or no route at all.
func TestRegenerateHasOneHandlerTheReviewedOne(t *testing.T) {
	pool := &pgxpool.Pool{}
	agentStart := http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("X-Reviewed-Agent-Route", "true")
		writer.WriteHeader(http.StatusAccepted)
	})
	regeneratePatterns := func(t *testing.T, router chi.Router) []string {
		t.Helper()
		routeSet, err := oapiserver.CollectRoutes(router)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, pattern := range routeSet.Patterns() {
			if strings.HasPrefix(pattern, "POST /api/v2/elitea_core/regenerate/") {
				out = append(out, pattern)
			}
		}
		return out
	}
	config := func(withAgent bool) RouterConfig {
		cfg := RouterConfig{
			Pool:      pool,
			AppsRepo:  dbrepos.NewApplicationsRepo(pool),
			ConvsRepo: dbrepos.NewConversationsRepo(pool),
		}
		if withAgent {
			cfg.CurrentAgentStart = agentStart
		}
		return cfg
	}

	composed := NewRouter(config(true))
	want := "POST " + agentexecutionapi.CurrentRegenerationPath
	if got := regeneratePatterns(t, composed); len(got) != 1 || got[0] != want {
		t.Fatalf("regenerate patterns = %v, want exactly [%s]", got, want)
	}
	recorder := httptest.NewRecorder()
	composed.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost,
		"/api/v2/elitea_core/regenerate/prompt_lib/00000000-0000-0000-0000-000000000002/30000000-0000-4000-8000-000000000141", nil))
	if recorder.Code != http.StatusAccepted || recorder.Header().Get("X-Reviewed-Agent-Route") != "true" {
		t.Fatalf("regenerate reached status %d (reviewed=%q), want the reviewed route",
			recorder.Code, recorder.Header().Get("X-Reviewed-Agent-Route"))
	}

	if got := regeneratePatterns(t, NewRouter(config(false))); len(got) != 0 {
		t.Fatalf("without agent execution, regenerate patterns = %v, want none (no route that pretends to regenerate)", got)
	}
}

// emptySignalStore is a ledger with no signal: the route test is about the
// gates, not the rows.
type emptySignalStore struct{}

func (emptySignalStore) List(context.Context, v2security.Query) ([]v2security.Record, error) {
	return nil, nil
}

func (emptySignalStore) Get(context.Context, string, *objectids.ProjectID) (v2security.Record, error) {
	return v2security.Record{}, v2security.ErrNotFound
}

// The security signal read API's gates (ADR-0058 E5.2a, issue 2404) through
// the production router: the administration `admin` role reads the central
// list; a caller with only security.signals.project.view is refused the
// central route and passes the project gate; a caller with no grant is
// refused both.
func TestSecuritySignalReadRoutesAnswerTheirGates(t *testing.T) {
	adminRole, ok := adminaccess.LookupBuiltInRole(adminaccess.RoleAdmin)
	if !ok {
		t.Fatal("the registry has no admin role")
	}
	routerFor := func(granted ...string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:       testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator:  testPrincipalValidator{},
			PermissionResolver:  platformGateResolver{granted: granted},
			SecuritySignalStore: emptySignalStore{},
		})
	}
	serve := func(router http.Handler, path string) int {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	const (
		central       = "/api/v2/console/security_signals"
		centralDetail = "/api/v2/console/security_signals/7b0f6a52-6c1e-4f0e-9d0b-3a1c2e4f5a6b"
		project       = "/api/v2/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007"
		projectDetail = "/api/v2/elitea_core/security_signals/prompt_lib/00000000-0000-0000-0000-000000000007/7b0f6a52-6c1e-4f0e-9d0b-3a1c2e4f5a6b"
	)

	admin := routerFor(adminRole.Set()...)
	if got := serve(admin, central); got != http.StatusOK {
		t.Fatalf("an admin reads the central list: %d, want 200", got)
	}
	if got := serve(admin, centralDetail); got != http.StatusNotFound {
		t.Fatalf("an admin reads a central detail the ledger does not hold: %d, want 404", got)
	}

	projectOnly := routerFor(v2security.PermissionProjectView)
	for _, path := range []string{central, centralDetail} {
		if got := serve(projectOnly, path); got != http.StatusForbidden {
			t.Fatalf("security.signals.project.view only, %s: %d, want 403", path, got)
		}
	}
	for _, path := range []string{project, projectDetail} {
		if got := serve(projectOnly, path); got == http.StatusForbidden || got == http.StatusUnauthorized {
			t.Fatalf("security.signals.project.view, %s: %d, want past the gate", path, got)
		}
	}

	nobody := routerFor()
	for _, path := range []string{central, centralDetail, project, projectDetail} {
		if got := serve(nobody, path); got != http.StatusForbidden {
			t.Fatalf("no grant, %s: %d, want 403", path, got)
		}
	}
}

// modeGateResolver grants permissions per permission mode, so a test can
// tell an administration-mode gate from a project gate.
type modeGateResolver struct{ granted map[string][]string }

func (m modeGateResolver) ResolvePermissions(_ context.Context, _ auth.User, mode, _ string) (auth.PermissionResolution, error) {
	return auth.PermissionResolution{UserID: objectids.UserIDFromTestNumber(1), Permissions: append([]string(nil), m.granted[mode]...)}, nil
}

func (m modeGateResolver) ResolveMembershipPermissions(ctx context.Context, user auth.User, mode string) (auth.PermissionResolution, error) {
	return m.ResolvePermissions(ctx, user, mode, "")
}

// The evidence reference resolve routes (ADR-0058 E7.1b, issue 2682)
// through the production router: the central route is mounted behind
// runs.evidence.read in the administration mode only (the same permission
// held in a project does not open it, nor does security.signals.view), and
// the project route behind runs.evidence.read in the project. Past the gate,
// with no database, both answer 503.
func TestEvidenceReferenceRoutesAnswerTheirGates(t *testing.T) {
	routerFor := func(granted map[string][]string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator: testPrincipalValidator{},
			PermissionResolver: modeGateResolver{granted: granted},
		})
	}
	serve := func(router http.Handler, path string) int {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), http.MethodPost, path,
			strings.NewReader(`{"reference":"x","reason_code":"other"}`)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	const (
		central = "/api/v2/console/evidence_references/console/resolve"
		project = "/api/v2/elitea_core/evidence_references/prompt_lib/00000000-0000-0000-0000-000000000007/resolve"
	)
	administration, defaultMode := auth.PermissionModeAdministration, auth.PermissionModeDefault
	auditor := routerFor(map[string][]string{administration: {adminaccess.RunsEvidenceRead, adminaccess.SecuritySignalsView}})
	if got := serve(auditor, central); got != http.StatusServiceUnavailable {
		t.Fatalf("runs.evidence.read in the administration mode, central: %d, want 503 past the gate", got)
	}
	if got := serve(auditor, project); got != http.StatusForbidden {
		t.Fatalf("an auditor with no project grant, project route: %d, want 403", got)
	}
	member := routerFor(map[string][]string{defaultMode: {adminaccess.RunsEvidenceRead}})
	if got := serve(member, project); got != http.StatusServiceUnavailable {
		t.Fatalf("runs.evidence.read in the project, project route: %d, want 503 past the gate", got)
	}
	for name, router := range map[string]chi.Router{
		"runs.evidence.read in a project only": member,
		"security.signals.view only":           routerFor(map[string][]string{administration: {adminaccess.SecuritySignalsView}}),
		"no grant":                             routerFor(nil),
	} {
		if got := serve(router, central); got != http.StatusForbidden {
			t.Fatalf("%s, central: %d, want 403", name, got)
		}
	}
}

// The re-identification route (ADR-0058 E7.3, issue 2431) through the
// production router: mounted behind security.signals.reidentify in the
// administration mode only. Every other security signal permission, the
// same permission held in a project, and every built-in administration
// role's set are refused 403: no built-in role holds it (decision 8 rule
// 4). Past the gate, with no database, the route answers 503.
func TestReidentifyRouteAnswersItsGate(t *testing.T) {
	routerFor := func(granted map[string][]string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator: testPrincipalValidator{},
			PermissionResolver: modeGateResolver{granted: granted},
		})
	}
	const path = "/api/v2/console/security_signals/console/reidentify"
	serve := func(router http.Handler) int {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), http.MethodPost, path,
			strings.NewReader(`{"signal_id":"0b9f3c52-4c1e-4f7a-9d55-2f1c8a6e7b10","role":"actor","reason_code":"other"}`)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	administration, defaultMode := auth.PermissionModeAdministration, auth.PermissionModeDefault
	holder := routerFor(map[string][]string{administration: {adminaccess.SecuritySignalsReidentify}})
	if got := serve(holder); got != http.StatusServiceUnavailable {
		t.Fatalf("security.signals.reidentify in the administration mode: %d, want 503 past the gate", got)
	}
	refused := map[string]chi.Router{
		"the permission in a project only": routerFor(map[string][]string{defaultMode: {adminaccess.SecuritySignalsReidentify}}),
		"every other signal permission": routerFor(map[string][]string{administration: {
			adminaccess.SecuritySignalsView, adminaccess.SecuritySignalsProjectView, adminaccess.SecuritySignalsReview,
			adminaccess.SecuritySignalsManage, adminaccess.SecurityExportManage, adminaccess.RunsEvidenceRead}}),
		"no grant": routerFor(nil),
	}
	for _, role := range adminaccess.BuiltInRoles() {
		if !role.DeclaresSet() {
			continue
		}
		refused["the built-in role "+role.Name] = routerFor(map[string][]string{administration: role.Set()})
	}
	for name, router := range refused {
		if got := serve(router); got != http.StatusForbidden {
			t.Fatalf("%s: %d, want 403", name, got)
		}
	}
}

// The security signal posture route's gate (ADR-0058 E5.18, issue 2678)
// through the production router: security.signals.view passes (and, with no
// reader composed, answers 503); security.signals.project.view alone, and
// no grant, are refused 403. The static segment is not read as a signal id.
func TestSecuritySignalPostureRouteAnswersItsGate(t *testing.T) {
	routerFor := func(reader v2security.PostureReader, granted ...string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:         testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator:    testPrincipalValidator{},
			PermissionResolver:    platformGateResolver{granted: granted},
			SecuritySignalStore:   emptySignalStore{},
			SecuritySignalPosture: reader,
		})
	}
	serve := func(router http.Handler) (int, string) {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v2/console/security_signals/posture", nil))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	reader := &posture.Reader{Sources: func() posture.Sources { return posture.Sources{StoreDisabled: true} }}
	if got, body := serve(routerFor(reader, adminaccess.SecuritySignalsView)); got != http.StatusOK || !strings.Contains(body, `"store_disabled"`) {
		t.Fatalf("security.signals.view: %d %s, want 200 with the entries", got, body)
	}
	if got, _ := serve(routerFor(nil, adminaccess.SecuritySignalsView)); got != http.StatusServiceUnavailable {
		t.Fatalf("security.signals.view, no reader: %d, want 503", got)
	}
	for _, router := range []chi.Router{routerFor(reader, v2security.PermissionProjectView), routerFor(reader)} {
		if got, _ := serve(router); got != http.StatusForbidden {
			t.Fatalf("without security.signals.view: %d, want 403", got)
		}
	}
}

// The Client health route's gate (ADR-0058 E9.12, issue 2704) through the
// production router: security.signals.view passes (and answers the
// aggregates of the composed window; with no window and no pool, 503);
// security.signals.project.view alone, and no grant, are refused 403. The
// static segment is not read as a signal id.
func TestClientHealthRouteAnswersItsGate(t *testing.T) {
	routerFor := func(store v2telemetry.HealthStore, granted ...string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:       testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator:  testPrincipalValidator{},
			PermissionResolver:  platformGateResolver{granted: granted},
			SecuritySignalStore: emptySignalStore{},
			ClientHealth:        store,
		})
	}
	serve := func(router http.Handler) (int, string) {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v2/console/security_signals/client_health", nil))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	store := clientHealthStub{health: dbrepos.ClientHealth{Reports: 3, Users: 1}}
	if got, body := serve(routerFor(store, adminaccess.SecuritySignalsView)); got != http.StatusOK || !strings.Contains(body, `"reports":3`) {
		t.Fatalf("security.signals.view: %d %s, want 200 with the aggregates", got, body)
	}
	if got, _ := serve(routerFor(nil, adminaccess.SecuritySignalsView)); got != http.StatusServiceUnavailable {
		t.Fatalf("security.signals.view, no window: %d, want 503", got)
	}
	for _, router := range []chi.Router{routerFor(store, v2security.PermissionProjectView), routerFor(store)} {
		if got, body := serve(router); got != http.StatusForbidden || strings.Contains(body, `"reports"`) {
			t.Fatalf("without security.signals.view: %d %s, want 403", got, body)
		}
	}
}

type clientHealthStub struct{ health dbrepos.ClientHealth }

func (s clientHealthStub) Read(context.Context, time.Time) (dbrepos.ClientHealth, error) {
	return s.health, nil
}

// The audit export chain routes' gate (ADR-0058 E4.15a, issue 2571) through
// the production router: security.signals.manage passes (and, with no
// service composed, answers 503); security.signals.view alone, and no
// grant, are refused.
func TestAuditChainRoutesAnswerTheirGate(t *testing.T) {
	routerFor := func(granted ...string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator: testPrincipalValidator{},
			PermissionResolver: platformGateResolver{granted: granted},
		})
	}
	serve := func(router http.Handler, method, path string) int {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), method, path,
			strings.NewReader(`{"stream":"admin_audit","partition":"0","acknowledged_at_sequence":2,"reason":"r"}`)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code
	}
	routes := [][2]string{
		{http.MethodGet, "/api/v2/console/audit_export/chain_state"},
		{http.MethodPost, "/api/v2/console/audit_export/chain_reanchor"},
	}
	manage := routerFor(adminaccess.SecuritySignalsManage)
	for _, rt := range routes {
		if got := serve(manage, rt[0], rt[1]); got != http.StatusServiceUnavailable {
			t.Fatalf("security.signals.manage, %s %s: %d, want 503 past the gate", rt[0], rt[1], got)
		}
	}
	for _, router := range []chi.Router{routerFor(adminaccess.SecuritySignalsView), routerFor()} {
		for _, rt := range routes {
			if got := serve(router, rt[0], rt[1]); got != http.StatusForbidden {
				t.Fatalf("%s %s without security.signals.manage: %d, want 403", rt[0], rt[1], got)
			}
		}
	}
}

// The Audit Trail event-type read's gate (ADR-0058 E10.8, issue 3646)
// through the production router: models.admin.audit_trail.view, the trail's
// own permission, answers the vocabulary; another administration permission
// alone, and no grant, are refused 403.
func TestAuditEventTypesRouteAnswersTheAuditTrailGate(t *testing.T) {
	routerFor := func(granted ...string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator: testPrincipalValidator{},
			PermissionResolver: platformGateResolver{granted: granted},
		})
	}
	serve := func(router http.Handler) (int, string) {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), http.MethodGet,
			"/api/v2/console/audit/event_types", nil))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	code, body := serve(routerFor(adminaccess.ModelsAdminAuditTrailView))
	if code != http.StatusOK || !strings.Contains(body, `"event_type":"retention"`) ||
		!strings.Contains(body, `"legacy":true`) {
		t.Fatalf("models.admin.audit_trail.view: %d %s, want 200 with the vocabulary", code, body)
	}
	for _, router := range []chi.Router{routerFor(adminaccess.SecuritySignalsView), routerFor()} {
		if code, body := serve(router); code != http.StatusForbidden {
			t.Fatalf("without models.admin.audit_trail.view: %d %s, want 403", code, body)
		}
	}
}

// The administrator export sink routes' gate (ADR-0058 E4.3b, issue 2662)
// through the production router: security.export.manage passes (and, with
// no sink services composed, answers 503 sink_store_unavailable); other
// security permissions alone, and no grant, are refused 403.
func TestAuditExportSinkRoutesAnswerTheirGate(t *testing.T) {
	routerFor := func(granted ...string) chi.Router {
		return NewRouter(RouterConfig{
			AuthValidator:      testTokenValidator{user: authenticatedTestUser()},
			PrincipalValidator: testPrincipalValidator{},
			PermissionResolver: platformGateResolver{granted: granted},
		})
	}
	const sink = "/api/v2/console/audit_export/sinks/0b9c7d2e-4f1a-4c55-9d1e-2f6a8e3b7c10"
	routes := [][2]string{
		{http.MethodGet, "/api/v2/console/audit_export/sinks"},
		{http.MethodPost, "/api/v2/console/audit_export/sinks"},
		{http.MethodGet, sink},
		{http.MethodPut, sink},
		{http.MethodDelete, sink},
		{http.MethodPost, sink + "/test"},
		{http.MethodPost, sink + "/backfill"},
		{http.MethodGet, "/api/v2/console/audit_export/settings"},
	}
	serve := func(router http.Handler, method, path string) (int, string) {
		req := testAuthHeader(httptest.NewRequestWithContext(context.Background(), method, path, strings.NewReader(`{}`)))
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	manage := routerFor(adminaccess.SecurityExportManage)
	for _, rt := range routes {
		code, body := serve(manage, rt[0], rt[1])
		if code != http.StatusServiceUnavailable || !strings.Contains(body, "sink_store_unavailable") {
			t.Fatalf("security.export.manage, %s %s: %d %s, want 503 sink_store_unavailable past the gate", rt[0], rt[1], code, body)
		}
	}
	for _, router := range []chi.Router{routerFor(adminaccess.SecuritySignalsManage, adminaccess.SecuritySignalsView), routerFor()} {
		for _, rt := range routes {
			if code, _ := serve(router, rt[0], rt[1]); code != http.StatusForbidden {
				t.Fatalf("%s %s without security.export.manage: %d, want 403", rt[0], rt[1], code)
			}
		}
	}
}
