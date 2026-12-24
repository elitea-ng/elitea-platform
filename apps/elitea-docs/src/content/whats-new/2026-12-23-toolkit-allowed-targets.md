---
date: 2026-12-23
---

## Limit a toolkit to some repositories or projects

The GitHub, Bitbucket, Azure DevOps (Repos, Boards, Plans and Wiki) and qTest toolkits have a new optional setting, **Allowed Targets**. It is a list of the repositories, projects or qTest project numbers the toolkit may use. A call outside the list is refused before it is sent, with the code `toolkit.target_not_allowed`, and the answer names the list. A toolkit's own repository or project must be on the list, or the toolkit is not saved. An empty list means no limit, so a toolkit that has none works as before.

The list is part of the approval when an agent that has the toolkit is attached to another agent. A list that grows makes the approval stale, and the agent that is called uses only the targets that were approved. The Bitbucket answer for a call with no repository now has the code `toolkit.target_required`.
