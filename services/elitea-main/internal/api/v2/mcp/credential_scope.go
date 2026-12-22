package mcp

// What a session of an `mcp` client may do at the project MCP server
// (ADR-0064 Amendment 2, A2.3).
//
// The route's authentication opened the request for a token that holds at
// least one of the two scopes. This file decides, tool by tool, which one a
// tool needs:
//
//	project.mcp.agents   an agent or a pipeline (a tool that starts a run)
//	project.mcp.tools    every other tool: toolkit tools and the fixed
//	                     internal categories
//
// A scope only cuts. It is checked in ADDITION to what the person may do in the
// project, which every tool already checks against the person's roles read at
// this call (authorizeRun, authorizePermission, the internal executors). A
// token never sees, and so never calls, a tool its scopes do not cover. Every
// other credential, a personal access token above all, passes unchanged.

import (
	"net/http"
	"slices"

	apimw "github.com/elitea-ng/elitea-platform/services/elitea-main/internal/api/middleware"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/auth"
	"github.com/elitea-ng/elitea-platform/services/elitea-main/internal/nativeauth"
)

// scopedCredential is the principal of the request when its credential is an
// `mcp` session, which is the only credential that carries scopes.
func scopedCredential(r *http.Request) (auth.User, bool) {
	user, ok := auth.UserFromContext(r.Context())
	if !ok || user.CredentialKind != auth.CredentialKindMCP {
		return auth.User{}, false
	}
	return user, true
}

// neededScope is the scope a tool needs.
func neededScope(tool Tool) string {
	if tool.runnableAgent() || tool.startsRun() {
		return nativeauth.ScopeProjectMCPAgents
	}
	return nativeauth.ScopeProjectMCPTools
}

// startsRun reports whether a fixed internal tool starts an agent or a
// pipeline run: running a pipeline, and sending a message to a conversation
// (which runs the application or the model behind it).
func (t Tool) startsRun() bool {
	return t.internalBuilderOperation == internalBuilderRunPipeline || t.internalChatOperation == internalChatSend
}

// missingScope is the scope the request's credential lacks for tool, "" when
// it holds it or holds no scopes by design.
func missingScope(r *http.Request, tool Tool) string {
	user, scoped := scopedCredential(r)
	if !scoped {
		return ""
	}
	if needed := neededScope(tool); !slices.Contains(user.CredentialScopes, needed) {
		return needed
	}
	return ""
}

// visibleToCredential drops the tools the credential's scopes do not cover from
// a listing. A credential with no scopes by design (every kind but `mcp`) keeps
// them all.
func visibleToCredential(r *http.Request, tools []Tool) []Tool {
	if _, scoped := scopedCredential(r); !scoped {
		return tools
	}
	return slices.DeleteFunc(slices.Clone(tools), func(tool Tool) bool { return missingScope(r, tool) != "" })
}

// refuseScope answers 403 insufficient_scope for the tool. It returns true
// when it did.
func refuseScope(w http.ResponseWriter, r *http.Request, tool Tool) bool {
	needed := missingScope(r, tool)
	if needed == "" {
		return false
	}
	user, _ := scopedCredential(r)
	apimw.RefuseInsufficientScope(w, r, apimw.SourceProjectMCPToken, user, needed)
	return true
}
