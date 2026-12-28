---
date: 2026-12-25
---
## Nesting limits align at depth 6

Elitea now supports up to 6 nesting levels for ordinary pipeline graph scopes, sub-agents, and the default delegation depth. Before, ordinary graph scopes stopped at 4, default delegation depth was 4, and sub-agents stopped at 2 or 4 depending on the layer.

The platform widens saved-child member paths and web ancestry call ID checks to 1024 characters so 6-tier paths stay intact. Live and reloaded sub-agent lanes now nest recursively up to depth 6, and deep rows in the execution tree rail cap indentation so labels stay readable. Nested pipelines also keep separate Map and Parallel timeline groups.
