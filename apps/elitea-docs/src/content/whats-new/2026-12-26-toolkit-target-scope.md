---
date: 2026-12-26
---

## Require a list of allowed targets

A new setting, **Toolkit Target Scope**, is under Agent rules, Connector Catalogue. With `required`, a GitHub, Bitbucket, Azure DevOps or qTest toolkit that can write is saved only with a list of allowed targets. The default is `open`, so nothing changes until you turn it on. The governed profile always uses `required`. Toolkits that are already saved keep running; only the next save needs the list. Run `elitea-main toolkit-targets-report` first to see which toolkits have no list.
