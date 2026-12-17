# Remote MCP: Max Tool Description Length (#3952)

**What changed.** The Remote MCP (`mcp`) toolkit type serves a new setting,
`max_tool_description_length` (integer, default `0`, minimum `0`), and the
agent worker honours it. `0` keeps each tool description whole. A positive
value shortens a longer description to that many characters at a sentence,
line or word boundary, ends it with `...`, and keeps the line naming the MCP
server, as the legacy SDK did (one difference: a stop followed by more text, such as
the dot in `v1.2`, is not taken for a sentence end). A whole float such as
`500.0` counts as `500`. A negative or non-numeric value is treated as `0`,
and a non-numeric one is logged. Prebuilt `mcp_*` types do not have the setting
yet (#4055).

**Who is affected.** Users and API clients that create or edit Remote MCP
toolkits. The form shows the new field; existing toolkits keep full
descriptions.

**What to do.** Nothing. No contract or migration change.
