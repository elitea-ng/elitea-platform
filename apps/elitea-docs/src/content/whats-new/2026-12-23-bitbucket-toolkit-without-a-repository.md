---
date: 2026-12-23
---

## A Bitbucket toolkit no longer needs a repository

When you create a Bitbucket toolkit, **Project/Workspace** and **Repository** are now optional. Leave them empty to make one toolkit that works on any repository: each call names the repository it acts on. A call that names none is told so, and nothing is sent to Bitbucket. A toolkit with no repository cannot be indexed; the index run fails with a short message that says why.
