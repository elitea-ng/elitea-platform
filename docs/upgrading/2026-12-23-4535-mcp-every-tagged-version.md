# MCP: every version tagged `mcp` is a tool

**What changed.** The MCP endpoints of a project (project-wide and the `applications` category) listed one tool per
agent or pipeline: the newest version tagged `mcp`. They now list one tool per tagged version. The newest tagged version keeps
its tool name. Each older tagged version is added as `<agent>__<version>`, with a short code from the agent name and the version name when that name is taken or longer than 64 characters. The version-scoped URL is unchanged.

**Who is affected.** Owners of MCP clients, and administrators whose agents have several versions tagged `mcp`. `tools/list`
gets longer, and a client that passes the whole list to a model sends more tool definitions. Clients that call tools by the plain
name see no change.

**What to do.** Nothing is required. To keep an older version out of the list, remove its `mcp` tag. A client that stores tool
names should expect that renaming an agent or a version renames its tool. No migration and no contract change.
