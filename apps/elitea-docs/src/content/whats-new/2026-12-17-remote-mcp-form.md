---
date: 2026-12-17
---
## Remote MCP: the URL is required, and the form shows its defaults

A Remote MCP can no longer be saved without a server URL. **Save** stays available, and a save with no URL creates nothing and shows **Enter the URL of the MCP server.** under **URL**. Before, the MCP was created and its page could never load its tools. See [Remote MCP](/integrations/mcp/remote-mcp).

A new Remote MCP now opens with the values a save stores: **Timeout** and **Cache TTL** 300, **Enable Caching** and **Verify TLS Certificates** on. **Timeout**, **Cache TTL** and **Enable Caching** have info tooltips.

Also in this release: **Raw JSON** shows a toolkit's description, and on a saved toolkit or MCP page, **Discard** (named **Cancel** before) puts back the saved values in Raw JSON as well as in the form.
