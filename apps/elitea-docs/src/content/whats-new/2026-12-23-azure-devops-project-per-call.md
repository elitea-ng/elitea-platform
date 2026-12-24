---
date: 2026-12-23
---

## Azure DevOps and QTest: pick the project of a call, and list what you can use

Every tool of the Azure DevOps Repos, Boards, Wiki and Test Plans toolkits now takes an optional **project**, and the Repos tools that act on one repository also take **repository_id**. QTest tools already took **project_id**. Leave them empty to use the toolkit's own. **Allowed Targets** is checked for each call, and a call outside the list is refused before anything is sent.

A toolkit can now be saved with no project (and, for Repos, no repository). Every call then has to name one.

Each of these toolkits also has one new read-only tool that lists what the credential can reach, cut to **Allowed Targets**: **List repositories** (GitHub, Bitbucket, Azure DevOps Repos) and **List projects** (Azure DevOps Boards, Wiki and Test Plans, and QTest). At most 1,000 entries are read before the list is applied. See [Azure DevOps Repos toolkit](/integrations/toolkits/ado_repos_toolkit#limit-the-toolkit-to-some-projects-or-repositories).
