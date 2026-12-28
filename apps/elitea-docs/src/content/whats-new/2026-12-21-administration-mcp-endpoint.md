---
date: 2026-12-21
---

## Administration MCP endpoint: the access rules, off by default

The deployment has a new endpoint for AI clients that administer it, `/mcp/admin`. It is **off by default**, it has no tools yet, and no client can sign in to it yet. This release adds its access rules: a token must be issued for this endpoint, cookies and API keys are never read, and web pages of other sites are refused. A sign-in for it ends after 8 hours, or at once when you turn the setting off. The desktop app, the mobile app and Pi sign in as before. See [Agentic administration](/console/agentic-administration).
