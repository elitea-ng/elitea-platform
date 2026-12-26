---
date: 2026-12-25
---
## Azure DevOps: search code and search work items by text

The Azure DevOps repos toolkit has a **Search code** tool, and the boards toolkit has a **Search work items by text** tool. Both use the Azure DevOps Search service, return short summaries with a `next_skip` to page on, and are read tools. Search runs on its own address, `almsearch.dev.azure.com`; a deployment that limits outbound addresses must allow it. See [ADO repos](/integrations/toolkits/ado_repos_toolkit) and [ADO boards](/integrations/toolkits/ado_boards_toolkit).
