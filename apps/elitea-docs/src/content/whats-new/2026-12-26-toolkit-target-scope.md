---
date: 2026-12-26
---

## A required list of allowed targets, and the target on every approval

A GitHub, Bitbucket, Azure DevOps or qTest toolkit can have a list of allowed targets, and the toolkit form now has a field for it. An approval card shows where the call goes, also when the model sent no target, and the approval ledger records the same text. The review of an agent used as a tool names the list of each toolkit, and says when it grew and needs approval again. An administrator can set **Toolkit Target Scope** to `required`, and the governed profile always does: a toolkit that can write is then saved only with a list. The default is `open`, so nothing changes until you turn it on. **Admin › Toolkits** shows the toolkits that the setting would refuse, so you can add the lists first.
