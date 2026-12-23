---
date: 2026-12-23
---

## Sprint metric for Analyse Jira

`calculate_jira_metrics` has a new metric, `sprint`. For each sprint it gives the issues and story points that were committed, added, removed and completed. `get_jira_issues` now also writes a sprint-changes file that this metric reads, together with the file from `get_jira_sprints`. See the Analyse Jira page for the rules.
