---
date: 2026-12-23
---

## Azure DevOps: agents can read pull requests with more than 100 changed files

The Azure DevOps repositories toolkit now reads every changed file of a pull request, up to 5,000, instead of refusing a pull request with more than 100 files. **List pull request files** says how many files there are and how many it returned, and tells the agent how to read the next part with `offset`. New optional arguments help with large pull requests: `paths_only`, `max_files`, `offset`, `name_filter` and `change_types`. A pull request of up to 100 files reads as before. See [ADO repos toolkit](/integrations/toolkits/ado_repos_toolkit#large-pull-requests).
