package main

import (
	"context"
	"net/http"
	"slices"

	"github.com/go-chi/chi/v5"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	v2deepwiki "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/deepwiki"
	v2inventory "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/v2/inventory"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth/runtoken"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/transport/internaltoolgrpc"
)

// governedProviderAuth is the API group's authentication with a governed
// run's token admitted for AudienceProviderTools in the facade path's own
// project (#4015, ADR-0039 A1.6). Only the facade instances the provider
// bridge's governed handler serves use it; no public route does. Nil
// validator (no governed deployment): the configuration is returned as is,
// and the token stays refused.
func governedProviderAuth(base apimw.AuthConfig, validator apimw.RunTokenValidator) apimw.AuthConfig {
	if validator == nil {
		return base
	}
	scoped := base
	scoped.RunTokens = &apimw.RunTokenScope{
		Audience: runtoken.AudienceProviderTools, Validator: validator,
		Project: func(r *http.Request) string { return chi.URLParam(r, "project_id") },
	}
	return scoped
}

// governedProviderHandler is the handler the provider bridge serves a
// governed run's in-process calls on: the toolkit row and type catalogue
// reads (bound by the router) and the two facades, each instance built with
// governedProviderAuth. It is never mounted on the public router. The facade
// routes admit only the governed allowlist's tools, the same list the bridge
// enforces (defence in depth: nothing but the bridge reaches this handler).
func governedProviderHandler(toolkits http.Handler, deepwiki, inventory http.Handler) http.Handler {
	allowlist := internaltoolgrpc.GovernedProviderTools()
	allowed := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !slices.Contains(allowlist[chi.URLParam(r, "toolkit_name")], chi.URLParam(r, "tool_name")) {
				http.Error(w, internaltoolgrpc.GovernedRefusalCode, http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	router := chi.NewRouter()
	router.Method(http.MethodGet, "/api/v2/elitea_core/tool/prompt_lib/{projectID}/{toolkitID}", routedAfresh(toolkits))
	router.Method(http.MethodGet, "/api/v2/elitea_core/toolkits/prompt_lib/{projectID}", routedAfresh(toolkits))
	for _, facade := range []struct {
		invoke, invocation string
		handler            http.Handler
	}{
		{v2deepwiki.InvokePath, v2deepwiki.InvocationPath, deepwiki},
		{v2inventory.InvokePath, v2inventory.InvocationPath, inventory},
	} {
		if facade.handler == nil {
			continue
		}
		guarded := allowed(routedAfresh(facade.handler))
		router.Method(http.MethodPost, facade.invoke, guarded)
		router.Method(http.MethodGet, facade.invocation, guarded)
		router.Method(http.MethodDelete, facade.invocation, guarded)
	}
	return router
}

// routedAfresh serves next as a request no router has matched yet: next is a
// router of its own over the same full paths, which a matched route context
// would make it skip.
func routedAfresh(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), chi.RouteCtxKey, (*chi.Context)(nil))))
	})
}
