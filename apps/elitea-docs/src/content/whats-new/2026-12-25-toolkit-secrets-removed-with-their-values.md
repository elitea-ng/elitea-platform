---
date: 2026-12-25
---

## Toolkits: an old secret is deleted when its value is replaced or the toolkit is deleted

When you rotate or clear a secret value of a toolkit (an API token, a client secret or an MCP header), or delete the toolkit, the secret that held the earlier value is now deleted from the project vault. Before, it stayed there with nothing using it. A secret that another toolkit, a saved credential, a copy or any other saved setting still uses is kept. See [Toolkits](/menus/toolkits).
