---
date: 2026-12-31
---

## Built-in tools state whether they read or write

The tools of the Jira, Confluence, GitHub, GitLab, Bitbucket, Azure DevOps, SharePoint, wiki, spreadsheet, document and presentation toolkits now carry an explicit category. Tools that create or edit a record in the connected system are `write`, which is what they were treated as before, so no approval changes for them. A few tools that only read, such as reading a wiki page or a spreadsheet range, are now `read`. Under an approval policy that names `write` for a risk tier, these read tools no longer ask at that tier. Tools that notify people, publish, remove something, take a raw request or call a model stay undeclared and keep asking.
