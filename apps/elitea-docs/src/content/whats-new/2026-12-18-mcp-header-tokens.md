---
date: 2026-12-18
---
## Remote MCP: a header token is kept in the vault, and secret references load tools

A token you type in the **Headers** of a Remote MCP (for example `Authorization: Bearer <token>`) is now moved into the project secrets when you save, and the MCP keeps a `{{secret.NAME}}` reference to it. Before, the save kept the token, the edit form hid it, and the next save removed it with no message. Now the form shows the reference, and editing other settings keeps it. **Load Tools** and agent runs also replace a `{{secret.NAME}}` reference in a header with the project secret's value; before, **Load Tools** sent the reference as typed and the server refused it. Header tokens saved by earlier releases are moved into the vault automatically. A token that an earlier save already removed must be entered again. See [Remote MCP](/integrations/mcp/remote-mcp).
