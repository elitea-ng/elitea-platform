package nativeauth

// The scopes of the two coding resources (ADR-0064 Amendment 2, A2.3). They
// are names a discovery document lists and a token of the resource carries; a
// scope only ever narrows what the person may already do.
const (
	ScopeProjectMCPTools  = "project.mcp.tools"
	ScopeProjectMCPAgents = "project.mcp.agents"
	ScopeModelInvoke      = "llm.invoke"
)

// CodingScopes lists the scopes of a coding resource: the project MCP server
// or the model endpoint. The administration endpoint's scopes belong to
// adminaccess, and any other kind has none.
func CodingScopes(kind ResourceKind) []string {
	switch kind {
	case ResourceProjectMCP:
		return []string{ScopeProjectMCPTools, ScopeProjectMCPAgents}
	case ResourceModel:
		return []string{ScopeModelInvoke}
	}
	return nil
}
