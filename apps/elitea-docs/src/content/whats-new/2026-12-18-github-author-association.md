---
date: 2026-12-18
---
## GitHub issues and pull requests name who wrote them

The GitHub toolkit's issue and pull-request tools now return `author_association` for each issue, pull request and comment: for example `MEMBER`, `CONTRIBUTOR` or `NONE` for someone with no relation to the repository. An agent's instructions can then act only on requests from members and triage the rest read-only. The new [Factory agents](/how-tos/agents-pipelines/factory-agents#untrusted-issue-text) page gives the full recipe, with the approval policy and guardrails that keep an outsider's issue from leading to a write. See [GitHub](/integrations/toolkits/github_toolkit#who-wrote-an-issue-or-a-pull-request).
