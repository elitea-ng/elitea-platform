# MCP authorization card for pipeline MCP nodes (#3960)

**What changed.** A pipeline whose MCP node uses a Remote MCP that needs
authorization now pauses on the "Toolkit Authorization Required" card, as an
agent does. Before, the run was refused with
`PIPELINE_NODE_TYPE_NOT_AVAILABLE` ("This pipeline uses a node type that is
not available on this deployment"). This holds when an LLM node of the same
pipeline uses the same MCP too.

A nested agent's MCP still needs the owner to approve the delegation
(ADR-0039); that refusal (`DELEGATION_GRANT_MISSING`) is unchanged and names
the MCP.

**Who is affected.** Pipeline users in all clients; API clients that matched
the old refusal code for this case now receive an MCP authorization pause.

**What to do.** Nothing. No contract or migration change.
