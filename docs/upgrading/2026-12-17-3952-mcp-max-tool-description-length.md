# Remote MCP: Max Tool Description Length (#3952)

**What changed.** The Remote MCP (`mcp`) toolkit type serves a new setting,
`max_tool_description_length` (integer, default `0`, minimum `0`), and the
agent worker honours it. `0` keeps each tool description whole. A positive
value shortens a longer description to that many characters at a sentence,
line or word boundary, ends it with `...`, and keeps the line naming the MCP
server, as the legacy SDK did. A negative or non-numeric value is treated as
`0`.

**Who is affected.** Users and API clients that create or edit Remote MCP
toolkits. The form shows the new field; existing toolkits keep full
descriptions.

**What to do.** Nothing. No contract or migration change.
