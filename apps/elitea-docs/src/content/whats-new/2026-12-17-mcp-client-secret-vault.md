---
date: 2026-12-17
---
## Remote MCP: the Client Secret is kept in the vault and survives an edit

The **Client Secret** of a Remote MCP is now stored in the project vault when you save the MCP, like every other secret field. Before, it was saved with the ordinary settings, the edit form showed it empty, and the next save of the settings removed it. Now editing and saving other settings keeps it, and runs and the OAuth sign-in read it from the vault. Client secrets saved by earlier releases are moved into the vault automatically. A client secret that an earlier save already removed must be entered again. See [Remote MCP](/integrations/mcp/remote-mcp).
