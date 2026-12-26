---
date: 2026-12-26
---

## Azure DevOps Boards: the list of allowed projects also covers work items

The setting **Allowed Targets** of an Azure DevOps Boards toolkit now limits more than the project a call names. A call that takes a work item id (get, update, delete, link, comments, attach a file) first reads the project of the work item, and is refused with `toolkit.target_not_allowed` if that project is not on the list. A search by WIQL or by text returns only work items of the listed projects, even when the query names other projects. A work item cannot be moved to a project that is not on the list.

A toolkit without a list works as before.

An index run now keeps the repository or project it read, and a scheduled run reads that one again. If the list no longer holds it, the run fails with `target_not_allowed`.
