---
date: 2026-12-23
---

## Every version tagged `mcp` is an MCP tool

Until now an agent or pipeline with several versions tagged `mcp` showed only its newest tagged version to MCP clients. Now every tagged version is a tool. The newest keeps the plain name, so existing clients do not change. Each older tagged version is a second tool named `<agent>__<version>`, and the description says which version it runs. To stop serving a version, remove its tag. See [Elitea as an MCP server](/integrations/mcp/mcp-server).
