---
date: 2026-12-25
---

## GitHub App: project board writes use the token of the board's repository

With GitHub App credentials, **Create issue on project** and **Update issue on project** now use a token for the board's repository to change the board and its fields, and a token for the issue's repository to create or change the issue, its labels and its assignees. Before, both used a token for the toolkit's own repository, so a board in another repository could not be written. The App must be installed on each repository the call names; a call that names one it is not installed on is refused before anything is written. See [GitHub toolkit](/integrations/toolkits/github_toolkit#naming-another-repository-in-a-call).
