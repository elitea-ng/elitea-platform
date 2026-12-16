---
date: 2026-12-15
---
## Inventory runs start again, and line-separated scope patterns select files

**Run ingestion** and its estimate no longer fail with "The invocation named a source this facade cannot expand." An agent can now name a source by its toolkit id as a number or as a string of digits. A scope whose include or exclude patterns are saved one per line, for example through the API, now selects the files those patterns match. Before, it selected none. Patterns separated by commas still work. See [Inventory](/integrations/apps/inventory#scope-a-source).
